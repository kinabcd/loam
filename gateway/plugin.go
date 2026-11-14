package gateway

import (
	"context"

	"github.com/kinabcd/loam/agent"
)

type ChannelProvider interface {
	// Type returns the channel type this provider handles (gateway.json "type").
	Type() string

	// New builds a Channel from cc. name is the channel's key in
	// gateway.json and should become the channel's Name.
	New(name string, cc ChannelConfig) (Channel, error)
}

// Plugin extends a Gateway's behavior via optional hooks. Any field may be
// left nil, in which case that hook is skipped.
type Plugin struct {
	// ChannelProviders returns the channel providers this plugin offers.
	// For each channel in gateway.json whose "type" matches a provider's
	// Type, the gateway calls the provider's New to build the instance.
	ChannelProviders func() []ChannelProvider

	// HookGatewayStart runs once, in Gateway.Run, before any agent's
	// Listen callbacks are registered. g is the fully assembled Gateway
	// (channels and agents are all populated by then).
	HookGatewayStart func(ctx context.Context, g *Gateway)

	// HookAgentStart runs once per gateway agent, in Gateway.Run, after the
	// agent's Listen callbacks have been registered on its bound channels.
	// Plugins use it to start per-agent background work (e.g. the cron
	// Scheduler).
	HookAgentStart func(ctx context.Context, ga *Agent)

	// HookAgentStop runs once for every started agent, after its Listen
	// callbacks are removed and the ctx given to HookAgentStart is done: when
	// the agent is replaced by one with new config, or the gateway stops.
	// Plugins release what they keep for ga here; the replacement starts only
	// after every HookAgentStop returns. Turns already running on ga may
	// still be finishing.
	HookAgentStop func(ga *Agent)

	// HookInboundMessage runs for every inbound message, in Agent.Dispatch,
	// after the conversation lock is taken and before the message reaches the
	// agent. A plugin may mutate *msg in place.
	HookInboundMessage func(ctx context.Context, ga *Agent, msg *InboundMessage)

	// HookSessionAgentBuilt runs every time a fresh *agent.Agent is built
	// for a session (Agent.newAgent), just before it is returned. ga is
	// the gateway agent that owns the session, ag the newly built agent.
	HookSessionAgentBuilt func(ga *Agent, ag *agent.Agent)

	// HookSessionUpdate runs after a session's persisted data changes (a
	// turn is saved, or its summary is set), so plugins can refresh views
	// of the session list. It may run on any goroutine, concurrently with
	// other hooks, and must not block.
	HookSessionUpdate func(ga *Agent, sessionID string)
}

// Plugins is the ordered set of plugins a Gateway runs. All methods skip
// nil hooks, so a plugin may leave any field unset.
type Plugins []*Plugin

func (ps Plugins) ChannelProviders() []ChannelProvider {
	var out []ChannelProvider
	for _, p := range ps {
		if p.ChannelProviders != nil {
			out = append(out, p.ChannelProviders()...)
		}
	}
	return out
}

func (ps Plugins) HookGatewayStart(ctx context.Context, g *Gateway) {
	for _, p := range ps {
		if p.HookGatewayStart != nil {
			p.HookGatewayStart(ctx, g)
		}
	}
}

func (ps Plugins) HookAgentStart(ctx context.Context, ga *Agent) {
	for _, p := range ps {
		if p.HookAgentStart != nil {
			p.HookAgentStart(ctx, ga)
		}
	}
}

func (ps Plugins) HookAgentStop(ga *Agent) {
	for _, p := range ps {
		if p.HookAgentStop != nil {
			p.HookAgentStop(ga)
		}
	}
}

// HookInboundMessage passes the same *InboundMessage through every plugin in
// order so plugins can mutate it.
func (ps Plugins) HookInboundMessage(ctx context.Context, ga *Agent, msg *InboundMessage) {
	for _, p := range ps {
		if p.HookInboundMessage != nil {
			p.HookInboundMessage(ctx, ga, msg)
		}
	}
}

func (ps Plugins) HookSessionAgentBuilt(ga *Agent, ag *agent.Agent) {
	for _, p := range ps {
		if p.HookSessionAgentBuilt != nil {
			p.HookSessionAgentBuilt(ga, ag)
		}
	}
}

func (ps Plugins) HookSessionUpdate(ga *Agent, sessionID string) {
	for _, p := range ps {
		if p.HookSessionUpdate != nil {
			p.HookSessionUpdate(ga, sessionID)
		}
	}
}
