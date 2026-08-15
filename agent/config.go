package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
	"github.com/zendev-sh/goai/provider/anthropic"
	"github.com/zendev-sh/goai/provider/compat"
	"github.com/zendev-sh/goai/provider/google"
	"github.com/zendev-sh/goai/provider/openai"
)

// DefaultContextWindow is used for Session compaction (see 4.2) when a
// model's ContextWindow is not configured.
const DefaultContextWindow = 64000

// DefaultMaxSteps is used for Agent.MaxSteps when Config.MaxSteps is not set.
const DefaultMaxSteps = 100

// Config is the top-level shape of <config_dir>/config.json (see spec 6.2).
type Config struct {
	Model     string                    `json:"model"`
	MaxSteps  int                       `json:"max_steps"`
	Providers map[string]ProviderConfig `json:"providers"`
}

// ProviderConfig configures a single named provider entry (see spec 6.4).
type ProviderConfig struct {
	Type    string                 `json:"type"`
	BaseURL string                 `json:"base_url"`
	APIKey  string                 `json:"api_key"`
	Models  map[string]ModelConfig `json:"models"`
}

// ModelConfig configures a single named model under a provider (see spec 6.4).
type ModelConfig struct {
	ID              string          `json:"id"`
	Temperature     *float64        `json:"temperature,omitempty"`
	TopP            *float64        `json:"top_p,omitempty"`
	MaxOutputTokens *int            `json:"max_output_tokens,omitempty"`
	Thinking        *ThinkingConfig `json:"thinking,omitempty"`
	ContextWindow   int             `json:"context_window,omitempty"`
}

// ThinkingConfig is the Anthropic-specific extended-thinking configuration.
type ThinkingConfig struct {
	Enabled      bool `json:"enabled"`
	BudgetTokens int  `json:"budget_tokens"`
}

// LoadConfig reads and parses the config file at path.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("agent: reading config %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("agent: parsing config %s: %w", path, err)
	}
	return &cfg, nil
}

// Resolve picks the provider+model to use: modelOverride (from -model), if
// non-empty, wins over Config.Model. The selector must be "<provider
// key>/<model key>", matching Config.Providers[...].Models[...].
func (c *Config) Resolve(modelOverride string) (ProviderConfig, ModelConfig, error) {
	sel := c.Model
	if modelOverride != "" {
		sel = modelOverride
	}
	if sel == "" {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf(`agent: no model selected: set "model" in config.json or pass -model`)
	}
	providerKey, modelKey, ok := strings.Cut(sel, "/")
	if !ok {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf("agent: invalid model selector %q: expected <provider>/<model>", sel)
	}
	p, ok := c.Providers[providerKey]
	if !ok {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf("agent: unknown provider %q", providerKey)
	}
	m, ok := p.Models[modelKey]
	if !ok {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf("agent: unknown model %q for provider %q", modelKey, providerKey)
	}
	return p, m, nil
}

// BuildModel constructs the goai provider.LanguageModel for p, using modelID
// as the actual model identifier sent to the provider (see spec 6.4).
func BuildModel(p ProviderConfig, modelID string) (provider.LanguageModel, error) {
	switch p.Type {
	case "anthropic":
		return anthropic.Chat(modelID, anthropicOpts(p)...), nil
	case "openai":
		return openai.Chat(modelID, openaiOpts(p)...), nil
	case "google":
		return google.Chat(modelID, googleOpts(p)...), nil
	case "openai-compat":
		if p.BaseURL == "" {
			return nil, fmt.Errorf("agent: provider type %q requires base_url", p.Type)
		}
		return compat.Chat(modelID, compatOpts(p)...), nil
	default:
		return nil, fmt.Errorf("agent: unknown provider type %q", p.Type)
	}
}

func anthropicOpts(p ProviderConfig) []anthropic.Option {
	var opts []anthropic.Option
	if p.BaseURL != "" {
		opts = append(opts, anthropic.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, anthropic.WithAPIKey(p.APIKey))
	}
	return opts
}

func openaiOpts(p ProviderConfig) []openai.Option {
	var opts []openai.Option
	if p.BaseURL != "" {
		opts = append(opts, openai.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, openai.WithAPIKey(p.APIKey))
	}
	return opts
}

func googleOpts(p ProviderConfig) []google.Option {
	var opts []google.Option
	if p.BaseURL != "" {
		opts = append(opts, google.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, google.WithAPIKey(p.APIKey))
	}
	return opts
}

func compatOpts(p ProviderConfig) []compat.Option {
	var opts []compat.Option
	if p.BaseURL != "" {
		opts = append(opts, compat.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, compat.WithAPIKey(p.APIKey))
	}
	return opts
}

// BuildExtraOptions converts the generation-parameter fields of m into
// goai.Option values, one per explicitly-set field (see spec 6.5). Unset
// fields contribute nothing, leaving the LLM server's own defaults in effect.
func BuildExtraOptions(m ModelConfig) []goai.Option {
	var opts []goai.Option
	if m.Temperature != nil {
		opts = append(opts, goai.WithTemperature(*m.Temperature))
	}
	if m.TopP != nil {
		opts = append(opts, goai.WithTopP(*m.TopP))
	}
	if m.MaxOutputTokens != nil {
		opts = append(opts, goai.WithMaxOutputTokens(*m.MaxOutputTokens))
	}
	if m.Thinking != nil {
		thinkingType := "disabled"
		if m.Thinking.Enabled {
			thinkingType = "enabled"
		}
		thinking := map[string]any{"type": thinkingType}
		if m.Thinking.BudgetTokens > 0 {
			thinking["budgetTokens"] = m.Thinking.BudgetTokens
		}
		opts = append(opts, goai.WithProviderOptions(map[string]any{"thinking": thinking}))
	}
	return opts
}
