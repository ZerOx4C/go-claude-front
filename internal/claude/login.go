package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sync"
	"time"

	"go-claude-front/internal/hidden"
)

// LoginState は Claude Code のログインの状態。画面はこの値で見分ける。
type LoginState string

const (
	// LoginOK は、ログイン済みか、ログインが要らないことを表す。
	LoginOK LoginState = "ok"
	// LoginRequired は、ログインが要ることを表す。
	LoginRequired LoginState = "required"
	// LoginWaiting は、ログインのコマンドを動かし、ブラウザでの認証を待っていることを表す。
	LoginWaiting LoginState = "waiting"
	// LoginFailed は、ログインが要り、直前のログインに失敗したことを表す。
	LoginFailed LoginState = "failed"
	// LoginUnknown は、確認そのものに失敗し、ログインが要るか分からないことを表す。
	LoginUnknown LoginState = "unknown"
)

const (
	loginCheckTimeout = 15 * time.Second
	// loginTimeout はブラウザでの認証を待つ時間の上限。
	loginTimeout = 10 * time.Minute
	// loginReuse の間は前の確認の結果を使い、画面をいくつ開いてもコマンドの起動を増やさない。
	loginReuse = 2 * time.Second
)

// Login は claude コマンドで、ログイン状態の確認とログインをする。複数の goroutine から使ってよい。
// コマンドの出力にはメールアドレスや認証の URL が入るので、ログにもエラーにも入れない。
type Login struct {
	client       *Client
	ctx          context.Context // Close で終わる
	close        context.CancelFunc
	checkTimeout time.Duration
	loginTimeout time.Duration
	reuse        time.Duration

	checkMu   sync.Mutex // 確認を1つずつにする。mu より先に取る
	checkedAt time.Time
	loggedIn  bool
	checkErr  error

	mu     sync.Mutex
	cancel context.CancelFunc // 動いているログインを止める。動いていなければ nil
	done   chan struct{}      // 動いているログインが終わると閉じる
	failed bool               // 直前のログインに失敗した
}

// NewLogin は client の claude コマンドを使う Login を返す。使い終わったら Close を呼ぶ。
func NewLogin(client *Client) *Login {
	ctx, cancel := context.WithCancel(context.Background())
	return &Login{client: client, ctx: ctx, close: cancel, checkTimeout: loginCheckTimeout, loginTimeout: loginTimeout, reuse: loginReuse}
}

// Status は今の状態を返す。ログインを待っているあいだは、コマンドで確認しない。
func (l *Login) Status() LoginState {
	if l.waiting() {
		return LoginWaiting
	}
	loggedIn, err := l.check(false)
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.cancel != nil:
		return LoginWaiting
	case err != nil:
		return LoginUnknown
	case loggedIn:
		l.failed = false
		return LoginOK
	case l.failed:
		return LoginFailed
	}
	return LoginRequired
}

// Start は、ログイン済みでなければブラウザでのログインを始め、終わりを待たずに状態を返す。すでに待っていれば何もしない。
func (l *Login) Start() LoginState {
	if s := l.Status(); s == LoginOK || s == LoginWaiting {
		return s
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancel != nil {
		return LoginWaiting
	}
	if l.ctx.Err() != nil {
		return LoginUnknown
	}
	ctx, cancel := context.WithTimeout(l.ctx, l.loginTimeout)
	cmd := l.command(ctx, "auth", "login")
	// 標準入力が閉じていると、認証コードの貼り付けをやめたとみなされかねないので、終わるまで開いておく。
	_, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		log.Printf("claude login: start: %v", err)
		l.failed = true
		return LoginFailed
	}
	l.cancel, l.done, l.failed = cancel, make(chan struct{}), false
	go l.wait(ctx, cmd)
	return LoginWaiting
}

// wait はログインのコマンドの終わりを待ち、ログインできたかを確かめる。
func (l *Login) wait(ctx context.Context, cmd *exec.Cmd) {
	runErr := cmd.Wait()
	canceled := errors.Is(ctx.Err(), context.Canceled)
	failed := false
	if !canceled {
		// 終了コードではなく、確認の結果を正とする。確認できなかったときだけ終了コードで決める。
		loggedIn, err := l.check(true)
		failed = !loggedIn && (err == nil || runErr != nil)
		if failed {
			log.Printf("claude login: not logged in after login (command: %v, timed out: %v)", runErr, ctx.Err() != nil)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cancel()
	l.cancel = nil
	l.failed = failed
	close(l.done)
}

// Cancel は、待っているログインをやめ、コマンドが終わるまで待つ。待っていなければ何もしない。
func (l *Login) Cancel() {
	l.mu.Lock()
	cancel, done := l.cancel, l.done
	l.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// Close は動いているコマンドを止め、これから先のログインを始められないようにする。
func (l *Login) Close() {
	l.close()
	l.Cancel()
}

func (l *Login) waiting() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cancel != nil
}

// check はログイン済みかを claude コマンドで確かめる。fresh が false なら、直前の結果があればそれを返す。
func (l *Login) check(fresh bool) (bool, error) {
	l.checkMu.Lock()
	defer l.checkMu.Unlock()
	if !fresh && !l.checkedAt.IsZero() && time.Since(l.checkedAt) < l.reuse {
		return l.loggedIn, l.checkErr
	}
	prev := l.checkErr
	l.loggedIn, l.checkErr = l.authStatus()
	l.checkedAt = time.Now()
	// 失敗が続くあいだ、同じログを繰り返さない。
	if l.checkErr != nil && l.ctx.Err() == nil && (prev == nil || prev.Error() != l.checkErr.Error()) {
		log.Printf("claude login: check: %v", l.checkErr)
	}
	return l.loggedIn, l.checkErr
}

// authStatus は claude auth status の答えを読む。未ログインなら、答えを出したうえで終了コードが 1 になる。
// アクセストークンの期限が切れただけならログイン済みになる。更新できないと分かると、Claude Code がログイン情報を消し、未ログインになる。
func (l *Login) authStatus() (bool, error) {
	ctx, cancel := context.WithTimeout(l.ctx, l.checkTimeout)
	defer cancel()
	out, runErr := l.command(ctx, "auth", "status", "--json").Output()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(out, &status) != nil || status.LoggedIn == nil {
		return false, fmt.Errorf("unexpected output (command: %v)", runErr)
	}
	return *status.LoggedIn, nil
}

func (l *Login) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, l.client.command, args...)
	cmd.Dir = os.TempDir() // リポジトリごとの設定に左右されないようにする
	cmd.Env = l.client.env
	hidden.Console(cmd)
	stopTree(cmd)
	return cmd
}
