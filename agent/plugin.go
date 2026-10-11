package agent

import (
	"context"
	"strings"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// AfterStepInfo carries the state passed to a plugin's HookAfterStep after
// each step's round-trip is appended to the history.
type AfterStepInfo struct {
	// Step is the 1-based index of the step that just finished.
	Step int
	// Messages is the current message history, including this step's
	// round-trip. The hook's return value replaces it.
	Messages []provider.Message
	// ContextTokens is this step's context token usage (input + cache read +
	// cache write + output).
	ContextTokens int
	// HighContextUsage reports whether ContextTokens exceeds half the agent's
	// ContextWindow. Plugins can use it to decide whether to compact.
	HighContextUsage bool
}

// Plugin extends an agent's behavior via optional hooks. Any field may be
// left nil, in which case that hook is skipped.
type Plugin struct {
	// Prompt returns additional system prompt text contributed by the plugin.
	Prompt func() string

	// Tools returns the set of tools the plugin makes available to the agent.
	Tools func() []goai.Tool

	// HookBuildMessages runs before a chat request is sent, letting the plugin
	// transform or augment the outgoing message list.
	HookBuildMessages func(ctx context.Context, messages Messages) Messages

	// HookBeforeChat runs before a chat request is sent. If it returns
	// skip=true, the returned string is used as the response and the chat
	// call is skipped; if skip=false, the string is ignored.
	HookBeforeChat func(ctx context.Context, messages Messages) (response string, skip bool)

	// HookBeforeStep runs before every step's model call, including the
	// first. The returned slice REPLACES the message history for the next
	// call, so it can append or rewrite the conversation before the model
	// sees it.
	HookBeforeStep func(ctx context.Context, step int, messages []provider.Message) []provider.Message

	// HookStreamEvent runs for each StreamEvent emitted while a chat request
	// is in flight. Process always drives the model via DoStream; setting
	// this on any plugin makes the stream events (text/thinking deltas,
	// tool call/result, step finish) get forwarded to it.
	HookStreamEvent func(ctx context.Context, ev StreamEvent)

	// HookStepFinish runs after each generation step completes. It fires
	// after the LLM call returns and BEFORE that step's tool calls execute.
	HookStepFinish func(ctx context.Context, step goai.StepResult)

	// HookToolCall runs right before each tool executes. It is the
	// user-facing counterpart of the "using tool" debug log.
	HookToolCall func(ctx context.Context, info goai.ToolCallStartInfo)

	// HookAfterStep runs after each step's round-trip is appended to the
	// history, including the final no-tool step. The returned slice
	// REPLACES the history, so it can compact or rewrite it before the next
	// step (or before the turn ends).
	HookAfterStep func(ctx context.Context, info AfterStepInfo) []provider.Message

	// HookAnswer runs as soon as the model's answer is appended - before
	// compaction, summary generation, persistence, and HookAfterChat run.
	// Use this to react to the answer as fast as possible.
	HookAnswer func(ctx context.Context, result *goai.TextResult)

	// HookAfterChat runs after a chat turn completes.
	//
	// - skipPersist: true when this Process call ran entirely in-memory, so
	//   plugins that spawn sub-agents should check it and return early.
	HookAfterChat func(ctx context.Context, messages Messages, result *goai.TextResult, skipPersist bool)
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

// BeforeStep runs every plugin's HookBeforeStep in order, before each step's
// model call. The message list is threaded through each hook, so a plugin can
// append or rewrite it. Plugins with no HookBeforeStep set are skipped, so
// calling this when none are interested is a no-op.
func (ps Plugins) BeforeStep(ctx context.Context, step int, messages []provider.Message) []provider.Message {
	for _, p := range ps {
		if p.HookBeforeStep != nil {
			messages = p.HookBeforeStep(ctx, step, messages)
		}
	}
	return messages
}

// StreamEvent runs every plugin's HookStreamEvent in order, for each event
// the tool loop emits. Plugins with no HookStreamEvent set are skipped, so
// calling this when none are interested is a no-op.
func (ps Plugins) StreamEvent(ctx context.Context, ev StreamEvent) {
	for _, p := range ps {
		if p.HookStreamEvent != nil {
			p.HookStreamEvent(ctx, ev)
		}
	}
}

// StepFinish runs every plugin's HookStepFinish in order, after each
// generation step completes. Plugins with no HookStepFinish set are skipped,
// so calling this when none are interested is a no-op.
func (ps Plugins) StepFinish(ctx context.Context, step goai.StepResult) {
	for _, p := range ps {
		if p.HookStepFinish != nil {
			p.HookStepFinish(ctx, step)
		}
	}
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

// AfterStep runs every plugin's HookAfterStep in order, after each step's
// round-trip is appended to the history. The message list is threaded through
// each hook, so a plugin can compact or rewrite it. Plugins with no
// HookAfterStep set are skipped, so calling this when none are interested is
// a no-op.
func (ps Plugins) AfterStep(ctx context.Context, info AfterStepInfo) []provider.Message {
	for _, p := range ps {
		if p.HookAfterStep != nil {
			info.Messages = p.HookAfterStep(ctx, info)
		}
	}
	return info.Messages
}

// BuildMessages runs every plugin's HookBuildMessages in order, threading the
// message list through each one.
func (ps Plugins) BuildMessages(ctx context.Context, messages Messages) Messages {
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
func (ps Plugins) BeforeChat(ctx context.Context, messages Messages) (response string, skip bool) {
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
func (ps Plugins) AfterChat(ctx context.Context, messages Messages, result *goai.TextResult, skipPersist bool) {
	for _, p := range ps {
		if p.HookAfterChat != nil {
			p.HookAfterChat(ctx, messages, result, skipPersist)
		}
	}
}
