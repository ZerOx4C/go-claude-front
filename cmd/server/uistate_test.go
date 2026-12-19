package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newUIStateServer(path string) *httptest.Server {
	a := &uiStateAPI{path: path}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ui-state", a.get)
	mux.HandleFunc("PUT /api/ui-state", a.put)
	return httptest.NewServer(mux)
}

func getUIState(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	res, err := http.Get(srv.URL + "/api/ui-state")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.StatusCode, body)
	}
	return strings.TrimSpace(string(body))
}

func putUIState(t *testing.T, srv *httptest.Server, body string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/ui-state", strings.NewReader(body))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// 保存した設定を、次に起動したサーバーが返す。
func TestUIStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "ui-state.json")
	srv := newUIStateServer(path)
	want := `{"treeMode":true,"collapsed":["repo"],"shown":{"task":["open"]},"hiddenRepos":["a"]}`
	if code := putUIState(t, srv, want); code != http.StatusNoContent {
		t.Fatalf("put status = %d", code)
	}
	srv.Close()

	srv = newUIStateServer(path)
	defer srv.Close()
	if got := getUIState(t, srv); got != want {
		t.Errorf("get = %s, want %s", got, want)
	}
}

// ファイルが無いか壊れていれば、空のオブジェクトを返す。
func TestUIStateMissingOrBroken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-state.json")
	srv := newUIStateServer(path)
	defer srv.Close()
	if got := getUIState(t, srv); got != "{}" {
		t.Errorf("missing: get = %s", got)
	}
	for _, broken := range []string{`{"treeMode":`, `[1,2]`, `null`, ``} {
		if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := getUIState(t, srv); got != "{}" {
			t.Errorf("broken %q: get = %s", broken, got)
		}
	}
}

// オブジェクトでないものは保存せず、前の設定を残す。
func TestUIStateRejectsNonObject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-state.json")
	srv := newUIStateServer(path)
	defer srv.Close()
	if code := putUIState(t, srv, `{"treeMode":false}`); code != http.StatusNoContent {
		t.Fatalf("put status = %d", code)
	}
	for _, bad := range []string{`[]`, `null`, `"x"`, `{"treeMode":`} {
		if code := putUIState(t, srv, bad); code != http.StatusBadRequest {
			t.Errorf("put %q: status = %d, want 400", bad, code)
		}
	}
	if got := getUIState(t, srv); got != `{"treeMode":false}` {
		t.Errorf("get = %s", got)
	}
}
