//go:build windows

package exec

import (
	"os/exec"
	"strconv"
)

// killTreeOnCancel makes cancellation kill the whole process tree, so
// children of the shell don't outlive the timeout.
func killTreeOnCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		pid := strconv.Itoa(cmd.Process.Pid)
		if err := exec.Command("taskkill", "/T", "/F", "/PID", pid).Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
