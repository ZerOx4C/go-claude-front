//go:build !windows

// Package hidden は、コマンドを黒い画面(コンソール)を出さずに動かす。
package hidden

import "os/exec"

// Console は Windows 以外では何もしない。
func Console(*exec.Cmd) {}
