package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go-claude-front/internal/docs"
)

// 詳細には、その文書のための呼び出しで使ったトークンと費用だけが、処理ごとに入る。
func TestDetailUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claude-usage.jsonl")
	log := `{"label":"tasking","doc":"r1","input_tokens":100,"output_tokens":20,"session_cost_usd":0.5}
{"label":"implement","doc":"t1","input_tokens":1000,"cache_read_input_tokens":200,"session_cost_usd":0.25}
{"label":"verify","doc":"t1","output_tokens":30,"session_cost_usd":1}
`
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	reqs := docs.NewStore(filepath.Join(t.TempDir(), "requests"))
	for v, want := range map[string]struct {
		view view
		id   string
		json string
	}{
		"request": {requestView(path), "r1", `"usage":[{"label":"tasking","tokens":120,"cost":0.5}]`},
		"task":    {taskView(reqs, path), "t1", `"usage":[{"label":"implement","tokens":1200,"cost":0.25},{"label":"verify","tokens":30,"cost":1}]`},
	} {
		b, err := json.Marshal(want.view(docs.Detail{Item: docs.Item{ID: want.id}}))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want.json) {
			t.Errorf("%s: %s", v, b)
		}
		b, _ = json.Marshal(want.view(docs.Detail{Item: docs.Item{ID: "none"}}))
		if strings.Contains(string(b), `"usage"`) {
			t.Errorf("%s without usage: %s", v, b)
		}
	}
}
