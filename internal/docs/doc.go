package docs

import "strings"

// document は文書を、先頭の「---」で囲まれたフロントマターの行と、本文と、質問・修正指示・作業の記録の欄に分けたもの。
// フロントマターは知らないキーの行も順番どおりに残し、書き戻したときに消えないようにする。
type document struct {
	front     []string   // フロントマターの行(「---」は含めない)。フロントマターが無ければ nil
	body      string     // 本文(前後の空白を除いたもの)。後ろの欄は含めない
	questions []Question // 本文の後ろに記録した質問
	revisions []Revision // 質問の後ろに記録した修正指示
	reports   []Report   // 最後に置く作業の記録
}

// parseDocument は文書を document に分ける。改行は LF にそろえる。
func parseDocument(s string) (document, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var d document
	rest := s
	if r, ok := strings.CutPrefix(s, "---\n"); ok {
		lines := strings.Split(r, "\n")
		for i, line := range lines {
			if strings.TrimSpace(line) == "---" {
				d.front = lines[:i]
				rest = strings.Join(lines[i+1:], "\n")
				break
			}
		}
	}
	// 後ろの欄から順に取り出す。
	body, err := splitSection(rest, reportsMarker, &d.reports)
	if err != nil {
		return document{}, err
	}
	body, err = splitSection(body, revisionsMarker, &d.revisions)
	if err != nil {
		return document{}, err
	}
	body, err = splitSection(body, questionsMarker, &d.questions)
	if err != nil {
		return document{}, err
	}
	d.body = strings.TrimSpace(body)
	return d, nil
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

// set はフロントマターの key の行を書き換える。無ければ末尾に足す。
func (d *document) set(key, value string) {
	line := key + ": " + value
	for i, l := range d.front {
		if k, _, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == key {
			d.front[i] = line
			return
		}
	}
	d.front = append(d.front, line)
}

// del はフロントマターの key の行を消す。
func (d *document) del(key string) {
	front := d.front[:0:0]
	for _, l := range d.front {
		if k, _, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == key {
			continue
		}
		front = append(front, l)
	}
	d.front = front
}

// setField はフロントマターの f.Key の値を f.Value にする。値が空なら f.Key の行を消す。
func (d *document) setField(f Field) {
	if f.Value == "" {
		d.del(f.Key)
		return
	}
	d.set(f.Key, f.Value)
}

// setList はフロントマターの key の値を list にする。list が空なら key の行を消す。
func (d *document) setList(key string, list []string) {
	if len(list) == 0 {
		d.del(key)
		return
	}
	d.set(key, formatList(list))
}

// parseList はフロントマターの「[a, b]」の形の値を要素に分ける。空の要素は除く。
func parseList(v string) []string {
	v = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "["), "]")
	var list []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			list = append(list, s)
		}
	}
	return list
}

// formatList は要素をフロントマターの「[a, b]」の形の値にする。
func formatList(list []string) string {
	return "[" + strings.Join(list, ", ") + "]"
}

// String は文書の文字列に戻す。本文が空なら本文の前の空行も付けない。質問、修正指示、作業の記録があれば本文の後ろに欄を付ける。
func (d document) String() (string, error) {
	var b strings.Builder
	b.WriteString("---\n")
	for _, line := range d.front {
		b.WriteString(line + "\n")
	}
	b.WriteString("---\n")
	if d.body != "" {
		b.WriteString("\n" + d.body + "\n")
	}
	qs, err := formatSection(questionsMarker, questionsHeader, d.questions)
	if err != nil {
		return "", err
	}
	rs, err := formatSection(revisionsMarker, revisionsHeader, d.revisions)
	if err != nil {
		return "", err
	}
	ps, err := formatSection(reportsMarker, reportsHeader, d.reports)
	if err != nil {
		return "", err
	}
	for _, section := range []string{qs, rs, ps} {
		if section != "" {
			b.WriteString("\n" + section)
		}
	}
	return b.String(), nil
}
