package docs

import "strings"

// document は文書を、先頭の「---」で囲まれたフロントマターの行と本文に分けたもの。
// 知らないキーの行も順番どおりに残し、書き戻したときに消えないようにする。
type document struct {
	front []string // フロントマターの行(「---」は含めない)。フロントマターが無ければ nil
	body  string   // 本文(前後の空白を除いたもの)
}

// parseDocument は文書を document に分ける。改行は LF にそろえる。
func parseDocument(s string) document {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		lines := strings.Split(rest, "\n")
		for i, line := range lines {
			if strings.TrimSpace(line) == "---" {
				return document{
					front: lines[:i],
					body:  strings.TrimSpace(strings.Join(lines[i+1:], "\n")),
				}
			}
		}
	}
	return document{body: strings.TrimSpace(s)}
}

// get はフロントマターの「key: value」の値を返す。無ければ空文字を返す。
func (d document) get(key string) string {
	for _, line := range d.front {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// set はフロントマターの key の行を書き換える。無ければ先頭に足す。
func (d *document) set(key, value string) {
	line := key + ": " + value
	for i, l := range d.front {
		if k, _, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == key {
			d.front[i] = line
			return
		}
	}
	d.front = append([]string{line}, d.front...)
}

// String は文書の文字列に戻す。本文が空なら本文の前の空行も付けない。
func (d document) String() string {
	var b strings.Builder
	b.WriteString("---\n")
	for _, line := range d.front {
		b.WriteString(line + "\n")
	}
	b.WriteString("---\n")
	if d.body != "" {
		b.WriteString("\n" + d.body + "\n")
	}
	return b.String()
}
