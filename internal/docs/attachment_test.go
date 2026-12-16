package docs

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func newAttachmentStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	return NewStoreWithAttachments(filepath.Join(dir, "requests"), filepath.Join(dir, "attachments"))
}

// stage は「名前, 中身, 名前, 中身, …」を受け取った Staging を返す。
func stage(t *testing.T, s *Store, files ...string) *Staging {
	t.Helper()
	st := s.NewStaging()
	t.Cleanup(st.Close)
	for i := 0; i < len(files); i += 2 {
		if err := st.Save(files[i], strings.NewReader(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func attachmentIDs(t *testing.T, s *Store, id string) []string {
	t.Helper()
	d, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, a := range d.Attachments {
		ids = append(ids, a.ID)
	}
	return ids
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestCleanName(t *testing.T) {
	cases := map[string]string{
		"a b.txt":                         "a b.txt",
		"画面の 案.png":                       "画面の 案.png",
		".gitignore":                      ".gitignore",
		"":                                "file",
		"..":                              "file",
		"../../evil.txt":                  "evil.txt",
		`..\..\evil.txt`:                  "evil.txt",
		`C:\x\y.txt`:                      "y.txt",
		"a/..":                            "file",
		"a:stream.txt":                    "a_stream.txt",
		"q?<*>|\"\n.md":                   "q_______.md",
		"tail. .":                         "tail",
		"tail\u3000.":                     "tail",
		"con":                             "_con",
		"NUL.tar.gz":                      "_NUL.tar.gz",
		"com1 .txt":                       "_com1 .txt",
		"console.log":                     "console.log",
		"bad\xffutf8":                     "bad_utf8",
		strings.Repeat("あ", 100):          strings.Repeat("あ", 66),
		strings.Repeat("x", 300) + ".png": strings.Repeat("x", 196) + ".png",
	}
	for in, want := range cases {
		got := cleanName(in)
		if got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
		if again := safeName(got); again != got {
			t.Errorf("safeName(%q) = %q", got, again)
		}
	}
}

func TestAddWithFiles(t *testing.T) {
	s := newAttachmentStore(t)
	long := strings.Repeat("長", 100) + ".txt"
	png := "\x89PNG\r\n\x1a\nabc"
	st := stage(t, s, "image.png", png, "image.png", "\x00\x01", "IMAGE.png", "x", "b, \"c\" & 日本語.svg", "<svg/>", "", "", long, "1", long, "2")
	r, err := s.AddWithFiles("x", "x", "本文", st)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	d, err := s.Get(r.ID)
	if err != nil || len(d.Attachments) != 6 || d.Body != "本文" {
		t.Fatalf("Get = %+v, %v", d, err)
	}
	for i, want := range []struct{ id, kind, content string }{
		{"image.png", KindImage, png},
		{"image-2.png", KindOther, "\x00\x01"},
		{"", KindText, "x"}, // 名前はファイルシステムが大文字と小文字を区別するかで変わる
		{"b, _c_ & 日本語.svg", KindText, "<svg/>"},
		{strings.Repeat("長", 65) + ".txt", KindText, "1"},
		{strings.Repeat("長", 65) + "-2.txt", KindText, "2"},
	} {
		a := d.Attachments[i]
		if want.id != "" && a.ID != want.id || a.Kind != want.kind || a.Size != int64(len(want.content)) {
			t.Errorf("attachment %d = %+v, want %+v", i, a, want)
		}
		f, _, err := s.OpenAttachment(r.ID, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(f)
		f.Close()
		if string(got) != want.content {
			t.Errorf("%s: content = %q", a.ID, got)
		}
	}
	if got := dirNames(t, s.attachDir); !slices.Equal(got, []string{r.ID}) {
		t.Errorf("attachments dir = %v", got)
	}

	for _, bad := range []string{"", ".", "..", "../" + r.ID + "/image.png", `..\..\requests\` + r.ID + ".md", "none.png"} {
		if f, _, err := s.OpenAttachment(r.ID, bad); !errors.Is(err, ErrAttachmentNotFound) {
			f.Close()
			t.Errorf("OpenAttachment(%q) err = %v", bad, err)
		}
	}
	if _, _, err := s.OpenAttachment("../requests", r.ID+".md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("bad request id err = %v", err)
	}

	if err := s.Delete(r.ID); err != nil {
		t.Fatal(err)
	}
	if got := dirNames(t, s.attachDir); len(got) != 0 {
		t.Errorf("after delete = %v", got)
	}
}

// 手で書き換えた文書からも、添付のフォルダの外は読めない。
func TestAttachmentsRejectOutsideNames(t *testing.T) {
	s := newAttachmentStore(t)
	r, err := s.AddWithFiles("x", "x", "x", stage(t, s, "a.txt", "a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(r.ID), []byte("---\nstatus: open\nattachments: [\"../../requests/"+r.ID+".md\"]\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.OpenAttachment(r.ID, "../../requests/"+r.ID+".md"); err == nil {
		t.Fatal("want error")
	}
}

func TestAddWithFilesFailureLeavesNothing(t *testing.T) {
	s := newAttachmentStore(t)
	st := stage(t, s, "a.txt", "a", "b.txt", "b")
	os.Remove(st.files[1].path) // 2件目を移せなくする
	if _, err := s.AddWithFiles("x", "x", "x", st); err == nil {
		t.Fatal("want error")
	}
	st.Close()
	if got := append(dirNames(t, s.dir), dirNames(t, s.attachDir)...); len(got) != 0 {
		t.Fatalf("left = %v", got)
	}
}

func TestUpdateWithFiles(t *testing.T) {
	s := newAttachmentStore(t)
	r, err := s.AddWithFiles("x", "x", "x", stage(t, s, "a.txt", "a", "b.txt", "b"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.UpdateWithFiles(r.ID, "y", "y", []string{"a.txt"}, stage(t, s, "b.txt", "b2"))
	if err != nil || len(d.Attachments) != 2 {
		t.Fatalf("Update = %+v, %v", d, err)
	}
	want := []string{"b.txt", "b-2.txt"}
	check := func() {
		t.Helper()
		if got := attachmentIDs(t, s, r.ID); !slices.Equal(got, want) {
			t.Fatalf("attachments = %v, want %v", got, want)
		}
		if got := dirNames(t, filepath.Join(s.attachDir, r.ID)); len(got) != len(want) {
			t.Fatalf("files = %v, want %v", got, want)
		}
	}
	check()

	// 添付に触れない編集では残る。
	if _, err := s.Update(r.ID, "y", "z"); err != nil {
		t.Fatal(err)
	}
	check()

	// 無い添付を消そうとしたら、ほかの変更もしない。
	if _, err := s.UpdateWithFiles(r.ID, "n", "n", []string{"b.txt", "../x"}, stage(t, s, "c.txt", "c")); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("err = %v", err)
	}
	check()

	// 編集できない状態では変えない。
	if err := s.SetStatus(r.ID, StatusOpen, StatusTasking); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateWithFiles(r.ID, "n", "n", []string{"b.txt"}, stage(t, s, "c.txt", "c")); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("err = %v", err)
	}
	if err := s.Delete(r.ID); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("err = %v", err)
	}
	check()

	// すべて消すと、フロントマターの行もフォルダも無くなる。
	if err := s.SetStatus(r.ID, StatusTasking, StatusFailed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateWithFiles(r.ID, "y", "y", want, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.path(r.ID))
	if strings.Contains(string(data), "attachments") || slices.Contains(dirNames(t, s.attachDir), r.ID) {
		t.Fatalf("file = %q, dir = %v", data, dirNames(t, s.attachDir))
	}
}

func TestCleanAttachments(t *testing.T) {
	s := newAttachmentStore(t)
	if err := s.CleanAttachments(); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 12, 15, 9, 45, 0, 0, time.Local) }
	r, err := s.AddWithFiles("x", "x", "x", stage(t, s, "a.txt", "a"))
	if err != nil {
		t.Fatal(err)
	}
	stage(t, s, "staged.txt", "x")
	orphan := "20261215-094500-x-2"
	for _, p := range []string{orphan + "/o.txt", r.ID + "/stray.txt"} {
		p = filepath.Join(s.attachDir, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 持ち主のない添付のフォルダがあれば、その ID は使わない。
	if next, err := s.Add("x", "x", "x"); err != nil || next.ID != "20261215-094500-x-3" {
		t.Fatalf("next = %+v, %v", next, err)
	}

	if err := s.CleanAttachments(); err != nil {
		t.Fatal(err)
	}
	if got := dirNames(t, s.attachDir); !slices.Equal(got, []string{r.ID}) {
		t.Fatalf("dirs = %v", got)
	}
	if got := dirNames(t, filepath.Join(s.attachDir, r.ID)); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("files = %v", got)
	}
}
