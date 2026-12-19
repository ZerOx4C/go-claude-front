package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTokensByLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	log := `{"label":"verify","doc":"a","input_tokens":1,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":4}
{"label":"implement","doc":"a","input_tokens":10,"output_tokens":5}
{"label":"verify","doc":"a","input_tokens":100}
{"label":"zz","doc":"a","output_tokens":7}
{"label":"tasking","doc":"b","input_tokens":1000}
{"label":"implement","input_tokens":5000}
{"label":"verify","doc":"a","error":"failed"}
壊れた行
`
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := TokensByLabel(path, "a")
	if err != nil {
		t.Fatal(err)
	}
	want := []LabelTokens{{"implement", 15}, {"verify", 110}, {"zz", 7}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got, err := TokensByLabel(filepath.Join(t.TempDir(), "none.jsonl"), "a"); err != nil || len(got) != 0 {
		t.Errorf("missing log: %+v, %v", got, err)
	}
}
