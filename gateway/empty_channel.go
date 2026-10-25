package gateway

import "context"

// emptyChannel is the no-op Channel behind the reserved empty ChannelName.
// Internal messages (e.g. from the webui) carry an empty ChannelName and a
// Target that is already the session ID; they have no real transport, so Send
// is a no-op and it deliberately does not implement DraftSender. Replies are
// delivered through other means (the webui's SSE) instead of a channel.
type emptyChannel struct{}

func (emptyChannel) Name() string                                        { return "" }
func (emptyChannel) Listen(context.Context, func(InboundMessage)) error  { return nil }
func (emptyChannel) Send(context.Context, string, OutboundMessage) error { return nil }

// emptyChannelInstance is the shared no-op channel that empty ChannelNames
// resolve to.
var emptyChannelInstance = emptyChannel{}
