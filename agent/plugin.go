package agent

import (
	"context"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// Plugin extends an agent's behavior via optional hooks. Any field may be
// left nil, in which case that hook is skipped.
type Plugin struct {
	// Prompt returns additional system prompt text contributed by the plugin.
	Prompt func() string

	// Tools returns the set of tools the plugin makes available to the agent.
	Tools func() []goai.Tool

	// BuildMessages runs before a chat request is sent, letting the plugin
	// transform or augment the outgoing message list.
	BuildMessages func(ctx context.Context, messages []provider.Message) []provider.Message

	// BeforeChat runs before a chat request is sent. If it returns skip=true,
	// the returned string is used as the response and the chat call is
	// skipped. If skip=false, the string is ignored and the chat request
	// proceeds.
	BeforeChat func(ctx context.Context, messages []provider.Message) (response string, skip bool)

	// AfterChat runs after a chat turn completes, receiving this round's result.
	AfterChat func(ctx context.Context, result *goai.TextResult)
}
