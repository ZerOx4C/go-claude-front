// Package ask は、Claude から利用者への質問を受け取り、回答を依頼文に書くための部品。タスク化と作業で共用する。
package ask

import (
	"fmt"
	"slices"
	"strings"

	"go-claude-front/internal/docs"
)

// Rules は質問の書き方。システムプロンプトに入れる。
const Rules = `- 4件まで。
- question: 前提を含めて、この文だけで答えられるように書き、「?」で終える。
- options: 2〜4個。選んだときに何が起きるかが分かる短い文にする。おすすめがあれば先頭に置き、末尾に「(おすすめ)」を付ける。「その他」は入れない。自由記述の欄は画面に必ず出る。
- multiple: 選択肢を同時に選べるときだけ true。`

// Schema は質問の一覧の JSON Schema を返す。答えは []docs.Question に読み込める。
func Schema() map[string]any {
	str := map[string]any{"type": "string"}
	return List(Object(map[string]any{"question": str, "multiple": map[string]any{"type": "boolean"}, "options": List(str)}))
}

// List は items の配列の JSON Schema を返す。
func List(items any) map[string]any { return map[string]any{"type": "array", "items": items} }

// Object は props をすべて必須にした JSON Schema を返す。
func Object(props map[string]any) map[string]any {
	required := make([]string, 0, len(props))
	for k := range props {
		required = append(required, k)
	}
	slices.Sort(required)
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// Clean は受け取った質問を、文書に記録できる形にする。
// 画面は選択肢を文字で見分けるので、同じものは1つにする。
func Clean(qs []docs.Question) []docs.Question {
	for i, q := range qs {
		var u []string
		for _, o := range q.Options {
			if !slices.Contains(u, o) {
				u = append(u, o)
			}
		}
		qs[i].Options = u
	}
	return qs
}

// WriteAnswers は回答済みの質問を、依頼文の「質問への回答」の節として書く。無ければ何も書かない。
func WriteAnswers(b *strings.Builder, qs []docs.Question) {
	if len(qs) == 0 {
		return
	}
	b.WriteString("\n# 質問への回答\n\n")
	for _, q := range qs {
		if q.Answer == nil {
			continue
		}
		parts := slices.Clone(q.Answer.Selected)
		if q.Answer.Text != "" {
			parts = append(parts, q.Answer.Text)
		}
		fmt.Fprintf(b, "質問: %s\n回答: %s\n\n", q.Text, strings.Join(parts, " / "))
	}
}
