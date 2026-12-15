// Package config はアプリの設定を config.yaml と環境変数から読む。
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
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
}

// file は config.yaml の中身。書かれていない項目は既定値を使う。
type file struct {
	// 相対パスは config.yaml のあるフォルダから数える。
	RequestsDir string `yaml:"requests_dir"`
	TasksDir    string `yaml:"tasks_dir"`
}

// Load は path の設定ファイルと環境変数から設定を読む。設定ファイルが無ければすべて既定値にする。
func Load(path string) (Config, error) {
	cfg := Config{
		Addr:        getEnv("CLAUDE_FRONT_ADDR", ":8080"),
		DevMode:     os.Getenv("DEV_MODE") == "1",
		RequestsDir: filepath.Join("data", "requests"),
		TasksDir:    filepath.Join("data", "tasks"),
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
