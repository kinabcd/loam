package sessioncommand

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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
	ctx := context.Background()
	msg := &gateway.InboundMessage{ChannelName: "test", Sender: "u", Target: "u"}

	// No session yet for this chat.
	msg.Content = "/session"
	out, skip := hookInboundMessage(ctx, ga, msg)
	if !skip {
		t.Fatal("expected /session to be handled")
	}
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
	msg.Content = "/session new"
	out, skip = hookInboundMessage(ctx, ga, msg)
	if !skip || !strings.Contains(out, "Switched to new session") {
		t.Fatalf("expected 'Switched to new session', got %q (skip=%v)", out, skip)
	}
	secondID, ok := ga.Sessions.Lookup("test", "u")
	if !ok || secondID == firstID {
		t.Fatalf("expected /session new to switch to a different session, got %q (was %q)", secondID, firstID)
	}

	// /session <id> switches back.
	msg.Content = "/session " + firstID
	out, skip = hookInboundMessage(ctx, ga, msg)
	if !skip || !strings.Contains(out, "Switched to session "+firstID) {
		t.Fatalf("expected 'Switched to session %s', got %q (skip=%v)", firstID, out, skip)
	}
	gotID, ok := ga.Sessions.Lookup("test", "u")
	if !ok || gotID != firstID {
		t.Fatalf("expected to switch back to %q, got %q", firstID, gotID)
	}
}

func TestSessionCommandIgnoresOtherMessages(t *testing.T) {
	ga := newTestAgent(t)
	msg := &gateway.InboundMessage{ChannelName: "test", Sender: "u", Target: "u", Content: "hello"}
	if _, skip := hookInboundMessage(context.Background(), ga, msg); skip {
		t.Fatal("expected non-/session messages to pass through")
	}
}
