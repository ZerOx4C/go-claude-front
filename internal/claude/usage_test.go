package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestUsageByLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	log := `{"label":"verify","doc":"a","input_tokens":1,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":4,"session_cost_usd":0.5}
{"label":"implement","doc":"a","input_tokens":10,"output_tokens":5,"session_cost_usd":0.25}
{"label":"verify","doc":"a","input_tokens":100,"session_cost_usd":1}
{"label":"zz","doc":"a","output_tokens":7}
{"label":"tasking","doc":"b","input_tokens":1000,"session_cost_usd":8}
{"label":"implement","input_tokens":5000,"session_cost_usd":8}
{"label":"verify","doc":"a","error":"failed"}
壊れた行
`
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := UsageByLabel(path, "a")
	if err != nil {
		t.Fatal(err)
	}
	want := []LabelUsage{{"implement", 15, 0.25}, {"verify", 110, 1.5}, {"zz", 7, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got, err := UsageByLabel(filepath.Join(t.TempDir(), "none.jsonl"), "a"); err != nil || len(got) != 0 {
		t.Errorf("missing log: %+v, %v", got, err)
	}
}

// 会話を続けた行の費用は、同じ会話の前の行からの増えた分だけを数える。
func TestUsageByLabelResumed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	log := `{"label":"implement","doc":"a","session":"s1","output_tokens":1,"session_cost_usd":0.25}
{"label":"verify","doc":"a","session":"s2","output_tokens":1,"session_cost_usd":0.5}
{"label":"implement","doc":"a","session":"s1","resumed":true,"output_tokens":1,"session_cost_usd":0.375}
{"label":"implement","doc":"a","session":"s1","resumed":true,"output_tokens":1,"session_cost_usd":0.5}
{"label":"implement","doc":"a","session":"s3","resumed":true,"output_tokens":1,"session_cost_usd":0.125}
`
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := UsageByLabel(path, "a")
	if err != nil {
		t.Fatal(err)
	}
	// s1 は 0.25 + 0.125 + 0.125、前の行の無い s3 はそのまま 0.125。
	want := []LabelUsage{{"implement", 4, 0.625}, {"verify", 1, 0.5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
