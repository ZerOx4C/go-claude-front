package docs

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSaveRevision(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	it, err := s.Propose("要望", "test-slug", "本文")
	if err != nil {
		t.Fatal(err)
	}
	save := func(task, text string) {
		t.Helper()
		if err := s.SaveRevision(it.ID, task, "名前"+task, text); err != nil {
			t.Fatal(err)
		}
	}
	want := func(status string, revs ...Revision) {
		t.Helper()
		s = NewStore(dir) // 開き直しても残る
		d, err := s.Get(it.ID)
		if err != nil || d.Status != status || d.Body != "本文" || !slices.Equal(d.Revisions, revs) {
			t.Fatalf("detail = %+v, %v", d, err)
		}
	}
	a, b := Revision{Task: "a", Title: "名前a", Text: "1行目\n2行目"}, Revision{Task: "b", Title: "名前b", Text: "B"}

	save("a", "")
	want(StatusReview)
	save("a", "古い")
	save("b", "B")
	save("a", " 1行目\r\n2行目\n")
	want(StatusReview, a, b)
	if err := s.Approve(it.ID); !errors.Is(err, ErrPendingRevision) {
		t.Fatalf("approve err = %v", err)
	}
	save("b", " \n")
	want(StatusReview, a)
	save("b", "B")

	// 反映中は書き換えられない。終わると、すべて反映済みになる。
	if err := s.RequestRevision(it.ID, ""); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"別", ""} {
		if err := s.SaveRevision(it.ID, "a", "", text); !errors.Is(err, ErrStatusChanged) {
			t.Fatalf("save while tasking err = %v", err)
		}
	}
	want(StatusTasking, a, b)
	if err := s.FinishTasking(it.ID); err != nil {
		t.Fatal(err)
	}
	a.Applied, b.Applied = true, true
	want(StatusReview, a, b)

	// 反映済みの記録は書き換えず、新しい指示を後ろに足す。
	save("a", "次")
	next := Revision{Task: "a", Title: "名前a", Text: "次"}
	want(StatusReview, a, b, next)
	save("a", "")
	if err := s.RequestRevision(it.ID, " "); !errors.Is(err, ErrEmptyRevision) {
		t.Fatalf("empty revision err = %v", err)
	}
	if err := s.Approve(it.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveRevision(it.ID, "a", "", "別"); !errors.Is(err, ErrStatusChanged) {
		t.Fatalf("save after approval err = %v", err)
	}
	want(StatusTasked, a, b)
}

// 対象のタスクが無い、古い形の修正指示も読める。
func TestOldRevisions(t *testing.T) {
	dir := t.TempDir()
	doc := "---\ntitle: 要望\nstatus: review\n---\n\n本文\n\n" + revisionsMarker +
		"\n## 修正指示\n\n```yaml\n- instruction: 前\n  applied: true\n- instruction: 失敗した指示\n  applied: false\n```\n"
	if err := os.WriteFile(filepath.Join(dir, "old.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(dir)
	d, err := s.Get("old")
	if err != nil || !slices.Equal(d.Revisions, []Revision{{Text: "前", Applied: true}, {Text: "失敗した指示"}}) {
		t.Fatalf("detail = %+v, %v", d, err)
	}
	// 失敗して残った要望全体への指示は、今までどおり承認を止めない。
	if err := s.Approve("old"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "old.md")); strings.Contains(string(data), "task:") {
		t.Errorf("doc = %s", data)
	}
}
