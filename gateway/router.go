package gateway

import (
	"context"
	"log/slog"
)

// Router dispatches InboundMessages to whichever agents are bound to the
// channel they arrived on. It owns only the channel registry and the
// fan-out; per-conversation state lives on each *Agent.
type Router struct {
	channelsByName  map[string]Channel
	agentsByChannel map[string][]*Agent
}

// NewRouter builds a Router. The binding is 1-to-many in both directions.
func NewRouter(channelsByName map[string]Channel, agentsByChannel map[string][]*Agent) *Router {
	return &Router{
		channelsByName:  channelsByName,
		agentsByChannel: agentsByChannel,
	}
}

// Handle is the callback given to Channel.Listen. It fans out to every agent
// bound to msg.ChannelName, each in its own goroutine. Messages within the
// same (agent, channel, target) are serialized by the agent's conversation lock.
func (r *Router) Handle(ctx context.Context, msg InboundMessage) {
	if _, ok := r.channelsByName[msg.ChannelName]; !ok {
		slog.Warn("gateway: message from unregistered channel", "channel", msg.ChannelName)
		return
	}
	for _, ga := range r.agentsByChannel[msg.ChannelName] {
		go ga.Dispatch(ctx, msg)
	}
}

// channelContext carries the (channel, target) a message arrived on, so
// tools invoked while handling it (namely cron_add) can bind to "here"
// without the model having to say which chat that is.
type channelContext struct {
	Channel string
	Target  string
}

type channelContextKey struct{}

func WithChannelContext(ctx context.Context, channel, target string) context.Context {
	return context.WithValue(ctx, channelContextKey{}, channelContext{Channel: channel, Target: target})
}

func ChannelContextFrom(ctx context.Context) (channel, target string, ok bool) {
	cc, ok := ctx.Value(channelContextKey{}).(channelContext)
	return cc.Channel, cc.Target, ok
}
