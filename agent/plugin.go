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

type Context interface {
	context.Context
	EmitBeforeCompacting(messages Messages)
}

// NewContext wraps a context.Context for use in plugin hooks outside of
// Agent.Process (e.g. tests).
func NewContext(ctx context.Context) Context {
	return &agentContext{Context: ctx}
}

type agentContext struct {
	context.Context
	agent *Agent
}

func (ac *agentContext) EmitBeforeCompacting(messages Messages) {
	if ac.agent != nil {
		ac.agent.Plugins.BeforeCompacting(ac, messages)
	}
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
	HookBuildMessages func(ctx Context, messages Messages) Messages

	// HookBeforeChat runs before a chat request is sent. The returned
	// messages REPLACE the turn's message history (whether or not skip is
	// set), so a hook that rewrites the history (e.g. compaction) must
	// return the rewritten slice; a hook that leaves it alone returns the
	// input unchanged. If skip=true, the returned string is used as the
	// response and the chat call is skipped; if skip=false, the string is
	// ignored.
	HookBeforeChat func(ctx Context, messages Messages) (Messages, string, bool)

	// HookBeforeStep runs before every step's model call, including the
	// first. The returned slice REPLACES the message history for the next
	// call, so it can append or rewrite the conversation before the model
	// sees it.
	HookBeforeStep func(ctx Context, step int, messages []provider.Message) []provider.Message

	// HookStreamEvent runs for each StreamEvent emitted while a chat request
	// is in flight. Process always drives the model via DoStream; setting
	// this on any plugin makes the stream events (text/thinking deltas,
	// tool call/result, step finish) get forwarded to it.
	HookStreamEvent func(ctx Context, ev StreamEvent)

	// HookStepFinish runs after each generation step completes. It fires
	// after the LLM call returns and BEFORE that step's tool calls execute.
	HookStepFinish func(ctx Context, step goai.StepResult)

	// HookToolCall runs right before each tool executes. It is the
	// user-facing counterpart of the "using tool" debug log.
	HookToolCall func(ctx Context, info goai.ToolCallStartInfo)

	// HookAfterToolCall runs right after each tool finishes, with the full
	// ToolResult (including Error). It is observational: the result has
	// already been built and cannot be modified.
	HookAfterToolCall func(ctx Context, result provider.ToolResult)

	// HookAfterStep runs after each step's round-trip is appended to the
	// history, including the final no-tool step. The returned slice
	// REPLACES the history, so it can compact or rewrite it before the next
	// step (or before the turn ends).
	HookAfterStep func(ctx Context, info AfterStepInfo) []provider.Message

	// HookBeforeCompacting runs right before a plugin starts compacting the
	// history. It is triggered via ctx.EmitBeforeCompacting() so that other
	// plugins (e.g. a channel reply plugin) can react - for example, notify
	// the user that compaction is in progress. messages is the history that
	// is about to be compacted.
	HookBeforeCompacting func(ctx Context, messages Messages)

	// HookAnswer runs as soon as the model's answer is appended - before
	// compaction, summary generation, persistence, and HookAfterChat run.
	// Use this to react to the answer as fast as possible.
	HookAnswer func(ctx Context, result *goai.TextResult)

	// HookAfterChat runs after a chat turn completes.
	HookAfterChat func(ctx Context, messages Messages, result *goai.TextResult)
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
func (ps Plugins) BeforeStep(ctx Context, step int, messages []provider.Message) []provider.Message {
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
func (ps Plugins) StreamEvent(ctx Context, ev StreamEvent) {
	for _, p := range ps {
		if p.HookStreamEvent != nil {
			p.HookStreamEvent(ctx, ev)
		}
	}
}

// StepFinish runs every plugin's HookStepFinish in order, after each
// generation step completes. Plugins with no HookStepFinish set are skipped,
// so calling this when none are interested is a no-op.
func (ps Plugins) StepFinish(ctx Context, step goai.StepResult) {
	for _, p := range ps {
		if p.HookStepFinish != nil {
			p.HookStepFinish(ctx, step)
		}
	}
}

// ToolCall runs every plugin's HookToolCall in order, right before a tool
// executes (goai's OnToolCallStart). Plugins with no HookToolCall set are
// skipped, so calling this when none are interested is a no-op.
func (ps Plugins) ToolCall(ctx Context, info goai.ToolCallStartInfo) {
	for _, p := range ps {
		if p.HookToolCall != nil {
			p.HookToolCall(ctx, info)
		}
	}
}

// AfterToolCall runs every plugin's HookAfterToolCall in order, right after
// a tool finishes. Plugins with no HookAfterToolCall set are skipped, so
// calling this when none are interested is a no-op.
func (ps Plugins) AfterToolCall(ctx Context, result provider.ToolResult) {
	for _, p := range ps {
		if p.HookAfterToolCall != nil {
			p.HookAfterToolCall(ctx, result)
		}
	}
}

// AfterStep runs every plugin's HookAfterStep in order, after each step's
// round-trip is appended to the history. The message list is threaded through
// each hook, so a plugin can compact or rewrite it. Plugins with no
// HookAfterStep set are skipped, so calling this when none are interested is
// a no-op.
func (ps Plugins) AfterStep(ctx Context, info AfterStepInfo) []provider.Message {
	for _, p := range ps {
		if p.HookAfterStep != nil {
			info.Messages = p.HookAfterStep(ctx, info)
		}
	}
	return info.Messages
}

// BeforeCompacting runs every plugin's HookBeforeCompacting in order.
// Plugins with no HookBeforeCompacting set are skipped, so calling this
// when none are interested is a no-op.
func (ps Plugins) BeforeCompacting(ctx Context, messages Messages) {
	for _, p := range ps {
		if p.HookBeforeCompacting != nil {
			p.HookBeforeCompacting(ctx, messages)
		}
	}
}

// BuildMessages runs every plugin's HookBuildMessages in order, threading the
// message list through each one.
func (ps Plugins) BuildMessages(ctx Context, messages Messages) Messages {
	for _, p := range ps {
		if p.HookBuildMessages != nil {
			messages = p.HookBuildMessages(ctx, messages)
		}
	}
	return messages
}

// BeforeChat runs every plugin's HookBeforeChat in order, threading the
// message list through each one. The first plugin that returns skip=true
// wins: its response is returned and the remaining plugins are not
// consulted. The returned messages are the (possibly rewritten) history.
func (ps Plugins) BeforeChat(ctx Context, messages Messages) (Messages, string, bool) {
	for _, p := range ps {
		if p.HookBeforeChat == nil {
			continue
		}
		var resp string
		var skip bool
		messages, resp, skip = p.HookBeforeChat(ctx, messages)
		if skip {
			return messages, resp, true
		}
	}
	return messages, "", false
}

// Answer runs every plugin's HookAnswer in order.
func (ps Plugins) Answer(ctx Context, result *goai.TextResult) {
	for _, p := range ps {
		if p.HookAnswer != nil {
			p.HookAnswer(ctx, result)
		}
	}
}

// AfterChat runs every plugin's HookAfterChat in order.
func (ps Plugins) AfterChat(ctx Context, messages Messages, result *goai.TextResult) {
	for _, p := range ps {
		if p.HookAfterChat != nil {
			p.HookAfterChat(ctx, messages, result)
		}
	}
}
