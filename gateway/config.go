package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kinabcd/loam/oneshot"
)

// GatewayConfig is the shape of <config_dir>/gateway.json.
type GatewayConfig struct {
	Providers map[string]oneshot.ProviderConfig `json:"providers"`
	Channels  map[string]ChannelConfig          `json:"channels"`
	Agents    map[string]GatewayAgentConfig     `json:"agents"`
}

type ChannelConfig struct {
	Type           string   `json:"type"` // matched against a ChannelProvider's Type
	Token          string   `json:"token,omitempty"`
	AllowedChatIDs []string `json:"allowed_chat_ids,omitempty"`
}

type GatewayAgentConfig struct {
	Channels  []string `json:"channels"`
	Model     string   `json:"model"`
	Workspace string   `json:"workspace"`
	LoamPath  string   `json:"loam_path,omitempty"`
	MaxSteps  int      `json:"max_steps,omitempty"`
}

func LoadConfig(path string) (*GatewayConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gateway: reading config %s: %w", path, err)
	}
	var cfg GatewayConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("gateway: parsing config %s: %w", path, err)
	}
	return &cfg, nil
}

func (c *GatewayConfig) Validate() error {
	providerCfg := oneshot.Config{Providers: c.Providers}
	for name := range c.Channels {
		if name == "" {
			return fmt.Errorf("gateway: channel name cannot be empty")
		}
	}
	for name, ag := range c.Agents {
		if name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("gateway: agent name %q must be non-empty and not contain '/'", name)
		}
		if _, _, err := providerCfg.Resolve(ag.Model); err != nil {
			return fmt.Errorf("gateway: agent %q: %w", name, err)
		}
		if len(ag.Channels) == 0 {
			return fmt.Errorf("gateway: agent %q: no channels bound", name)
		}
		for _, chName := range ag.Channels {
			if _, ok := c.Channels[chName]; !ok {
				return fmt.Errorf("gateway: agent %q: unknown channel %q", name, chName)
			}
		}
	}
	return nil
}
