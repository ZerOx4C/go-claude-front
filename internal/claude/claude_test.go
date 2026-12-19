package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain は FAKE_CLAUDE があるとき、テストの実行ファイル自身を偽の claude コマンドとして動かす。
func TestMain(m *testing.M) {
	mode := os.Getenv("FAKE_CLAUDE")
	if mode == "" {
		os.Exit(m.Run())
	}
	switch mode {
	case "ok": // 引数と標準入力をそのまま答えに入れて返す
		in, _ := io.ReadAll(os.Stdin)
		answer, _ := json.Marshal(map[string]any{"args": os.Args[1:], "prompt": string(in), "no_memory": os.Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY")})
		fmt.Printf(`{"subtype":"success","is_error":false,"session_id":"s1","total_cost_usd":0.5,"usage":{"input_tokens":1,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":4},"structured_output":%s}`, answer)
	case "api-error":
		fmt.Print(`{"subtype":"success","is_error":true,"result":"model not found","session_id":"s2"}`)
		os.Exit(1)
	case "no-answer":
		fmt.Print(`{"subtype":"success","is_error":false,"result":"ただの文章","structured_output":null}`)
	case "crash":
		fmt.Fprint(os.Stderr, "No conversation found")
		os.Exit(1)
	case "auth":
		fakeAuth(os.Getenv("FAKE_DIR"))
	case "slow":
		time.Sleep(30 * time.Second)
	case "short":
		// 動いていた時間を書き残し、同時に動いた数を調べられるようにする。
		s := time.Now()
		time.Sleep(150 * time.Millisecond)
		os.WriteFile(filepath.Join(os.Getenv("FAKE_DIR"), fmt.Sprint(os.Getpid())), fmt.Appendf(nil, "%d %d", s.UnixNano(), time.Now().UnixNano()), 0o644)
		fmt.Print(`{"structured_output":{}}`)
	}
	os.Exit(0)
}

type echo struct {
	Args     []string `json:"args"`
	Prompt   string   `json:"prompt"`
	NoMemory string   `json:"no_memory"`
}

func newFake(t *testing.T, mode string, o Options) *Client {
	t.Helper()
	t.Setenv("FAKE_CLAUDE", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	o.Command = exe
	if o.Timeout == 0 {
		o.Timeout = 20 * time.Second
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func req() Request {
	return Request{Label: "test", Model: "haiku", System: "役割\n2行目", Prompt: "依頼 \"引用\"", Schema: `{"type":"object"}`}
}

func TestRun(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "sub", "usage.jsonl")
	c := newFake(t, "ok", Options{UsageLog: logPath})
	var out echo
	res, err := c.Run(context.Background(), req(), &out)
	if out.NoMemory != "1" {
		t.Errorf("auto memory should be disabled: %q", out.NoMemory)
	}
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != "s1" || res.Usage != (Usage{1, 2, 3, 4}) || res.SessionCostUSD != 0.5 {
		t.Fatalf("result = %+v", res)
	}
	if out.Prompt != "依頼 \"引用\"" {
		t.Fatalf("prompt = %q", out.Prompt)
	}
	// 値が壊れずに渡り、ツールは空で、会話は保存しない。
	for flag, want := range map[string]string{"--system-prompt": "役割\n2行目", "--json-schema": `{"type":"object"}`, "--tools": "", "--model": "haiku"} {
		i := slices.Index(out.Args, flag)
		if i < 0 || out.Args[i+1] != want {
			t.Errorf("%s: args = %q", flag, out.Args)
		}
	}
	if !slices.Contains(out.Args, "--no-session-persistence") || slices.Contains(out.Args, "--resume") {
		t.Errorf("args = %q", out.Args)
	}

	// 利用者の設定を読ませるのは、ツールを使わせるときだけ。
	if !slices.Contains(out.Args, "--setting-sources=") {
		t.Errorf("args = %q", out.Args)
	}

	// 変更を許すのは Write を指定したときだけ。
	if slices.Contains(out.Args, "--permission-mode") || strings.Contains(strings.Join(out.Args, " "), "--add-dir") {
		t.Errorf("args = %q", out.Args)
	}
	r := req()
	r.Write, r.Tools, r.AddDirs, r.Doc = true, []string{"Bash"}, []string{"shots", "files"}, "20261219-000000-doc"
	if _, err := c.Run(context.Background(), r, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(out.Args, "auto") || !slices.Contains(out.Args, "--disallowedTools=Bash(git push *)") || !slices.Contains(out.Args, "--add-dir=shots") || !slices.Contains(out.Args, "--add-dir=files") {
		t.Errorf("write args = %q", out.Args)
	}

	// --restricted や --settings を付けると、利用者の設定が効かなくなる。
	if !slices.Contains(out.Args, "--setting-sources=user,project,local") || slices.Contains(out.Args, "--restricted") || slices.Contains(out.Args, "--settings") {
		t.Errorf("write args = %q", out.Args)
	}

	// 次は会話の続き。記録は1回につき1行になる。
	r = req()
	r.Resume, r.Tools = "s1", []string{"Read", "Grep"}
	if _, err := c.Run(context.Background(), r, &out); err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(out.Args, "--resume"); i < 0 || out.Args[i+1] != "s1" || slices.Contains(out.Args, "--no-session-persistence") || !slices.Contains(out.Args, "Read,Grep") {
		t.Errorf("resume args = %q", out.Args)
	}
	data, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"label":"test"`) || !strings.Contains(lines[0], `"cache_read_input_tokens":3`) || !strings.Contains(lines[2], `"resumed":true`) ||
		strings.Contains(lines[0], `"doc"`) || !strings.Contains(lines[1], `"doc":"20261219-000000-doc"`) {
		t.Fatalf("log = %s", data)
	}
}

func TestRunErrors(t *testing.T) {
	for mode, want := range map[string]string{"api-error": "model not found", "no-answer": "ただの文章", "crash": "No conversation found"} {
		logPath := filepath.Join(t.TempDir(), "usage.jsonl")
		_, err := newFake(t, mode, Options{UsageLog: logPath}).Run(context.Background(), req(), &echo{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", mode, err)
		}
		if data, _ := os.ReadFile(logPath); !strings.Contains(string(data), want) {
			t.Errorf("%s: log = %s", mode, data)
		}
	}
	if _, err := New(Options{Command: "no-such-claude-command"}); err == nil {
		t.Error("New should fail when the command is missing")
	}
}

func TestIsSessionNotFound(t *testing.T) {
	_, err := newFake(t, "crash", Options{}).Run(context.Background(), req(), &echo{})
	if !IsSessionNotFound(err) {
		t.Errorf("err = %v", err)
	}
	_, err = newFake(t, "api-error", Options{}).Run(context.Background(), req(), &echo{})
	if IsSessionNotFound(err) || IsSessionNotFound(nil) {
		t.Errorf("api error should not match: %v", err)
	}
}

func TestRunTimeoutAndCancel(t *testing.T) {
	c := newFake(t, "slow", Options{Timeout: 200 * time.Millisecond})
	start := time.Now()
	if _, err := c.Run(context.Background(), req(), &echo{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v", err)
	}
	c = newFake(t, "slow", Options{})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := c.Run(ctx, req(), &echo{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestMaxParallel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FAKE_DIR", dir)
	c := newFake(t, "short", Options{MaxParallel: 2})
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := c.Run(context.Background(), req(), &echo{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	var spans [][2]int64
	for _, f := range files {
		data, _ := os.ReadFile(f)
		var s [2]int64
		fmt.Sscan(string(data), &s[0], &s[1])
		spans = append(spans, s)
	}
	if len(spans) != 5 {
		t.Fatalf("spans = %v", spans)
	}
	for _, a := range spans {
		n := 0
		for _, b := range spans {
			if b[0] <= a[0] && a[0] < b[1] {
				n++
			}
		}
		if n > 2 {
			t.Fatalf("%d calls ran at once", n)
		}
	}
}
