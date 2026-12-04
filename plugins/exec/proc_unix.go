//go:build !windows

package exec

import (
	"os/exec"
	"syscall"
)

// killTreeOnCancel makes cancellation kill the whole process group, so
// children of the shell don't outlive the timeout.
func killTreeOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
