// Package claude は claude コマンド(Claude Code)を非対話で1回ずつ起動し、決まった形の JSON で答えを受け取る。
//
// 何も指定せずに起動すると、既定のシステムプロンプト、組み込みツール、スキル、MCP サーバー、CLAUDE.md、自動メモリが
// すべて読み込まれ、短い依頼でも数万トークンを使う。ここでは CLAUDE.md のほかを外し、要るツールだけを渡す。
// 利用者の方針に従わせるため、ツールを使わせる呼び出しでは、利用者とリポジトリの CLAUDE.md と settings.json を読ませる。
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"go-claude-front/internal/hidden"
)

// Request は1回の呼び出しの内容。
type Request struct {
	// Label は使用量の記録に残す、処理の名前(例: naming)。
	Label string
	// Doc は、どの要望かタスクのための呼び出しかを示す文書の ID。使用量の記録に残す。空なら残さない。
	Doc string
	// Model はモデルの名前か別名(例: haiku)。
	Model string
	// System はシステムプロンプト。既定の長いものを使わせないために必ず指定する。
	System string
	// Prompt は依頼文。
	Prompt string
	// Schema は答えの JSON Schema。
	Schema string
	// Tools は使わせる組み込みツール(例: Read, Grep, Glob)。空なら何も使わせない。
	// 1つでもあれば、利用者とリポジトリの CLAUDE.md と settings.json を読ませる。
	// 許可の要る操作は、尋ねる相手がいないのですべて断られる。
	Tools []string
	// Write が true なら、Dir の中のファイルの変更とコマンドの実行を許す。
	// 危ない操作かどうかは、settings.json の許可の設定と Claude Code の auto モードが判断し、git push は必ず断る。
	Write bool
	// Dir は作業フォルダ。空ならこのプロセスの作業フォルダ。
	Dir string
	// AddDirs は、Dir のほかにファイルのツールで扱えるようにするフォルダ。空なら足さない。
	AddDirs []string
	// Resume は続きから始める会話の ID。空なら新しい会話にする。会話を始めたときと同じ Dir を指定する。
	Resume string
	// Keep が true なら、あとで Resume できるように会話を保存する。
	Keep bool
}

// Usage は1回の呼び出しで使ったトークンの数。
type Usage struct {
	Input      int `json:"input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	Output     int `json:"output_tokens"`
}

// Result は呼び出しの結果。答えそのものは Run の out に入れる。
type Result struct {
	SessionID string
	Usage     Usage
	// SessionCostUSD は定価で換算した費用。Resume したときは、それまでの会話の分も含む。
	SessionCostUSD float64
	Duration       time.Duration
}

// Client は claude コマンドを起動する。複数の goroutine から使ってよい。
type Client struct {
	command  string
	timeout  time.Duration
	usageLog string
	env      []string
	slots    chan struct{}
	logMu    sync.Mutex
}

// Options は Client の設定。
type Options struct {
	// Command は claude コマンドの名前かパス。
	Command string
	// Timeout は1回の呼び出しを待つ時間の上限。順番待ちの時間は含めない。
	Timeout time.Duration
	// MaxParallel は同時に動かす数の上限。
	MaxParallel int
	// UsageLog は使用量を1行1件の JSON で追記するファイル。空なら記録しない。
	UsageLog string
}

// New は Client を返す。claude コマンドが見つからなければエラーにする。
func New(o Options) (*Client, error) {
	command, err := exec.LookPath(o.Command)
	if err != nil {
		return nil, fmt.Errorf("claude コマンドが見つかりません: %w", err)
	}
	// 利用者の自動メモリ(MEMORY.md)は引数では外せない。
	env := append(os.Environ(), "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	if bash := findGitBash(); bash != "" {
		env = append(env, gitBashEnv+"="+bash)
	}
	return &Client{command: command, timeout: o.Timeout, usageLog: o.UsageLog, env: env, slots: make(chan struct{}, max(o.MaxParallel, 1))}, nil
}

const gitBashEnv = "CLAUDE_CODE_GIT_BASH_PATH"

// findGitBash は Windows で、PATH にある git と一緒に入っている bash.exe のパスを返す。
// claude は既定の場所に無い Git Bash を見つけられず、Bash ツールを使えなくするため。
// 環境変数で指定済みか、見つからなければ空文字を返す。
func findGitBash() string {
	if runtime.GOOS != "windows" || os.Getenv(gitBashEnv) != "" {
		return ""
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	// git.exe は、入れたフォルダの cmd、bin、mingw64/bin のどれかにある。
	for dir := filepath.Dir(git); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		bash := filepath.Join(dir, "bin", "bash.exe")
		if _, err := os.Stat(bash); err == nil {
			return bash
		}
	}
	return ""
}

// response は --output-format json の出力のうち使う項目。
type response struct {
	IsError    bool            `json:"is_error"`
	Subtype    string          `json:"subtype"`
	Result     string          `json:"result"`
	Structured json.RawMessage `json:"structured_output"`
	SessionID  string          `json:"session_id"`
	CostUSD    float64         `json:"total_cost_usd"`
	Usage      Usage           `json:"usage"`
}

// Run は claude を1回起動し、答えの JSON を out に読み込む。同時に動いている数が上限なら空くまで待つ。
// ctx が終わったら claude を止め、ctx のエラーを包んで返す。時間切れは context.DeadlineExceeded を包んで返す。
// 失敗したときも、分かっている範囲の Result を返す。
func (c *Client) Run(ctx context.Context, req Request, out any) (Result, error) {
	if req.Model == "" || req.System == "" || req.Schema == "" {
		return Result{}, errors.New("claude: Model, System, Schema are required")
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return Result{}, fmt.Errorf("claude: %w", ctx.Err())
	}

	start := time.Now()
	resp, err := c.exec(ctx, req)
	if err == nil {
		if len(resp.Structured) == 0 || string(resp.Structured) == "null" {
			err = fmt.Errorf("claude: 決めた形の答えが返りませんでした: %s", clip(resp.Result))
		} else if e := json.Unmarshal(resp.Structured, out); e != nil {
			err = fmt.Errorf("claude: read answer: %w", e)
		}
	}
	res := Result{SessionID: resp.SessionID, Usage: resp.Usage, SessionCostUSD: resp.CostUSD, Duration: time.Since(start)}
	c.record(start, req, res, err)
	return res, err
}

func (c *Client) exec(ctx context.Context, req Request) (response, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.command, args(req)...)
	cmd.Dir = req.Dir
	cmd.Env = c.env
	hidden.Console(cmd)
	stopTree(cmd)
	// 依頼文は長くなりうるので、コマンドラインの長さの上限に触れないよう標準入力で渡す。
	cmd.Stdin = strings.NewReader(req.Prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	runErr := cmd.Run()
	if ctx.Err() != nil {
		if parent.Err() == nil {
			return response{}, timeoutError{c.timeout}
		}
		return response{}, fmt.Errorf("claude: %w", ctx.Err())
	}
	// API のエラーなどでは、終了コードが 0 以外でも理由の入った JSON が出る。
	var resp response
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		if runErr != nil {
			return response{}, fmt.Errorf("claude: %w: %s", runErr, clip(stderr.String()))
		}
		return response{}, fmt.Errorf("claude: read output: %w: %s", err, clip(stdout.String()))
	}
	if resp.IsError || runErr != nil {
		reason := resp.Result
		if reason == "" {
			reason = resp.Subtype + " " + stderr.String()
		}
		return resp, fmt.Errorf("claude: %s", clip(reason))
	}
	return resp, nil
}

// stopTree は、cmd の context が終わったら、claude が動かしているコマンドも一緒に止めるようにする。cmd を始める前に呼ぶ。
func stopTree(cmd *exec.Cmd) {
	if runtime.GOOS == "windows" {
		cmd.Cancel = func() error {
			kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
			hidden.Console(kill)
			return kill.Run()
		}
	}
	// 止めたあとに子プロセスが出力を開いたままでも、待ち続けない。
	cmd.WaitDelay = 5 * time.Second
}

// timeoutError は時間切れのエラー。画面にそのまま出せるよう、context のエラーの文は入れない。
type timeoutError struct{ limit time.Duration }

func (e timeoutError) Error() string {
	return fmt.Sprintf("claude: %v 待っても終わらなかったので止めました", e.limit)
}

func (timeoutError) Unwrap() error { return context.DeadlineExceeded }

// IsSessionNotFound は、Resume に指定した会話が見つからなかったときのエラーなら true を返す。
func IsSessionNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "No conversation found")
}

// args は claude に渡す引数を返す。
func args(req Request) []string {
	// 名前を付けるだけのような、ツールの要らない呼び出しには読ませない。
	sources := ""
	if len(req.Tools) > 0 {
		sources = "user,project,local"
	}
	a := []string{
		"-p", "--output-format", "json",
		"--model", req.Model,
		"--system-prompt", req.System,
		"--json-schema", req.Schema,
		"--tools", strings.Join(req.Tools, ","),
		"--setting-sources=" + sources,
		// 使わないものを読み込ませない。
		"--strict-mcp-config", "--disable-slash-commands",
		// 許可を尋ねる操作は、待たずに断る。
		"--permission-prompts", "none",
	}
	if req.Write {
		// --restricted は settings.json を無視させるので付けない。
		a = append(a, "--permission-mode", "auto", "--disallowedTools=Bash(git push *)")
	}
	for _, dir := range req.AddDirs {
		a = append(a, "--add-dir="+dir)
	}
	if req.Resume != "" {
		a = append(a, "--resume", req.Resume)
	}
	if !req.Keep && req.Resume == "" {
		a = append(a, "--no-session-persistence")
	}
	return a
}

// clip はエラーの文に入れる出力を、読める長さに切る。
func clip(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 500 {
		return string(r[:500]) + "…"
	}
	return string(r)
}

// record は使用量を記録する。記録に失敗しても呼び出しは失敗にせず、ログに残す。
func (c *Client) record(start time.Time, req Request, res Result, runErr error) {
	if c.usageLog == "" {
		return
	}
	entry := struct {
		Time    string `json:"time"`
		Label   string `json:"label"`
		Doc     string `json:"doc,omitempty"`
		Model   string `json:"model"`
		Session string `json:"session,omitempty"`
		Resumed bool   `json:"resumed,omitempty"`
		Usage
		SessionCostUSD float64 `json:"session_cost_usd"`
		DurationMS     int64   `json:"duration_ms"`
		Error          string  `json:"error,omitempty"`
	}{
		Time: start.Format(time.RFC3339), Label: req.Label, Doc: req.Doc, Model: req.Model, Session: res.SessionID, Resumed: req.Resume != "",
		Usage: res.Usage, SessionCostUSD: res.SessionCostUSD, DurationMS: res.Duration.Milliseconds(),
	}
	if runErr != nil {
		entry.Error = runErr.Error()
	}
	line, err := json.Marshal(entry)
	if err == nil {
		err = c.appendLog(append(line, '\n'))
	}
	if err != nil {
		log.Printf("claude: record usage: %v", err)
	}
}

func (c *Client) appendLog(line []byte) error {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(c.usageLog), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(c.usageLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
