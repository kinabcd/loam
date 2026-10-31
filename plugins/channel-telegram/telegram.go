package channeltelegram

import (
	"context"
	"log/slog"

	"github.com/go-telegram/bot/models"

	"github.com/kinabcd/loam/agent"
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

// SetCommands publishes the agent's slash commands as the bot's command
// menu, scoped to each chat in this wrapper's allowlist. It runs in a
// goroutine so a slow API call never blocks the agent's Start.
func (c *TelegramChannel) SetCommands(ctx context.Context, commands []agent.Command) error {
	cmds := toBotCommands(commands)
	if len(cmds) == 0 {
		return nil
	}
	go func() {
		for id := range c.allowedChatIDs {
			scope := &models.BotCommandScopeChat{ChatID: id}
			if err := c.sharedTelegram.setMyCommands(ctx, scope, cmds); err != nil {
				slog.Error("telegram: failed to set command menu", tag, "chat_id", id, "error", err)
			}
		}
	}()
	return nil
}

// toBotCommands maps agent commands to Telegram bot commands, deduplicated
// by name in first-seen order.
func toBotCommands(commands []agent.Command) []models.BotCommand {
	seen := make(map[string]bool)
	var out []models.BotCommand
	for _, c := range commands {
		if seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		out = append(out, models.BotCommand{
			Command:     c.Name,
			Description: c.Description,
		})
	}
	return out
}
