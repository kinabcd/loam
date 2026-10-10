package channeltelegram

import (
	"context"

	"github.com/kinabcd/loam/gateway"
)

// TelegramChannel is a per-name wrapper over a sharedTelegram. Each
// wrapper has its own name (the gateway.json key) and its own fail-closed
// allowedChatIDs allowlist, but they all share the same underlying bot
// client (one per token).
type TelegramChannel struct {
	name           string
	allowedChatIDs map[string]struct{}
	*sharedTelegram
}

// NewTelegramChannel creates a TelegramChannel wrapper over the shared
// bot client for token. allowedChatIDs is fail-closed: empty means no
// chat is allowed to talk to this wrapper.
func NewTelegramChannel(name, token string, allowedChatIDs []string) (*TelegramChannel, error) {
	st, err := getSharedTelegram(token)
	if err != nil {
		return nil, err
	}
	tc := &TelegramChannel{
		name:           name,
		allowedChatIDs: make(map[string]struct{}, len(allowedChatIDs)),
		sharedTelegram: st,
	}
	for _, id := range allowedChatIDs {
		tc.allowedChatIDs[id] = struct{}{}
	}
	return tc, nil
}

func (c *TelegramChannel) Name() string { return c.name }

// Listen registers callback on the shared channel, attributed to this
// wrapper's name and filtered by its allowlist.
func (c *TelegramChannel) Listen(ctx context.Context, fn func(gateway.InboundMessage)) error {
	return c.sharedTelegram.listen(ctx, callback{name: c.name, allowedChatIDs: c.allowedChatIDs, fn: fn})
}
