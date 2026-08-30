package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"

	agentpkg "github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/channels"
)

// defaultCronInterval is how often each Agent's Scheduler checks for due
// cron jobs (see specs/gateway.md 7.2).
const defaultCronInterval = 20 * time.Second

// Agent is the runtime wrapper around one gateway.json agent entry: its
// resolved model, the channels it's bound to, and its own Store,
// SessionRouter, CronStore and Scheduler (see specs/gateway.md 2, 8).
type Agent struct {
	Name          string
	Config        GatewayAgentConfig
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	ExtraOptions  []goai.Option
	ContextWindow int

	Store     *agentpkg.Store
	Sessions  *SessionRouter
	Cron      *CronStore
	Scheduler *Scheduler
}

// newAgent builds a fresh *agent.Agent bound to session, wiring up the same
// plugin set cmd/loam/main.go uses for the CLI, plus the cron tools (see
// specs/gateway.md 6 step 3).
func (a *Agent) newAgent(session *agentpkg.Session) (*agentpkg.Agent, error) {
	ag, err := agentpkg.New(agentpkg.AgentConfig{
		Name:          a.Name,
		Workspace:     a.Workspace,
		LoamPath:      a.LoamPath,
		Model:         a.Model,
		ExtraOptions:  a.ExtraOptions,
		ContextWindow: a.ContextWindow,
		MaxSteps:      a.Config.MaxSteps,
		Plugins: []*agentpkg.Plugin{
			agentpkg.NewAgentsMdPlugin(a.Workspace),
			agentpkg.NewSoulPlugin(a.LoamPath),
			agentpkg.NewSkillsPlugin(a.Workspace, a.LoamPath),
			agentpkg.NewExecPlugin(a.Workspace),
			agentpkg.NewFsPlugin(a.Workspace),
			agentpkg.NewSearchPlugin(a.Workspace),
			NewCronPlugin(a.Cron),
		},
	})
	if err != nil {
		return nil, err
	}
	ag.Plugins = append(ag.Plugins,
		agentpkg.NewSessionPlugin(ag, a.LoamPath, session.ID),
		agentpkg.NewMemoryPlugin(ag, a.Workspace, a.LoamPath),
	)
	return ag, nil
}

// Gateway owns every configured channel instance and agent, and runs until
// its context is cancelled (see specs/gateway.md 8).
type Gateway struct {
	channelsByName map[string]channels.Channel
	agents         []*Agent
	router         *Router
}

// New builds a Gateway from cfg. It validates the configuration (fail-fast,
// see specs/gateway.md 4), constructs every channel instance, and assembles
// one *Agent per configured agent.
func New(cfg *GatewayConfig) (*Gateway, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	channelsByName := make(map[string]channels.Channel, len(cfg.Channels))
	for name, cc := range cfg.Channels {
		ch, err := buildChannel(name, cc)
		if err != nil {
			return nil, fmt.Errorf("gateway: channel %q: %w", name, err)
		}
		channelsByName[name] = ch
	}

	var agents []*Agent
	agentsByChannel := make(map[string][]*Agent)
	for name, ac := range cfg.Agents {
		ga, err := newGatewayAgent(name, ac, cfg.Providers)
		if err != nil {
			return nil, fmt.Errorf("gateway: agent %q: %w", name, err)
		}

		allowed := make(map[string][]string, len(ac.Channels))
		for _, chName := range ac.Channels {
			allowed[chName] = cfg.Channels[chName].AllowedChatIDs
		}
		ga.Scheduler = NewScheduler(ga, channelsByName, ac.Channels, allowed, defaultCronInterval)

		agents = append(agents, ga)
		for _, chName := range ac.Channels {
			agentsByChannel[chName] = append(agentsByChannel[chName], ga)
		}
	}

	return &Gateway{
		channelsByName: channelsByName,
		agents:         agents,
		router:         NewRouter(channelsByName, agentsByChannel),
	}, nil
}

func buildChannel(name string, cc ChannelConfig) (channels.Channel, error) {
	switch cc.Type {
	case "telegram":
		if len(cc.AllowedChatIDs) == 0 {
			slog.Warn("channel has no allowed_chat_ids, will reject all messages", "channel", name)
		}
		return channels.NewTelegramChannel(name, cc.Token, cc.AllowedChatIDs)
	case "console":
		if len(cc.AllowedChatIDs) == 0 {
			slog.Warn("channel has no allowed_chat_ids, will reject all messages", "channel", name)
		}
		return channels.NewConsoleChannel(name), nil
	default:
		return nil, fmt.Errorf("unknown channel type %q", cc.Type)
	}
}

func newGatewayAgent(name string, ac GatewayAgentConfig, providers map[string]agentpkg.ProviderConfig) (*Agent, error) {
	providerCfg := agentpkg.Config{Providers: providers}
	p, m, err := providerCfg.Resolve(ac.Model)
	if err != nil {
		return nil, err
	}
	model, err := agentpkg.BuildModel(p, m.ID)
	if err != nil {
		return nil, err
	}

	loamPath := ac.LoamPath
	if loamPath == "" {
		loamPath = filepath.Join(ac.Workspace, ".loam")
	}

	store, err := agentpkg.NewStore(loamPath)
	if err != nil {
		return nil, err
	}
	sessions, err := NewSessionRouter(loamPath, store)
	if err != nil {
		return nil, err
	}
	cronStore, err := NewCronStore(loamPath, store)
	if err != nil {
		return nil, err
	}

	return &Agent{
		Name:          name,
		Config:        ac,
		Workspace:     ac.Workspace,
		LoamPath:      loamPath,
		Model:         model,
		ExtraOptions:  agentpkg.BuildExtraOptions(m),
		ContextWindow: m.ContextWindow,
		Store:         store,
		Sessions:      sessions,
		Cron:          cronStore,
	}, nil
}

// Run starts every channel's Listen loop and every agent's cron Scheduler,
// then blocks until ctx is cancelled.
func (g *Gateway) Run(ctx context.Context) error {
	for name, ch := range g.channelsByName {
		if err := ch.Listen(ctx, func(msg channels.InboundMessage) { g.router.Handle(ctx, msg) }); err != nil {
			return fmt.Errorf("gateway: channel %q: %w", name, err)
		}
	}
	for _, ga := range g.agents {
		go ga.Scheduler.Run(ctx)
	}

	<-ctx.Done()
	return nil
}
