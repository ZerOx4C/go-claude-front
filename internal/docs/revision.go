package docs

import (
	"errors"
	"strings"
)

// Revision は承認待ちの要望に利用者が出した修正指示1件。
type Revision struct {
	// Text は指示の内容。
	Text string `yaml:"instruction" json:"instruction"`
	// Applied はタスクに反映し終えたら true。false になるのは最後の1件だけ。
	Applied bool `yaml:"applied" json:"applied"`
}

// ErrEmptyRevision は空の修正指示を出そうとしたときのエラー。
var ErrEmptyRevision = errors.New("revision is empty")

const (
	// revisionsMarker は修正指示の欄の始まりの行。本文と質問の欄の後ろに置く。
	revisionsMarker = "<!-- go-claude-front:revisions -->"
	revisionsHeader = "## 修正指示\n\nタスク案への修正指示。go-claude-front が書き換えるので、手で直さない。\n"
)

// PendingRevision はまだタスクに反映していない修正指示を返す。無ければ空文字を返す。
func (d Detail) PendingRevision() string {
	if n := len(d.Revisions); n > 0 && !d.Revisions[n-1].Applied {
		return d.Revisions[n-1].Text
	}
	return ""
}

// RequestRevision は承認待ちの要望に修正指示を記録し、tasking にする。
// 前の指示が反映できずに残っていれば、それを置き換える。承認待ちでなければ ErrStatusChanged を返す。
func (s *Store) RequestRevision(id, text string) error {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if text == "" {
		return ErrEmptyRevision
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusReview {
		return ErrStatusChanged
	}
	if d.PendingRevision() != "" {
		raw.revisions = raw.revisions[:len(raw.revisions)-1]
	}
	raw.revisions = append(raw.revisions, Revision{Text: text})
	raw.set("status", StatusTasking)
	raw.del("error")
	return s.write(id, raw)
}

// FinishRevision は tasking の要望の修正指示を反映済みにし、承認待ちに戻す。tasking でなければ ErrStatusChanged を返す。
func (s *Store) FinishRevision(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusTasking {
		return ErrStatusChanged
	}
	if n := len(raw.revisions); n > 0 {
		raw.revisions[n-1].Applied = true
	}
	raw.set("status", StatusReview)
	return s.write(id, raw)
}

// Rewrite は承認待ちのタスクの名前、本文、対象リポジトリを書き換える。承認待ちでなければ ErrStatusChanged を返す。
func (s *Store) Rewrite(id, title, body string, repos []string) error {
	title, body, err := cleanInput(title, body)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusReview {
		return ErrStatusChanged
	}
	raw.set("title", title)
	raw.setList("repos", repos)
	raw.body = body
	return s.write(id, raw)
}
