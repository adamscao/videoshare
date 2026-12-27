package service

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	cueMaxSeconds = 7.0
	cueMaxWidth   = 74  // in Latin letters; a CJK character counts as two
	cueMaxCJK     = 44  // same unit, for speech in a CJK language
	cueMaxGap     = 0.8 // a longer pause always starts a new cue
	cueMinSeconds = 1.2 // shorter cues are merged or stay on screen longer
)

// Cue is one subtitle line. Translation is empty for Chinese speech.
type Cue struct {
	Start, End  float64
	Text        string
	Translation string
}

// buildCues regroups words into readable lines that end at sentence or clause
// boundaries. Transcripts without word timestamps keep Whisper's segments.
func buildCues(t *Transcript) []Cue {
	var cues []Cue
	if len(t.Words) == 0 {
		for _, seg := range t.Segments {
			if text := strings.TrimSpace(soundNote.ReplaceAllString(seg.Text, "")); len(letters(text)) > 0 {
				cues = append(cues, Cue{Start: seg.Start, End: seg.End, Text: text})
			}
		}
		return cues
	}

	limit := cueMaxWidth
	if letters := []rune(t.Text); textWidth(t.Text) > len(letters)*3/2 {
		limit = cueMaxCJK
	}

	// Sentences first, then break up the ones that are too long.
	var sentence []TranscriptWord
	flush := func() {
		for _, part := range splitSentence(sentence, limit) {
			cues = append(cues, wordsToCue(part))
		}
		sentence = nil
	}
	for _, w := range dropSoundNotes(t.Words) {
		if n := len(sentence); n > 0 && w.Start-sentence[n-1].End > cueMaxGap {
			flush()
		}
		sentence = append(sentence, w)
		if endsSentence(joinWords(sentence)) {
			flush()
		}
	}
	flush()

	return smoothCues(cues, limit)
}

// dropSoundNotes removes labels like "*water splashing*" or "[music]", which may
// span several words, and stray dashes and notes.
func dropSoundNotes(words []TranscriptWord) []TranscriptWord {
	const maxNoteWords = 8
	var out []TranscriptWord
	for i := 0; i < len(words); i++ {
		text := strings.TrimSpace(words[i].Word)
		if strings.HasPrefix(text, "*") || strings.HasPrefix(text, "[") {
			end := "]"
			if text[0] == '*' {
				end = "*"
			}
			closing := -1
			for j := i; j < min(i+maxNoteWords, len(words)); j++ {
				rest := strings.TrimSpace(words[j].Word)
				if j == i {
					rest = rest[1:]
				}
				if strings.Contains(rest, end) {
					closing = j
					break
				}
			}
			if closing >= 0 {
				i = closing
				continue
			}
		}
		if strings.Trim(text, "-–—♪♫* ") == "" {
			continue
		}
		out = append(out, words[i])
	}
	return out
}

func joinWords(words []TranscriptWord) string {
	var b strings.Builder
	for _, w := range words {
		b.WriteString(w.Word)
	}
	return strings.TrimSpace(b.String())
}

func wordsToCue(words []TranscriptWord) Cue {
	return Cue{Start: words[0].Start, End: words[len(words)-1].End, Text: joinWords(words)}
}

// Words that a new line can naturally start with.
var lineStarters = map[string]bool{
	"and": true, "but": true, "or": true, "so": true, "because": true, "that": true,
	"which": true, "who": true, "when": true, "where": true, "while": true, "if": true,
	"to": true, "for": true, "with": true, "in": true, "on": true, "at": true, "from": true,
	"as": true, "than": true, "is": true, "are": true, "was": true, "were": true,
}

// splitSentence halves a sentence until every part fits, preferring to break at
// punctuation, pauses and conjunctions close to the middle.
func splitSentence(words []TranscriptWord, limit int) [][]TranscriptWord {
	if len(words) == 0 {
		return nil
	}
	duration := words[len(words)-1].End - words[0].Start
	total := textWidth(joinWords(words))
	if len(words) == 1 || (total <= limit && duration <= cueMaxSeconds) {
		return [][]TranscriptWord{words}
	}

	best, bestCost := 1, math.Inf(1)
	left := 0
	for i := 1; i < len(words); i++ {
		left += textWidth(words[i-1].Word)
		cost := math.Abs(float64(2*left-total)) / float64(total) // 0 in the middle, 1 at the ends
		cost += cost * cost                                      // tiny leftovers look worst
		if endsClause(words[i-1].Word) {
			cost -= 0.6
		}
		cost -= math.Min(words[i].Start-words[i-1].End, 0.5)
		if lineStarters[strings.ToLower(strings.TrimSpace(words[i].Word))] {
			cost -= 0.25
		}
		if cost < bestCost {
			best, bestCost = i, cost
		}
	}
	return append(splitSentence(words[:best:best], limit), splitSentence(words[best:], limit)...)
}

// Whisper typically hears a bare lowercase "you" in noise without speech.
var phantomYou = regexp.MustCompile(`^you( you)*$`)

// smoothCues joins cues that would only flash by with the next one, and keeps
// the remaining short ones on screen while there is room.
func smoothCues(cues []Cue, limit int) []Cue {
	var out []Cue
	for _, cue := range cues {
		if phantomYou.MatchString(cue.Text) {
			continue
		}
		if n := len(out); n > 0 {
			prev := &out[n-1]
			short := prev.End-prev.Start < cueMinSeconds || cue.End-cue.Start < cueMinSeconds
			if short && cue.Start-prev.End < 0.4 && cue.End-prev.Start <= cueMaxSeconds &&
				textWidth(prev.Text)+textWidth(cue.Text) < limit {
				if limit != cueMaxCJK {
					prev.Text += " "
				}
				prev.Text += cue.Text
				prev.End = cue.End
				continue
			}
		}
		out = append(out, cue)
	}
	for i := range out {
		if i > 0 { // word times of neighbouring pieces can overlap slightly
			out[i].Start = math.Max(out[i].Start, out[i-1].End)
		}
		end := math.Max(out[i].End, out[i].Start+cueMinSeconds)
		if i+1 < len(out) {
			end = math.Min(end, math.Max(out[i+1].Start, out[i].Start+0.1))
		}
		out[i].End = math.Max(end, out[i].Start+0.1)
	}
	return out
}

func textWidth(s string) int {
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			n++
		}
		n++
	}
	return n
}

func endsSentence(s string) bool {
	s = strings.TrimRight(s, " \"'”’)）」』")
	r, _ := utf8.DecodeLastRuneInString(s)
	if !strings.ContainsRune(".?!。？！…", r) {
		return false
	}
	if r != '.' {
		return true
	}
	// "Mr." or "U.S." do not end a sentence
	word := s[strings.LastIndexByte(s, ' ')+1:]
	switch word {
	case "Mr.", "Mrs.", "Ms.", "Dr.", "St.", "vs.", "Prof.", "Gen.", "Sen.", "Rep.", "Gov.":
		return false
	}
	return strings.Count(word, ".") == 1 && len(word) > 2
}

func endsClause(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(strings.TrimSpace(s))
	return strings.ContainsRune(",;:，；：、", r)
}
