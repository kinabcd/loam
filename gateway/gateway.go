package gateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/kinabcd/loam/oneshot"
)

type Gateway struct {
	channelsByName map[string]Channel
	plugins        Plugins

	// mu guards the fields below; it is held through a whole config update
	mu     sync.Mutex
	cfg    *GatewayConfig
	agents []*Agent
	runCtx context.Context               // set by Run
	stops  map[string]context.CancelFunc // agent ID -> stops that agent
}

// New builds a Gateway from cfg. It validates the configuration (fail-fast),
// constructs every channel instance via the plugins' ChannelProviders, and
// assembles one *Agent per configured agent.
func New(cfg *GatewayConfig, plugins ...*Plugin) (*Gateway, error) {
	ps := Plugins(plugins)
	providers := ps.ChannelProviders()
	providerByName := make(map[string]ChannelProvider, len(providers))
	for _, p := range providers {
		if _, dup := providerByName[p.Type()]; dup {
			return nil, fmt.Errorf("gateway: duplicate channel provider %q", p.Type())
		}
		providerByName[p.Type()] = p
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	channelsByName := make(map[string]Channel, len(cfg.Channels))
	for name, cc := range cfg.Channels {
		provider, ok := providerByName[cc.Type]
		if !ok {
			return nil, fmt.Errorf("gateway: channel %q: unknown channel type %q", name, cc.Type)
		}
		ch, err := provider.New(name, cc)
		if err != nil {
			return nil, fmt.Errorf("gateway: channel %q: %w", name, err)
		}
		channelsByName[name] = ch
	}

	var agents []*Agent
	for name, ac := range cfg.Agents {
		ga, err := NewGatewayAgent(name, ac, cfg.Providers, ps, channelsByName)
		if err != nil {
			return nil, fmt.Errorf("gateway: agent %q: %w", name, err)
		}
		agents = append(agents, ga)
	}

	return &Gateway{
		channelsByName: channelsByName,
		agents:         agents,
		plugins:        ps,
		cfg:            cfg,
		stops:          make(map[string]context.CancelFunc),
	}, nil
}

func (g *Gateway) Agents() []*Agent {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.agents)
}

// Run blocks until ctx is cancelled. Each agent's Start registers its
// Listen callbacks on the channels it's bound to and fires the plugins'
// HookAgentStart (e.g. the cron Scheduler); every started agent gets
// HookAgentStop, and its background exec jobs are killed, before Run returns.
func (g *Gateway) Run(ctx context.Context) error {
	g.plugins.HookGatewayStart(ctx, g)

	g.mu.Lock()
	g.runCtx = ctx
	for _, ga := range g.agents {
		if err := g.startLocked(ga); err != nil {
			for _, started := range g.agents {
				g.stopLocked(started)
			}
			g.mu.Unlock()
			return err
		}
	}
	g.mu.Unlock()

	<-ctx.Done()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ga := range g.agents {
		g.stopLocked(ga)
		ga.KillJobs()
	}
	return nil
}

func (g *Gateway) startLocked(ga *Agent) error {
	ctx, stop := context.WithCancel(g.runCtx)
	if err := ga.Start(ctx); err != nil {
		stop()
		return fmt.Errorf("gateway: agent %q: %w", ga.ID, err)
	}
	g.stops[ga.ID] = stop
	return nil
}

// stopLocked stops a started agent and waits for the plugins' HookAgentStop.
func (g *Gateway) stopLocked(ga *Agent) {
	stop, ok := g.stops[ga.ID]
	if !ok {
		return
	}
	delete(g.stops, ga.ID)
	stop()
	g.plugins.HookAgentStop(ga)
}

// ModelOption is one model an agent can be set to.
type ModelOption struct {
	Selector      string `json:"selector"` // "<provider>/<model>"
	ContextWindow int    `json:"context_window,omitempty"`
}

// Models lists every model in the config, sorted by selector.
func (g *Gateway) Models() []ModelOption {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.modelsLocked()
}

func (g *Gateway) modelsLocked() []ModelOption {
	var out []ModelOption
	for pName, p := range g.cfg.Providers {
		for mName, m := range p.Models {
			out = append(out, ModelOption{Selector: pName + "/" + mName, ContextWindow: m.ContextWindow})
		}
	}
	slices.SortFunc(out, func(a, b ModelOption) int { return strings.Compare(a.Selector, b.Selector) })
	return out
}

// AgentConfig returns agent id's current config entry.
func (g *Gateway) AgentConfig(id string) (GatewayAgentConfig, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ac, ok := g.cfg.Agents[id]
	return ac, ok
}

// UpdateAgentConfig saves ac as agent id's entry in the config file and
// replaces the running agent with one built from it. Turns already running
// on the old agent still finish.
func (g *Gateway) UpdateAgentConfig(id string, ac GatewayAgentConfig) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.agents, func(a *Agent) bool { return a.ID == id })
	if i < 0 {
		return fmt.Errorf("gateway: unknown agent %q", id)
	}
	next, err := g.withAgentLocked(id, ac)
	if err != nil {
		return err
	}
	ga, err := newGatewayAgent(id, ac, next.Providers, g.plugins, g.channelsByName, g.agents[i])
	if err != nil {
		return fmt.Errorf("gateway: agent %q: %w", id, err)
	}
	if err := writeConfigEntry(next.path, "agents", id, func(e configEntry) error { return e.setAgent(ac) }); err != nil {
		return err
	}
	g.cfg = next
	return g.replaceLocked(map[int]*Agent{i: ga})
}

// AddAgent saves ac as a new agent in the config file under a generated key,
// starts it and returns the key. An empty model becomes the first model of
// the config, and an empty workspace a new directory of the agent's own
// under the user's home.
func (g *Gateway) AddAgent(ac GatewayAgentConfig) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id, err := newAgentID()
	if err != nil {
		return "", err
	}
	if ac.Model == "" {
		models := g.modelsLocked()
		if len(models) == 0 {
			return "", fmt.Errorf("gateway: no model to give the agent: add a provider with a model first")
		}
		ac.Model = models[0].Selector
	}
	if ac.Workspace == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("gateway: finding the default workspace: %w", err)
		}
		ac.Workspace = filepath.Join(home, ".loam", "workspace", id)
		if err := os.MkdirAll(ac.Workspace, 0o755); err != nil {
			return "", fmt.Errorf("gateway: creating workspace: %w", err)
		}
	}
	next, err := g.withAgentLocked(id, ac)
	if err != nil {
		return "", err
	}
	ga, err := NewGatewayAgent(id, ac, next.Providers, g.plugins, g.channelsByName)
	if err != nil {
		return "", fmt.Errorf("gateway: agent %q: %w", id, err)
	}
	if err := writeConfigEntry(next.path, "agents", id, func(e configEntry) error { return e.setAgent(ac) }); err != nil {
		return "", err
	}
	g.cfg = next
	g.agents = append(slices.Clone(g.agents), ga)
	if g.runCtx == nil {
		return id, nil
	}
	return id, g.startLocked(ga)
}

// newAgentID returns a random UUID (version 4).
func newAgentID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("gateway: generating agent key: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// RemoveAgent takes agent id out of the config file, stops it and kills its
// background exec jobs. Its workspace and sessions stay on disk, and turns
// already running still finish.
func (g *Gateway) RemoveAgent(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.agents, func(a *Agent) bool { return a.ID == id })
	if i < 0 {
		return fmt.Errorf("gateway: unknown agent %q", id)
	}
	next := *g.cfg
	next.Agents = maps.Clone(g.cfg.Agents)
	delete(next.Agents, id)
	if err := writeConfigEntry(next.path, "agents", id, nil); err != nil {
		return err
	}
	old := g.agents[i]
	g.cfg = &next
	g.agents = slices.Delete(slices.Clone(g.agents), i, i+1)
	g.stopLocked(old)
	old.KillJobs()
	return nil
}

// withAgentLocked returns a copy of the config with ac as agent id's
// entry, or an error when that config is not valid.
func (g *Gateway) withAgentLocked(id string, ac GatewayAgentConfig) (*GatewayConfig, error) {
	next := *g.cfg
	next.Agents = maps.Clone(g.cfg.Agents)
	if next.Agents == nil {
		next.Agents = make(map[string]GatewayAgentConfig)
	}
	next.Agents[id] = ac
	if err := next.Validate(); err != nil {
		return nil, err
	}
	if info, err := os.Stat(ac.Workspace); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("gateway: agent %q: workspace %q is not a directory", cmp.Or(ac.Name, id), ac.Workspace)
	}
	return &next, nil
}

// replaceLocked swaps in the agents of replacements (index in g.agents ->
// new agent), stopping each old agent before its replacement starts.
func (g *Gateway) replaceLocked(replacements map[int]*Agent) error {
	old := g.agents
	g.agents = slices.Clone(g.agents)
	for i, ga := range replacements {
		g.agents[i] = ga
	}
	if g.runCtx == nil {
		return nil
	}
	var errs []error
	for i, ga := range replacements {
		g.stopLocked(old[i])
		errs = append(errs, g.startLocked(ga))
	}
	return errors.Join(errs...)
}

// Providers returns the providers in the config, by name.
func (g *Gateway) Providers() map[string]oneshot.ProviderConfig {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]oneshot.ProviderConfig, len(g.cfg.Providers))
	for name, pc := range g.cfg.Providers {
		pc.Models = maps.Clone(pc.Models)
		out[name] = pc
	}
	return out
}

// SetProvider saves pc as provider name in the config file, adding it when
// it is new, and replaces the running agents that use it. It fails when an
// agent uses a model that pc no longer has.
func (g *Gateway) SetProvider(name string, pc oneshot.ProviderConfig) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := *g.cfg
	next.Providers = maps.Clone(g.cfg.Providers)
	if next.Providers == nil {
		next.Providers = make(map[string]oneshot.ProviderConfig)
	}
	next.Providers[name] = pc
	if err := validateProvider(name, pc); err != nil {
		return err
	}
	if err := next.Validate(); err != nil {
		return err
	}
	replacements := make(map[int]*Agent)
	for i, old := range g.agents {
		ac := next.Agents[old.ID]
		if providerName, _, _ := strings.Cut(ac.Model, "/"); providerName != name {
			continue
		}
		ga, err := newGatewayAgent(old.ID, ac, next.Providers, g.plugins, g.channelsByName, old)
		if err != nil {
			return fmt.Errorf("gateway: agent %q: %w", old.ID, err)
		}
		replacements[i] = ga
	}
	if err := writeConfigEntry(next.path, "providers", name, func(e configEntry) error { return e.setProvider(pc) }); err != nil {
		return err
	}
	g.cfg = &next
	return g.replaceLocked(replacements)
}

// RemoveProvider takes provider name out of the config file. It fails when
// an agent still uses one of its models.
func (g *Gateway) RemoveProvider(name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.cfg.Providers[name]; !ok {
		return fmt.Errorf("gateway: unknown provider %q", name)
	}
	for id, ac := range g.cfg.Agents {
		if providerName, _, _ := strings.Cut(ac.Model, "/"); providerName == name {
			return fmt.Errorf("gateway: provider %q is used by agent %q", name, cmp.Or(ac.Name, id))
		}
	}
	next := *g.cfg
	next.Providers = maps.Clone(g.cfg.Providers)
	delete(next.Providers, name)
	if err := writeConfigEntry(next.path, "providers", name, nil); err != nil {
		return err
	}
	g.cfg = &next
	return nil
}
