package service

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"unicode"
)

const (
	punctuatePiece  = 300 // characters per request
	punctuatePrompt = `The user sends a speech recognition transcript in Chinese without proper punctuation. Return a JSON object {"text":"..."} with the same text plus Chinese punctuation (，。？！、：). Never add, remove, replace or reorder any other character, not even to fix obvious mistakes. Output JSON only.`
)

// punctuate adds missing punctuation to a Chinese transcript, which Whisper
// often leaves out and without which lines would break in the middle of words.
// Answers that change anything but punctuation are discarded.
func (c *aiClient) punctuate(t *Transcript) {
	var pieces [][]TranscriptWord // slices of t.Words, so edits are in place
	start, size := 0, 0
	for i, w := range t.Words {
		size += len([]rune(w.Word))
		if size >= punctuatePiece || i == len(t.Words)-1 {
			pieces = append(pieces, t.Words[start:i+1])
			start, size = i+1, 0
		}
	}

	slots := make(chan struct{}, translateWorkers)
	var wg sync.WaitGroup
	for _, piece := range pieces {
		if !lacksPunctuation(joinWords(piece)) {
			continue
		}
		wg.Add(1)
		go func(piece []TranscriptWord) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()

			for attempt := 0; attempt < 2; attempt++ {
				reply, err := c.chatJSON(punctuatePrompt, joinWords(piece))
				if err != nil {
					log.Printf("subtitle: punctuation skipped: %v", err)
					return
				}
				var output struct {
					Text string `json:"text"`
				}
				if json.Unmarshal([]byte(extractJSON(reply)), &output) == nil && applyPunctuation(piece, output.Text) {
					return
				}
			}
			log.Printf("subtitle: punctuation skipped: model changed the text")
		}(piece)
	}
	wg.Wait()

	for i, w := range t.Words {
		if hanChar.MatchString(w.Word) {
			t.Words[i].Word = fullWidthMarks.Replace(w.Word)
		}
	}
}

// lacksPunctuation looks for a long stretch without any mark; Whisper often
// punctuates one part of a transcript and not the next.
func lacksPunctuation(s string) bool {
	run := 0
	for _, r := range s {
		if unicode.IsPunct(r) {
			run = 0
		} else if run++; run > 24 {
			return true
		}
	}
	return false
}

var fullWidthMarks = strings.NewReplacer(",", "，", "?", "？", "!", "！", ":", "：", ";", "；")

// applyPunctuation copies punctuation from text onto words. It reports false,
// leaving words untouched, unless both have exactly the same letters.
func applyPunctuation(words []TranscriptWord, text string) bool {
	if string(letters(joinWords(words))) != string(letters(text)) {
		return false
	}
	runes := []rune(text)
	pos := 0
	isLetter := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for i := range words {
		n := len(letters(words[i].Word))
		if n == 0 {
			continue
		}
		for n > 0 && pos < len(runes) {
			if isLetter(runes[pos]) {
				n--
			}
			pos++
		}
		var marks strings.Builder
		for pos < len(runes) && !isLetter(runes[pos]) {
			if unicode.IsPunct(runes[pos]) {
				marks.WriteRune(runes[pos])
			}
			pos++
		}
		// The piece may end in the middle of a sentence, so its last mark is a guess.
		if i < len(words)-1 && marks.Len() > 0 {
			words[i].Word = strings.TrimRightFunc(words[i].Word, unicode.IsPunct) + marks.String()
		}
	}
	return true
}
