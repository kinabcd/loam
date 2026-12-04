//go:build linux

package exec

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadProcStat(t *testing.T) {
	state, ppid, pgrp, ok := readProcStat(os.Getpid())
	if !ok || state != 'R' && state != 'S' || ppid != os.Getppid() || pgrp != syscall.Getpgrp() {
		t.Fatalf("readProcStat = (%c, %d, %d, %v)", state, ppid, pgrp, ok)
	}
}

// TestKillWithOrphansReparentedToLoam covers loam running as PID 1 or a
// subreaper: killed orphans become loam's zombies and must not keep the
// job running.
func TestKillWithOrphansReparentedToLoam(t *testing.T) {
	const prSetChildSubreaper = 36
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); e != 0 {
		t.Skipf("cannot become a subreaper: %v", e)
	}
	defer syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 0, 0)

	jobs := NewJobs(nil)
	defer jobs.KillAll()
	ctx := context.Background()
	startBackground(ctx, jobs, "sleep 30 & sleep 30 & sleep 3", "", 0, t.TempDir())
	time.Sleep(300 * time.Millisecond)

	start := time.Now()
	got, err := killJob(ctx, jobs, "1")
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("kill took %v", d)
	}
	if !strings.Contains(got, "Killed") || strings.Contains(got, "running") {
		t.Fatalf("kill = %q, want the job finished as Killed", got)
	}
}
