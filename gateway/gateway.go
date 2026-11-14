package gateway

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
)

type Gateway struct {
	channelsByName map[string]Channel
	plugins        Plugins

	// mu guards the fields below; it is held through a whole config update
	mu     sync.Mutex
	cfg    *GatewayConfig
	agents []*Agent
	runCtx context.Context               // set by Run
	stops  map[string]context.CancelFunc // agent name -> stops that agent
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
// HookAgentStop before Run returns.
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
	}
	return nil
}

func (g *Gateway) startLocked(ga *Agent) error {
	ctx, stop := context.WithCancel(g.runCtx)
	if err := ga.Start(ctx); err != nil {
		stop()
		return fmt.Errorf("gateway: agent %q: %w", ga.Name, err)
	}
	g.stops[ga.Name] = stop
	return nil
}

// stopLocked stops a started agent and waits for the plugins' HookAgentStop.
func (g *Gateway) stopLocked(ga *Agent) {
	stop, ok := g.stops[ga.Name]
	if !ok {
		return
	}
	delete(g.stops, ga.Name)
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
	var out []ModelOption
	for pName, p := range g.cfg.Providers {
		for mName, m := range p.Models {
			out = append(out, ModelOption{Selector: pName + "/" + mName, ContextWindow: m.ContextWindow})
		}
	}
	slices.SortFunc(out, func(a, b ModelOption) int { return strings.Compare(a.Selector, b.Selector) })
	return out
}

// AgentConfig returns agent name's current config entry.
func (g *Gateway) AgentConfig(name string) (GatewayAgentConfig, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ac, ok := g.cfg.Agents[name]
	return ac, ok
}

// UpdateAgentConfig saves ac as agent name's entry in the config file and
// replaces the running agent with one built from it. Turns already running
// on the old agent still finish.
func (g *Gateway) UpdateAgentConfig(name string, ac GatewayAgentConfig) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.agents, func(a *Agent) bool { return a.Name == name })
	if i < 0 {
		return fmt.Errorf("gateway: unknown agent %q", name)
	}
	old := g.agents[i]

	next := *g.cfg
	next.Agents = maps.Clone(g.cfg.Agents)
	next.Agents[name] = ac
	if err := next.Validate(); err != nil {
		return err
	}
	if info, err := os.Stat(ac.Workspace); err != nil || !info.IsDir() {
		return fmt.Errorf("gateway: agent %q: workspace %q is not a directory", name, ac.Workspace)
	}
	ga, err := newGatewayAgent(name, ac, next.Providers, g.plugins, g.channelsByName, old)
	if err != nil {
		return fmt.Errorf("gateway: agent %q: %w", name, err)
	}
	if err := writeAgentConfig(next.path, name, ac); err != nil {
		return err
	}
	g.cfg = &next
	g.agents = slices.Clone(g.agents)
	g.agents[i] = ga

	if g.runCtx == nil {
		return nil
	}
	g.stopLocked(old)
	return g.startLocked(ga)
}
