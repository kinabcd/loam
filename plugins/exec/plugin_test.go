package exec

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kinabcd/loam/agent"
)

func TestParseExecCommand(t *testing.T) {
	tests := []struct {
		input      string
		command    string
		workingDir string
		timeout    int
		ok         bool
	}{
		{"/exec ls -la", "ls -la", "", 0, true},
		{"/exec", "", "", 0, true},
		{"/exec -wd /tmp ls", "ls", "/tmp", 0, true},
		{"/exec -t 5 echo hi", "echo hi", "", 5, true},
		{"/exec -wd /tmp -t 5 ls -la", "ls -la", "/tmp", 5, true},
		{"/exec -t 5 -wd /tmp ls", "ls", "/tmp", 5, true},
		{"/execx ls", "", "", 0, false},
		{"/exec -t abc ls", "", "", 0, false},
		{"/exec -z ls", "", "", 0, false},
		{"hello", "", "", 0, false},
		{"", "", "", 0, false},
	}
	for _, tt := range tests {
		cmd, wd, timeout, ok := parseExecCommand(tt.input)
		if ok != tt.ok || cmd != tt.command || wd != tt.workingDir || timeout != tt.timeout {
			t.Errorf("parseExecCommand(%q) = (%q, %q, %d, %v), want (%q, %q, %d, %v)",
				tt.input, cmd, wd, timeout, ok, tt.command, tt.workingDir, tt.timeout, tt.ok)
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
	p := NewPlugin(t.TempDir())
	ctx := agent.NewContext(context.Background())

	cmds := p.Commands()
	if len(cmds) != 1 || cmds[0].Name != "exec" {
		t.Fatalf("Commands() = %+v, want a single 'exec' command", cmds)
	}
	cmd := cmds[0]

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"exec runs command", "/exec echo hi", "hi"},
		{"exec with working dir", "/exec -wd /tmp pwd", "/tmp"},
		{"exec with timeout", "/exec -t 5 echo ok", "ok"},
		{"exec without command shows usage", "/exec", "usage: /exec [-wd <path>] [-t <sec>] cmd"},
		{"non-zero exit code", "/exec sh -c 'exit 3'", "exit: 3"},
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
