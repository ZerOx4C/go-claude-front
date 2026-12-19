// Package config はアプリの設定を config.yaml と環境変数から読む。
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"go-claude-front/internal/claude"
)

// DefaultPath は設定ファイルの既定の場所(作業フォルダから数える)。
const DefaultPath = "config.yaml"

// Config はアプリ全体の設定。
type Config struct {
	// Addr は待ち受けアドレス(環境変数 CLAUDE_FRONT_ADDR)。指定が無ければ空で、既定は動かし方によって main が決める。
	Addr string
	// DevMode が true のとき、画面ファイルを embed ではなくディスクから配信する(DEV_MODE=1)。
	DevMode bool
	Data    Data
	// WorkspaceDir は対象リポジトリを並べて置いているフォルダ(config.yaml の workspace_dir、既定 "..")。
	WorkspaceDir string
	Claude       Claude
}

// Data はアプリが作るファイルの置き場所。どれもデータフォルダ(config.yaml の data_dir、既定 "data")の中にある。
type Data struct {
	// Requests と Tasks は要望とタスクの文書を置くフォルダ。
	Requests, Tasks string
	// Attachments は要望の添付ファイルを、要望の ID のフォルダに分けて置くフォルダ。
	Attachments string
	// Worktrees はタスクごとの作業フォルダ(git worktree)を置くフォルダ。
	Worktrees string
	// Screenshots は検証で撮った画面の画像を、検証が終わるまで置くフォルダ。
	Screenshots string
	// WebView は WebView2 のキャッシュなどを置くフォルダ。
	WebView string
	// Log はウィンドウで動かすときのログ。
	Log string
	// Lock は、同じデータフォルダを2つのプロセスが使わないようにロックするファイル。
	Lock string
	// UsageLog は Claude の使用量を追記するファイル。
	UsageLog string
	// UIState は画面の表示モードと絞り込みを、次に起動したときへ引き継ぐファイル。
	UIState string
}

// dataIn は、データフォルダを dir にしたときの置き場所を返す。
func dataIn(dir string) Data {
	return Data{
		Requests:    filepath.Join(dir, "requests"),
		Tasks:       filepath.Join(dir, "tasks"),
		Attachments: filepath.Join(dir, "attachments"),
		Worktrees:   filepath.Join(dir, "worktrees"),
		Screenshots: filepath.Join(dir, "screenshots"),
		WebView:     filepath.Join(dir, "webview"),
		Log:         filepath.Join(dir, "go-claude-front.log"),
		Lock:        filepath.Join(dir, "go-claude-front.lock"),
		UsageLog:    filepath.Join(dir, "claude-usage.jsonl"),
		UIState:     filepath.Join(dir, "ui-state.json"),
	}
}

// Claude は claude コマンドの呼び出しの設定(config.yaml の claude)。
type Claude struct {
	// Enabled が false なら、Claude を呼ばずに仮の実装で動かす。
	Enabled bool
	// Command は claude コマンドの名前かパス。
	Command string
	// Timeout は1回の呼び出しを待つ時間の上限。
	Timeout time.Duration
	// MaxParallel は同時に動かす数の上限。
	MaxParallel int
	// WorkTimeout と WorkMaxParallel は、タスクの実装と検証の呼び出しでの Timeout と MaxParallel。
	// 作業は長くかかるので、命名やタスク化を待たせないよう別に数える。
	WorkTimeout     time.Duration
	WorkMaxParallel int
	Models          Models
}

// Models は処理ごとに使うモデル。
type Models struct {
	// Naming は要望の名前と slug を作るモデル。
	Naming string `yaml:"naming"`
	// Tasking は要望をタスクに分け、修正指示に沿って直すモデル。
	Tasking string `yaml:"tasking"`
	// Working と WorkingHard は、難度が標準のタスクと難しいタスクを実装するモデル。
	Working     string `yaml:"working"`
	WorkingHard string `yaml:"working_hard"`
	// Verifying と VerifyingHard は、難度が標準のタスクと難しいタスクを検証するモデル。
	Verifying     string `yaml:"verifying"`
	VerifyingHard string `yaml:"verifying_hard"`
}

// ClaudeOptions は claude.New に渡す設定を返す。
func (c Config) ClaudeOptions() claude.Options {
	return claude.Options{Command: c.Claude.Command, Timeout: c.Claude.Timeout, MaxParallel: c.Claude.MaxParallel, UsageLog: c.Data.UsageLog}
}

// WorkOptions はタスクの実装と検証に使う Client の設定を返す。
func (c Config) WorkOptions() claude.Options {
	return claude.Options{Command: c.Claude.Command, Timeout: c.Claude.WorkTimeout, MaxParallel: c.Claude.WorkMaxParallel, UsageLog: c.Data.UsageLog}
}

// file は config.yaml の中身。書かれていない項目は既定値を使う。
type file struct {
	// 相対パスは config.yaml のあるフォルダから数える。
	DataDir      string `yaml:"data_dir"`
	WorkspaceDir string `yaml:"workspace_dir"`
	Claude       struct {
		Enabled         bool   `yaml:"enabled"`
		Command         string `yaml:"command"`
		Timeout         string `yaml:"timeout"`
		MaxParallel     int    `yaml:"max_parallel"`
		WorkTimeout     string `yaml:"work_timeout"`
		WorkMaxParallel int    `yaml:"work_max_parallel"`
		Models          Models `yaml:"models"`
	} `yaml:"claude"`
}

// Load は path の設定ファイルと環境変数から設定を読む。設定ファイルが無ければすべて既定値にする。
func Load(path string) (Config, error) {
	cfg := Config{
		Addr:         os.Getenv("CLAUDE_FRONT_ADDR"),
		DevMode:      os.Getenv("DEV_MODE") == "1",
		Data:         dataIn("data"),
		WorkspaceDir: "..",
		Claude: Claude{
			Command:         "claude",
			Timeout:         10 * time.Minute,
			MaxParallel:     2,
			WorkTimeout:     time.Hour,
			WorkMaxParallel: 2,
			Models:          Models{Naming: "haiku", Tasking: "opus", Working: "sonnet", WorkingHard: "opus", Verifying: "sonnet", VerifyingHard: "opus"},
		},
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return Config{}, err
	}
	var f file
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if f.DataDir != "" {
		cfg.Data = dataIn(resolve(filepath.Dir(path), f.DataDir))
	}
	if f.WorkspaceDir != "" {
		cfg.WorkspaceDir = resolve(filepath.Dir(path), f.WorkspaceDir)
	}
	cfg.Claude.Enabled = f.Claude.Enabled
	if f.Claude.Command != "" {
		cfg.Claude.Command = f.Claude.Command
	}
	for _, t := range []struct {
		name, value string
		to          *time.Duration
	}{{"timeout", f.Claude.Timeout, &cfg.Claude.Timeout}, {"work_timeout", f.Claude.WorkTimeout, &cfg.Claude.WorkTimeout}} {
		if t.value == "" {
			continue
		}
		d, err := time.ParseDuration(t.value)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("%s: claude.%s %q は 10m や 90s のように書いてください", path, t.name, t.value)
		}
		*t.to = d
	}
	for _, n := range []struct {
		name  string
		value int
		to    *int
	}{{"max_parallel", f.Claude.MaxParallel, &cfg.Claude.MaxParallel}, {"work_max_parallel", f.Claude.WorkMaxParallel, &cfg.Claude.WorkMaxParallel}} {
		if n.value < 0 {
			return Config{}, fmt.Errorf("%s: claude.%s は1以上にしてください", path, n.name)
		}
		if n.value > 0 {
			*n.to = n.value
		}
	}
	m, models := f.Claude.Models, &cfg.Claude.Models
	for _, v := range []struct {
		value string
		to    *string
	}{{m.Naming, &models.Naming}, {m.Tasking, &models.Tasking}, {m.Working, &models.Working}, {m.WorkingHard, &models.WorkingHard}, {m.Verifying, &models.Verifying}, {m.VerifyingHard, &models.VerifyingHard}} {
		if v.value != "" {
			*v.to = v.value
		}
	}
	return cfg, nil
}

// resolve は base から数えた p のパスを返す。p が絶対パスならそのまま返す。
func resolve(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}
