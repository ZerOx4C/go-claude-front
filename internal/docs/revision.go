package docs

import (
	"errors"
	"slices"
	"strings"
)

// Revision は承認待ちの要望に利用者が出した修正指示1件。要望の文書に、反映済みのものを先、未反映のものを後ろに並べる。
// 未反映のものは、要望が承認待ちなら書きかけ(反映に失敗したものを含む)、タスク化の途中なら反映中。
type Revision struct {
	// Task は対象のタスクの ID。要望全体への指示なら空。消えたタスクを指していることもある。
	Task string `yaml:"task,omitempty" json:"task,omitempty"`
	// Title は指示を書いたときのタスクの名前。タスクが消えても、何への指示だったか分かるように残す。
	Title string `yaml:"title,omitempty" json:"title,omitempty"`
	// Text は指示の内容。
	Text string `yaml:"instruction" json:"instruction"`
	// Applied はタスクに反映し終えたら true。未反映のものは、対象のタスクごとに1件までで、要望全体へのものも1件まで。
	Applied bool `yaml:"applied" json:"applied"`
}

var (
	// ErrEmptyRevision は、修正指示が1つも無いまま反映を始めようとしたときのエラー。
	ErrEmptyRevision = errors.New("revision is empty")
	// ErrPendingRevision は、タスクへの修正指示が残っている要望を承認しようとしたときのエラー。
	ErrPendingRevision = errors.New("pending revisions remain")
)

const (
	// revisionsMarker は修正指示の欄の始まりの行。本文と質問の欄の後ろに置く。
	revisionsMarker = "<!-- go-claude-front:revisions -->"
	revisionsHeader = "## 修正指示\n\nタスク案への修正指示。task と title は対象のタスクで、無ければ要望全体への指示。go-claude-front が書き換えるので、手で直さない。\n"
)

// PendingRevisions はまだタスクに反映していない修正指示を返す。
func (d Detail) PendingRevisions() []Revision {
	var list []Revision
	for _, r := range d.Revisions {
		if !r.Applied {
			list = append(list, r)
		}
	}
	return list
}

// cleanRevision は修正指示の改行を LF にそろえ、前後の空白を除く。
func cleanRevision(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
}

// setPending は対象が r.Task の未反映の修正指示を r にする。r.Text が空なら消す。
func (d *document) setPending(r Revision) {
	i := slices.IndexFunc(d.revisions, func(o Revision) bool { return !o.Applied && o.Task == r.Task })
	switch {
	case i < 0 && r.Text != "":
		d.revisions = append(d.revisions, r)
	case i >= 0 && r.Text != "":
		d.revisions[i] = r
	case i >= 0:
		d.revisions = slices.Delete(d.revisions, i, i+1)
	}
}

// SaveRevision は承認待ちの要望 id に、名前が title のタスク taskID への未反映の修正指示を記録する。状態は変えない。
// text が空白だけなら、指示なしに戻す。要望が承認待ちでなければ ErrStatusChanged を返す。
func (s *Store) SaveRevision(id, taskID, title, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusReview {
		return ErrStatusChanged
	}
	raw.setPending(Revision{Task: taskID, Title: title, Text: cleanRevision(text)})
	return s.write(id, raw)
}

// RequestRevision は承認待ちの要望を tasking にし、未反映の修正指示をすべて反映する段階に進める。
// text は要望全体への指示。空白だけでなければ、未反映の要望全体への指示と置き換える。
// 指示が1つも無ければ ErrEmptyRevision、承認待ちでなければ ErrStatusChanged を返す。
func (s *Store) RequestRevision(id, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusReview {
		return ErrStatusChanged
	}
	if text = cleanRevision(text); text != "" {
		raw.setPending(Revision{Text: text})
	}
	if !slices.ContainsFunc(raw.revisions, func(r Revision) bool { return !r.Applied }) {
		return ErrEmptyRevision
	}
	raw.set("status", StatusTasking)
	raw.del("error")
	return s.write(id, raw)
}

// Approve は承認待ちの要望を tasked にする。タスクへの未反映の修正指示があれば ErrPendingRevision、
// 承認待ちでなければ ErrStatusChanged を返す。
// 要望全体への指示は、反映に失敗して残ったものだけで、消す手段が無いため、残っていても承認できる。
func (s *Store) Approve(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusReview {
		return ErrStatusChanged
	}
	if slices.ContainsFunc(raw.revisions, func(r Revision) bool { return !r.Applied && r.Task != "" }) {
		return ErrPendingRevision
	}
	raw.set("status", StatusTasked)
	raw.del("error")
	return s.write(id, raw)
}

// FinishTasking は tasking の要望を承認待ちにする。反映していない修正指示があれば、すべて反映済みにする。tasking でなければ ErrStatusChanged を返す。
func (s *Store) FinishTasking(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, raw, err := s.readRaw(id)
	if err != nil {
		return err
	}
	if d.Status != StatusTasking {
		return ErrStatusChanged
	}
	for i := range raw.revisions {
		raw.revisions[i].Applied = true
	}
	raw.set("status", StatusReview)
	return s.write(id, raw)
}

// Rewrite は承認待ちのタスクの名前、本文と、フロントマターの fields の項目を書き換える。値が空の項目は消す。承認待ちでなければ ErrStatusChanged を返す。
func (s *Store) Rewrite(id, title, body string, fields ...Field) error {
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
	for _, f := range fields {
		raw.setField(f)
	}
	raw.body = body
	return s.write(id, raw)
}
