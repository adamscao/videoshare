package service

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"unicode"
)

const (
	translateBatch   = 30
	translateContext = 4 // preceding lines shown to the model for continuity
	translateRounds  = 4
	translateWorkers = 4
)

const translatePrompt = `You translate video subtitles into natural, concise Simplified Chinese.

Input: a JSON object with the video "title", "context" (preceding lines {"text","zh"} with their translation if known, for reference only) and "lines", an array of consecutive subtitle lines {"id","text"}. A sentence may span several lines.

Output: a JSON object {"lines":[{"id":<same id>,"src":"<first 10 characters of that line, copied>","zh":"<translation of that line only>"}]}

Rules:
- Never repeat in "zh" what the previous line already says.
- Exactly one output entry per entry of "lines", in the same order. Never translate "context".
- When a sentence spans several lines, split the Chinese over the same lines so that each part matches its own line. Never repeat a part or move it to another line.
- Leave no English words in "zh" except names, brands and acronyms.
- Drop filler words and stutters. Keep names and terms consistent.
- "zh" must never be empty.
- Output JSON only.`

type contextLine struct {
	Text string `json:"text"`
	Zh   string `json:"zh,omitempty"`
}

type translateLine struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

// translateCues fills in Translation for every cue. Each returned line must echo
// the beginning of its source, so a shifted answer is detected and only the
// affected lines are asked again.
func (c *aiClient) translateCues(cues []Cue, title string) error {
	var batches [][]int
	for i := 0; i < len(cues); i += translateBatch {
		var ids []int
		for j := i; j < min(i+translateBatch, len(cues)); j++ {
			ids = append(ids, j)
		}
		batches = append(batches, ids)
	}

	// Batches touch disjoint cues, so workers can write to them directly.
	errs := make([]error, len(batches))
	slots := make(chan struct{}, translateWorkers)
	var wg sync.WaitGroup
	for i, ids := range batches {
		wg.Add(1)
		go func(i int, ids []int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[i] = c.translateLines(cues, ids, title)
		}(i, ids)
	}
	wg.Wait()

	missing := 0
	var firstErr error
	for i := range cues {
		if cues[i].Translation == "" {
			missing++
		}
	}
	for _, err := range errs {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	// A few untranslated lines are shown in the original language only.
	if missing*20 > len(cues) {
		return fmt.Errorf("%d/%d 条未能翻译: %v", missing, len(cues), firstErr)
	}
	if missing > 0 {
		log.Printf("subtitle: %d/%d lines left untranslated: %v", missing, len(cues), firstErr)
	}
	return nil
}

// translateLines retries until every line has a verified translation,
// halving the request size each round.
func (c *aiClient) translateLines(cues []Cue, ids []int, title string) error {
	var lastErr error
	size := len(ids)
	for round := 0; round < translateRounds && len(ids) > 0; round++ {
		var remaining []int
		for start := 0; start < len(ids); start += size {
			part := ids[start:min(start+size, len(ids))]
			// In the last round a leftover foreign word is better than no translation.
			if err := c.requestTranslation(cues, part, title, round == translateRounds-1); err != nil {
				lastErr = err
			}
			for _, id := range part {
				if cues[id].Translation == "" {
					remaining = append(remaining, id)
				}
			}
		}
		ids = remaining
		size = max(1, size/2)
	}
	if len(ids) == 0 {
		return nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("模型返回的行与原文对不上")
	}
	return lastErr
}

func (c *aiClient) requestTranslation(cues []Cue, ids []int, title string, lenient bool) error {
	var request struct {
		Title   string          `json:"title"`
		Context []contextLine   `json:"context"`
		Lines   []translateLine `json:"lines"`
	}
	request.Title = title
	request.Context = []contextLine{}
	batchStart := ids[0] / translateBatch * translateBatch
	for i := max(0, ids[0]-translateContext); i < ids[0]; i++ {
		line := contextLine{Text: cues[i].Text}
		if i >= batchStart { // earlier translations belong to another worker
			line.Zh = cues[i].Translation
		}
		request.Context = append(request.Context, line)
	}
	wanted := make(map[int]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
		request.Lines = append(request.Lines, translateLine{ID: id, Text: cues[id].Text})
	}
	input, err := json.Marshal(request)
	if err != nil {
		return err
	}

	reply, err := c.chatJSON(translatePrompt, string(input))
	if err != nil {
		return err
	}
	var output struct {
		Lines []struct {
			ID  int    `json:"id"`
			Src string `json:"src"`
			Zh  string `json:"zh"`
		} `json:"lines"`
	}
	if err := json.Unmarshal([]byte(extractJSON(reply)), &output); err != nil {
		return fmt.Errorf("模型返回的不是有效 JSON: %w", err)
	}

	for _, line := range output.Lines {
		zh := strings.Join(strings.Fields(line.Zh), " ")
		if !wanted[line.ID] || zh == "" || !sameStart(cues[line.ID].Text, line.Src) {
			continue
		}
		repeated := line.ID%translateBatch > 0 && zh == cues[line.ID-1].Translation &&
			!sameStart(cues[line.ID].Text, cues[line.ID-1].Text)
		if lenient || (!repeated && !hasLeftover(cues[line.ID].Text, zh)) {
			cues[line.ID].Translation = zh
		}
	}
	return nil
}

var lowercaseWord = regexp.MustCompile(`\b[a-z]{4,}\b`)

// hasLeftover reports whether an ordinary (lowercase) word of the source was
// copied into the translation, as in "从他的 writings 中".
func hasLeftover(text, zh string) bool {
	for _, word := range lowercaseWord.FindAllString(zh, -1) {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// extractJSON drops anything around the outermost object, such as code fences.
func extractJSON(s string) string {
	start, end := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if start < 0 || end < start {
		return s
	}
	return s[start : end+1]
}

// sameStart compares the first few letters, ignoring case and punctuation.
func sameStart(text, echo string) bool {
	a, b := letters(text), letters(echo)
	if len(a) == 0 {
		return true // nothing but punctuation, nothing to compare
	}
	n := min(len(a), len(b), 6)
	return n > 0 && string(a[:n]) == string(b[:n])
}

func letters(s string) []rune {
	var out []rune
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, r)
		}
	}
	return out
}
