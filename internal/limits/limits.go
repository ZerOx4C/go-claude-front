// Package limits は Claude の使用量の上限(5時間と週次)の使用割合を、Anthropic の使用量 API から定期的に取って保持する。
// 呼び出しごとのトークン数(claude.Usage)とは別のもの。
//
// 使用量 API は公開されていないので、取れないことがあっても理由を返すだけで、ほかの機能には影響させない。
package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// DefaultURL は使用量 API の URL。
	DefaultURL = "https://api.anthropic.com/api/oauth/usage"
	// DefaultInterval は使用量 API に問い合わせる間隔。
	DefaultInterval = 5 * time.Minute

	timeout     = 15 * time.Second
	maxResponse = 1 << 20
)

// Reason は使用割合が無い理由。画面はこの値で見分ける。
type Reason string

const (
	// Pending は、起動してから最初の結果をまだ受け取っていないことを表す。
	Pending Reason = "pending"
	// NoCredentials は、ログイン情報が無いか、読めないことを表す。
	NoCredentials Reason = "no_credentials"
	// Expired は、トークンの期限が切れているか、受け付けられなかったことを表す。
	Expired Reason = "expired"
	// Failed は、通信に失敗したか、使用量 API がエラーを返したことを表す。
	Failed Reason = "failed"
	// Unexpected は、応答の形が想定と違い、読み取れなかったことを表す。
	Unexpected Reason = "unexpected_response"
)

// Limit は上限1つの状態。取得できなかったときは Error に理由が入り、ほかは nil になる。
type Limit struct {
	// UsedPercent は使用割合(%)。
	UsedPercent *float64 `json:"usedPercent"`
	// ResetsAt はリセットされる日時。使用割合があっても、使用量 API が日時を決めていなければ nil になる。
	ResetsAt *time.Time `json:"resetsAt"`
	Error    Reason     `json:"error,omitempty"`
}

// Status は最後の問い合わせの結果。
type Status struct {
	// CheckedAt は最後に取得を試みた日時。まだなら nil。
	CheckedAt *time.Time `json:"checkedAt"`
	FiveHour  Limit      `json:"fiveHour"`
	// SevenDay は週次(全モデル)の上限。
	SevenDay Limit `json:"sevenDay"`
}

// Monitor は使用量 API に定期的に問い合わせ、最後の結果を保持する。
type Monitor struct {
	credentials, url string
	interval         time.Duration
	client           *http.Client

	mu     sync.Mutex
	status Status
}

// New は、credentials のログイン情報を使って interval ごとに url に問い合わせる Monitor を返す。問い合わせは Run で始まる。
func New(credentials, url string, interval time.Duration) *Monitor {
	return &Monitor{
		credentials: credentials,
		url:         url,
		interval:    interval,
		client: &http.Client{
			Timeout: timeout,
			// トークンを別の宛先に送らないよう、転送には従わない。
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		status: Status{FiveHour: Limit{Error: Pending}, SevenDay: Limit{Error: Pending}},
	}
}

// DefaultCredentials は Claude Code のログイン情報のファイルのパスを返す。ホームが分からなければ空文字を返す。
func DefaultCredentials() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", ".credentials.json")
}

// Status は保持している結果を返す。使用量 API には問い合わせない。
func (m *Monitor) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Run は ctx が終わるまで、始めた直後と interval ごとに使用量 API に問い合わせる。
func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(m.interval)
	defer t.Stop()
	for {
		m.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refresh は1回問い合わせて結果を保持する。失敗が続く間に同じログを繰り返さないよう、理由が変わったときだけログに残す。
func (m *Monitor) refresh(ctx context.Context) {
	five, seven, err := m.fetch(ctx)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	next := Status{CheckedAt: &now, FiveHour: five, SevenDay: seven}

	m.mu.Lock()
	prev := m.status
	m.status = next
	m.mu.Unlock()

	if err != nil && (prev.FiveHour.Error != five.Error || prev.SevenDay.Error != seven.Error) {
		log.Printf("usage limits: %v", err)
	}
}

// fetch は上限を取得する。err はログのためのもので、トークン、ログイン情報や応答の中身を含めない。
func (m *Monitor) fetch(ctx context.Context) (five, seven Limit, err error) {
	fail := func(r Reason, err error) (Limit, Limit, error) {
		return Limit{Error: r}, Limit{Error: r}, err
	}
	// Claude Code がトークンを更新したら使えるよう、毎回読み直す。
	token, expired, err := readToken(m.credentials)
	if err != nil {
		return fail(NoCredentials, err)
	}
	if expired {
		return fail(Expired, errors.New("token is expired"))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.url, nil)
	if err != nil {
		return fail(Failed, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	res, err := m.client.Do(req)
	if err != nil {
		return fail(Failed, err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return fail(Expired, errors.New("token is not accepted"))
	}
	if res.StatusCode != http.StatusOK {
		return fail(Failed, fmt.Errorf("status %d", res.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return fail(Failed, err)
	}

	var out struct {
		FiveHour json.RawMessage `json:"five_hour"`
		SevenDay json.RawMessage `json:"seven_day"`
	}
	if json.Unmarshal(body, &out) != nil {
		return fail(Unexpected, errors.New("response is not the expected json"))
	}
	five, seven = parseLimit(out.FiveHour), parseLimit(out.SevenDay)
	if five.Error != "" || seven.Error != "" {
		err = fmt.Errorf("unexpected response (five_hour ok: %v, seven_day ok: %v)", five.Error == "", seven.Error == "")
	}
	return five, seven, err
}

// parseLimit は応答の上限1つを読む。片方だけ形が変わっても、もう片方は使えるようにする。
func parseLimit(data json.RawMessage) Limit {
	var in struct {
		Utilization *float64        `json:"utilization"`
		ResetsAt    json.RawMessage `json:"resets_at"` // null と、項目が無いことを見分ける
	}
	if json.Unmarshal(data, &in) != nil || in.Utilization == nil || in.ResetsAt == nil {
		return Limit{Error: Unexpected}
	}
	var resetsAt *time.Time
	if json.Unmarshal(in.ResetsAt, &resetsAt) != nil {
		return Limit{Error: Unexpected}
	}
	return Limit{UsedPercent: in.Utilization, ResetsAt: resetsAt}
}

// readToken は Claude Code のログイン情報からトークンを読み、期限が切れているかも返す。ファイルは書き換えない。
func readToken(path string) (token string, expired bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	var in struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"` // ミリ秒。無ければ、期限は使用量 API の応答で判断する
		} `json:"claudeAiOauth"`
	}
	// JSON のエラーは中身の一部を含むことがあるので、そのまま返さない。
	if json.Unmarshal(data, &in) != nil || in.OAuth.AccessToken == "" {
		return "", false, errors.New("no access token in credentials file")
	}
	at := in.OAuth.ExpiresAt
	return in.OAuth.AccessToken, at > 0 && !time.Now().Before(time.UnixMilli(at)), nil
}
