//go:build !windows

package window

import (
	"context"
	"errors"
)

// Supported はウィンドウを開ける環境なら true。
const Supported = false

// Run はこの環境では使えない。
func Run(context.Context, Options) error { return errors.ErrUnsupported }

// Raise は何もせずに false を返す。
func Raise(string, int) bool { return false }

// Alert は何もしない。
func Alert(_, _ string) {}
