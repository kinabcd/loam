package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinabcd/loam/oneshot"
)

func writeGatewayConfig(t *testing.T, content string) *GatewayConfig {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return cfg
}

const sampleGatewayConfig = `{
  "providers": {
    "p": { "type": "anthropic", "models": { "m": { "id": "claude-x" } } }
  },
  "channels": {
    "telegram-main": { "type": "telegram", "token": "x", "allowed_chat_ids": ["1"] }
  },
  "agents": {
    "assistant": {
      "channels": ["telegram-main"],
      "model": "p/m",
      "workspace": "/tmp/ws"
    }
  }
}`

func TestGatewayConfigValidateOK(t *testing.T) {
	cfg := writeGatewayConfig(t, sampleGatewayConfig)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestGatewayConfigValidateAgentName(t *testing.T) {
	for _, name := range []string{"", "a/b"} {
		cfg := writeGatewayConfig(t, sampleGatewayConfig)
		cfg.Agents[name] = cfg.Agents["assistant"]
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "agent name") {
			t.Fatalf("name %q: expected agent name error, got %v", name, err)
		}
	}
}

func TestGatewayConfigValidateUnknownModel(t *testing.T) {
	cfg := writeGatewayConfig(t, sampleGatewayConfig)
	cfg.Agents["assistant"] = GatewayAgentConfig{
		Channels:  []string{"telegram-main"},
		Model:     "p/nope",
		Workspace: "/tmp/ws",
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "unknown model") {
		t.Fatalf("expected unknown model error, got %v", err)
	}
}

func TestGatewayConfigValidateUnknownChannel(t *testing.T) {
	cfg := writeGatewayConfig(t, sampleGatewayConfig)
	cfg.Agents["assistant"] = GatewayAgentConfig{
		Channels:  []string{"does-not-exist"},
		Model:     "p/m",
		Workspace: "/tmp/ws",
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "unknown channel") {
		t.Fatalf("expected unknown channel error, got %v", err)
	}
}

func TestGatewayConfigValidateNoChannels(t *testing.T) {
	cfg := writeGatewayConfig(t, sampleGatewayConfig)
	cfg.Agents["assistant"] = GatewayAgentConfig{
		Model:     "p/m",
		Workspace: "/tmp/ws",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("an agent without channels should be valid (webui-only), got %v", err)
	}
}

// sanity check that GatewayConfig.Providers really is the same type as
// oneshot.Config.Providers.
var _ map[string]oneshot.ProviderConfig = GatewayConfig{}.Providers

func TestUpdateAgentConfig(t *testing.T) {
	workspace := t.TempDir()
	cfg := writeGatewayConfig(t, `{
  "providers": {"p": {"type": "openai-compat", "base_url": "http://127.0.0.1:0", "models": {
    "a": {"id": "model-a", "context_window": 1000},
    "b": {"id": "model-b", "context_window": 2000}
  }}},
  "channels": {},
  "agents": {"x": {"model": "p/a", "workspace": "`+workspace+`", "max_steps": 5, "extra": "keep"}}
}`)
	g, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	old := g.Agents()[0]

	newLoam := t.TempDir()
	ac, _ := g.AgentConfig("x")
	ac.Model = "p/b"
	ac.MaxSteps = 0
	ac.LoamPath = newLoam
	if err := g.UpdateAgentConfig("x", ac); err != nil {
		t.Fatalf("UpdateAgentConfig: %v", err)
	}

	ga := g.Agents()[0]
	if ga == old {
		t.Fatal("agent was not replaced")
	}
	if ga.Model.ModelID() != "model-b" || ga.ContextWindow != 2000 || ga.MaxSteps != 0 || ga.LoamPath != newLoam {
		t.Fatalf("new agent settings: %+v", ga)
	}
	if ga.Store == old.Store || ga.locks != old.locks {
		t.Fatal("want a new store for the new loam path and shared conversation locks")
	}

	data, err := os.ReadFile(cfg.path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]map[string]map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("saved config is not JSON: %v\n%s", err, data)
	}
	x := saved["agents"]["x"]
	if x["model"] != "p/b" || x["loam_path"] != newLoam || x["extra"] != "keep" {
		t.Fatalf("saved agent entry: %v", x)
	}
	if _, ok := x["max_steps"]; ok {
		t.Fatalf("max_steps 0 should be omitted: %v", x)
	}
	reloaded, err := LoadConfig(cfg.path)
	if err != nil || reloaded.Agents["x"].Model != "p/b" {
		t.Fatalf("reload: %v %+v", err, reloaded)
	}

	ac.Model = "p/missing"
	if err := g.UpdateAgentConfig("x", ac); err == nil {
		t.Fatal("unknown model: want error")
	}
	if got, _ := g.AgentConfig("x"); got.Model != "p/b" || g.Agents()[0] != ga {
		t.Fatalf("failed update changed config: %+v", got)
	}

	// an unchanged loam path keeps the store
	ac.Model = "p/a"
	if err := g.UpdateAgentConfig("x", ac); err != nil {
		t.Fatalf("UpdateAgentConfig: %v", err)
	}
	if g.Agents()[0].Store != ga.Store {
		t.Fatal("store not reused for an unchanged loam path")
	}
}

func TestUpdateAgentConfigStopsOldAgentBeforeStartingNew(t *testing.T) {
	workspace := t.TempDir()
	cfg := writeGatewayConfig(t, `{
  "providers": {"p": {"type": "openai-compat", "base_url": "http://127.0.0.1:0", "models": {"a": {"id": "a"}}}},
  "agents": {"x": {"model": "p/a", "workspace": "`+workspace+`"}}
}`)
	var mu sync.Mutex
	var events []string
	record := func(ev string, ga *Agent) {
		mu.Lock()
		events = append(events, fmt.Sprintf("%s %d", ev, ga.MaxSteps))
		mu.Unlock()
	}
	g, err := New(cfg, &Plugin{
		HookAgentStart: func(ctx context.Context, ga *Agent) { record("start", ga) },
		HookAgentStop:  func(ga *Agent) { record("stop", ga) },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	waitFor(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 1
	})

	ac, _ := g.AgentConfig("x")
	ac.MaxSteps = 9
	if err := g.UpdateAgentConfig("x", ac); err != nil {
		t.Fatalf("UpdateAgentConfig: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"start 0", "stop 0", "start 9", "stop 9"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}
