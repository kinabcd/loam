package exec

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kinabcd/loam/agent"
)

func TestParseExecCommand(t *testing.T) {
	tests := []struct {
		input string
		want  execArgs
		ok    bool
	}{
		{"/exec ls -la", execArgs{command: "ls -la"}, true},
		{"/exec", execArgs{}, true},
		{"/exec -wd /tmp ls", execArgs{command: "ls", workingDir: "/tmp"}, true},
		{"/exec -t 5 echo hi", execArgs{command: "echo hi", timeout: 5}, true},
		{"/exec -wd /tmp -t 5 ls -la", execArgs{command: "ls -la", workingDir: "/tmp", timeout: 5}, true},
		{"/exec -t 5 -wd /tmp ls", execArgs{command: "ls", workingDir: "/tmp", timeout: 5}, true},
		{"/exec -bg sleep 1", execArgs{command: "sleep 1", background: true}, true},
		{"/exec -t 5 -bg sleep 1", execArgs{command: "sleep 1", timeout: 5, background: true}, true},
		{"/exec -detach sleep 1", execArgs{command: "sleep 1", detach: true}, true},
		{"/execx ls", execArgs{}, false},
		{"/exec -t abc ls", execArgs{}, false},
		{"/exec -z ls", execArgs{}, false},
		{"hello", execArgs{}, false},
		{"", execArgs{}, false},
	}
	for _, tt := range tests {
		got, ok := parseExecCommand(tt.input, true)
		if ok != tt.ok || got != tt.want {
			t.Errorf("parseExecCommand(%q) = (%+v, %v), want (%+v, %v)", tt.input, got, ok, tt.want, tt.ok)
		}
	}
	for _, in := range []string{"/exec -bg sleep 1", "/exec -detach sleep 1"} {
		if _, ok := parseExecCommand(in, false); ok {
			t.Errorf("%q should be rejected when background mode is off", in)
		}
	}
}

func TestFormatRaw(t *testing.T) {
	stdout := "A & B <C> \"D\" 5>3\nhttps://a.b/c?x=1&y=2\n"
	got := formatRaw(execResult{
		ExitCode:    0,
		Stdout:      stdout,
		StdoutBytes: len(stdout),
		Duration:    420 * time.Millisecond,
	})
	want := "exit: 0 (0.42s)\n" +
		fmt.Sprintf("─── stdout (%d B) ───\n", len(stdout)) +
		stdout +
		"─── stderr (0 B) ───\n" +
		"(no output)\n"
	if got != want {
		t.Errorf("formatRaw = %q, want %q", got, want)
	}

	got = formatRaw(execResult{
		ExitCode:    124,
		Error:       "Command timed out after 15s",
		Stdout:      strings.Repeat("a", maxOutputBytes),
		StdoutBytes: 128431,
		Duration:    15 * time.Second,
	})
	want = "exit: 124 (15.00s)\n" +
		"error: Command timed out after 15s\n" +
		"─── stdout (128431 B) ───\n" +
		strings.Repeat("a", maxOutputBytes) + "\n" +
		"[... truncated: showing 1~10000 of 128431 bytes]\n" +
		"─── stderr (0 B) ───\n" +
		"(no output)\n"
	if got != want {
		t.Errorf("formatRaw = %q, want %q", got, want)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("abc", 5); got != "abc" {
		t.Errorf("truncate short = %q", got)
	}
	if got := truncate(strings.Repeat("a", 10), 4); got != "aaaa" {
		t.Errorf("truncate long = %q", got)
	}
	// must not split a UTF-8 rune
	if got := truncate("aé", 2); got != "a" {
		t.Errorf("truncate utf8 = %q", got)
	}
}

func TestExecCommand(t *testing.T) {
	p := NewPlugin(t.TempDir(), nil)
	ctx := agent.NewContext(context.Background())

	cmds := p.Commands()
	if len(cmds) == 0 || cmds[0].Name != "exec" {
		t.Fatalf("Commands() = %+v, want 'exec' first", cmds)
	}
	cmd := cmds[0]
	wd := t.TempDir()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"exec runs command", "/exec echo hi", "hi"},
		{"exec with working dir", "/exec -wd " + wd + " pwd", filepath.Base(wd)},
		{"exec with timeout", "/exec -t 5 echo ok", "ok"},
		{"exec without command shows usage", "/exec", "usage: " + execUsage(false)},
		{"non-zero exit code", "/exec exit 3", "exit: 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs := agent.Messages{{
				Role:    agent.RoleUser,
				Content: []agent.Part{{Type: agent.PartText, Text: tt.input}},
			}}
			req := &agent.TurnRequest{RequestMessage: msgs[0], InitMessages: msgs}
			resp := cmd.Run(ctx, req)
			if !strings.Contains(resp, tt.want) {
				t.Fatalf("resp = %q, want it to contain %q", resp, tt.want)
			}
		})
	}
}

func TestRunCommandTimeoutKillsChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	for _, c := range []string{"sleep 10; echo done", "sleep 10 | cat", "(sleep 10 &); sleep 10"} {
		t.Run(c, func(t *testing.T) {
			start := time.Now()
			ret := runCommand(context.Background(), c, "", 1, t.TempDir())
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("took %v, want it to stop near the 1s timeout", d)
			}
			if !strings.Contains(ret.Error, "timed out") {
				t.Fatalf("Error = %q, want a timeout error", ret.Error)
			}
		})
	}
}

// notifyRecorder collects the notifications of a Jobs.
type notifyRecorder struct {
	ch chan string
}

func newNotifyRecorder() *notifyRecorder { return &notifyRecorder{ch: make(chan string, 10)} }

func (n *notifyRecorder) notify(ctx context.Context, text string) { n.ch <- text }

func (n *notifyRecorder) next(t *testing.T) string {
	t.Helper()
	select {
	case s := <-n.ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no notification")
		return ""
	}
}

func (n *notifyRecorder) none(t *testing.T) {
	t.Helper()
	select {
	case s := <-n.ch:
		t.Fatalf("unexpected notification %q", s)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestPluginWithoutJobs(t *testing.T) {
	p := NewPlugin(t.TempDir(), nil)
	tools := p.Tools()
	if len(tools) != 1 || strings.Contains(string(tools[0].InputSchema), "background") {
		t.Fatalf("tools without jobs should be a single exec without background, got %+v", tools)
	}
	if cmds := p.Commands(); len(cmds) != 1 {
		t.Fatalf("Commands() = %d commands, want only /exec", len(cmds))
	}
}

func TestPluginWithJobs(t *testing.T) {
	jobs := NewJobs(nil)
	defer jobs.KillAll()
	p := NewPlugin(t.TempDir(), jobs)
	var names []string
	for _, tool := range p.Tools() {
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "exec,exec_status,exec_kill" {
		t.Fatalf("tools = %v", names)
	}
	if !strings.Contains(string(p.Tools()[0].InputSchema), "background") {
		t.Fatal("exec should offer background")
	}
	if cmds := p.Commands(); len(cmds) != 3 {
		t.Fatalf("Commands() = %d commands, want /exec, /jobs and /kill", len(cmds))
	}
}

func TestBackgroundJobNotify(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	rec := newNotifyRecorder()
	var gotCtx context.Context
	jobs := NewJobs(func(ctx context.Context, text string) { gotCtx = ctx; rec.notify(ctx, text) })
	defer jobs.KillAll()
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "origin"))
	out := startBackground(ctx, jobs, "echo hello; echo bye >&2", "", 0, t.TempDir())
	cancel()
	if !strings.HasPrefix(out, "started job 1 ") {
		t.Fatalf("startBackground = %q", out)
	}
	got := rec.next(t)
	for _, want := range []string{"[background job 1 finished]", "exited 0", "hello", "bye"} {
		if !strings.Contains(got, want) {
			t.Fatalf("notification = %q, want it to contain %q", got, want)
		}
	}
	if gotCtx.Value(key{}) != "origin" || gotCtx.Err() != nil {
		t.Fatal("notify should get the starting context, without its cancellation")
	}
	if _, err := jobStatus(context.Background(), jobs, "9", 0); err == nil {
		t.Fatal("jobStatus of an unknown job should fail")
	}
}

func TestBackgroundJobWaitSkipsNotify(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	rec := newNotifyRecorder()
	jobs := NewJobs(rec.notify)
	defer jobs.KillAll()
	ctx := context.Background()

	startBackground(ctx, jobs, "sleep 0.2; echo hello", "", 0, t.TempDir())
	got, err := jobStatus(ctx, jobs, "1", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "exited 0") || !strings.Contains(got, "hello") {
		t.Fatalf("status = %q", got)
	}
	rec.none(t)
}

func TestBackgroundJobKill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	rec := newNotifyRecorder()
	jobs := NewJobs(rec.notify)
	defer jobs.KillAll()
	ctx := context.Background()

	startBackground(ctx, jobs, "sleep 30 | cat", "", 0, t.TempDir())
	if list := jobs.formatJobList(); !strings.Contains(list, "[1] running") {
		t.Fatalf("list = %q, want job 1 running", list)
	}
	start := time.Now()
	got, err := killJob(ctx, jobs, "1")
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("kill took %v", d)
	}
	if !strings.Contains(got, "Killed") {
		t.Fatalf("kill = %q, want it to report Killed", got)
	}
	rec.none(t)
}

func TestBackgroundJobOutlivesShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	for _, c := range []string{"sleep 30 & sleep 30 &", "sleep 30 >/dev/null 2>&1 &"} {
		t.Run(c, func(t *testing.T) {
			rec := newNotifyRecorder()
			jobs := NewJobs(rec.notify)
			defer jobs.KillAll()
			ctx := context.Background()

			startBackground(ctx, jobs, c, "", 0, t.TempDir())
			j := jobs.get(1)
			time.Sleep(waitDelay + 500*time.Millisecond)
			if st := jobs.status(j); !strings.Contains(st, "still run") {
				t.Fatalf("status = %q, want it running with the shell exited", st)
			}
			rec.none(t)

			got, err := killJob(ctx, jobs, "1")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, "Killed") {
				t.Fatalf("kill = %q, want it to report Killed", got)
			}
			if j.tree.alive() {
				t.Fatal("child processes survived the kill")
			}
			rec.none(t)
		})
	}
}

func TestStartDetached(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses ps")
	}
	out := startDetached("sleep 30", "", 0, t.TempDir())
	var pid int
	if _, err := fmt.Sscanf(out, "detached (pid %d)", &pid); err != nil {
		t.Fatalf("startDetached = %q", out)
	}
	defer (&procTree{pid: pid}).kill()

	sid, err := exec.Command("ps", "-o", "sid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	if strings.TrimSpace(string(sid)) != strconv.Itoa(pid) {
		t.Fatalf("session of %d = %s, want a session of its own", pid, sid)
	}

	if out := startDetached("sleep 30", "", 5, t.TempDir()); !strings.Contains(out, "timeout cannot be used with detach") {
		t.Fatalf("detach with timeout = %q, want a failure", out)
	}
}

func TestBackgroundJobTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	rec := newNotifyRecorder()
	jobs := NewJobs(rec.notify)
	defer jobs.KillAll()
	startBackground(context.Background(), jobs, "sleep 30; echo done", "", 1, t.TempDir())
	if got := rec.next(t); !strings.Contains(got, "timed out after 1s") {
		t.Fatalf("notification = %q, want a timeout", got)
	}
}

func TestJobsKillAll(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh syntax")
	}
	rec := newNotifyRecorder()
	jobs := NewJobs(rec.notify)
	ctx := context.Background()
	startBackground(ctx, jobs, "sleep 30", "", 0, t.TempDir())
	startBackground(ctx, jobs, "sleep 30 | cat", "", 0, t.TempDir())

	start := time.Now()
	jobs.KillAll()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("KillAll took %v", d)
	}
	if list := jobs.formatJobList(); strings.Contains(list, "running") {
		t.Fatalf("list = %q, want no running job", list)
	}
	rec.none(t)
	if out := startBackground(ctx, jobs, "true", "", 0, t.TempDir()); !strings.HasPrefix(out, "failed to start") {
		t.Fatalf("start after KillAll = %q, want a failure", out)
	}
}

func TestTailBuffer(t *testing.T) {
	b := &tailBuffer{max: 4}
	b.Write([]byte("ab"))
	b.Write([]byte("cdef"))
	if got, total := b.snapshot(); got != "cdef" || total != 6 {
		t.Fatalf("snapshot = (%q, %d), want (\"cdef\", 6)", got, total)
	}
	b = &tailBuffer{max: 4}
	b.Write([]byte("a中文"))
	if got, _ := b.snapshot(); got != "文" {
		t.Fatalf("snapshot = %q, want it to start at a rune boundary", got)
	}
}
