//go:build !windows && !linux

package exec

import (
	"errors"
	"syscall"
)

// alive reports whether any process of the tree is still running. Zombies
// count as running.
func (t *procTree) alive() bool {
	return !errors.Is(syscall.Kill(-t.pid, 0), syscall.ESRCH)
}
