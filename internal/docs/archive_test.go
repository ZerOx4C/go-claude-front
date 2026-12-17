package docs

import (
	"errors"
	"testing"
)

func TestArchived(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	it, err := s.Add("文書", "test-slug", "本文", Field{Key: "request", Value: "r"})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{StatusOpen, StatusDone}, {StatusDone, StatusArchived}} {
		if err := s.SetStatus(it.ID, step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	// 開き直しても残る。
	s = NewStore(dir)
	d, err := s.Get(it.ID)
	if err != nil || d.Status != StatusArchived || d.Editable() || d.Deletable() || !Finished(d.Status) {
		t.Fatalf("detail = %+v, %v", d, err)
	}
	if _, err := s.Update(it.ID, "名前", "本文"); !errors.Is(err, ErrNotOpen) {
		t.Errorf("update: %v", err)
	}
	if err := s.Delete(it.ID); !errors.Is(err, ErrNotOpen) {
		t.Errorf("delete: %v", err)
	}
}
