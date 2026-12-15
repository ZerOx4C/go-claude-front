package title

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDummy(t *testing.T) {
	tests := []struct{ body, want string }{
		{"一行目\n二行目", "一行目"},
		{"\n  \r\n  前に空行  \n次", "前に空行"},
		{"## 見出し\n本文", "見出し"},
	}
	for _, tt := range tests {
		got, err := Dummy{}.Generate(context.Background(), tt.body)
		if err != nil || got != tt.want {
			t.Errorf("Generate(%q) = %q, %v; want %q", tt.body, got, err, tt.want)
		}
	}

	for _, body := range []string{"", " \n\t\n", "#\n"} {
		if _, err := (Dummy{}).Generate(context.Background(), body); !errors.Is(err, ErrEmpty) {
			t.Errorf("Generate(%q) err = %v; want ErrEmpty", body, err)
		}
	}

	got, _ := Dummy{}.Generate(context.Background(), strings.Repeat("あ", MaxRunes+5))
	if utf8.RuneCountInString(got) != MaxRunes || !strings.HasSuffix(got, "…") {
		t.Errorf("long line = %q", got)
	}
}
