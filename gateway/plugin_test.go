package gateway

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentpkg "github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/plugins/session"
)

// consolePluginConfig is a gateway.json whose single agent binds to a
// "console" channel that is built by the console plugin's provider.
const consolePluginConfig = `{
  "providers": {
    "p": { "type": "anthropic", "models": { "m": { "id": "claude-x" } } }
  },
  "channels": {
    "plug": { "type": "console" }
  },
  "agents": {
    "assistant": {
      "channels": ["plug"],
      "model": "p/m",
      "workspace": "/tmp/ws"
    }
  }
}`

func TestPluginChannelProviderBuildsChannel(t *testing.T) {
	cfg := writeGatewayConfig(t, consolePluginConfig)

	gw, err := New(cfg, &Plugin{
		ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch, ok := gw.channelsByName["plug"]
	if !ok {
		t.Fatal("channel built from provider config not registered in gateway")
	}
	if ch.Name() != "plug" {
		t.Fatalf("channel Name = %q, want %q (the gateway.json key)", ch.Name(), "plug")
	}
	if len(gw.agents) != 1 || gw.agents[0].Name != "assistant" {
		t.Fatalf("expected one agent named assistant, got %+v", gw.agents)
	}
}

func TestPluginUnknownChannelType(t *testing.T) {
	cfg := writeGatewayConfig(t, consolePluginConfig)
	cc := cfg.Channels["plug"]
	cc.Type = "nope"
	cfg.Channels["plug"] = cc

	if _, err := New(cfg, &Plugin{
		ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} },
	}); err == nil || !strings.Contains(err.Error(), `unknown channel type "nope"`) {
		t.Fatalf("expected unknown channel type error, got %v", err)
	}
}

func TestPluginDuplicateProviderType(t *testing.T) {
	cfg := writeGatewayConfig(t, consolePluginConfig)

	if _, err := New(cfg,
		&Plugin{ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} }},
		&Plugin{ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} }},
	); err == nil || !strings.Contains(err.Error(), `duplicate channel provider "console"`) {
		t.Fatalf("expected duplicate provider error, got %v", err)
	}
}

func TestPluginHookNewAgentFires(t *testing.T) {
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

	var mu sync.Mutex
	var gotGa *Agent
	var gotAg *agentpkg.Agent
	ga := &Agent{
		Name:          "test-agent",
		Workspace:     workspace,
		LoamPath:      loamPath,
		Model:         &fakeModel{reply: "ok"},
		ContextWindow: 64000,
		Store:         store,
		Sessions:      sessions,
		Plugins: Plugins{&Plugin{
			HookNewAgent: func(g *Agent, ag *agentpkg.Agent) {
				mu.Lock()
				gotGa, gotAg = g, ag
				mu.Unlock()
			},
		}},
	}

	ag, err := ga.newAgent("test-session")
	if err != nil {
		t.Fatalf("newAgent: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotGa != ga {
		t.Fatal("HookNewAgent did not receive the gateway agent")
	}
	if gotAg != ag {
		t.Fatal("HookNewAgent did not receive the built agent")
	}
}

func TestPluginHookInboundMessageSkipsAgent(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "should not be called"})
	out := &syncBuffer{}
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), out)
	ga.channelsByName = map[string]Channel{"test": ch}
	ga.Plugins = Plugins{&Plugin{
		HookInboundMessage: func(ctx context.Context, g *Agent, msg *InboundMessage) (string, bool) {
			return "blocked by plugin", true
		},
	}}

	router := NewRouter(map[string]Channel{"test": ch}, map[string][]*Agent{"test": {ga}})
	if err := ch.Listen(context.Background(), func(msg InboundMessage) { router.Handle(context.Background(), msg) }); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ch.Inject(InboundMessage{ChannelName: "test", Sender: "tester", Target: "tester", Content: "hi"})

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "blocked by plugin") })
	if strings.Contains(out.String(), "should not be called") {
		t.Fatal("agent was invoked even though the plugin skipped the message")
	}
}

func TestPluginHookInboundMessageMutatesMessage(t *testing.T) {
	model := &fakeModel{reply: "echo: " + "rewritten"}
	ga := newTestGatewayAgent(t, model)
	out := &syncBuffer{}
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), out)
	ga.channelsByName = map[string]Channel{"test": ch}
	ga.Plugins = Plugins{&Plugin{
		HookInboundMessage: func(ctx context.Context, g *Agent, msg *InboundMessage) (string, bool) {
			msg.Content = "rewritten"
			return "", false
		},
	}}

	router := NewRouter(map[string]Channel{"test": ch}, map[string][]*Agent{"test": {ga}})
	if err := ch.Listen(context.Background(), func(msg InboundMessage) { router.Handle(context.Background(), msg) }); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ch.Inject(InboundMessage{ChannelName: "test", Sender: "tester", Target: "tester", Content: "original"})

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "echo: rewritten") })
}

func TestPluginHookGatewayStartFires(t *testing.T) {
	cfg := writeGatewayConfig(t, consolePluginConfig)

	var mu sync.Mutex
	started := false
	var seen *Gateway
	agentStarted := 0
	plugin := &Plugin{
		ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} },
		HookGatewayStart: func(ctx context.Context, g *Gateway) {
			mu.Lock()
			started = true
			seen = g
			mu.Unlock()
		},
		HookAgentStart: func(ctx context.Context, ga *Agent) {
			mu.Lock()
			agentStarted++
			mu.Unlock()
		},
	}

	gw, err := New(cfg, plugin)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gw.Run(ctx) }()

	// Give Run a moment to fire the hook, then stop it.
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !started {
		t.Fatal("HookGatewayStart was not called")
	}
	if seen != gw {
		t.Fatal("HookGatewayStart did not receive the gateway")
	}
	if _, ok := seen.channelsByName["plug"]; !ok {
		t.Fatal("gateway passed to HookGatewayStart is missing the provider-built channel")
	}
	if agentStarted != 1 {
		t.Fatalf("HookAgentStart fired %d times, want 1 (once per agent)", agentStarted)
	}
}
