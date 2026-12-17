// Package lock は、同じデータフォルダを2つのプロセスが同時に使わないようにする。
package lock

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrHeld は、ほかのプロセスがロックを持っていることを表す。
var ErrHeld = errors.New("同じデータフォルダを使うアプリがすでに動いています")

// Lock は取ったロック。プロセスが終わると、異常終了でも OS が放す。
// 参照が無くなると GC がファイルを閉じてロックも外れるので、使い終わるまで持っておき、Release を呼ぶ。
type Lock struct{ f *os.File }

// Acquire は path のファイルをロックし、自分のプロセス ID を書く。待たずに戻る。
// ほかのプロセスが持っていれば、ErrHeld と、そのプロセス ID(読めなければ 0)を返す。
func Acquire(path string) (l *Lock, holder int, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, 0, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, 0, err
	}
	if err := tryLock(f); err != nil {
		defer f.Close()
		if errors.Is(err, ErrHeld) {
			b, _ := io.ReadAll(f)
			holder, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			return nil, holder, ErrHeld
		}
		return nil, 0, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := writePID(f); err != nil {
		f.Close()
		return nil, 0, err
	}
	return &Lock{f}, 0, nil
}

func writePID(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	return err
}

// Release はロックを放す。ファイルは残す(消すと、開いたばかりのほかのプロセスと別々のファイルをロックしうる)。
func (l *Lock) Release() error { return l.f.Close() }
