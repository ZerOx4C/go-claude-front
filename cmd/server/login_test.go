package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go-claude-front/internal/claude"
)

func TestLoginHandler(t *testing.T) {
	for state, want := range map[claude.LoginState]string{
		noLogin{}.Status():   `{"state":"ok"}`, // 仮の実装ではログインが要らない
		claude.LoginRequired: `{"state":"required"}`,
		claude.LoginUnknown:  `{"state":"unknown"}`,
	} {
		w := httptest.NewRecorder()
		loginHandler(func() claude.LoginState { return state })(w, httptest.NewRequest(http.MethodGet, "/api/login", nil))
		if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || got != want {
			t.Errorf("%s: status %d, body %s", state, w.Code, got)
		}
	}
}
