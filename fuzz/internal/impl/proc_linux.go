//go:build linux

package impl

import (
	"os/exec"
	"syscall"
)

// dieWithParent has Linux kill the child when the fuzzer dies, so that a
// fuzzer stopped by a signal leaves no run behind.
func dieWithParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
