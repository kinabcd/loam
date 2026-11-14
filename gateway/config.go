package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kinabcd/loam/oneshot"
)

// GatewayConfig is the shape of <config_dir>/gateway.json.
type GatewayConfig struct {
	Providers map[string]oneshot.ProviderConfig `json:"providers"`
	Channels  map[string]ChannelConfig          `json:"channels"`
	Agents    map[string]GatewayAgentConfig     `json:"agents"`

	path string // the file the config was loaded from, for saving changes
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

// ResolvedLoamPath returns LoamPath, defaulting to <workspace>/.loam.
func (ac GatewayAgentConfig) ResolvedLoamPath() string {
	if ac.LoamPath != "" {
		return ac.LoamPath
	}
	return filepath.Join(ac.Workspace, ".loam")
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
	cfg.path = path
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
		if ag.Workspace == "" {
			return fmt.Errorf("gateway: agent %q: workspace cannot be empty", name)
		}
		if ag.MaxSteps < 0 {
			return fmt.Errorf("gateway: agent %q: max_steps cannot be negative", name)
		}
		if _, _, err := providerCfg.Resolve(ag.Model); err != nil {
			return fmt.Errorf("gateway: agent %q: %w", name, err)
		}
		for _, chName := range ag.Channels {
			if _, ok := c.Channels[chName]; !ok {
				return fmt.Errorf("gateway: agent %q: unknown channel %q", name, chName)
			}
		}
	}
	return nil
}

// writeAgentConfig replaces agent name's entry in the config file at path
// with ac, keeping the file's other content and unknown fields.
func writeAgentConfig(path, name string, ac GatewayAgentConfig) error {
	if path == "" {
		return fmt.Errorf("gateway: config was not loaded from a file")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("gateway: reading config %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("gateway: reading config %s: %w", path, err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("gateway: parsing config %s: %w", path, err)
	}
	var agents map[string]json.RawMessage
	if raw, ok := root["agents"]; ok {
		if err := json.Unmarshal(raw, &agents); err != nil {
			return fmt.Errorf("gateway: parsing config %s: %w", path, err)
		}
	}
	if agents == nil {
		agents = make(map[string]json.RawMessage)
	}
	var entry map[string]json.RawMessage
	if raw, ok := agents[name]; ok {
		if err := json.Unmarshal(raw, &entry); err != nil {
			return fmt.Errorf("gateway: parsing config %s: %w", path, err)
		}
	}
	if entry == nil {
		entry = make(map[string]json.RawMessage)
	}

	set := func(key string, v any, omit bool) error {
		if omit {
			delete(entry, key)
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		entry[key] = b
		return nil
	}
	for _, f := range []struct {
		key  string
		v    any
		omit bool
	}{
		{"channels", ac.Channels, ac.Channels == nil},
		{"model", ac.Model, false},
		{"workspace", ac.Workspace, false},
		{"loam_path", ac.LoamPath, ac.LoamPath == ""},
		{"max_steps", ac.MaxSteps, ac.MaxSteps == 0},
	} {
		if err := set(f.key, f.v, f.omit); err != nil {
			return fmt.Errorf("gateway: encoding config: %w", err)
		}
	}

	if agents[name], err = json.Marshal(entry); err != nil {
		return fmt.Errorf("gateway: encoding config: %w", err)
	}
	if root["agents"], err = json.Marshal(agents); err != nil {
		return fmt.Errorf("gateway: encoding config: %w", err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return fmt.Errorf("gateway: encoding config: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".gateway-*.json")
	if err != nil {
		return fmt.Errorf("gateway: writing config %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return fmt.Errorf("gateway: writing config %s: %w", path, err)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return fmt.Errorf("gateway: writing config %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("gateway: writing config %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("gateway: writing config %s: %w", path, err)
	}
	return nil
}
