//go:build linux

package exec

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"syscall"
)

// alive reports whether any process of the tree is still running. Zombies
// don't count; those left to loam (as PID 1 or a subreaper) are reaped.
func (t *procTree) alive() bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return !errors.Is(syscall.Kill(-t.pid, 0), syscall.ESRCH)
	}
	self := os.Getpid()
	alive := false
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		state, ppid, pgrp, ok := readProcStat(pid)
		if !ok || pgrp != t.pid {
			continue
		}
		if state == 'Z' || state == 'X' {
			// the shell itself is reaped by its exec.Cmd
			if ppid == self && pid != t.pid {
				var ws syscall.WaitStatus
				syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
			}
			continue
		}
		alive = true
	}
	return alive
}

// readProcStat reads the state, parent pid and process group of pid from
// /proc/<pid>/stat.
func readProcStat(pid int) (state byte, ppid, pgrp int, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, 0, false
	}
	// the command name may hold spaces and parentheses
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, 0, false
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 3 || len(f[0]) != 1 {
		return 0, 0, 0, false
	}
	ppid, err1 := strconv.Atoi(string(f[1]))
	pgrp, err2 := strconv.Atoi(string(f[2]))
	if err1 != nil || err2 != nil {
		return 0, 0, 0, false
	}
	return f[0][0], ppid, pgrp, true
}
