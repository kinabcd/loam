package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/kinabcd/loam/oneshot"
	"github.com/kinabcd/loam/plugins/session"
)

type Gateway struct {
	channelsByName map[string]Channel
	agents         []*Agent
	plugins        Plugins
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
		ga, err := newGatewayAgent(name, ac, cfg.Providers, ps, channelsByName)
		if err != nil {
			return nil, fmt.Errorf("gateway: agent %q: %w", name, err)
		}
		agents = append(agents, ga)
	}

	return &Gateway{
		channelsByName: channelsByName,
		agents:         agents,
		plugins:        ps,
	}, nil
}

func newGatewayAgent(name string, ac GatewayAgentConfig, providers map[string]oneshot.ProviderConfig, plugins Plugins, channelsByName map[string]Channel) (*Agent, error) {
	providerCfg := oneshot.Config{Providers: providers}
	p, m, err := providerCfg.Resolve(ac.Model)
	if err != nil {
		return nil, err
	}
	model, err := oneshot.BuildModel(p, m.ID)
	if err != nil {
		return nil, err
	}

	loamPath := ac.LoamPath
	if loamPath == "" {
		loamPath = filepath.Join(ac.Workspace, ".loam")
	}

	store, err := session.NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		return nil, err
	}
	sessions, err := NewSessionRouter(loamPath)
	if err != nil {
		return nil, err
	}

	return &Agent{
		Name:           name,
		Channels:       ac.Channels,
		Workspace:      ac.Workspace,
		LoamPath:       loamPath,
		Model:          model,
		ExtraOptions:   oneshot.BuildExtraOptions(m),
		ContextWindow:  m.ContextWindow,
		MaxSteps:       ac.MaxSteps,
		Store:          store,
		Sessions:       sessions,
		Plugins:        plugins,
		channelsByName: channelsByName,
		locks:          make(map[string]*sync.Mutex),
	}, nil
}

func (g *Gateway) Agents() []*Agent {
	return g.agents
}

// Run blocks until ctx is cancelled. Each agent's Start registers its
// Listen callbacks on the channels it's bound to and fires the plugins'
// HookAgentStart (e.g. the cron Scheduler).
func (g *Gateway) Run(ctx context.Context) error {
	g.plugins.HookGatewayStart(ctx, g)

	for _, ga := range g.agents {
		if err := ga.Start(ctx); err != nil {
			return fmt.Errorf("gateway: agent %q: %w", ga.Name, err)
		}
	}

	<-ctx.Done()
	return nil
}
