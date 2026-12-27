package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	MaxTags      = 5
	MaxTagLength = 20 // characters
)

// Tags is stored as a JSON array in a text column.
type Tags []string

func (Tags) GormDataType() string { return "text" }

func (t Tags) Value() (driver.Value, error) {
	data, err := json.Marshal(t)
	return string(data), err
}

func (t *Tags) Scan(value interface{}) error {
	*t = nil
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		if v == "" {
			return nil
		}
		return json.Unmarshal([]byte(v), t)
	case []byte:
		if len(v) == 0 {
			return nil
		}
		return json.Unmarshal(v, t)
	}
	return fmt.Errorf("cannot read tags from %T", value)
}

// MarshalJSON writes [] instead of null for videos without tags.
func (t Tags) MarshalJSON() ([]byte, error) {
	if t == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]string(t))
}

// ParseTags splits on commas and line breaks, trims, and removes duplicates
// (ignoring case). The returned tags are always within the limits; the error
// says what had to be left out.
func ParseTags(raw ...string) (Tags, error) {
	tags := Tags{}
	seen := map[string]bool{}
	var problem error
	for _, part := range strings.FieldsFunc(strings.Join(raw, ","), func(r rune) bool {
		return strings.ContainsRune(",，、;；\r\n", r)
	}) {
		tag := strings.Join(strings.Fields(strings.TrimLeft(strings.TrimSpace(part), "#＃")), " ")
		key := strings.ToLower(tag)
		if tag == "" || seen[key] {
			continue
		}
		if utf8.RuneCountInString(tag) > MaxTagLength {
			problem = fmt.Errorf("标签不能超过 %d 个字：%s", MaxTagLength, tag)
			continue
		}
		if len(tags) == MaxTags {
			problem = fmt.Errorf("最多 %d 个标签", MaxTags)
			break
		}
		seen[key] = true
		tags = append(tags, tag)
	}
	return tags, problem
}
