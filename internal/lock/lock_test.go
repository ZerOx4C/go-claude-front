package lock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAcquire(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data", "lock")
	l, _, err := Acquire(path) // フォルダが無ければ作る
	if err != nil {
		t.Fatal(err)
	}
	if _, holder, err := Acquire(path); !errors.Is(err, ErrHeld) || holder != os.Getpid() {
		t.Fatalf("holder = %d, err = %v", holder, err)
	}

	// 別のデータフォルダは同時に使える。
	other, _, err := Acquire(filepath.Join(dir, "other", "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()

	// 放せば、ファイルが残っていても取れる。
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	l, _, err = Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
}
