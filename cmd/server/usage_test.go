package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go-claude-front/internal/limits"
)

// 画面から何度呼ばれても、使用量 API への問い合わせは増えない。
func TestUsageDoesNotQueryPerRequest(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"five_hour":{"utilization":84.0,"resets_at":"2026-12-17T03:40:00+00:00"},"seven_day":null}`)
	}))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(`{"claudeAiOauth":{"accessToken":"secret-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := limits.New(path, upstream.URL, time.Hour)
	srv := httptest.NewServer(usageHandler(m))
	defer srv.Close()
	get := func() string {
		t.Helper()
		res, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("status %d, err %v", res.StatusCode, err)
		}
		return string(b)
	}

	if got := get(); !strings.Contains(got, `"error":"pending"`) {
		t.Errorf("before the first result: %s", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(5 * time.Second); m.Status().CheckedAt == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no result")
		}
	}
	for range 50 {
		got := get()
		if !strings.Contains(got, `"fiveHour":{"usedPercent":84,"resetsAt":"2026-12-17T03:40:00Z"},"sevenDay":{"usedPercent":null,"resetsAt":null,"error":"unexpected_response"}`) {
			t.Fatalf("body = %s", got)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("hits = %d, want 1", n)
	}
}
