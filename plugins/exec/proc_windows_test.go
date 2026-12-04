//go:build windows

package exec

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// spawnOrphan starts a ping through Start-Process, so it outlives the
// powershell that started it, and prints its pid.
const spawnOrphan = `$p = Start-Process -PassThru -WindowStyle Hidden ping.exe -ArgumentList '-n 300 127.0.0.1'; Write-Output "child=$($p.Id)"`

var childPidRe = regexp.MustCompile(`child=(\d+)`)

func childPid(t *testing.T, out string) int {
	t.Helper()
	m := childPidRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no child pid in %q", out)
	}
	pid, _ := strconv.Atoi(m[1])
	return pid
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

func killPid(pid int) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err == nil {
		windows.TerminateProcess(h, 1)
		windows.CloseHandle(h)
	}
}

func waitDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			killPid(pid)
			t.Fatalf("process %d survived", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestWindowsTimeoutKillsOrphans(t *testing.T) {
	start := time.Now()
	ret := runCommand(context.Background(), spawnOrphan+"; Start-Sleep 300", "", 3, t.TempDir())
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v, want it to stop near the 3s timeout", d)
	}
	if !strings.Contains(ret.Error, "timed out") {
		t.Fatalf("Error = %q, want a timeout", ret.Error)
	}
	waitDead(t, childPid(t, ret.Stdout))
}

func TestWindowsBackgroundJobTracksOrphans(t *testing.T) {
	rec := newNotifyRecorder()
	jobs := NewJobs(rec.notify)
	defer jobs.KillAll()
	ctx := context.Background()

	startBackground(ctx, jobs, spawnOrphan, "", 0, t.TempDir())
	j := jobs.get(1)
	var pid int
	deadline := time.Now().Add(20 * time.Second)
	for {
		if out, _ := j.stdout.snapshot(); childPidRe.MatchString(out) {
			pid = childPid(t, out)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no child pid: %s", jobs.formatJob(j))
		}
		time.Sleep(100 * time.Millisecond)
	}
	defer killPid(pid)

	deadline = time.Now().Add(20 * time.Second)
	for st := jobs.status(j); !strings.Contains(st, "still run"); st = jobs.status(j) {
		if time.Now().After(deadline) {
			t.Fatalf("status = %q, want it running with the shell exited", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
	rec.none(t)

	got, err := killJob(ctx, jobs, "1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Killed") {
		t.Fatalf("kill = %q, want it to report Killed", got)
	}
	waitDead(t, pid)
	rec.none(t)
}

func TestWindowsDetachSurvivesKillAll(t *testing.T) {
	jobs := NewJobs(nil)
	out := startDetached("ping -n 300 127.0.0.1", "", 0, t.TempDir())
	var pid int
	if _, err := fmt.Sscanf(out, "detached (pid %d)", &pid); err != nil {
		t.Fatalf("startDetached = %q", out)
	}
	defer exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()

	startBackground(context.Background(), jobs, "Start-Sleep 300", "", 0, t.TempDir())
	jobs.KillAll()
	time.Sleep(500 * time.Millisecond)
	if !processAlive(pid) {
		t.Fatal("detached process was killed")
	}
}
