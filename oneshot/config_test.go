package oneshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) *Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return cfg
}

const sampleConfig = `{
  "model": "anthropic-main/sonnet",
  "max_steps": 42,
  "providers": {
    "anthropic-main": {
      "type": "anthropic",
      "models": {
        "sonnet": { "id": "claude-sonnet-4-20260101", "context_window": 200000 },
        "haiku": { "id": "claude-haiku-3-5-20241022" }
      }
    },
    "loquat-compat": {
      "type": "openai-compat",
      "base_url": "https://example.test/v1",
      "api_key": "secret",
      "models": {
        "default": { "id": "some-model" }
      }
    }
  }
}`

func TestConfigResolveDefaultModel(t *testing.T) {
	cfg := writeConfig(t, sampleConfig)
	p, m, err := cfg.Resolve("")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if p.Type != "anthropic" || m.ID != "claude-sonnet-4-20260101" {
		t.Fatalf("unexpected resolve result: %+v %+v", p, m)
	}
}

func TestConfigResolveOverride(t *testing.T) {
	cfg := writeConfig(t, sampleConfig)
	p, m, err := cfg.Resolve("anthropic-main/haiku")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if p.Type != "anthropic" || m.ID != "claude-haiku-3-5-20241022" {
		t.Fatalf("unexpected resolve result: %+v %+v", p, m)
	}
}

func TestConfigResolveUnknownProvider(t *testing.T) {
	cfg := writeConfig(t, sampleConfig)
	if _, _, err := cfg.Resolve("nope/sonnet"); err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("expected unknown provider error, got %v", err)
	}
}

func TestConfigResolveUnknownModel(t *testing.T) {
	cfg := writeConfig(t, sampleConfig)
	if _, _, err := cfg.Resolve("anthropic-main/nope"); err == nil || !strings.Contains(err.Error(), "unknown model") {
		t.Fatalf("expected unknown model error, got %v", err)
	}
}

func TestConfigResolveInvalidSelector(t *testing.T) {
	cfg := writeConfig(t, sampleConfig)
	if _, _, err := cfg.Resolve("no-slash-here"); err == nil || !strings.Contains(err.Error(), "expected <provider>/<model>") {
		t.Fatalf("expected invalid selector error, got %v", err)
	}
}

func TestConfigResolveNoModelSelected(t *testing.T) {
	cfg := &Config{}
	if _, _, err := cfg.Resolve(""); err == nil || !strings.Contains(err.Error(), "no model selected") {
		t.Fatalf("expected no model selected error, got %v", err)
	}
}

func TestBuildModelOpenAICompatRequiresBaseURL(t *testing.T) {
	_, err := BuildModel(ProviderConfig{Type: "openai-compat"}, "some-model")
	if err == nil || !strings.Contains(err.Error(), "base_url") {
		t.Fatalf("expected base_url required error, got %v", err)
	}
}

func TestBuildModelUnknownType(t *testing.T) {
	_, err := BuildModel(ProviderConfig{Type: "nope"}, "m")
	if err == nil || !strings.Contains(err.Error(), "unknown provider type") {
		t.Fatalf("expected unknown provider type error, got %v", err)
	}
}

func TestBuildModelKnownTypesSucceed(t *testing.T) {
	cfg := writeConfig(t, sampleConfig)
	for _, sel := range []string{"anthropic-main/sonnet", "loquat-compat/default"} {
		p, m, err := cfg.Resolve(sel)
		if err != nil {
			t.Fatalf("Resolve(%s): %v", sel, err)
		}
		if _, err := BuildModel(p, m.ID); err != nil {
			t.Fatalf("BuildModel(%s): %v", sel, err)
		}
	}
}

func TestBuildExtraOptionsOnlyIncludesSetFields(t *testing.T) {
	if got := len(BuildExtraOptions(ModelConfig{ID: "m"})); got != 0 {
		t.Fatalf("expected no options for a bare ModelConfig, got %d", got)
	}

	temp := 0.5
	opts := BuildExtraOptions(ModelConfig{ID: "m", Temperature: &temp})
	if len(opts) != 1 {
		t.Fatalf("expected exactly one option for Temperature, got %d", len(opts))
	}

	opts = BuildExtraOptions(ModelConfig{ID: "m", Thinking: &ThinkingConfig{Enabled: true, BudgetTokens: 1024}})
	if len(opts) != 1 {
		t.Fatalf("expected exactly one option for Thinking, got %d", len(opts))
	}
}
