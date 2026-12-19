package docs

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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

	a, err := s.Add("  一覧を\n出す ", "test-slug", "本文1\r\n2行目")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Add("同じ秒の要望", "test-slug", "")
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
	if _, err := NewStore(t.TempDir()).Add(" \n ", "test-slug", "x"); err == nil || !strings.Contains(err.Error(), "title") {
		t.Fatalf("err = %v", err)
	}
}

func TestAddNormalizesSlug(t *testing.T) {
	s := NewStore(t.TempDir())
	r, err := s.Add("x", " Add Login Rate ", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(r.ID, "-add-login-rate") {
		t.Fatalf("ID = %q", r.ID)
	}
	if _, err := NewStore(t.TempDir()).Add("x", "日本語", ""); err == nil {
		t.Fatal("want error for empty slug")
	}
}

func TestGetUpdateDelete(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	r, err := s.Add("元の名前", "test-slug", "元の本文")
	if err != nil {
		t.Fatal(err)
	}

	d, err := s.Get(r.ID)
	if err != nil || d.Title != "元の名前" || d.Body != "元の本文" || d.Status != StatusOpen {
		t.Fatalf("Get = %+v, %v", d, err)
	}

	// 知らないキーの行は編集しても残る。
	path := filepath.Join(dir, r.ID+".md")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "status: open\n", "status: open\nrepos: [a, b]\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(r.ID, "新しい名前", "新しい\r\n本文"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	want := "---\ntitle: 新しい名前\ncreated: " + r.Created + "\nstatus: open\nrepos: [a, b]\n---\n\n新しい\n本文\n"
	if string(data) != want {
		t.Fatalf("file = %q", data)
	}
	if _, err := s.Update(r.ID, " ", "x"); !errors.Is(err, ErrEmptyTitle) {
		t.Fatalf("Update empty title err = %v", err)
	}

	if err := s.Delete(r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete err = %v", err)
	}
}

func TestNotOpenCannotChange(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	id := "20261214-093525-tasked"
	if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte("---\ncreated: 2026-12-14 09:35\nstatus: tasked\n---\n\n本文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(id)
	if err != nil || d.Title != id || d.Body != "本文" {
		t.Fatalf("Get = %+v, %v", d, err)
	}
	if _, err := s.Update(id, "x", "y"); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("Update err = %v", err)
	}
	if err := s.Delete(id); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("Delete err = %v", err)
	}
}

func TestInvalidID(t *testing.T) {
	s := NewStore(t.TempDir())
	for _, id := range []string{"", "../x", "a/b", `a\b`, ".hidden"} {
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) err = %v", id, err)
		}
	}
}

func TestAddExtraAndSetStatus(t *testing.T) {
	s := NewStore(t.TempDir())
	it, err := s.Add("タスク", "test-slug", "", Field{"request", "20261215-000000-req"})
	if err != nil {
		t.Fatal(err)
	}
	if it.Request != "20261215-000000-req" {
		t.Fatalf("Request = %q", it.Request)
	}
	if err := s.SetStatus(it.ID, StatusTasking, StatusTasked); !errors.Is(err, ErrStatusChanged) {
		t.Fatalf("SetStatus from wrong status err = %v", err)
	}
	if err := s.SetStatus(it.ID, StatusOpen, StatusTasking); err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(it.ID)
	if err != nil || d.Status != StatusTasking || d.Request != "20261215-000000-req" {
		t.Fatalf("Get = %+v, %v", d, err)
	}
}

func TestSetDepends(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	it, err := s.Add("タスク", "test-slug", "本文", Field{Key: "request", Value: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDepends(it.ID, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	d, _ := s.Get(it.ID)
	if !slices.Equal(d.Depends, []string{"a", "b"}) || d.Request != "r1" || d.Body != "本文" {
		t.Fatalf("after set = %+v", d)
	}
	data, _ := os.ReadFile(filepath.Join(dir, it.ID+".md"))
	if !strings.Contains(string(data), "\nrequest: r1\ndepends: [a, b]\n---\n") {
		t.Fatalf("file = %s", data)
	}

	// 空にすると depends の行を消す。
	if err := s.SetDepends(it.ID, nil); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(dir, it.ID+".md"))
	if d, _ := s.Get(it.ID); d.Depends != nil || strings.Contains(string(data), "depends") {
		t.Fatalf("after clear = %+v, file = %s", d, data)
	}

	// 作業を始めたあとは書き換えない。
	s.SetStatus(it.ID, StatusOpen, StatusWorking)
	if err := s.SetDepends(it.ID, []string{"a"}); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("SetDepends working err = %v", err)
	}
}

func TestRepos(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	it, err := s.Add("タスク", "test-slug", "本文", ReposField("repo-a"))
	if err != nil || !slices.Equal(it.Repos, []string{"repo-a"}) {
		t.Fatalf("Add = %+v, %v", it, err)
	}
	// 未着手でなくても書き換えられる。
	s.SetStatus(it.ID, StatusOpen, StatusTasking)
	if err := s.SetRepos(it.ID, []string{"repo-a", "repo-b"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(it.ID); !slices.Equal(d.Repos, []string{"repo-a", "repo-b"}) || d.Body != "本文" {
		t.Fatalf("after set = %+v", d)
	}
	data, _ := os.ReadFile(filepath.Join(dir, it.ID+".md"))
	if !strings.Contains(string(data), "\nrepos: [repo-a, repo-b]\n") {
		t.Fatalf("file = %s", data)
	}
	if err := s.SetRepos(it.ID, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ = os.ReadFile(filepath.Join(dir, it.ID+".md")); strings.Contains(string(data), "repos") {
		t.Fatalf("after clear = %s", data)
	}
}

func TestFail(t *testing.T) {
	s := NewStore(t.TempDir())
	it, _ := s.Add("要望", "test-slug", "本文")
	if err := s.Fail(it.ID, StatusTasking, StatusFailed, "x"); !errors.Is(err, ErrStatusChanged) {
		t.Fatalf("Fail from wrong status err = %v", err)
	}
	if err := s.Fail(it.ID, StatusOpen, StatusFailed, "理由: 1行目\n---\n3行目"); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(it.ID); d.Status != StatusFailed || d.Error != "理由: 1行目 --- 3行目" || d.Body != "本文" {
		t.Fatalf("after fail = %+v", d)
	}
	// 失敗した文書は編集できる。編集しただけでは失敗のまま。
	if _, err := s.Update(it.ID, "要望", "直した本文"); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(it.ID); d.Status != StatusFailed || d.Error == "" {
		t.Fatalf("after update = %+v", d)
	}
	if err := s.SetStatus(it.ID, StatusFailed, StatusTasking); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(it.ID); d.Error != "" {
		t.Fatalf("after restart = %+v", d)
	}
	s.Fail(it.ID, StatusTasking, StatusFailed, "x")
	if err := s.Delete(it.ID); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedCanDeleteButNotUpdate(t *testing.T) {
	s := NewStore(t.TempDir())
	it, _ := s.Add("タスク", "test-slug", "本文")
	s.SetStatus(it.ID, StatusOpen, StatusWorking)
	if err := s.SetStatus(it.ID, StatusWorking, StatusInterrupted); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(it.ID, "x", "y"); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("Update err = %v", err)
	}
	if err := s.Delete(it.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDeletable(t *testing.T) {
	for _, c := range []struct {
		status  string
		request string
		want    bool
	}{
		{StatusOpen, "", true},
		{StatusFailed, "", true},
		{StatusAsking, "", true},
		{StatusReview, "", true},
		{StatusTasking, "", false},
		{StatusTasked, "", false},
		{StatusDone, "", false},
		{StatusArchived, "", false},
		{StatusReview, "r", true},
		{StatusInterrupted, "r", true},
		{StatusAsking, "r", false},
		{StatusWorking, "r", false},
		{StatusDone, "r", false},
	} {
		if got := (Item{Status: c.status, Request: c.request}).Deletable(); got != c.want {
			t.Errorf("Deletable(%s, request %q) = %v", c.status, c.request, got)
		}
	}
}
