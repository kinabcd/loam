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

func TestGatewayConfigValidateAgentKey(t *testing.T) {
	for _, key := range []string{"", "a/b"} {
		cfg := writeGatewayConfig(t, sampleGatewayConfig)
		cfg.Agents[key] = cfg.Agents["assistant"]
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "agent key") {
			t.Fatalf("key %q: expected agent key error, got %v", key, err)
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
	if ga.Store == old.Store || ga.shared != old.shared {
		t.Fatal("want a new store for the new loam path and shared state")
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

func TestAddAndRemoveAgent(t *testing.T) {
	workspace := t.TempDir()
	cfg := writeGatewayConfig(t, `{
  "providers": {"p": {"type": "openai-compat", "base_url": "http://127.0.0.1:0", "models": {"a": {"id": "a"}}}},
  "agents": {"x": {"model": "p/a", "workspace": "`+workspace+`"}}
}`)
	var mu sync.Mutex
	var events []string
	record := func(ev string, ga *Agent) {
		mu.Lock()
		events = append(events, ev+" "+ga.Name)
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
	defer cancel()
	go g.Run(ctx)
	waitFor(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) == 1
	})

	if _, err := g.AddAgent(GatewayAgentConfig{Model: "p/a", Workspace: filepath.Join(workspace, "missing")}); err == nil {
		t.Fatal("missing workspace: want error")
	}
	if _, err := g.AddAgent(GatewayAgentConfig{Model: "p/nope", Workspace: workspace}); err == nil {
		t.Fatal("unknown model: want error")
	}

	// the defaults: the first model and a workspace of the agent's own
	home := t.TempDir()
	t.Setenv("HOME", home)
	id, err := g.AddAgent(GatewayAgentConfig{Name: "y"})
	if err != nil {
		t.Fatalf("AddAgent: %v", err)
	}
	if len(id) != 36 || id[14] != '4' {
		t.Fatalf("key %q is not a UUIDv4", id)
	}
	if len(g.Agents()) != 2 {
		t.Fatalf("agents: %d, want 2", len(g.Agents()))
	}
	added := g.Agents()[1]
	wantWorkspace := filepath.Join(home, ".loam", "workspace", id)
	if added.ID != id || added.Name != "y" || added.Workspace != wantWorkspace {
		t.Fatalf("added agent: id=%q name=%q workspace=%q", added.ID, added.Name, added.Workspace)
	}
	if info, err := os.Stat(wantWorkspace); err != nil || !info.IsDir() {
		t.Fatalf("default workspace was not created: %v", err)
	}
	reloaded, err := LoadConfig(cfg.path)
	if err != nil || reloaded.Agents[id].Name != "y" || reloaded.Agents[id].Model != "p/a" {
		t.Fatalf("reload after add: %v %+v", err, reloaded)
	}

	// the name can change; the key stays
	ac, _ := g.AgentConfig(id)
	ac.Name = "z"
	if err := g.UpdateAgentConfig(id, ac); err != nil {
		t.Fatalf("UpdateAgentConfig: %v", err)
	}
	if renamed := g.Agents()[1]; renamed.ID != id || renamed.Name != "z" {
		t.Fatalf("renamed agent: id=%q name=%q", renamed.ID, renamed.Name)
	}

	if err := g.RemoveAgent("nope"); err == nil {
		t.Fatal("unknown agent: want error")
	}
	if err := g.RemoveAgent(id); err != nil {
		t.Fatalf("RemoveAgent: %v", err)
	}
	if agents := g.Agents(); len(agents) != 1 || agents[0].ID != "x" {
		t.Fatalf("agents after remove: %+v", agents)
	}
	if reloaded, err = LoadConfig(cfg.path); err != nil || len(reloaded.Agents) != 1 {
		t.Fatalf("reload after remove: %v %+v", err, reloaded)
	}
	if _, err := os.Stat(wantWorkspace); err != nil {
		t.Fatalf("removing the agent removed its workspace: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"start x", "start y", "stop y", "start z", "stop z"}; !slices.Equal(events, want) {
		t.Fatalf("events: %v, want %v", events, want)
	}
}

func TestSetAndRemoveProvider(t *testing.T) {
	workspace := t.TempDir()
	cfg := writeGatewayConfig(t, `{
  "providers": {"p": {"type": "openai-compat", "base_url": "http://127.0.0.1:0", "api_key": "k", "extra": "keep", "models": {
    "a": {"id": "model-a", "context_window": 1000, "extra": "keep"},
    "b": {"id": "model-b"}
  }}},
  "agents": {"x": {"model": "p/a", "workspace": "`+workspace+`"}}
}`)
	g, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	old := g.Agents()[0]

	pc := g.Providers()["p"]
	pc.APIKey = ""
	pc.Models = map[string]oneshot.ModelConfig{"a": {ID: "model-a2", ContextWindow: 3000}}
	if err := g.SetProvider("p", pc); err != nil {
		t.Fatalf("SetProvider: %v", err)
	}
	ga := g.Agents()[0]
	if ga == old || ga.Model.ModelID() != "model-a2" || ga.ContextWindow != 3000 {
		t.Fatalf("agent not rebuilt from the new provider: %+v", ga)
	}
	data, err := os.ReadFile(cfg.path)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Providers map[string]struct {
			Extra  string                    `json:"extra"`
			APIKey *string                   `json:"api_key"`
			Models map[string]map[string]any `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("saved config is not JSON: %v\n%s", err, data)
	}
	p := saved.Providers["p"]
	if p.Extra != "keep" || p.APIKey != nil || len(p.Models) != 1 || p.Models["a"]["extra"] != "keep" || p.Models["a"]["id"] != "model-a2" {
		t.Fatalf("saved provider: %s", data)
	}

	// a model an agent uses cannot go away
	pc.Models = map[string]oneshot.ModelConfig{"c": {ID: "model-c"}}
	if err := g.SetProvider("p", pc); err == nil {
		t.Fatal("removing a model in use: want error")
	}
	for name, bad := range map[string]oneshot.ProviderConfig{
		"q":   {Type: "nope"},
		"q/r": {Type: "anthropic"},
		"s":   {Type: "anthropic", Models: map[string]oneshot.ModelConfig{"m": {}}},
	} {
		if err := g.SetProvider(name, bad); err == nil {
			t.Fatalf("provider %q %+v: want error", name, bad)
		}
	}
	if g.Agents()[0] != ga || len(g.Providers()) != 1 {
		t.Fatal("failed updates changed the gateway")
	}

	if err := g.SetProvider("q", oneshot.ProviderConfig{Type: "anthropic"}); err != nil {
		t.Fatalf("SetProvider new: %v", err)
	}
	if err := g.RemoveProvider("p"); err == nil {
		t.Fatal("removing a provider in use: want error")
	}
	if err := g.RemoveProvider("q"); err != nil {
		t.Fatalf("RemoveProvider: %v", err)
	}
	reloaded, err := LoadConfig(cfg.path)
	if err != nil || len(reloaded.Providers) != 1 {
		t.Fatalf("reload: %v %+v", err, reloaded)
	}
}

func TestLoadConfigCreatesMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "gateway.json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(cfg.Agents) != 0 || len(cfg.Providers) != 0 || len(cfg.Channels) != 0 {
		t.Fatalf("expected empty config, got %+v", cfg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config file not created: %v", err)
	}
}
