package oneshot

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/zendev-sh/goai/provider"
	"github.com/zendev-sh/goai/provider/anthropic"
	"github.com/zendev-sh/goai/provider/compat"
	"github.com/zendev-sh/goai/provider/google"
	"github.com/zendev-sh/goai/provider/openai"
)

// Config is the top-level shape of <config_dir>/config.json.
type Config struct {
	Model     string                    `json:"model"`
	MaxSteps  int                       `json:"max_steps"`
	Providers map[string]ProviderConfig `json:"providers"`
}

// ProviderConfig configures a single named provider entry.
type ProviderConfig struct {
	Type    string                 `json:"type"`
	BaseURL string                 `json:"base_url"`
	APIKey  string                 `json:"api_key"`
	Models  map[string]ModelConfig `json:"models"`
	// ResponseTimeout is how many seconds a response may take to start;
	// 0 means DefaultResponseTimeout.
	ResponseTimeout int `json:"response_timeout,omitempty"`
	// IdleTimeout is how many seconds a started response may go without
	// output; 0 means DefaultIdleTimeout.
	IdleTimeout int `json:"idle_timeout,omitempty"`
}

// ModelConfig configures a single named model under a provider.
type ModelConfig struct {
	ID              string          `json:"id"`
	Temperature     *float64        `json:"temperature,omitempty"`
	TopP            *float64        `json:"top_p,omitempty"`
	MaxOutputTokens *int            `json:"max_output_tokens,omitempty"`
	Thinking        *ThinkingConfig `json:"thinking,omitempty"`
	ContextWindow   int             `json:"context_window,omitempty"`
	// MaxImages is how many images of the history are sent; older ones are
	// left out. 0 means all.
	MaxImages int `json:"max_images,omitempty"`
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
		return nil, fmt.Errorf("oneshot: reading config %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("oneshot: parsing config %s: %w", path, err)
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
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf(`oneshot: no model selected: set "model" in config.json or pass -model`)
	}
	providerKey, modelKey, ok := strings.Cut(sel, "/")
	if !ok {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf("oneshot: invalid model selector %q: expected <provider>/<model>", sel)
	}
	p, ok := c.Providers[providerKey]
	if !ok {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf("oneshot: unknown provider %q", providerKey)
	}
	m, ok := p.Models[modelKey]
	if !ok {
		return ProviderConfig{}, ModelConfig{}, fmt.Errorf("oneshot: unknown model %q for provider %q", modelKey, providerKey)
	}
	return p, m, nil
}

// BuildModel constructs the goai provider.LanguageModel for p, using modelID
// as the actual model identifier sent to the provider. Its calls fail when
// the provider stops answering for longer than p's timeouts.
func BuildModel(p ProviderConfig, modelID string) (provider.LanguageModel, error) {
	model, err := buildModel(p, modelID)
	if err != nil {
		return nil, err
	}
	return &timeoutModel{LanguageModel: model, response: p.responseTimeout(), idle: p.idleTimeout()}, nil
}

func buildModel(p ProviderConfig, modelID string) (provider.LanguageModel, error) {
	switch p.Type {
	case "anthropic":
		return anthropic.Chat(modelID, anthropicOpts(p)...), nil
	case "openai":
		return openai.Chat(modelID, openaiOpts(p)...), nil
	case "google":
		return google.Chat(modelID, googleOpts(p)...), nil
	case "openai-compat":
		if p.BaseURL == "" {
			return nil, fmt.Errorf("oneshot: provider type %q requires base_url", p.Type)
		}
		return compat.Chat(modelID, compatOpts(p)...), nil
	default:
		return nil, fmt.Errorf("oneshot: unknown provider type %q", p.Type)
	}
}

func anthropicOpts(p ProviderConfig) []anthropic.Option {
	opts := []anthropic.Option{anthropic.WithHTTPClient(httpClient(p.responseTimeout()))}
	if p.BaseURL != "" {
		opts = append(opts, anthropic.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, anthropic.WithAPIKey(p.APIKey))
	}
	return opts
}

func openaiOpts(p ProviderConfig) []openai.Option {
	opts := []openai.Option{openai.WithHTTPClient(httpClient(p.responseTimeout()))}
	if p.BaseURL != "" {
		opts = append(opts, openai.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, openai.WithAPIKey(p.APIKey))
	}
	return opts
}

func googleOpts(p ProviderConfig) []google.Option {
	opts := []google.Option{google.WithHTTPClient(httpClient(p.responseTimeout()))}
	if p.BaseURL != "" {
		opts = append(opts, google.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, google.WithAPIKey(p.APIKey))
	}
	return opts
}

func compatOpts(p ProviderConfig) []compat.Option {
	opts := []compat.Option{compat.WithHTTPClient(httpClient(p.responseTimeout()))}
	if p.BaseURL != "" {
		opts = append(opts, compat.WithBaseURL(p.BaseURL))
	}
	if p.APIKey != "" {
		opts = append(opts, compat.WithAPIKey(p.APIKey))
	}
	return opts
}

// BuildParams converts the generation-parameter fields of m into a
// provider.GenerateParams. Unset fields contribute nothing, leaving the LLM
// server's own defaults in effect. Prompt caching is turned on for providers
// that need it requested explicitly.
func BuildParams(pc ProviderConfig, m ModelConfig) provider.GenerateParams {
	var p provider.GenerateParams
	// other providers cache prefixes on their own, and openai-compat warns on
	// every request when it is set
	p.PromptCaching = pc.Type == "anthropic"
	if m.Temperature != nil {
		p.Temperature = m.Temperature
	}
	if m.TopP != nil {
		p.TopP = m.TopP
	}
	if m.MaxOutputTokens != nil {
		p.MaxOutputTokens = *m.MaxOutputTokens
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
		p.ProviderOptions = map[string]any{"thinking": thinking}
	}
	return p
}
