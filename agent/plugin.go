package agent

import (
	"context"
	"strings"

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

	// HookBuildMessages runs before a chat request is sent, letting the plugin
	// transform or augment the outgoing message list.
	HookBuildMessages func(ctx context.Context, messages []provider.Message) []provider.Message

	// HookBeforeChat runs before a chat request is sent. If it returns skip=true,
	// the returned string is used as the response and the chat call is
	// skipped. If skip=false, the string is ignored and the chat request
	// proceeds.
	HookBeforeChat func(ctx context.Context, messages []provider.Message) (response string, skip bool)

	// HookStreamEvent runs for each StreamEvent emitted while a chat request
	// is in flight. Setting this on any plugin makes Process drive the model
	// through the streaming path (goai.StreamText) instead of a single
	// blocking goai.GenerateText call.
	HookStreamEvent func(ctx context.Context, ev StreamEvent)

	// HookToolCall runs right before each tool executes (goai's
	// OnToolCallStart), on both the streaming and non-streaming paths. It is
	// the user-facing counterpart of the "using tool" debug log: a channel
	// plugin (e.g. the gateway's Telegram reply plugin) can use it to show
	// the user which tool the agent is about to run. info carries the tool
	// name, its raw JSON input, the step, and the provider-assigned call ID.
	HookToolCall func(ctx context.Context, info goai.ToolCallStartInfo)

	// HookStepFinish runs after each generation step completes (goai's
	// OnStepFinish), on both the streaming and non-streaming paths. It fires
	// after the LLM call for the step returns and BEFORE that step's tool
	// calls execute, so step.ToolResults is always empty (see goai's
	// WithOnStepFinish docs); step carries the step number, the step's text
	// and reasoning, the tool calls requested, the finish reason, and usage.
	HookStepFinish func(ctx context.Context, step goai.StepResult)

	// HookAnswer runs as soon as the model's answer is appended to the
	// session - before compaction, summary generation, persistence, and
	// HookAfterChat run. Plugins that want to react to the answer as fast as
	// possible (e.g. sending a reply to a channel before a slow HookAfterChat
	// runs) should use this instead of HookAfterChat.
	HookAnswer func(ctx context.Context, result *goai.TextResult)

	// HookAfterChat runs after a chat turn completes. messages is this turn's
	// full message list (whatever HookBuildMessages seeded, plus the user's
	// message and the model's response) - Process holds no session state of
	// its own, so this is the only way a plugin sees the up-to-date history
	// (e.g. SessionPlugin persists it; MemoryPlugin snapshots it for its
	// flush sub-agent). skipPersist mirrors Agent.skipPersist: it is true
	// when this Process call ran entirely in-memory (no compaction, no
	// summary, no Store.Save) - currently only true inside MemoryPlugin's
	// own flush sub-agent. Plugins that spawn their own sub-agent calls (as
	// MemoryPlugin does) should check skipPersist and return early to avoid
	// recursing into another flush.
	HookAfterChat func(ctx context.Context, messages []provider.Message, result *goai.TextResult, skipPersist bool)
}

// Plugins is the ordered set of plugins an Agent runs. All methods iterate in
// slice order and skip nil hooks, so a plugin may leave any field unset.
type Plugins []*Plugin

// Prompt returns the combined system prompt text contributed by all plugins,
// with each non-empty contribution separated by a blank line.
func (ps Plugins) Prompt() string {
	var b strings.Builder
	for _, p := range ps {
		if p.Prompt != nil {
			if s := p.Prompt(); s != "" {
				b.WriteString(s)
				b.WriteString("\n\n")
			}
		}
	}
	return b.String()
}

// Tools returns the combined tool set of all plugins, in plugin order.
func (ps Plugins) Tools() []goai.Tool {
	var tools []goai.Tool
	for _, p := range ps {
		if p.Tools != nil {
			tools = append(tools, p.Tools()...)
		}
	}
	return tools
}

// StreamHooks returns the HookStreamEvent of every plugin that set one. A
// non-empty result makes Process drive the model through the streaming path
// (goai.StreamText) instead of a single blocking goai.GenerateText call.
func (ps Plugins) StreamHooks() []func(context.Context, StreamEvent) {
	var hooks []func(context.Context, StreamEvent)
	for _, p := range ps {
		if p.HookStreamEvent != nil {
			hooks = append(hooks, p.HookStreamEvent)
		}
	}
	return hooks
}

// ToolCall runs every plugin's HookToolCall in order, right before a tool
// executes (goai's OnToolCallStart). Plugins with no HookToolCall set are
// skipped, so calling this when none are interested is a no-op.
func (ps Plugins) ToolCall(ctx context.Context, info goai.ToolCallStartInfo) {
	for _, p := range ps {
		if p.HookToolCall != nil {
			p.HookToolCall(ctx, info)
		}
	}
}

// StepFinish runs every plugin's HookStepFinish in order, after each
// generation step completes (goai's OnStepFinish). Plugins with no
// HookStepFinish set are skipped, so calling this when none are interested
// is a no-op.
func (ps Plugins) StepFinish(ctx context.Context, step goai.StepResult) {
	for _, p := range ps {
		if p.HookStepFinish != nil {
			p.HookStepFinish(ctx, step)
		}
	}
}

// BuildMessages runs every plugin's HookBuildMessages in order, threading the
// message list through each one.
func (ps Plugins) BuildMessages(ctx context.Context, messages []provider.Message) []provider.Message {
	for _, p := range ps {
		if p.HookBuildMessages != nil {
			messages = p.HookBuildMessages(ctx, messages)
		}
	}
	return messages
}

// BeforeChat runs every plugin's HookBeforeChat in order. The first plugin
// that returns skip=true wins: its response is returned and the remaining
// plugins are not consulted.
func (ps Plugins) BeforeChat(ctx context.Context, messages []provider.Message) (response string, skip bool) {
	for _, p := range ps {
		if p.HookBeforeChat == nil {
			continue
		}
		if resp, skip := p.HookBeforeChat(ctx, messages); skip {
			return resp, true
		}
	}
	return "", false
}

// Answer runs every plugin's HookAnswer in order.
func (ps Plugins) Answer(ctx context.Context, result *goai.TextResult) {
	for _, p := range ps {
		if p.HookAnswer != nil {
			p.HookAnswer(ctx, result)
		}
	}
}

// AfterChat runs every plugin's HookAfterChat in order, passing skipPersist
// through unchanged.
func (ps Plugins) AfterChat(ctx context.Context, messages []provider.Message, result *goai.TextResult, skipPersist bool) {
	for _, p := range ps {
		if p.HookAfterChat != nil {
			p.HookAfterChat(ctx, messages, result, skipPersist)
		}
	}
}
