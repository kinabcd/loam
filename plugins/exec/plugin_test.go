package exec

import (
	"context"
	"strings"
	"testing"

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
		{"non-zero exit code", "/exec sh -c 'exit 3'", "exit code: 3", true},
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
