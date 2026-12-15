package requests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-claude-front/internal/slug"
)

func TestAddAndList(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "requests")
	s := NewStore(dir, slug.Dummy{})
	s.now = func() time.Time { return time.Date(2026, 12, 15, 9, 45, 0, 0, time.Local) }

	if got, err := s.List(); err != nil || len(got) != 0 {
		t.Fatalf("List on missing dir = %v, %v", got, err)
	}

	a, err := s.Add(ctx, "  一覧を\n出す ", "本文1\r\n2行目")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Add(ctx, "同じ秒の要望", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "20261215-094500-test-slug" || b.ID != "20261215-094500-test-slug-2" {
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
	if _, err := NewStore(t.TempDir(), slug.Dummy{}).Add(context.Background(), " \n ", "x"); err == nil || !strings.Contains(err.Error(), "title") {
		t.Fatalf("err = %v", err)
	}
}

// fixedSlug は決まった文字列を返す Generator。
type fixedSlug string

func (f fixedSlug) Generate(context.Context, string, string) (string, error) { return string(f), nil }

func TestAddNormalizesSlug(t *testing.T) {
	s := NewStore(t.TempDir(), fixedSlug(" Add Login Rate "))
	r, err := s.Add(context.Background(), "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(r.ID, "-add-login-rate") {
		t.Fatalf("ID = %q", r.ID)
	}
	if _, err := NewStore(t.TempDir(), fixedSlug("日本語")).Add(context.Background(), "x", ""); err == nil {
		t.Fatal("want error for empty slug")
	}
}
