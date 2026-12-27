package models

import (
	"reflect"
	"testing"
)

func TestParseTags(t *testing.T) {
	for _, c := range []struct {
		in      []string
		want    Tags
		wantErr bool
	}{
		{nil, Tags{}, false},
		{[]string{" 家庭 ，#旅行、New  York"}, Tags{"家庭", "旅行", "New York"}, false},
		{[]string{"AI", "ai", "", "科普"}, Tags{"AI", "科普"}, false},
		{[]string{"1,2,3,4,5,5"}, Tags{"1", "2", "3", "4", "5"}, false},
		{[]string{"1,2,3,4,5,6"}, Tags{"1", "2", "3", "4", "5"}, true},
		{[]string{"一二三四五六七八九十一二三四五六七八九十", "一二三四五六七八九十一二三四五六七八九十一"}, Tags{"一二三四五六七八九十一二三四五六七八九十"}, true},
	} {
		got, err := ParseTags(c.in...)
		if !reflect.DeepEqual(got, c.want) || (err != nil) != c.wantErr {
			t.Errorf("ParseTags(%q) = %q, %v", c.in, got, err)
		}
	}
}
