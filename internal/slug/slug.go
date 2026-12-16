// Package slug は文書の内容を表す slug(英小文字の単語をハイフンでつないだ短い名前)の形をそろえる。
package slug

import (
	"errors"
	"regexp"
	"strings"
)

// ErrEmpty は Normalize のあとに slug が空になったときのエラー。
var ErrEmpty = errors.New("slug is empty")

var invalidChars = regexp.MustCompile(`[^a-z0-9]+`)

// Normalize は s をファイル名に使える slug にそろえる。
// 英小文字にし、英数字以外の並びをハイフン1つに置き換え、前後のハイフンを除く。
func Normalize(s string) (string, error) {
	s = strings.Trim(invalidChars.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		return "", ErrEmpty
	}
	return s, nil
}
