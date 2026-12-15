package slug

import (
	"context"
	"errors"
	"testing"
)

func TestDummy(t *testing.T) {
	got, err := Dummy{}.Generate(context.Background(), "名前", "本文")
	if err != nil || got != "test-slug" {
		t.Fatalf("Generate = %q, %v", got, err)
	}
}

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"add-login-rate-limit":   "add-login-rate-limit",
		" Add Login_Rate.Limit ": "add-login-rate-limit",
		"--a--b--":               "a-b",
		"日本語 and ascii":          "and-ascii",
	}
	for in, want := range cases {
		if got, err := Normalize(in); err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Normalize("日本語"); !errors.Is(err, ErrEmpty) {
		t.Errorf("Normalize(日本語) err = %v", err)
	}
}
