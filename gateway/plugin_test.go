package gateway

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestPluginDuplicateProviderName(t *testing.T) {
	cfg := writeGatewayConfig(t, consolePluginConfig)

	if _, err := New(cfg,
		&Plugin{ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} }},
		&Plugin{ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} }},
	); err == nil || !strings.Contains(err.Error(), `duplicate channel provider "console"`) {
		t.Fatalf("expected duplicate provider error, got %v", err)
	}
}

func TestPluginHookGatewayStartFires(t *testing.T) {
	cfg := writeGatewayConfig(t, consolePluginConfig)

	var mu sync.Mutex
	started := false
	var seen *Gateway
	plugin := &Plugin{
		ChannelProviders: func() []ChannelProvider { return []ChannelProvider{fakeConsoleProvider{}} },
		HookGatewayStart: func(ctx context.Context, g *Gateway) {
			mu.Lock()
			started = true
			seen = g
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
}
