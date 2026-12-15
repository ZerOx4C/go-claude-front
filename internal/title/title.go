// Package title は、名前を書かずに追加・編集した要望の名前を本文から作る。
package title

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

// Generator は要望の本文から名前を作る。
// 将来は Claude に問い合わせる実装に差し替える。
type Generator interface {
	Generate(ctx context.Context, body string) (string, error)
}

// ErrEmpty は本文から名前を作れなかったときのエラー。
var ErrEmpty = errors.New("title is empty")

// MaxRunes は Dummy が返す名前の最大の文字数。これより長い行は切り詰めて末尾に「…」を付ける。
const MaxRunes = 80

// Dummy は本文の最初の空でない行を名前にする仮の Generator。Claude との連携ができるまで使う。
type Dummy struct{}

// Generate は body の最初の空でない行を返す。Markdown の見出しの「#」は外す。
func (Dummy) Generate(_ context.Context, body string) (string, error) {
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > MaxRunes {
			line = string([]rune(line)[:MaxRunes-1]) + "…"
		}
		return line, nil
	}
	return "", ErrEmpty
}
