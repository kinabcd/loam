package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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
	Name      string   `json:"name,omitempty"` // shown to users; the agent's key when empty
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

// LoadConfig reads the config file at path, creating an empty one when it
// does not exist.
func LoadConfig(path string) (*GatewayConfig, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		data = []byte("{}\n")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("gateway: creating config %s: %w", path, err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return nil, fmt.Errorf("gateway: creating config %s: %w", path, err)
		}
		slog.Info("gateway: created empty config", "path", path)
	} else if err != nil {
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
			return fmt.Errorf("gateway: agent key %q must be non-empty and not contain '/'", name)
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

// validateProvider checks provider name's own settings: its name, that its
// type can build a model, and its models' names and values.
func validateProvider(name string, pc oneshot.ProviderConfig) error {
	if name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("gateway: provider name %q must be non-empty and not contain '/'", name)
	}
	if _, err := oneshot.BuildModel(pc, "validate"); err != nil {
		return fmt.Errorf("gateway: provider %q: %w", name, err)
	}
	for mName, m := range pc.Models {
		if mName == "" {
			return fmt.Errorf("gateway: provider %q: model name cannot be empty", name)
		}
		if m.ID == "" {
			return fmt.Errorf("gateway: provider %q: model %q: id cannot be empty", name, mName)
		}
		if m.ContextWindow < 0 {
			return fmt.Errorf("gateway: provider %q: model %q: context_window cannot be negative", name, mName)
		}
		if m.MaxImages < 0 {
			return fmt.Errorf("gateway: provider %q: model %q: max_images cannot be negative", name, mName)
		}
	}
	return nil
}

// configEntry is one named entry of a config file section, kept as raw
// fields so that the ones this package does not know survive a rewrite.
type configEntry map[string]json.RawMessage

func parseEntry(raw json.RawMessage) (configEntry, error) {
	entry := configEntry{}
	if len(raw) == 0 {
		return entry, nil
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return nil, err
	}
	if entry == nil {
		entry = configEntry{}
	}
	return entry, nil
}

// set stores v under key, or removes key when omit is set.
func (e configEntry) set(key string, v any, omit bool) error {
	if omit {
		delete(e, key)
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	e[key] = b
	return nil
}

func (e configEntry) setAgent(ac GatewayAgentConfig) error {
	return errors.Join(
		e.set("name", ac.Name, ac.Name == ""),
		e.set("channels", ac.Channels, ac.Channels == nil),
		e.set("model", ac.Model, false),
		e.set("workspace", ac.Workspace, false),
		e.set("loam_path", ac.LoamPath, ac.LoamPath == ""),
		e.set("max_steps", ac.MaxSteps, ac.MaxSteps == 0),
	)
}

func (e configEntry) setModel(m oneshot.ModelConfig) error {
	return errors.Join(
		e.set("id", m.ID, false),
		e.set("temperature", m.Temperature, m.Temperature == nil),
		e.set("top_p", m.TopP, m.TopP == nil),
		e.set("max_output_tokens", m.MaxOutputTokens, m.MaxOutputTokens == nil),
		e.set("thinking", m.Thinking, m.Thinking == nil),
		e.set("context_window", m.ContextWindow, m.ContextWindow == 0),
		e.set("max_images", m.MaxImages, m.MaxImages == 0),
	)
}

// setProvider replaces the provider's fields and its set of models.
func (e configEntry) setProvider(pc oneshot.ProviderConfig) error {
	old, err := parseEntry(e["models"])
	if err != nil {
		return err
	}
	models := configEntry{}
	for name, m := range pc.Models {
		entry, err := parseEntry(old[name])
		if err != nil {
			return err
		}
		if err := entry.setModel(m); err != nil {
			return err
		}
		if err := models.set(name, entry, false); err != nil {
			return err
		}
	}
	return errors.Join(
		e.set("type", pc.Type, false),
		e.set("base_url", pc.BaseURL, pc.BaseURL == ""),
		e.set("api_key", pc.APIKey, pc.APIKey == ""),
		e.set("models", models, false),
		e.set("response_timeout", pc.ResponseTimeout, pc.ResponseTimeout == 0),
		e.set("idle_timeout", pc.IdleTimeout, pc.IdleTimeout == 0),
	)
}

// writeConfigEntry rewrites one entry of a section ("agents", "providers") in
// the config file at path, keeping the file's other content and unknown
// fields.
//   - edit: changes the entry in place; nil removes the entry
func writeConfigEntry(path, section, name string, edit func(configEntry) error) error {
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
	root, err := parseEntry(data)
	if err != nil {
		return fmt.Errorf("gateway: parsing config %s: %w", path, err)
	}
	entries, err := parseEntry(root[section])
	if err != nil {
		return fmt.Errorf("gateway: parsing config %s: %w", path, err)
	}
	if edit == nil {
		delete(entries, name)
	} else {
		entry, err := parseEntry(entries[name])
		if err != nil {
			return fmt.Errorf("gateway: parsing config %s: %w", path, err)
		}
		if err := edit(entry); err != nil {
			return fmt.Errorf("gateway: encoding config: %w", err)
		}
		if err := entries.set(name, entry, false); err != nil {
			return fmt.Errorf("gateway: encoding config: %w", err)
		}
	}
	if err := root.set(section, entries, false); err != nil {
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
