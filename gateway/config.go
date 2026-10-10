package gateway

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/kinabcd/loam/oneshot"
)

// GatewayConfig is the shape of <config_dir>/gateway.json (see
// specs/gateway.md 4).
type GatewayConfig struct {
	Providers map[string]oneshot.ProviderConfig `json:"providers"`
	Channels  map[string]ChannelConfig        `json:"channels"`
	Agents    map[string]GatewayAgentConfig   `json:"agents"`
}

// ChannelConfig configures a single named channel instance.
type ChannelConfig struct {
	Type           string   `json:"type"` // matched against a ChannelProvider's Name
	Token          string   `json:"token,omitempty"`
	AllowedChatIDs []string `json:"allowed_chat_ids,omitempty"`
}

// GatewayAgentConfig configures a single named agent.
type GatewayAgentConfig struct {
	Channels  []string `json:"channels"`
	Model     string   `json:"model"`
	Workspace string   `json:"workspace"`
	LoamPath  string   `json:"loam_path,omitempty"`
	MaxSteps  int      `json:"max_steps,omitempty"`
}

// LoadConfig reads and parses the gateway config file at path.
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

// Validate checks that every agent's model resolves against Providers and
// every channel name an agent references exists in Channels. It fails fast
// on the first problem found (see specs/gateway.md 4: "任何一項失敗就直接
// fail-fast 退出，不嘗試部分啟動").
func (c *GatewayConfig) Validate() error {
	providerCfg := oneshot.Config{Providers: c.Providers}
	for name, ag := range c.Agents {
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
