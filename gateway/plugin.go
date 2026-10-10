package gateway

import (
	"context"

	agentpkg "github.com/kinabcd/loam/agent"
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

	// HookInboundMessage runs for every inbound message, in Agent.Dispatch,
	// after the conversation lock is taken and before the message reaches the
	// agent. A plugin may mutate *msg in place and return skip=true to
	// short-circuit (e.g. the session-command plugin answers /session here).
	HookInboundMessage func(ctx context.Context, ga *Agent, msg *InboundMessage) (outMessage string, skip bool)

	// HookSessionAgentBuilt runs every time a fresh *agent.Agent is built
	// for a session (Agent.newAgent), just before it is returned. ga is
	// the gateway agent that owns the session, ag the newly built agent.
	HookSessionAgentBuilt func(ga *Agent, ag *agentpkg.Agent)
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

// HookInboundMessage passes the same *InboundMessage through every plugin in
// order so plugins can mutate it. It stops at the first plugin that returns
// skip=true and reports that plugin's outMessage; otherwise skip=false.
func (ps Plugins) HookInboundMessage(ctx context.Context, ga *Agent, msg *InboundMessage) (outMessage string, skip bool) {
	for _, p := range ps {
		if p.HookInboundMessage == nil {
			continue
		}
		if out, skip := p.HookInboundMessage(ctx, ga, msg); skip {
			return out, true
		}
	}
	return "", false
}

func (ps Plugins) HookSessionAgentBuilt(ga *Agent, ag *agentpkg.Agent) {
	for _, p := range ps {
		if p.HookSessionAgentBuilt != nil {
			p.HookSessionAgentBuilt(ga, ag)
		}
	}
}
