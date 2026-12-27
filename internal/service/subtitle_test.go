package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/adamscao/videoshare/internal/config"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func words(start, step float64, list ...string) []TranscriptWord {
	var out []TranscriptWord
	for i, w := range list {
		t := start + float64(i)*step
		out = append(out, TranscriptWord{Start: t, End: t + step, Word: w})
	}
	return out
}

func cueTexts(cues []Cue) []string {
	var out []string
	for _, c := range cues {
		out = append(out, c.Text)
	}
	return out
}

func TestBuildCues(t *testing.T) {
	tests := []struct {
		name  string
		words []TranscriptWord
		want  []string
	}{
		{"sentences", words(0, 0.3, " Hello", " there.", " How", " are", " you?"), []string{"Hello there. How are you?"}},
		{"abbreviations", words(0, 0.3, " Mr.", " Smith", " left", " the", " U.S.", " today."), []string{"Mr. Smith left the U.S. today."}},
		{"pause", append(words(0, 0.3, " one", " two"), words(5, 0.3, " three")...), []string{"one two", "three"}},
		{"longer sentences", words(0, 0.7, " Hello", " there.", " How", " are", " you?"), []string{"Hello there.", "How are you?"}},
		{"chinese without spaces", words(0, 0.7, "你", "好。", "再", "见"), []string{"你好。", "再见"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cueTexts(buildCues(&Transcript{Words: tt.words})); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildCuesLimits(t *testing.T) {
	var list []string
	for i := 0; i < 200; i++ {
		list = append(list, " word")
	}
	cues := buildCues(&Transcript{Words: words(0, 0.25, list...)})
	total := 0
	for i, c := range cues {
		total += len(strings.Fields(c.Text))
		if c.End-c.Start > cueMaxSeconds+0.01 || textWidth(c.Text) > cueMaxWidth {
			t.Errorf("cue %d too long: %.2fs %q", i, c.End-c.Start, c.Text)
		}
		if i > 0 && c.Start < cues[i-1].End-0.001 {
			t.Errorf("cue %d overlaps the previous one", i)
		}
	}
	if total != 200 {
		t.Errorf("lost words: %d/200", total)
	}
}

func TestBuildCuesFromOldTranscript(t *testing.T) {
	got := buildCues(&Transcript{Segments: []TranscriptSegment{{0, 2, " a"}, {2, 3, "  "}, {3, 4, " b"}}})
	if !reflect.DeepEqual(cueTexts(got), []string{"a", "b"}) {
		t.Errorf("got %+v", got)
	}
}

func TestIsChinese(t *testing.T) {
	seg := func(s string) []TranscriptSegment { return []TranscriptSegment{{Text: s}} }
	tests := []struct {
		t    Transcript
		want bool
	}{
		{Transcript{Language: "zh"}, true},
		{Transcript{Language: "chinese"}, true},
		{Transcript{Language: "en", Segments: seg("the word 中文")}, false},
		{Transcript{Language: "ja", Segments: seg("日本語")}, false},
		{Transcript{Language: "auto", Segments: seg("今天天气很好")}, true}, // old cached long videos
		{Transcript{Language: "auto", Segments: seg("今日は天気がいい")}, false},
		{Transcript{Language: "auto", Segments: seg("hello")}, false},
	}
	for _, tt := range tests {
		if got := tt.t.isChinese(); got != tt.want {
			t.Errorf("isChinese(%+v) = %v", tt.t, got)
		}
	}
}

func TestChunkCuts(t *testing.T) {
	frames := func(seconds float64) []float64 {
		levels := make([]float64, int(seconds/frameSeconds))
		for i := range levels {
			levels[i] = 1000
		}
		return levels
	}
	if got := chunkCuts(frames(20)); len(got) != 2 {
		t.Errorf("short audio should not be split: %v", got)
	}

	levels := frames(60)
	for i := 1000; i < 1015; i++ { // a pause at 20.0-20.3 s
		levels[i] = 10
	}
	got := chunkCuts(levels)
	if got[1] < 20 || got[1] > 20.3 {
		t.Errorf("first cut should be in the pause: %v", got)
	}
	for i := 1; i < len(got); i++ {
		if d := got[i] - got[i-1]; d <= 0 || d > chunkMaxSeconds+0.01 {
			t.Errorf("piece %d is %.2fs long", i, d)
		}
	}
}

func TestMergeTranscripts(t *testing.T) {
	got := mergeTranscripts([]*Transcript{
		{Language: "en", Text: "long enough", Words: words(0, 5, " a")},
		{Language: "ja", Text: " ♪ ♪", Words: words(0, 1, " ♪")},
		{Language: "ja", Text: " *music*", Words: words(0, 1, " *music*")},
		{Language: "ja", Text: "b", Words: words(1, 1, " b"), Segments: []TranscriptSegment{{1, 2, " b"}}},
	}, []float64{0, 20, 40, 60, 70})
	if len(got.Words) != 2 || got.Words[1].Start != 61 || got.Segments[0].Start != 61 {
		t.Errorf("wrong words or offsets: %+v", got)
	}
	if got.Language != "en" || got.Duration != 70 {
		t.Errorf("language %q, duration %v", got.Language, got.Duration)
	}
}

func TestApplyPunctuation(t *testing.T) {
	w := words(0, 0.2, "你", "好", "今", "天", "好")
	if applyPunctuation(w, "您好，今天好。") {
		t.Error("changed text must be rejected")
	}
	if !applyPunctuation(w, "你好，今天好。") {
		t.Fatal("rejected")
	}
	if got := joinWords(w); got != "你好，今天好" {
		t.Errorf("got %q", got)
	}
}

func TestLongSentenceHasNoOrphans(t *testing.T) {
	text := "These documents in front of me contain important clues as to the real identity of Satoshi Nakamoto, the pseudonymous inventor of Bitcoin."
	var list []string
	for _, w := range strings.Fields(text) {
		list = append(list, " "+w)
	}
	cues := buildCues(&Transcript{Text: text, Words: words(0, 0.4, list...)})
	if got := strings.Join(cueTexts(cues), " "); got != text {
		t.Errorf("text changed: %q", got)
	}
	for _, c := range cues {
		if textWidth(c.Text) < 20 {
			t.Errorf("orphan line %q in %q", c.Text, cueTexts(cues))
		}
	}
}

func TestRenderVTT(t *testing.T) {
	got := renderVTT([]Cue{
		{Start: 0, End: 1.9996, Text: "a < b & c", Translation: "甲 < 乙"},
		{Start: 3661.5, End: 3662, Text: "你好"},
	})
	want := "WEBVTT\n\n1\n00:00:00.000 --> 00:00:02.000\n<v original>a &lt; b &amp; c</v>\n<v chinese>甲 &lt; 乙</v>\n\n" +
		"2\n01:01:01.500 --> 01:01:02.000\n你好\n\n"
	if got != want {
		t.Errorf("got:\n%s", got)
	}
}

func TestNormalizeSubtitle(t *testing.T) {
	srt := "1\r\n00:00:01,000 --> 00:00:02,500\r\n你好, 世界\r\n"
	want := "WEBVTT\n\n1\n00:00:01.000 --> 00:00:02.500\n你好, 世界\n"
	gbk, err := simplifiedchinese.GBK.NewEncoder().String(srt)
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]string{"utf8": srt, "bom": "\xef\xbb\xbf" + srt, "gbk": gbk, "vtt": want} {
		if got := normalizeSubtitle([]byte(in)); got != want {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// fakeAI serves chat completions; reply receives the requested lines.
func fakeAI(t *testing.T, reply func(call int, lines []translateLine) (int, interface{})) *aiClient {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &req)
		var input struct{ Lines []translateLine }
		json.Unmarshal([]byte(req.Messages[1].Content), &input)

		status, out := reply(int(atomic.AddInt32(&calls, 1)), input.Lines)
		content, _ := json.Marshal(map[string]interface{}{"lines": out})
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []interface{}{map[string]interface{}{"message": map[string]string{"content": "```json\n" + string(content) + "\n```"}}},
		})
	}))
	t.Cleanup(srv.Close)
	c := newAIClient(config.AIConfig{APIBase: srv.URL})
	c.retryDelay = 0
	return c
}

type outLine struct {
	ID  int    `json:"id"`
	Src string `json:"src"`
	Zh  string `json:"zh"`
}

func testCues(n int) []Cue {
	cues := make([]Cue, n)
	for i := range cues {
		cues[i].Text = fmt.Sprintf("%c%c line", 'a'+i%26, 'a'+i/26)
	}
	return cues
}

func checkTranslations(t *testing.T, cues []Cue) {
	t.Helper()
	for i, c := range cues {
		if c.Translation != "译"+c.Text {
			t.Fatalf("cue %d: %q -> %q", i, c.Text, c.Translation)
		}
	}
}

func TestTranslateRepairsShiftedAndMergedAnswers(t *testing.T) {
	c := fakeAI(t, func(call int, lines []translateLine) (int, interface{}) {
		var out []outLine
		for i, l := range lines {
			src := l
			if len(lines) == translateBatch && i > 10 { // model merged two lines, all later ones shift
				if i+1 == len(lines) {
					break
				}
				src = lines[i+1]
			}
			out = append(out, outLine{l.ID, src.Text, "译" + src.Text})
		}
		return 200, out
	})
	cues := testCues(translateBatch*2 + 5)
	if err := c.translateCues(cues, "t"); err != nil {
		t.Fatal(err)
	}
	checkTranslations(t, cues)
}

func TestTranslateRetriesServerErrors(t *testing.T) {
	c := fakeAI(t, func(call int, lines []translateLine) (int, interface{}) {
		if call <= 2 {
			return http.StatusTooManyRequests, nil
		}
		var out []outLine
		for _, l := range lines {
			out = append(out, outLine{l.ID, l.Text, "译" + l.Text})
		}
		return 200, out
	})
	cues := testCues(5)
	if err := c.translateCues(cues, "t"); err != nil {
		t.Fatal(err)
	}
	checkTranslations(t, cues)
}

func TestTranslateFailureIsReported(t *testing.T) {
	c := fakeAI(t, func(int, []translateLine) (int, interface{}) { return http.StatusUnauthorized, nil })
	if err := c.translateCues(testCues(3), "t"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v", err)
	}
}

func TestLacksPunctuation(t *testing.T) {
	if lacksPunctuation("第一，这个。第二，那个。") {
		t.Error("punctuated text")
	}
	if !lacksPunctuation("第一，这个。" + strings.Repeat("字", 30)) {
		t.Error("half punctuated text")
	}
}

func TestTranslateAsksAgainForLeftoverWords(t *testing.T) {
	c := fakeAI(t, func(call int, lines []translateLine) (int, interface{}) {
		if call == 1 {
			return 200, []outLine{{0, "clues from his", "从他的 writings 中"}}
		}
		return 200, []outLine{{0, "clues from his", "从他的文章中"}}
	})
	cues := []Cue{{Text: "clues from his writings"}}
	if err := c.translateCues(cues, ""); err != nil || cues[0].Translation != "从他的文章中" {
		t.Errorf("%v %q", err, cues[0].Translation)
	}
}

func TestDropSoundNotes(t *testing.T) {
	in := words(0, 0.5, " *water", " splashing*", " -", " Help!", " [Music]", " Now", " *", " go.")
	if got := joinWords(dropSoundNotes(in)); got != "Help! Now go." {
		t.Errorf("got %q", got)
	}
	unclosed := words(0, 0.5, " *oops", " still", " speech")
	if got := len(dropSoundNotes(unclosed)); got != 3 {
		t.Errorf("unclosed note swallowed speech, %d words left", got)
	}
}

func TestSmoothCuesRemovesOverlap(t *testing.T) {
	cues := smoothCues([]Cue{{Start: 0, End: 5, Text: "a"}, {Start: 4.8, End: 8, Text: "b"}}, cueMaxWidth)
	if cues[1].Start < cues[0].End {
		t.Errorf("overlap: %+v", cues)
	}
}

func TestTranslateAsksAgainForRepeatedLines(t *testing.T) {
	c := fakeAI(t, func(call int, lines []translateLine) (int, interface{}) {
		var out []outLine
		for _, l := range lines {
			zh := "只会更糟"
			if call > 1 {
				zh = "源于美国的干预"
			}
			out = append(out, outLine{l.ID, l.Text, zh})
		}
		return 200, out
	})
	cues := []Cue{{Text: "in the country resulting"}, {Text: "from the intervention"}}
	if err := c.translateCues(cues, ""); err != nil || cues[1].Translation != "源于美国的干预" {
		t.Errorf("%v %+v", err, cues)
	}
}

func TestPhantomYouIsDropped(t *testing.T) {
	cues := buildCues(&Transcript{Words: append(words(0, 0.5, " you", " you"), words(5, 0.7, " You.", " Me", " too.")...)})
	if got := cueTexts(cues); !reflect.DeepEqual(got, []string{"You.", "Me too."}) && !reflect.DeepEqual(got, []string{"You. Me too."}) {
		t.Errorf("got %q", got)
	}
}
