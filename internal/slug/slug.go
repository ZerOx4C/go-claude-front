// Package slug は要望の内容を表す slug(英小文字の単語をハイフンでつないだ短い名前)を作る。
package slug

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// Generator は要望の名前と本文から slug を作る。
// 将来は Claude に問い合わせる実装に差し替える。
type Generator interface {
	Generate(ctx context.Context, title, body string) (string, error)
}

// Dummy は内容によらず常に "test-slug" を返す仮の Generator。Claude との連携ができるまで使う。
type Dummy struct{}

// Generate は "test-slug" を返す。
func (Dummy) Generate(context.Context, string, string) (string, error) {
	return "test-slug", nil
}

// ErrEmpty は Normalize のあとに slug が空になったときのエラー。
var ErrEmpty = errors.New("slug is empty")

var (
	invalidChars = regexp.MustCompile(`[^a-z0-9]+`)
)

// Normalize は s をファイル名に使える slug にそろえる。
// 英小文字にし、英数字以外の並びをハイフン1つに置き換え、前後のハイフンを除く。
func Normalize(s string) (string, error) {
	s = strings.Trim(invalidChars.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		return "", ErrEmpty
	}
	return s, nil
}
