package sessioncommand

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zendev-sh/goai/provider"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/plugins/session"
)

// newTestAgent builds a minimal *gateway.Agent with a real session store and
// router in a scratch workspace.
func newTestAgent(t *testing.T) *gateway.Agent {
	t.Helper()
	workspace := t.TempDir()
	loamPath := filepath.Join(workspace, ".loam")

	store, err := session.NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessions, err := gateway.NewSessionRouter(loamPath)
	if err != nil {
		t.Fatalf("NewSessionRouter: %v", err)
	}
	return &gateway.Agent{
		Name:     "test-agent",
		Store:    store,
		Sessions: sessions,
	}
}

func TestSessionCommandStatusAndSwitch(t *testing.T) {
	ga := newTestAgent(t)
	ctx := gateway.WithChannelContext(context.Background(), "test", "u")

	// No session yet for this chat.
	out := handleSessionCommand(ctx, ga, "/session")
	if !strings.Contains(out, "No session yet") {
		t.Fatalf("expected 'No session yet', got %q", out)
	}

	// A real message establishes one.
	if _, err := ga.Sessions.EnsureSession("test", "u"); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	firstID, ok := ga.Sessions.Lookup("test", "u")
	if !ok {
		t.Fatal("expected a session mapping after EnsureSession")
	}

	// /session new switches to a different session.
	out = handleSessionCommand(ctx, ga, "/session new")
	if !strings.Contains(out, "Switched to new session") {
		t.Fatalf("expected 'Switched to new session', got %q", out)
	}
	secondID, ok := ga.Sessions.Lookup("test", "u")
	if !ok || secondID == firstID {
		t.Fatalf("expected /session new to switch to a different session, got %q (was %q)", secondID, firstID)
	}

	// /session <id> switches back.
	out = handleSessionCommand(ctx, ga, "/session "+firstID)
	if !strings.Contains(out, "Switched to session "+firstID) {
		t.Fatalf("expected 'Switched to session %s', got %q", firstID, out)
	}
	gotID, ok := ga.Sessions.Lookup("test", "u")
	if !ok || gotID != firstID {
		t.Fatalf("expected to switch back to %q, got %q", firstID, gotID)
	}
}

func TestSessionCommandRequiresChannelContext(t *testing.T) {
	ga := newTestAgent(t)
	out := handleSessionCommand(context.Background(), ga, "/session")
	if !strings.Contains(out, "requires a channel context") {
		t.Fatalf("expected channel context error, got %q", out)
	}
}

func TestSessionCommandViaCommands(t *testing.T) {
	ga := newTestAgent(t)
	cmds := newAgentPlugin(ga).Commands()
	if len(cmds) != 1 || cmds[0].Name != "session" {
		t.Fatalf("Commands() = %+v, want a single 'session' command", cmds)
	}
	ctx := gateway.WithChannelContext(context.Background(), "test", "u")
	msgs := agent.Messages{{
		Role:    provider.RoleUser,
		Content: []provider.Part{{Type: provider.PartText, Text: "/session"}},
	}}
	req := &agent.TurnRequest{RequestMessage: msgs[0], InitMessages: msgs}
	out := cmds[0].Run(agent.NewContext(ctx), req)
	if !strings.Contains(out, "No session yet") {
		t.Fatalf("expected 'No session yet', got %q", out)
	}
}
