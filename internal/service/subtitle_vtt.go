package service

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

var vttEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// renderVTT writes WebVTT. Bilingual cues use <v original> / <v chinese> voice
// tags, which the watch page uses for styling and for its Chinese-only mode.
func renderVTT(cues []Cue) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for i, cue := range cues {
		fmt.Fprintf(&b, "%d\n%s --> %s\n", i+1, formatVTTTime(cue.Start), formatVTTTime(cue.End))
		text := vttEscaper.Replace(trimChinese(cue.Text))
		if cue.Translation == "" {
			b.WriteString(text + "\n\n")
			continue
		}
		fmt.Fprintf(&b, "<v original>%s</v>\n<v chinese>%s</v>\n\n", text, vttEscaper.Replace(trimChinese(cue.Translation)))
	}
	return b.String()
}

// trimChinese drops trailing commas and full stops, as is usual in Chinese subtitles.
func trimChinese(s string) string {
	return strings.TrimRight(s, "，。、；")
}

func formatVTTTime(seconds float64) string {
	ms := int(math.Round(math.Max(0, seconds) * 1000))
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// normalizeSubtitle turns an uploaded SRT or VTT file into UTF-8 WebVTT.
// Chinese SRT files are often GBK encoded.
func normalizeSubtitle(content []byte) string {
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(content) {
		if decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(content); err == nil {
			content = decoded
		}
	}
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	if strings.HasPrefix(strings.TrimSpace(text), "WEBVTT") {
		return strings.TrimSpace(text) + "\n"
	}

	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.Contains(line, " --> ") {
			lines[i] = strings.ReplaceAll(line, ",", ".")
		}
	}
	return "WEBVTT\n\n" + strings.TrimSpace(strings.Join(lines, "\n")) + "\n"
}
