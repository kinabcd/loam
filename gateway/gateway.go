package gateway

import (
	"context"
	"fmt"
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
