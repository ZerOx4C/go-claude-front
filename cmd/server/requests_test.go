package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go-claude-front/internal/docs"
	"go-claude-front/internal/naming"
)

type testServer struct {
	*httptest.Server
	t     *testing.T
	store *docs.Store
	dir   string
	// started は、タスク化を始めた時点での要望の内容。
	started []docs.Detail
}

func newTestServer(t *testing.T, limit int64) *testServer {
	dir := t.TempDir()
	s := &testServer{t: t, dir: dir, store: docs.NewStoreWithAttachments(filepath.Join(dir, "requests"), filepath.Join(dir, "attachments"))}
	api := requestAPI{store: s.store, namer: naming.FirstLine{}, maxUpload: limit, start: func(id string) error {
		d, err := s.store.Get(id)
		s.started = append(s.started, d)
		return err
	}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/requests/{id}", getHandler(s.store, requestView("")))
	mux.HandleFunc("DELETE /api/requests/{id}", deleteHandler(s.store.Delete))
	mux.HandleFunc("POST /api/requests", api.add)
	mux.HandleFunc("PUT /api/requests/{id}", api.update)
	mux.HandleFunc("GET /api/requests/{id}/attachments/{attachment}", api.attachment)
	s.Server = httptest.NewServer(mux) // 127.0.0.1 の空いている番号で待ち受ける
	t.Cleanup(s.Close)
	return s
}

func (s *testServer) do(method, path, contentType string, body io.Reader) (*http.Response, string) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.URL+path, body)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	res, err := s.Client().Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return res, string(data)
}

// form は「欄, 値」の組を multipart/form-data で送る。欄が「files:名前」なら添付にする。
func (s *testServer) form(method, path string, fields ...string) (*http.Response, string) {
	s.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for i := 0; i < len(fields); i += 2 {
		if name, ok := strings.CutPrefix(fields[i], "files:"); ok {
			p, _ := w.CreateFormFile("files", name)
			io.WriteString(p, fields[i+1])
		} else {
			w.WriteField(fields[i], fields[i+1])
		}
	}
	w.Close()
	return s.do(method, path, w.FormDataContentType(), &b)
}

func (s *testServer) detail(id string) docs.Detail {
	s.t.Helper()
	res, body := s.do("GET", "/api/requests/"+id, "", nil)
	var d docs.Detail
	if err := json.Unmarshal([]byte(body), &d); err != nil || res.StatusCode != http.StatusOK {
		s.t.Fatalf("detail: %d %s", res.StatusCode, body)
	}
	return d
}

func (s *testServer) create(fields ...string) string {
	s.t.Helper()
	res, body := s.form("POST", "/api/requests", fields...)
	var it docs.Item
	if err := json.Unmarshal([]byte(body), &it); err != nil || res.StatusCode != http.StatusCreated {
		s.t.Fatalf("create: %d %s", res.StatusCode, body)
	}
	return it.ID
}

// files はデータフォルダにあるファイルの数を返す。
func (s *testServer) files() int {
	n := 0
	filepath.WalkDir(s.dir, func(_ string, e os.DirEntry, _ error) error {
		if !e.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestRequestAttachments(t *testing.T) {
	s := newTestServer(t, maxUpload)
	id := s.create("body", " 本文\r\n2行目 ", "files:image.png", "\x89PNG\r\n\x1a\n1", "files:image.png", "\x89PNG\r\n\x1a\n2",
		"files:設計 100%.html", "<html><script>alert(1)</script>", "files:a.bin", "\x00\x01")
	d := s.detail(id)
	if d.Body != "本文\n2行目" || len(d.Attachments) != 4 {
		t.Fatalf("detail = %+v", d)
	}
	if len(s.started) != 1 || len(s.started[0].Attachments) != 4 {
		t.Fatalf("started = %+v", s.started)
	}
	for i, want := range []struct{ name, kind, contentType, disposition, content string }{
		{"image.png", "image", "image/png", "inline", "\x89PNG\r\n\x1a\n1"},
		{"image-2.png", "image", "image/png", "inline", "\x89PNG\r\n\x1a\n2"},
		{"設計 100%.html", "text", "text/plain; charset=utf-8", "inline", "<html><script>alert(1)</script>"},
		{"a.bin", "other", "application/octet-stream", "attachment", "\x00\x01"},
	} {
		a := d.Attachments[i]
		if a.Name != want.name || a.Kind != want.kind || a.Size != int64(len(want.content)) {
			t.Errorf("attachment = %+v, want %+v", a, want)
		}
		res, body := s.do("GET", "/api/requests/"+id+"/attachments/"+url.PathEscape(a.ID), "", nil)
		disposition, params, err := mime.ParseMediaType(res.Header.Get("Content-Disposition"))
		if res.StatusCode != http.StatusOK || body != want.content || err != nil ||
			res.Header.Get("Content-Type") != want.contentType || disposition != want.disposition || params["filename"] != want.name ||
			res.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s: %d %v %q", a.ID, res.StatusCode, res.Header, body)
		}
	}
	for _, p := range []string{id + "/attachments/..%2F..%2Frequests%2F" + id + ".md", id + "/attachments/..%5Cx", id + "/attachments/%2E%2E", "..%2Frequests/attachments/" + id + ".md"} {
		if res, body := s.do("GET", "/api/requests/"+p, "", nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d %s", p, res.StatusCode, body)
		}
	}

	if res, body := s.form("PUT", "/api/requests/"+id, "body", "直した", "remove", "image.png", "remove", "a.bin", "files:b.txt", "b"); res.StatusCode != http.StatusOK {
		t.Fatalf("update: %d %s", res.StatusCode, body)
	}
	d = s.detail(id)
	if d.Body != "直した" || len(d.Attachments) != 3 || d.Attachments[0].ID != "image-2.png" || d.Attachments[2].ID != "b.txt" {
		t.Fatalf("updated = %+v", d)
	}

	// 編集できない状態では断り、何も変えない。
	s.store.SetStatus(id, docs.StatusOpen, docs.StatusTasking)
	before := s.files()
	if res, _ := s.form("PUT", "/api/requests/"+id, "body", "x", "remove", "b.txt", "files:c.txt", "c"); res.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if d = s.detail(id); d.Body != "直した" || len(d.Attachments) != 3 || s.files() != before {
		t.Fatalf("changed = %+v", d)
	}

	s.store.SetStatus(id, docs.StatusTasking, docs.StatusFailed)
	if res, _ := s.do("DELETE", "/api/requests/"+id, "", nil); res.StatusCode != http.StatusNoContent || s.files() != 0 {
		t.Fatalf("delete: %d, files = %d", res.StatusCode, s.files())
	}
}

func TestRequestWithoutAttachments(t *testing.T) {
	s := newTestServer(t, maxUpload)
	res, body := s.do("POST", "/api/requests", "application/json", strings.NewReader(`{"body":"本文"}`))
	var it docs.Item
	if err := json.Unmarshal([]byte(body), &it); err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", res.StatusCode, body)
	}
	if res, body := s.do("PUT", "/api/requests/"+it.ID, "application/json", strings.NewReader(`{"body":"直した"}`)); res.StatusCode != http.StatusOK || !strings.Contains(body, `"attachments":[]`) {
		t.Fatalf("update: %d %s", res.StatusCode, body)
	}
	if d := s.detail(it.ID); d.Body != "直した" || s.files() != 1 {
		t.Fatalf("detail = %+v", d)
	}
}

func TestRequestRepos(t *testing.T) {
	s := newTestServer(t, maxUpload)
	id := s.create("body", "本文", "repos", "repo-a", "repos", "repo-b", "repos", "repo-a")
	want := []string{"repo-a", "repo-b"}
	// タスク化を始める時点で記録されている。
	if d := s.detail(id); !slices.Equal(d.Repos, want) || len(s.started) != 1 || !slices.Equal(s.started[0].Repos, want) {
		t.Fatalf("detail = %+v, started = %+v", d, s.started)
	}

	res, body := s.form("PUT", "/api/requests/"+id, "body", "本文", "repos", "repo-c")
	if d := s.detail(id); res.StatusCode != http.StatusOK || !strings.Contains(body, `"repos":["repo-c"]`) || !slices.Equal(d.Repos, []string{"repo-c"}) {
		t.Fatalf("update: %d %s", res.StatusCode, body)
	}

	// 記録の形式を壊す名前は断り、何も変えない。
	for _, name := range []string{"a\nstatus: done", "a\r", "a,b"} {
		for method, path := range map[string]string{"POST": "/api/requests", "PUT": "/api/requests/" + id} {
			res, body := s.form(method, path, "body", "x", "repos", name, "files:a.txt", "a")
			if d := s.detail(id); res.StatusCode != http.StatusBadRequest || d.Body != "本文" || s.files() != 1 || len(s.started) != 1 {
				t.Errorf("%s %q: %d %s", method, name, res.StatusCode, body)
			}
		}
	}

	// すべて外すと repos の行が残らない。
	if res, body := s.do("PUT", "/api/requests/"+id, "application/json", strings.NewReader(`{"body":"本文","repos":[]}`)); res.StatusCode != http.StatusOK {
		t.Fatalf("clear: %d %s", res.StatusCode, body)
	}
	none := s.create("body", "選ばない")
	for _, id := range []string{id, none} {
		data, err := os.ReadFile(filepath.Join(s.dir, "requests", id+".md"))
		if err != nil || strings.Contains(string(data), "repos") {
			t.Errorf("%s: %v\n%s", id, err, data)
		}
	}
}

func TestRequestRejected(t *testing.T) {
	s := newTestServer(t, 3<<20)
	big := strings.Repeat("x", 3<<20)
	for _, c := range []struct {
		name   string
		status int
		fields []string
	}{
		{"本文が空", http.StatusBadRequest, []string{"body", " \n", "files:a.txt", "a"}},
		{"添付が大きい", http.StatusRequestEntityTooLarge, []string{"body", "x", "files:a.txt", "a", "files:b.txt", big}},
		{"本文が大きい", http.StatusRequestEntityTooLarge, []string{"files:a.txt", "a", "body", big[:maxBody+1]}},
	} {
		res, body := s.form("POST", "/api/requests", c.fields...)
		if res.StatusCode != c.status || s.files() != 0 || len(s.started) != 0 {
			t.Errorf("%s: %d %s, files = %d", c.name, res.StatusCode, body, s.files())
		}
	}

	// 長さを先に伝えない送信でも、上限で断る。途中で切れた送信も残さない。
	head := "--b\r\nContent-Disposition: form-data; name=\"files\"; filename=\"a.txt\"\r\n\r\n"
	for body, status := range map[string]int{head + big: http.StatusRequestEntityTooLarge, head + "x": http.StatusBadRequest} {
		res, _ := s.do("POST", "/api/requests", "multipart/form-data; boundary=b", io.MultiReader(strings.NewReader(body)))
		if res.StatusCode != status || s.files() != 0 {
			t.Errorf("status = %d, want %d, files = %d", res.StatusCode, status, s.files())
		}
	}
}

// 件数は制限しない。標準の ParseMultipartForm は1000件で失敗する。
func TestRequestManyAttachments(t *testing.T) {
	s := newTestServer(t, maxUpload)
	fields := []string{"body", "x"}
	for range 1001 {
		fields = append(fields, "files:a"+strings.Repeat("b", len(fields)%50)+".txt", "x")
	}
	if d := s.detail(s.create(fields...)); len(d.Attachments) != 1001 {
		t.Fatalf("attachments = %d", len(d.Attachments))
	}
}
