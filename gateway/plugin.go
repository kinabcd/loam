package gateway

import (
	"context"
)

// ChannelProvider builds Channel instances of one type. A provider's Name
// matches the "type" field of a ChannelConfig in gateway.json; the gateway
// calls New with the channel's key and its config to build the instance
// (see specs/gateway.md 8).
type ChannelProvider interface {
	// Name returns the channel type this provider handles (gateway.json "type").
	Name() string

	// New builds a Channel from cc. name is the channel's key in
	// gateway.json and should become the channel's Name.
	New(name string, cc ChannelConfig) (Channel, error)
}

// Plugin extends a Gateway's behavior via optional hooks. Any field may be
// left nil, in which case that hook is skipped.
type Plugin struct {
	// ChannelProviders returns the channel providers this plugin offers.
	// For each channel in gateway.json whose "type" matches a provider's
	// Name, the gateway calls the provider's New to build the instance.
	ChannelProviders func() []ChannelProvider

	// HookGatewayStart runs once, in Gateway.Run, before any channel's
	// Listen loop starts. g is the fully assembled Gateway (channels,
	// agents, and router are all populated by then).
	HookGatewayStart func(ctx context.Context, g *Gateway)
}

// Plugins is the ordered set of plugins a Gateway runs. All methods iterate
// in slice order and skip nil hooks, so a plugin may leave any field unset.
type Plugins []*Plugin

// ChannelProviders returns the combined provider set of all plugins, in
// plugin order.
func (ps Plugins) ChannelProviders() []ChannelProvider {
	var out []ChannelProvider
	for _, p := range ps {
		if p.ChannelProviders != nil {
			out = append(out, p.ChannelProviders()...)
		}
	}
	return out
}

// HookGatewayStart runs every plugin's HookGatewayStart in order. Plugins
// with no HookGatewayStart set are skipped, so calling this when none are
// interested is a no-op.
func (ps Plugins) HookGatewayStart(ctx context.Context, g *Gateway) {
	for _, p := range ps {
		if p.HookGatewayStart != nil {
			p.HookGatewayStart(ctx, g)
		}
	}
}
