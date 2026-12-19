package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadWithoutFile(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Data != dataIn("data") {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestLoadDataDir(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "abs")
	cases := []struct{ yaml, want string }{
		{"data_dir: ../.flow/data\n", filepath.Join(filepath.Dir(dir), ".flow", "data")},
		{"data_dir: " + filepath.ToSlash(abs) + "\n", abs},
		{"# 空\n", "data"},
	}
	for _, c := range cases {
		path := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(path, []byte(c.yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := dataIn(c.want); cfg.Data != want {
			t.Errorf("%q: Data = %+v, want %+v", c.yaml, cfg.Data, want)
		}
	}
}

func TestLoadInvalidYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("data_dir: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadClaude(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	load := func(yaml string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}

	// 書かなければ既定値で、Claude は呼ばない。
	cfg, err := load("# 空\n")
	if err != nil {
		t.Fatal(err)
	}
	want := Claude{Command: "claude", Timeout: 10 * time.Minute, MaxParallel: 2, WorkTimeout: time.Hour, WorkMaxParallel: 2,
		Models: Models{Naming: "haiku", Tasking: "opus", Working: "sonnet", WorkingHard: "opus", Verifying: "sonnet", VerifyingHard: "opus"}}
	if cfg.Claude != want || cfg.WorkspaceDir != ".." {
		t.Fatalf("default = %+v", cfg)
	}

	cfg, err = load("workspace_dir: ws\nclaude:\n  enabled: true\n  command: my-claude\n  timeout: 90s\n  max_parallel: 3\n  work_timeout: 2h\n  work_max_parallel: 4\n  models:\n    naming: sonnet\n    tasking: fable\n    working: m1\n    working_hard: m2\n    verifying: m3\n    verifying_hard: m4\n")
	if err != nil {
		t.Fatal(err)
	}
	want = Claude{Enabled: true, Command: "my-claude", Timeout: 90 * time.Second, MaxParallel: 3, WorkTimeout: 2 * time.Hour, WorkMaxParallel: 4,
		Models: Models{Naming: "sonnet", Tasking: "fable", Working: "m1", WorkingHard: "m2", Verifying: "m3", VerifyingHard: "m4"}}
	if cfg.Claude != want || cfg.WorkspaceDir != filepath.Join(dir, "ws") {
		t.Fatalf("cfg = %+v", cfg)
	}

	for _, bad := range []string{"timeout: 10", "timeout: -1s", "max_parallel: -1"} {
		if _, err := load("claude:\n  " + bad + "\n"); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}
