package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "no channels") {
		t.Fatalf("expected no-channels error, got %v", err)
	}
}

// sanity check that GatewayConfig.Providers really is the same type as
// oneshot.Config.Providers.
var _ map[string]oneshot.ProviderConfig = GatewayConfig{}.Providers
