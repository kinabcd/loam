package exec

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zendev-sh/goai/provider"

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

func TestHookBeforeChat(t *testing.T) {
	p := NewPlugin(t.TempDir())
	ctx := agent.NewContext(context.Background())

	tests := []struct {
		name     string
		input    string
		want     string
		wantSkip bool
	}{
		{"plain text passes through", "hello", "", false},
		{"exec runs command", "/exec echo hi", "hi", true},
		{"exec with working dir", "/exec -wd /tmp pwd", "/tmp", true},
		{"exec with timeout", "/exec -t 5 echo ok", "ok", true},
		{"exec without command shows usage", "/exec", "usage: /exec [-wd <path>] [-t <sec>] cmd", true},
		{"non-zero exit code", "/exec sh -c 'exit 3'", "exit: 3", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs := agent.Messages{{
				Role:    provider.RoleUser,
				Content: []provider.Part{{Type: provider.PartText, Text: tt.input}},
			}}
			req := &agent.TurnRequest{RequestMessage: msgs[0], InitMessages: msgs}
			resp, skip := p.HookBeforeChat(ctx, req)
			if skip != tt.wantSkip {
				t.Fatalf("skip = %v, want %v (resp %q)", skip, tt.wantSkip, resp)
			}
			if !strings.Contains(resp, tt.want) {
				t.Fatalf("resp = %q, want it to contain %q", resp, tt.want)
			}
		})
	}
}
