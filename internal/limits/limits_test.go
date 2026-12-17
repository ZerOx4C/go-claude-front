package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	token = "secret-token"
	// okBody は実際の応答から、使う項目と、使わない項目の一部を残したもの。
	okBody = `{"five_hour":{"utilization":84.0,"resets_at":"2026-12-17T03:40:00+00:00","locked_reason":null},
		"seven_day":{"utilization":61.0,"resets_at":"2026-12-19T23:00:00+00:00"},"seven_day_opus":null}`
)

func credentials(token string, expires time.Time) string {
	return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":"secret-refresh","expiresAt":%d}}`, token, expires.UnixMilli())
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// captureLog はテストの間のログを溜める。
func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRefresh(t *testing.T) {
	const (
		five  = `{"usedPercent":84,"resetsAt":"2026-12-17T03:40:00Z"}`
		seven = `{"usedPercent":61,"resetsAt":"2026-12-19T23:00:00Z"}`
	)
	failed := func(r Reason) string { return fmt.Sprintf(`{"usedPercent":null,"resetsAt":null,"error":%q}`, r) }
	valid := credentials(token, time.Now().Add(time.Hour))
	tests := []struct {
		name        string
		credentials string // 空ならファイルを置かない
		status      int
		body        string
		five, seven string
		hits        int32
	}{
		{"取得できる", valid, 200, okBody, five, seven, 1},
		{"期限の項目が無い", `{"claudeAiOauth":{"accessToken":"secret-token"}}`, 200, okBody, five, seven, 1},
		{"リセット日時が null", valid, 200, `{"five_hour":{"utilization":0,"resets_at":null},"seven_day":{"utilization":61,"resets_at":"2026-12-19T23:00:00Z"}}`, `{"usedPercent":0,"resetsAt":null}`, seven, 1},
		{"ログイン情報が無い", "", 200, okBody, failed(NoCredentials), failed(NoCredentials), 0},
		{"ログイン情報が壊れている", `secret-token`, 200, okBody, failed(NoCredentials), failed(NoCredentials), 0},
		{"トークンが無い", `{"claudeAiOauth":{}}`, 200, okBody, failed(NoCredentials), failed(NoCredentials), 0},
		{"期限切れ", credentials(token, time.Now().Add(-time.Minute)), 200, okBody, failed(Expired), failed(Expired), 0},
		{"トークンが拒まれる", valid, 401, `secret-token`, failed(Expired), failed(Expired), 1},
		{"ヘッダーに使えないトークン", credentials("secret-token\n", time.Now().Add(time.Hour)), 200, okBody, failed(Failed), failed(Failed), 0},
		{"問い合わせ過多", valid, 429, `secret-token`, failed(Failed), failed(Failed), 1},
		{"転送", valid, 302, ``, failed(Failed), failed(Failed), 1},
		{"JSON でない", valid, 200, `<html>secret-token`, failed(Unexpected), failed(Unexpected), 1},
		{"片方が無い", valid, 200, `{"seven_day":{"utilization":61,"resets_at":"2026-12-19T23:00:00Z"}}`, failed(Unexpected), seven, 1},
		{"片方の型が違う", valid, 200, `{"five_hour":{"utilization":84,"resets_at":"2026-12-17T03:40:00Z"},"seven_day":{"utilization":"secret-token","resets_at":null}}`, five, failed(Unexpected), 1},
		{"日時の形と項目名が違う", valid, 200, `{"five_hour":{"utilization":1,"resets_at":"secret-token"},"seven_day":{"utilization":1}}`, failed(Unexpected), failed(Unexpected), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLog(t)
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if got := r.Header.Get("Authorization"); got != "Bearer "+token {
					t.Errorf("Authorization = %q", got)
				}
				w.Header().Set("Location", "/moved")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "credentials.json")
			if tt.credentials != "" {
				writeFile(t, path, tt.credentials)
			}

			m := New(path, srv.URL, time.Hour)
			m.refresh(context.Background())
			m.refresh(context.Background())
			s := m.Status()
			if got := toJSON(t, s.FiveHour); got != tt.five {
				t.Errorf("fiveHour = %s, want %s", got, tt.five)
			}
			if got := toJSON(t, s.SevenDay); got != tt.seven {
				t.Errorf("sevenDay = %s, want %s", got, tt.seven)
			}
			if s.CheckedAt == nil {
				t.Error("checkedAt is nil")
			}
			if got := hits.Load(); got != tt.hits*2 {
				t.Errorf("hits = %d, want %d", got, tt.hits*2)
			}
			// 同じ失敗が続いても、ログは1回だけ。
			want := 0
			if s.FiveHour.Error != "" || s.SevenDay.Error != "" {
				want = 1
			}
			if got := strings.Count(logs.String(), "usage limits:"); got != want {
				t.Errorf("logged %d times, want %d: %s", got, want, logs)
			}
			if out := logs.String() + toJSON(t, s); strings.Contains(out, "secret") {
				t.Errorf("secret leaked: %s", out)
			}
			if tt.credentials != "" {
				if b, err := os.ReadFile(path); err != nil || string(b) != tt.credentials {
					t.Errorf("credentials file changed: %v", err)
				}
			}
		})
	}
}

func TestRefreshConnectionError(t *testing.T) {
	logs := captureLog(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	path := filepath.Join(t.TempDir(), "credentials.json")
	writeFile(t, path, credentials(token, time.Now().Add(time.Hour)))
	m := New(path, srv.URL, time.Hour)
	m.refresh(context.Background())
	if s := m.Status(); s.FiveHour.Error != Failed || s.SevenDay.Error != Failed {
		t.Errorf("status = %s", toJSON(t, s))
	}
	if strings.Contains(logs.String(), "secret") {
		t.Errorf("secret leaked: %s", logs)
	}
}

// 期限切れのあと Claude Code がファイルを更新したら、次の問い合わせから使える。
func TestRunRecovers(t *testing.T) {
	captureLog(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, okBody) }))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "credentials.json")
	writeFile(t, path, credentials("old", time.Now().Add(-time.Hour)))

	m := New(path, srv.URL, 10*time.Millisecond)
	if s := m.Status(); s.CheckedAt != nil || s.FiveHour.Error != Pending || s.SevenDay.Error != Pending {
		t.Errorf("before run: %s", toJSON(t, s))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor := func(r Reason) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); m.Status().FiveHour.Error != r; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("status = %s, want error %q", toJSON(t, m.Status()), r)
			}
		}
	}
	waitFor(Expired)
	writeFile(t, path, credentials(token, time.Now().Add(time.Hour)))
	waitFor("")
}

// トークンが使えなかったあとは、interval を待たずに、ファイルのトークンが替わったところで問い合わせ直す。
// 同じトークンのままなら、使用量 API には問い合わせ直さない。
func TestRunRechecksCredentials(t *testing.T) {
	tests := []struct {
		name  string
		first string // 最初のログイン情報。空ならファイルを置かない
		hits  int32  // 替わるまでに使用量 API に問い合わせる回数
	}{
		{"期限切れ", credentials("old", time.Now().Add(-time.Hour)), 0},
		{"トークンが拒まれる", credentials("old", time.Now().Add(time.Hour)), 1},
		{"ログイン情報が無い", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLog(t)
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+token {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, okBody)
			}))
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "credentials.json")
			if tt.first != "" {
				writeFile(t, path, tt.first)
			}

			m := New(path, srv.URL, time.Hour)
			m.recheck = time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { m.Run(ctx); close(done) }()
			defer func() { cancel(); <-done }()

			waitFor := func(r Reason) {
				t.Helper()
				for end := time.Now().Add(5 * time.Second); m.Status().FiveHour.Error != r; time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("status = %s, want error %q", toJSON(t, m.Status()), r)
					}
				}
			}
			want := Expired
			if tt.first == "" {
				want = NoCredentials
			}
			waitFor(want)
			time.Sleep(50 * time.Millisecond)
			if got := hits.Load(); got != tt.hits {
				t.Errorf("hits before update = %d, want %d", got, tt.hits)
			}
			writeFile(t, path, credentials(token, time.Now().Add(time.Hour)))
			waitFor("")
			if got := hits.Load(); got != tt.hits+1 {
				t.Errorf("hits after update = %d, want %d", got, tt.hits+1)
			}
		})
	}
}
