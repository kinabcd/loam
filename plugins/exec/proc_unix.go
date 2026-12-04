//go:build !windows

package exec

import (
	"os/exec"
	"syscall"
)

// procTree is the process tree of a started shell: the shell and every
// process it starts, including those whose parent has already exited.
type procTree struct {
	pid int // also the process group id
}

// prepareTree sets cmd up, before Start, to start a process tree.
func prepareTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// attachTree returns the process tree of cmd, right after Start.
func attachTree(cmd *exec.Cmd) *procTree {
	return &procTree{pid: cmd.Process.Pid}
}

func (t *procTree) kill() error {
	return syscall.Kill(-t.pid, syscall.SIGKILL)
}

// release frees what the tree holds; the tree must not be used afterwards.
func (t *procTree) release() {}

// startDetachedCmd starts a command built by newCmd in a session of its
// own, out of reach of signals sent to loam's process group or session.
func startDetachedCmd(newCmd func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}
