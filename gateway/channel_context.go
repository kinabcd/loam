package gateway

import "context"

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
