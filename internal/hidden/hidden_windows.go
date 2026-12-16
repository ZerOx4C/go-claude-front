// Package hidden は、コマンドを黒い画面(コンソール)を出さずに動かす。
package hidden

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// Console は cmd がコンソールの画面を出さないようにする。cmd を始める前に呼ぶ。
// 画面を出さない形でビルドしたアプリから普通に起動すると、コマンドごとに黒い画面が開くため。
// cmd には Ctrl+C が届かなくなるので、止めるときは context などで止める。
func Console(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
