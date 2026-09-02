package channels

import "context"

// Channel is a two-way messaging transport a gateway.Agent can be bound to
// (see specs/gateway.md 3). A single instance may serve many senders/chats;
// Send takes an explicit target rather than assuming one fixed recipient.
type Channel interface {
	Name() string
	Listen(ctx context.Context, callback func(InboundMessage)) error
	Send(ctx context.Context, target string, msg OutboundMessage) error
}

// InboundMessage is a single incoming message from a Channel.
type InboundMessage struct {
	ChannelName string // which channel instance this came from (gateway.json key)
	Sender      string // user identifier (e.g. Telegram user ID, possibly with username)
	Target      string // where to send the reply (e.g. Telegram chat ID; may differ from Sender)
	Content     string
	Media       []string // each entry a "data:<mediatype>;base64,..." URI (see LocalImageAsBase64/LocalFileAsBase64)
	Metadata    map[string]string
}

// OutboundMessage is a single reply to send back through a Channel.
type OutboundMessage struct {
	Content string
}

// TypingIndicator is an optional capability: a Channel that can show a
// "processing" hint implements this. Callers detect support via a type
// assertion; Channels that don't support it are simply skipped, not
// required to implement it.
type TypingIndicator interface {
	SendTyping(ctx context.Context, target string) error
}

// DraftSender is an optional capability: a Channel that can stream a
// message incrementally before it is actually sent implements this (see
// specs/gateway.md 6.1; Telegram maps this to sendMessageDraft). Detected
// the same way as TypingIndicator - unsupported channels fall back to
// waiting for the final result and sending once.
type DraftSender interface {
	SendDraft(ctx context.Context, target, draftID, text string) error
	ClearDraft(ctx context.Context, target, draftID string) error
}
