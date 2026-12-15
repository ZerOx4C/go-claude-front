package requests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAddAndList(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "requests")
	s := NewStore(dir)
	s.now = func() time.Time { return time.Date(2026, 12, 15, 9, 45, 0, 0, time.Local) }

	if got, err := s.List(); err != nil || len(got) != 0 {
		t.Fatalf("List on missing dir = %v, %v", got, err)
	}

	a, err := s.Add("  一覧を\n出す ", "本文1\r\n2行目")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Add("同じ秒の要望", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "20261215-094500" || b.ID != "20261215-094500-2" {
		t.Fatalf("ids = %q, %q", a.ID, b.ID)
	}

	data, err := os.ReadFile(filepath.Join(dir, a.ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	want := "---\ntitle: 一覧を 出す\ncreated: 2026-12-15 09:45\nstatus: open\n---\n\n本文1\n2行目\n"
	if string(data) != want {
		t.Fatalf("file = %q", data)
	}

	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != b.ID || list[1].Title != "一覧を 出す" || list[1].Status != "open" {
		t.Fatalf("list = %+v", list)
	}
}

func TestAddRejectsEmptyTitle(t *testing.T) {
	if _, err := NewStore(t.TempDir()).Add(" \n ", "x"); err == nil || !strings.Contains(err.Error(), "title") {
		t.Fatalf("err = %v", err)
	}
}
