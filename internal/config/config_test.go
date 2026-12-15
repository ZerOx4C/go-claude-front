package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadWithoutFile(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RequestsDir != filepath.Join("data", "requests") || cfg.TasksDir != filepath.Join("data", "tasks") {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestLoadRequestsDir(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "abs")
	cases := []struct{ yaml, want string }{
		{"requests_dir: ../.flow/requests\n", filepath.Join(filepath.Dir(dir), ".flow", "requests")},
		{"requests_dir: " + filepath.ToSlash(abs) + "\n", abs},
		{"# 空\n", filepath.Join("data", "requests")},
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
		if cfg.RequestsDir != c.want {
			t.Errorf("%q: RequestsDir = %q, want %q", c.yaml, cfg.RequestsDir, c.want)
		}
	}
}

func TestLoadInvalidYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("requests_dir: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadTasksDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("tasks_dir: ../.flow/tasks\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(dir), ".flow", "tasks"); cfg.TasksDir != want {
		t.Fatalf("TasksDir = %q, want %q", cfg.TasksDir, want)
	}
}
