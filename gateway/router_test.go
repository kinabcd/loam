package gateway

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinabcd/loam/channels"
	"github.com/kinabcd/loam/plugins/session"
	"github.com/zendev-sh/goai/provider"
)

// syncBuffer is a bytes.Buffer safe for concurrent Write (from replyTo's
// goroutine) and String (from the test goroutine polling for output).
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

// newTestGatewayAgent builds a minimal *Agent (bypassing GatewayConfig/
// newGatewayAgent entirely) so router/scheduler tests don't need a real
// provider config - just a fake model and a scratch workspace.
func newTestGatewayAgent(t *testing.T, model *fakeModel) *Agent {
	t.Helper()
	workspace := t.TempDir()
	loamPath := filepath.Join(workspace, ".loam")

	store, err := session.NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessions, err := NewSessionRouter(loamPath)
	if err != nil {
		t.Fatalf("NewSessionRouter: %v", err)
	}
	cronStore, err := NewCronStore(loamPath)
	if err != nil {
		t.Fatalf("NewCronStore: %v", err)
	}

	return &Agent{
		Name:          "test-agent",
		Config:        GatewayAgentConfig{Channels: []string{"test"}},
		Workspace:     workspace,
		LoamPath:      loamPath,
		Model:         model,
		ContextWindow: 64000,
		Store:         store,
		Sessions:      sessions,
		Cron:          cronStore,
	}
}

func TestRouterHandleRepliesThroughChannel(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "hello there"})
	out := &syncBuffer{}
	ch := channels.NewConsoleChannelIO("test", "tester", strings.NewReader(""), out)

	router := NewRouter(map[string]channels.Channel{"test": ch}, map[string][]*Agent{"test": {ga}})
	if err := ch.Listen(context.Background(), func(msg channels.InboundMessage) { router.Handle(context.Background(), msg) }); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "tester", Target: "tester", Content: "hi"})

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "hello there") })
}

func TestRouterSessionCommandStatusAndSwitch(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "ack"})
	out := &syncBuffer{}
	ch := channels.NewConsoleChannelIO("test", "tester", strings.NewReader(""), out)
	router := NewRouter(map[string]channels.Channel{"test": ch}, map[string][]*Agent{"test": {ga}})
	if err := ch.Listen(context.Background(), func(msg channels.InboundMessage) { router.Handle(context.Background(), msg) }); err != nil {
		t.Fatal(err)
	}

	// No session yet for this chat.
	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "u", Target: "u", Content: "/session"})
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "No session yet") })

	// A real message establishes one.
	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "u", Target: "u", Content: "hello"})
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "ack") })

	firstID, ok := ga.Sessions.Lookup("test", "u")
	if !ok {
		t.Fatal("expected a session mapping after the first message")
	}

	// /session new switches to a different session.
	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "u", Target: "u", Content: "/session new"})
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "Switched to new session") })

	secondID, ok := ga.Sessions.Lookup("test", "u")
	if !ok || secondID == firstID {
		t.Fatalf("expected /session new to switch to a different session, got %q (was %q)", secondID, firstID)
	}

	// /session <id> switches back.
	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "u", Target: "u", Content: "/session " + firstID})
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "Switched to session "+firstID) })

	gotID, ok := ga.Sessions.Lookup("test", "u")
	if !ok || gotID != firstID {
		t.Fatalf("expected to switch back to %q, got %q", firstID, gotID)
	}
}

func TestRouterForwardsMediaToAgent(t *testing.T) {
	model := &fakeModel{reply: "nice photo"}
	ga := newTestGatewayAgent(t, model)
	out := &syncBuffer{}
	ch := channels.NewConsoleChannelIO("test", "tester", strings.NewReader(""), out)

	router := NewRouter(map[string]channels.Channel{"test": ch}, map[string][]*Agent{"test": {ga}})
	if err := ch.Listen(context.Background(), func(msg channels.InboundMessage) { router.Handle(context.Background(), msg) }); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	const imageDataURI = "data:image/jpeg;base64,/9j/fake"
	ch.Inject(channels.InboundMessage{
		ChannelName: "test",
		Sender:      "tester",
		Target:      "tester",
		Content:     "what is this",
		Media:       []string{imageDataURI},
	})

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "nice photo") })

	var sawImage bool
	for _, params := range model.allParams() {
		for _, msg := range params.Messages {
			for _, part := range msg.Content {
				if part.Type == provider.PartImage && part.URL == imageDataURI {
					sawImage = true
				}
			}
		}
	}
	if !sawImage {
		t.Fatalf("expected some call to the model to include the inbound image part, got %+v", model.allParams())
	}
}

func TestRouterDifferentChatsGetIndependentSessions(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "ack"})
	out := &syncBuffer{}
	ch := channels.NewConsoleChannelIO("test", "tester", strings.NewReader(""), out)
	router := NewRouter(map[string]channels.Channel{"test": ch}, map[string][]*Agent{"test": {ga}})
	if err := ch.Listen(context.Background(), func(msg channels.InboundMessage) { router.Handle(context.Background(), msg) }); err != nil {
		t.Fatal(err)
	}

	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "alice", Target: "alice", Content: "hi"})
	ch.Inject(channels.InboundMessage{ChannelName: "test", Sender: "bob", Target: "bob", Content: "hi"})

	waitFor(t, 2*time.Second, func() bool {
		_, aliceOK := ga.Sessions.Lookup("test", "alice")
		_, bobOK := ga.Sessions.Lookup("test", "bob")
		return aliceOK && bobOK
	})

	aliceID, _ := ga.Sessions.Lookup("test", "alice")
	bobID, _ := ga.Sessions.Lookup("test", "bob")
	if aliceID == bobID {
		t.Fatalf("expected independent sessions per chat, both got %q", aliceID)
	}
}
