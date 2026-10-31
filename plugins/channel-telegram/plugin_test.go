package channeltelegram

import (
	"testing"

	"github.com/kinabcd/loam/agent"
)

func TestToBotCommandsDedupesByName(t *testing.T) {
	cmds := []agent.Command{
		{Name: "exec", Description: "run a command"},
		{Name: "cron", Description: "manage cron jobs"},
		{Name: "cron", Description: "duplicate, ignored"},
		{Name: "session", Description: "switch sessions"},
	}
	got := toBotCommands(cmds)

	want := []struct{ name, desc string }{
		{"exec", "run a command"},
		{"cron", "manage cron jobs"},
		{"session", "switch sessions"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d commands, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Command != w.name || got[i].Description != w.desc {
			t.Errorf("got[%d] = {%q, %q}, want {%q, %q}", i, got[i].Command, got[i].Description, w.name, w.desc)
		}
	}
}

func TestToBotCommandsEmpty(t *testing.T) {
	if got := toBotCommands(nil); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
}
