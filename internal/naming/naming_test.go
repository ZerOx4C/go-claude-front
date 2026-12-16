package naming

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"go-claude-front/internal/claude"
)

func TestFirstLine(t *testing.T) {
	tests := []struct{ body, want string }{
		{"一行目\n二行目", "一行目"},
		{"\n  \r\n  前に空行  \n次", "前に空行"},
		{"## 見出し\n本文", "見出し"},
	}
	for _, tt := range tests {
		got, err := FirstLine{}.Name(context.Background(), tt.body)
		if err != nil || got != (Name{tt.want, "request"}) {
			t.Errorf("Name(%q) = %+v, %v; want %q", tt.body, got, err, tt.want)
		}
	}
	for _, body := range []string{"", " \n\t\n", "#\n"} {
		if _, err := (FirstLine{}).Name(context.Background(), body); !errors.Is(err, ErrEmpty) {
			t.Errorf("Name(%q) err = %v; want ErrEmpty", body, err)
		}
	}
	got, _ := FirstLine{}.Name(context.Background(), strings.Repeat("あ", maxTitleRunes+5))
	if utf8.RuneCountInString(got.Title) != maxTitleRunes || !strings.HasSuffix(got.Title, "…") {
		t.Errorf("long line = %q", got.Title)
	}
}

// fakeRunner は決まった JSON かエラーを返し、受け取った依頼を覚える。
type fakeRunner struct {
	answer string
	err    error
	calls  int
	req    claude.Request
}

func (f *fakeRunner) Run(_ context.Context, req claude.Request, out any) (claude.Result, error) {
	f.calls++
	f.req = req
	if f.err != nil {
		return claude.Result{}, f.err
	}
	return claude.Result{}, json.Unmarshal([]byte(f.answer), out)
}

func TestClaude(t *testing.T) {
	long := strings.Repeat("abcdefghi-", 10)
	tests := []struct {
		name, answer string
		err          error
		want         Name
	}{
		{"答えを使う", `{"title":"ログイン回数を制限","slug":"limit-login"}`, nil, Name{"ログイン回数を制限", "limit-login"}},
		{"形をそろえる", `{"title":" 二行の\n名前 ","slug":"Limit Login_Rate"}`, nil, Name{"二行の 名前", "limit-login-rate"}},
		{"長い slug は単語で切る", `{"title":"名前","slug":"` + long + `"}`, nil, Name{"名前", strings.TrimSuffix(long[:60], "-")}},
		{"呼び出しの失敗", "", errors.New("limit reached"), Name{"一行目", "request"}},
		{"空の名前", `{"title":" ","slug":"a"}`, nil, Name{"一行目", "request"}},
		{"使えない slug", `{"title":"名前","slug":"日本語"}`, nil, Name{"一行目", "request"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeRunner{answer: tt.answer, err: tt.err}
			got, err := Claude{Runner: f, Model: "haiku"}.Name(context.Background(), "一行目\n二行目")
			if err != nil || got != tt.want {
				t.Fatalf("Name = %+v, %v; want %+v", got, err, tt.want)
			}
			if f.calls != 1 || f.req.Model != "haiku" || !strings.Contains(f.req.Prompt, "一行目\n二行目") {
				t.Fatalf("calls = %d, req = %+v", f.calls, f.req)
			}
		})
	}
}

func TestClaudeInput(t *testing.T) {
	f := &fakeRunner{answer: `{"title":"名前","slug":"a"}`}
	c := Claude{Runner: f}
	// 本文が空なら呼ばない。
	if _, err := c.Name(context.Background(), " \n"); !errors.Is(err, ErrEmpty) || f.calls != 0 {
		t.Fatalf("err = %v, calls = %d", err, f.calls)
	}
	// 長い本文は冒頭だけを渡す。
	if _, err := c.Name(context.Background(), strings.Repeat("あ", maxBodyRunes*2)); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(f.req.Prompt, "あ"); n != maxBodyRunes {
		t.Fatalf("prompt has %d runes", n)
	}
}
