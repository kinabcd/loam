package gateway

import "context"

// A single Channel instance may serve many senders/chats; Send takes an
// explicit target rather than assuming one fixed recipient.
type Channel interface {
	Name() string
	// Listen must be callable multiple times: each call registers a callback,
	// which is removed when that call's ctx is done; once all callbacks are
	// removed the channel may stop its internal resources.
	Listen(ctx context.Context, callback func(InboundMessage)) error
	Send(ctx context.Context, target string, msg OutboundMessage) error
}

type InboundMessage struct {
	ChannelName string // which channel instance this came from (gateway.json key)
	Sender      string
	Target      string // where to send the reply; may differ from Sender
	Content     string
	Media       []string // each entry a "data:<mediatype>;base64,..." URI (see LocalImageAsBase64/LocalFileAsBase64)
	Metadata    map[string]string
}

type OutboundMessage struct {
	Content string
}

// TypingIndicator is an optional capability: a Channel that can show a
// "processing" hint implements this. Channels that don't support it are
// simply skipped.
type TypingIndicator interface {
	SendTyping(ctx context.Context, target string) (cancel func(), err error)
}

// DraftSender is an optional capability: a Channel that can stream a message
// incrementally before it is actually sent implements this. Channels that
// don't support it fall back to waiting for the final result and sending once.
type DraftSender interface {
	SendDraft(ctx context.Context, target, draftID, text string) error
	ClearDraft(ctx context.Context, target, draftID string) error
}
