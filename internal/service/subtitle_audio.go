package service

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const (
	frameSeconds      = 0.02
	chunkMinSeconds   = 14.0
	chunkMaxSeconds   = 28.0
	transcribeWorkers = 8
)

// Transcript is a Whisper verbose_json response. Words is empty in transcripts
// cached before word timestamps were requested.
type Transcript struct {
	Language string              `json:"language"`
	Duration float64             `json:"duration"`
	Text     string              `json:"text"`
	Segments []TranscriptSegment `json:"segments"`
	Words    []TranscriptWord    `json:"words,omitempty"`
}

type TranscriptSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

type TranscriptWord struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Word  string  `json:"word"`
}

var (
	kanaOrHangul = regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Hangul}]`)
	hanChar      = regexp.MustCompile(`\p{Han}`)
)

// isChinese trusts Whisper's detected language and only looks at the text when
// there is none. Kanji alone must not make Japanese count as Chinese.
func (t *Transcript) isChinese() bool {
	switch strings.ToLower(t.Language) {
	case "zh", "yue", "chinese", "cantonese", "mandarin":
		return true
	case "", "auto":
		var text strings.Builder
		for _, seg := range t.Segments {
			text.WriteString(seg.Text)
		}
		s := text.String()
		return hanChar.MatchString(s) && !kanaOrHangul.MatchString(s)
	}
	return false
}

// transcribe cuts the audio at its quietest moments into pieces of at most 28
// seconds. Whisper works in 30-second windows and may skip whole sentences at
// the window borders of longer files, so every request stays within one window.
func (s *SubtitleService) transcribe(source string) (*Transcript, error) {
	dir, err := os.MkdirTemp("", "vshare-subtitle-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	audio := filepath.Join(dir, "audio.flac")
	levels, err := s.extractAudio(source, audio)
	if err != nil {
		return nil, fmt.Errorf("提取音频失败: %w", err)
	}

	cuts := chunkCuts(levels)
	parts := make([]*Transcript, len(cuts)-1)
	errs := make([]error, len(parts))
	slots := make(chan struct{}, transcribeWorkers)
	var wg sync.WaitGroup
	for i := range parts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()

			path := filepath.Join(dir, fmt.Sprintf("chunk_%04d.mp3", i))
			out, err := exec.Command(s.config.FFmpeg.Path, "-v", "error",
				"-ss", fmt.Sprintf("%.3f", cuts[i]),
				"-t", fmt.Sprintf("%.3f", cuts[i+1]-cuts[i]),
				"-i", audio, "-b:a", "48k", path,
			).CombinedOutput()
			if err != nil {
				errs[i] = fmt.Errorf("切分音频失败: %w: %s", err, tail(string(out), 300))
				return
			}
			parts[i], errs[i] = s.ai.transcribeFile(path)
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return mergeTranscripts(parts, cuts), nil
}

// extractAudio writes 16 kHz mono audio to dest and returns the loudness (RMS)
// of every frameSeconds, computed on the fly from a second PCM output.
func (s *SubtitleService) extractAudio(source, dest string) ([]float64, error) {
	cmd := exec.Command(s.config.FFmpeg.Path, "-v", "error", "-i", source,
		"-map", "0:a:0", "-ac", "1", "-ar", "16000", dest,
		"-map", "0:a:0", "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	var levels []float64
	reader := bufio.NewReaderSize(stdout, 1<<16)
	frame := make([]byte, int(16000*frameSeconds)*2)
	for {
		n, err := io.ReadFull(reader, frame)
		if n >= 2 {
			sum := 0.0
			for i := 0; i+1 < n; i += 2 {
				v := float64(int16(binary.LittleEndian.Uint16(frame[i:])))
				sum += v * v
			}
			levels = append(levels, math.Sqrt(sum/float64(n/2)))
		}
		if err != nil {
			break
		}
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, tail(stderr.String(), 300))
	}
	if len(levels) == 0 {
		return nil, errors.New("视频没有声音")
	}
	return levels, nil
}

// chunkCuts returns the piece borders in seconds, including 0 and the end.
func chunkCuts(levels []float64) []float64 {
	minFrames, maxFrames := int(chunkMinSeconds/frameSeconds), int(chunkMaxSeconds/frameSeconds)
	const around = 5 // smooth over 220 ms so a gap between words beats one inside a word

	cuts := []float64{0}
	start := 0
	for len(levels)-start > maxFrames {
		best, bestLevel := start+maxFrames, math.Inf(1)
		for i := start + minFrames; i <= start+maxFrames; i++ {
			sum := 0.0
			for j := max(0, i-around); j <= min(len(levels)-1, i+around); j++ {
				sum += levels[j]
			}
			if sum <= bestLevel { // on a tie the longer piece wins
				best, bestLevel = i, sum
			}
		}
		start = best
		cuts = append(cuts, float64(start)*frameSeconds)
	}
	return append(cuts, float64(len(levels))*frameSeconds)
}

var soundNote = regexp.MustCompile(`\*[^*]*\*|\[[^\]]*\]|\([^)]*\)|（[^）]*）`)

// hasSpeech is false for pieces Whisper only labels, like "♪ ♪" or "*music*".
func (t *Transcript) hasSpeech() bool {
	return len(letters(soundNote.ReplaceAllString(t.Text, ""))) > 0
}

// mergeTranscripts shifts each part by its real start time in the full audio.
func mergeTranscripts(parts []*Transcript, cuts []float64) *Transcript {
	merged := &Transcript{Duration: cuts[len(cuts)-1]}
	textByLanguage := map[string]int{}
	for i, part := range parts {
		if !part.hasSpeech() {
			continue
		}
		offset := cuts[i]
		merged.Text += part.Text
		textByLanguage[part.Language] += len(part.Text)
		for _, seg := range part.Segments {
			seg.Start += offset
			seg.End += offset
			merged.Segments = append(merged.Segments, seg)
		}
		for _, word := range part.Words {
			word.Start += offset
			word.End += offset
			merged.Words = append(merged.Words, word)
		}
	}
	// The language most of the text is in; single pieces may be misdetected.
	best := 0
	for language, n := range textByLanguage {
		if n > best || (n == best && language < merged.Language) {
			best, merged.Language = n, language
		}
	}
	return merged
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[len(s)-n:], "")
}
