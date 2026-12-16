package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Question は文書に記録する質問1件。タスク化や作業の途中で、利用者の判断が要るときに作る。
type Question struct {
	// Text は質問の内容。
	Text string `yaml:"question" json:"question"`
	// Multiple が true なら選択肢を複数選べる(チェックボックス)。false なら1つだけ(ラジオボタン)。
	Multiple bool `yaml:"multiple" json:"multiple"`
	// Options は選択肢。空なら自由記述だけで答える。
	Options []string `yaml:"options,omitempty" json:"options"`
	// Answer は回答。まだ答えていなければ nil。
	Answer *Answer `yaml:"answer,omitempty" json:"answer"`
}

// Answer は質問1件への回答。自由記述も選択肢の一つとして扱う。Text が空でなければ自由記述を選んだことになる。
type Answer struct {
	Selected []string `yaml:"selected,omitempty" json:"selected"`
	Text     string   `yaml:"text,omitempty" json:"text"`
}

// ErrInvalidAnswer は回答の中身が質問に合わないときのエラー。
var ErrInvalidAnswer = errors.New("invalid answer")

// AllAnswered は qs がすべて回答済みなら true を返す。質問が無いときも true。
func AllAnswered(qs []Question) bool {
	for _, q := range qs {
		if q.Answer == nil {
			return false
		}
	}
	return true
}

// validate は a が q への回答として正しいかを確かめる。自由記述も選択肢の一つとして数え、
// 1つ以上選ぶ必要がある。Multiple でなければ、自由記述を含めて1つだけ選べる。
func (q Question) validate(a Answer) error {
	n := len(a.Selected)
	if strings.TrimSpace(a.Text) != "" {
		n++
	}
	if n == 0 {
		return fmt.Errorf("%w: 選択肢か自由記述のどちらかが必要です", ErrInvalidAnswer)
	}
	if !q.Multiple && n > 1 {
		return fmt.Errorf("%w: 自由記述を含めて1つだけ選べます", ErrInvalidAnswer)
	}
	for _, s := range a.Selected {
		if !slices.Contains(q.Options, s) {
			return fmt.Errorf("%w: 選択肢にない値です: %q", ErrInvalidAnswer, s)
		}
	}
	return nil
}

// questionsMarker は文書の中で、本文と質問の欄を分ける行。この行から後ろは質問の欄で、本文には含めない。
const questionsMarker = "<!-- go-claude-front:questions -->"

// questionsHeader は質問の欄の見出しと説明。サブエージェントや人が文書を読んだときに、欄の意味が分かるようにする。
const questionsHeader = "## 質問\n\nタスク化や作業の途中で出た質問と、その回答。go-claude-front が書き換えるので、手で直さない。\n"

// splitSection は s の marker の行から後ろの欄を取り出し、その中の YAML を out に読み込む。marker より前を返す。
// 欄が無ければ s をそのまま返し、out は書き換えない。
func splitSection(s, marker string, out any) (string, error) {
	before, after, ok := strings.Cut(s, marker)
	if !ok {
		return s, nil
	}
	// 欄の中の最初の ```yaml から次の ``` までを読む。
	_, rest, ok := strings.Cut(after, "```yaml\n")
	if !ok {
		return before, nil
	}
	block, _, ok := strings.Cut(rest, "\n```")
	if !ok {
		return "", fmt.Errorf("%s: closing ``` not found", marker)
	}
	if err := yaml.Unmarshal([]byte(block), out); err != nil {
		return "", fmt.Errorf("%s: %w", marker, err)
	}
	return before, nil
}

// formatSection は list を YAML で書いた欄を文字列にする。list が空なら空文字を返す。
func formatSection[T any](marker, header string, list []T) (string, error) {
	if len(list) == 0 {
		return "", nil
	}
	data, err := yaml.Marshal(list)
	if err != nil {
		return "", err
	}
	return marker + "\n" + header + "\n```yaml\n" + string(data) + "```\n", nil
}
