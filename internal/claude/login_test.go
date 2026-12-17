package claude

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAuth は claude auth status と claude auth login の偽物。dir のファイルで動きを決める。
// status はファイル status の名前の動きをし、login は起動を記録して、ファイル finish ができるまで待つ。
func fakeAuth(dir string) {
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(dir, name))
		return string(data)
	}
	switch strings.Join(os.Args[1:], " ") {
	case "auth status --json":
		switch read("status") {
		case "in":
			fmt.Print(`{"loggedIn":true,"email":"secret@example.com"}`)
		case "out":
			fmt.Print(`{"loggedIn":false,"email":"secret@example.com"}`)
			os.Exit(1)
		case "slow":
			time.Sleep(30 * time.Second)
		default:
			fmt.Print("secret@example.com")
			fmt.Fprint(os.Stderr, "secret@example.com")
			os.Exit(1)
		}
	case "auth login":
		f, _ := os.OpenFile(filepath.Join(dir, "logins"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintln(f, os.Getpid())
		f.Close()
		fmt.Println("https://example.com/secret")
		for range 3000 {
			// 止められたあとも動いていれば、このファイルが更新され続ける。
			os.WriteFile(filepath.Join(dir, "alive"), []byte(fmt.Sprint(time.Now().UnixNano())), 0o644)
			switch read("finish") {
			case "ok":
				os.WriteFile(filepath.Join(dir, "status"), []byte("in"), 0o644)
				os.Exit(0)
			case "fail":
				os.Exit(1)
			}
			time.Sleep(10 * time.Millisecond)
		}
	default:
		os.Exit(2)
	}
}

type authFixture struct {
	*Login
	t   *testing.T
	dir string
	log *bytes.Buffer
}

func newAuth(t *testing.T, status string) authFixture {
	t.Helper()
	f := authFixture{t: t, dir: t.TempDir(), log: &bytes.Buffer{}}
	t.Setenv("FAKE_DIR", f.dir)
	f.Login = NewLogin(newFake(t, "auth", Options{}))
	f.reuse = 0
	log.SetOutput(f.log)
	t.Cleanup(func() {
		f.Close()
		log.SetOutput(os.Stderr)
		if strings.Contains(f.log.String(), "secret") {
			t.Errorf("log has the output of the command: %s", f.log)
		}
	})
	f.set("status", status)
	return f
}

func (f authFixture) set(name, value string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(value), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f authFixture) want(want LoginState) {
	f.t.Helper()
	if got := f.Status(); got != want {
		f.t.Fatalf("status = %s, want %s (log: %s)", got, want, f.log)
	}
}

// launched は、ログインのコマンドが n 回起動するまで待つ。
func (f authFixture) launched(n int) {
	f.t.Helper()
	f.eventually(func() bool {
		data, _ := os.ReadFile(filepath.Join(f.dir, "logins"))
		return strings.Count(string(data), "\n") == n
	})
}

func (f authFixture) eventually(ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatal("timed out")
		}
	}
}

// stopped は、ログインのコマンドが残っていないことを確かめる。
func (f authFixture) stopped() {
	f.t.Helper()
	read := func() string {
		data, _ := os.ReadFile(filepath.Join(f.dir, "alive"))
		return string(data)
	}
	before := read()
	time.Sleep(200 * time.Millisecond)
	if read() != before {
		f.t.Fatal("login command is still running")
	}
}

func TestLoginStatus(t *testing.T) {
	for status, want := range map[string]LoginState{"in": LoginOK, "out": LoginRequired, "broken": LoginUnknown, "slow": LoginUnknown} {
		f := newAuth(t, status)
		if status == "slow" {
			f.checkTimeout = 200 * time.Millisecond
		}
		f.want(want)
	}
}

func TestLoginStatusIsReused(t *testing.T) {
	f := newAuth(t, "in")
	f.reuse = time.Hour
	f.want(LoginOK)
	f.set("status", "out")
	f.want(LoginOK)
}

func TestLoginSucceeds(t *testing.T) {
	f := newAuth(t, "out")
	// 同時に何度始めても、起動するのは1つだけ。
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if s := f.Start(); s != LoginWaiting {
				t.Errorf("start = %s", s)
			}
		})
	}
	wg.Wait()
	f.launched(1)
	f.want(LoginWaiting)
	f.set("finish", "ok")
	f.eventually(func() bool { return f.Status() == LoginOK })
	if s := f.Start(); s != LoginOK {
		t.Errorf("start after login = %s", s)
	}
	f.launched(1)
}

func TestLoginRetry(t *testing.T) {
	f := newAuth(t, "out")
	f.set("finish", "fail")
	f.Start()
	f.eventually(func() bool { return f.Status() == LoginFailed })

	// 失敗しても、やめても、やり直せる。やめたときは失敗にしない。
	f.set("finish", "")
	if s := f.Start(); s != LoginWaiting {
		t.Fatalf("restart = %s", s)
	}
	f.launched(2)
	f.Cancel()
	f.stopped()
	f.want(LoginRequired)

	// 時間切れは失敗にする。
	f.loginTimeout = 500 * time.Millisecond
	f.Start()
	f.eventually(func() bool { return f.Status() == LoginFailed })
	f.stopped()

	// ほかの方法でログインしても、ログイン済みになる。
	f.set("status", "in")
	f.want(LoginOK)
}

func TestLoginClose(t *testing.T) {
	f := newAuth(t, "out")
	f.Start()
	f.launched(1)
	f.Close()
	f.stopped()
	if s := f.Start(); s == LoginWaiting {
		t.Error("login should not start after Close")
	}
}
