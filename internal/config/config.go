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
	// Addr は待ち受けアドレス(環境変数 CLAUDE_FRONT_ADDR、既定 ":8080")。
	Addr string
	// DevMode が true のとき、画面ファイルを embed ではなくディスクから配信する(DEV_MODE=1)。
	DevMode bool
	// RequestsDir は要望の文書を置くフォルダ(config.yaml の requests_dir、既定 "data/requests")。
	RequestsDir string
	// TasksDir はタスクの文書を置くフォルダ(config.yaml の tasks_dir、既定 "data/tasks")。
	TasksDir string
	// WorkspaceDir は対象リポジトリを並べて置いているフォルダ(config.yaml の workspace_dir、既定 "..")。
	WorkspaceDir string
	Claude       Claude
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
	// UsageLog は使用量を追記するファイル。
	UsageLog string
	Models   Models
}

// Models は処理ごとに使うモデル。
type Models struct {
	// Naming は要望の名前と slug を作るモデル。
	Naming string `yaml:"naming"`
	// Tasking は要望をタスクに分け、修正指示に沿って直すモデル。
	Tasking string `yaml:"tasking"`
}

// Options は claude.New に渡す設定を返す。
func (c Claude) Options() claude.Options {
	return claude.Options{Command: c.Command, Timeout: c.Timeout, MaxParallel: c.MaxParallel, UsageLog: c.UsageLog}
}

// file は config.yaml の中身。書かれていない項目は既定値を使う。
type file struct {
	// 相対パスは config.yaml のあるフォルダから数える。
	RequestsDir  string `yaml:"requests_dir"`
	TasksDir     string `yaml:"tasks_dir"`
	WorkspaceDir string `yaml:"workspace_dir"`
	Claude       struct {
		Enabled     bool   `yaml:"enabled"`
		Command     string `yaml:"command"`
		Timeout     string `yaml:"timeout"`
		MaxParallel int    `yaml:"max_parallel"`
		UsageLog    string `yaml:"usage_log"`
		Models      Models `yaml:"models"`
	} `yaml:"claude"`
}

// Load は path の設定ファイルと環境変数から設定を読む。設定ファイルが無ければすべて既定値にする。
func Load(path string) (Config, error) {
	cfg := Config{
		Addr:         getEnv("CLAUDE_FRONT_ADDR", ":8080"),
		DevMode:      os.Getenv("DEV_MODE") == "1",
		RequestsDir:  filepath.Join("data", "requests"),
		TasksDir:     filepath.Join("data", "tasks"),
		WorkspaceDir: "..",
		Claude: Claude{
			Command:     "claude",
			Timeout:     10 * time.Minute,
			MaxParallel: 2,
			UsageLog:    filepath.Join("data", "claude-usage.jsonl"),
			Models:      Models{Naming: "haiku", Tasking: "opus"},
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
	if f.RequestsDir != "" {
		cfg.RequestsDir = resolve(filepath.Dir(path), f.RequestsDir)
	}
	if f.TasksDir != "" {
		cfg.TasksDir = resolve(filepath.Dir(path), f.TasksDir)
	}
	if f.WorkspaceDir != "" {
		cfg.WorkspaceDir = resolve(filepath.Dir(path), f.WorkspaceDir)
	}
	cfg.Claude.Enabled = f.Claude.Enabled
	if f.Claude.Command != "" {
		cfg.Claude.Command = f.Claude.Command
	}
	if f.Claude.Timeout != "" {
		d, err := time.ParseDuration(f.Claude.Timeout)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("%s: claude.timeout %q は 10m や 90s のように書いてください", path, f.Claude.Timeout)
		}
		cfg.Claude.Timeout = d
	}
	if f.Claude.MaxParallel < 0 {
		return Config{}, fmt.Errorf("%s: claude.max_parallel は1以上にしてください", path)
	}
	if f.Claude.MaxParallel > 0 {
		cfg.Claude.MaxParallel = f.Claude.MaxParallel
	}
	if f.Claude.UsageLog != "" {
		cfg.Claude.UsageLog = resolve(filepath.Dir(path), f.Claude.UsageLog)
	}
	if f.Claude.Models.Naming != "" {
		cfg.Claude.Models.Naming = f.Claude.Models.Naming
	}
	if f.Claude.Models.Tasking != "" {
		cfg.Claude.Models.Tasking = f.Claude.Models.Tasking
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

// getEnv は環境変数の値を返す。未設定または空文字のときは fallback を返す。
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
