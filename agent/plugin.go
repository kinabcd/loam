package agent

import (
	"context"
	"errors"
	"strings"
)

type Context interface {
	context.Context
	EmitBeforeCompacting(messages Messages)
	// Turn returns the running turn, or nil outside Agent.Process.
	Turn() *TurnRequest
	// Fork runs Agent.Fork on the running turn's agent; it fails outside
	// Agent.Process.
	Fork(req *TurnRequest, history Messages, prompt string, maxSteps int) (*TurnResult, error)
}

// NewContext wraps a context.Context for use in plugin hooks outside of
// Agent.Process (e.g. tests).
func NewContext(ctx context.Context) Context {
	return &agentContext{Context: ctx}
}

type agentContext struct {
	context.Context
	agent *Agent
	turn  *TurnRequest
}

var errNoTurn = errors.New("agent: no running turn to fork")

func (ac *agentContext) Turn() *TurnRequest {
	return ac.turn
}

func (ac *agentContext) Fork(req *TurnRequest, history Messages, prompt string, maxSteps int) (*TurnResult, error) {
	if ac.agent == nil || req == nil {
		return nil, errNoTurn
	}
	return ac.agent.Fork(ac, req, history, prompt, maxSteps)
}

func (ac *agentContext) EmitBeforeCompacting(messages Messages) {
	if ac.agent != nil {
		ac.agent.Plugins.BeforeCompacting(ac, messages)
	}
}

// Command is a user-facing slash command handled directly by a plugin,
// skipping the model call.
type Command struct {
	// Name is the trigger without the leading slash, e.g. "exec" for "/exec".
	Name string

	// Description explains how to use the command.
	Description string

	// Run handles the command. req carries the turn's user message and
	// history; a command may rewrite req.InitMessages (e.g. /compact). The
	// returned string is shown to the user.
	Run func(ctx Context, req *TurnRequest) string
}

// Plugin extends an agent's behavior via optional hooks. Any field may be
// left nil, in which case that hook is skipped.
type Plugin struct {
	// Prompt returns additional system prompt text contributed by the plugin.
	Prompt func() string

	// Tools returns the set of tools the plugin makes available to the agent.
	Tools func() []Tool

	// Commands returns the slash commands the plugin handles directly. A
	// triggered command skips the model call; BeforeChat hooks still run
	// first.
	Commands func() []Command

	// HookBuildMessages runs before a chat request is sent, letting the plugin
	// transform or augment the outgoing message list.
	HookBuildMessages func(ctx Context, messages Messages) Messages

	// HookBeforeChat runs before a chat request is sent. req carries the
	// turn's user message and the built message history. A hook that
	// rewrites the history (e.g. compaction) sets req.InitMessages directly.
	HookBeforeChat func(ctx Context, req *TurnRequest)

	// HookBeforeStep runs before every step's model call, including the
	// first. The returned slice REPLACES the message history for the next
	// call, so it can append or rewrite the conversation before the model
	// sees it.
	HookBeforeStep func(ctx Context, step int, messages Messages) Messages

	// HookStepDelta runs for each text/thinking delta emitted while a chat
	// request is in flight. Process always drives the model via DoStream;
	// setting this on any plugin makes the deltas get forwarded to it.
	// Exactly one of thinking and text is non-empty per call.
	HookStepDelta func(ctx Context, step int, thinking string, text string)

	// HookStepFinish runs after each generation step completes. It fires
	// after the LLM call returns and BEFORE that step's tool calls execute.
	HookStepFinish func(ctx Context, step StepResult)

	// HookBeforeToolCall runs right before each tool executes. It is the
	// user-facing counterpart of the "using tool" debug log.
	HookBeforeToolCall func(ctx Context, step int, tool Tool, toolCall ToolCall)

	// HookAfterToolCall runs right after each tool finishes, with the full
	// ToolResult (including Error). It is observational: the result has
	// already been built and cannot be modified.
	HookAfterToolCall func(ctx Context, step int, result ToolResult)

	// HookInsertInput runs for each user message inserted into the running
	// turn (see AgentConfig.InsertedInput), after the step's tool results.
	HookInsertInput func(ctx Context, step int, text string)

	// HookAfterStep runs after each step's round-trip is appended to the
	// history, including the final no-tool step. The returned slice
	// REPLACES the history, so it can compact or rewrite it before the next
	// step (or before the turn ends).
	HookAfterStep func(ctx Context, info AfterStepInfo) Messages

	// HookBeforeCompacting runs right before a plugin starts compacting the
	// history. It is triggered via ctx.EmitBeforeCompacting() so that other
	// plugins (e.g. a channel reply plugin) can react - for example, notify
	// the user that compaction is in progress. messages is the history that
	// is about to be compacted.
	HookBeforeCompacting func(ctx Context, messages Messages)

	// HookAnswer runs as soon as the model's answer is appended - before
	// compaction, summary generation, persistence, and HookAfterChat run.
	// Use this to react to the answer as fast as possible.
	HookAnswer func(ctx Context, result *TurnResult)

	// HookAfterChat runs after a chat turn completes.
	HookAfterChat func(ctx Context, req *TurnRequest, result *TurnResult)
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
func (ps Plugins) Tools() []Tool {
	var tools []Tool
	for _, p := range ps {
		if p.Tools != nil {
			tools = append(tools, p.Tools()...)
		}
	}
	return tools
}

// Commands returns the combined command set of all plugins, in plugin order.
func (ps Plugins) Commands() []Command {
	var cmds []Command
	for _, p := range ps {
		if p.Commands != nil {
			cmds = append(cmds, p.Commands()...)
		}
	}
	return cmds
}

// MatchCommand reports whether input triggers a command. It matches the
// first word of input against the command names (case-sensitive, no leading
// slash) and returns the command plus the remaining input text.
func (ps Plugins) MatchCommand(input string) (Command, string, bool) {
	fields := strings.Fields(input)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return Command{}, "", false
	}
	name := fields[0][1:]
	for _, c := range ps.Commands() {
		if c.Name == name {
			return c, strings.TrimSpace(input[len(fields[0]):]), true
		}
	}
	return Command{}, "", false
}

// BeforeStep runs every plugin's HookBeforeStep in order, before each step's
// model call. The message list is threaded through each hook, so a plugin can
// append or rewrite it. Plugins with no HookBeforeStep set are skipped, so
// calling this when none are interested is a no-op.
func (ps Plugins) BeforeStep(ctx Context, step int, messages Messages) Messages {
	for _, p := range ps {
		if p.HookBeforeStep != nil {
			messages = p.HookBeforeStep(ctx, step, messages)
		}
	}
	return messages
}

// StepDelta runs every plugin's HookStepDelta in order, for each delta the
// tool loop emits. Plugins with no HookStepDelta set are skipped, so calling
// this when none are interested is a no-op.
func (ps Plugins) StepDelta(ctx Context, step int, thinking string, text string) {
	for _, p := range ps {
		if p.HookStepDelta != nil {
			p.HookStepDelta(ctx, step, thinking, text)
		}
	}
}

// StepFinish runs every plugin's HookStepFinish in order, after each
// generation step completes. Plugins with no HookStepFinish set are skipped,
// so calling this when none are interested is a no-op.
func (ps Plugins) StepFinish(ctx Context, step StepResult) {
	for _, p := range ps {
		if p.HookStepFinish != nil {
			p.HookStepFinish(ctx, step)
		}
	}
}

// BeforeToolCall runs every plugin's HookBeforeToolCall in order, right
// before a tool executes. Plugins with no HookBeforeToolCall set are
// skipped, so calling this when none are interested is a no-op.
func (ps Plugins) BeforeToolCall(ctx Context, step int, tool Tool, toolCall ToolCall) {
	for _, p := range ps {
		if p.HookBeforeToolCall != nil {
			p.HookBeforeToolCall(ctx, step, tool, toolCall)
		}
	}
}

// AfterToolCall runs every plugin's HookAfterToolCall in order, right after
// a tool finishes. Plugins with no HookAfterToolCall set are skipped, so
// calling this when none are interested is a no-op.
func (ps Plugins) AfterToolCall(ctx Context, step int, result ToolResult) {
	for _, p := range ps {
		if p.HookAfterToolCall != nil {
			p.HookAfterToolCall(ctx, step, result)
		}
	}
}

func (ps Plugins) InsertInput(ctx Context, step int, text string) {
	for _, p := range ps {
		if p.HookInsertInput != nil {
			p.HookInsertInput(ctx, step, text)
		}
	}
}

// AfterStep runs every plugin's HookAfterStep in order, after each step's
// round-trip is appended to the history. The message list is threaded through
// each hook, so a plugin can compact or rewrite it. Plugins with no
// HookAfterStep set are skipped, so calling this when none are interested is
// a no-op.
func (ps Plugins) AfterStep(ctx Context, info AfterStepInfo) Messages {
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

// BeforeChat runs every plugin's HookBeforeChat in order.
func (ps Plugins) BeforeChat(ctx Context, req *TurnRequest) {
	for _, p := range ps {
		if p.HookBeforeChat != nil {
			p.HookBeforeChat(ctx, req)
		}
	}
}

// Answer runs every plugin's HookAnswer in order.
func (ps Plugins) Answer(ctx Context, result *TurnResult) {
	for _, p := range ps {
		if p.HookAnswer != nil {
			p.HookAnswer(ctx, result)
		}
	}
}

// AfterChat runs every plugin's HookAfterChat in order.
func (ps Plugins) AfterChat(ctx Context, req *TurnRequest, result *TurnResult) {
	for _, p := range ps {
		if p.HookAfterChat != nil {
			p.HookAfterChat(ctx, req, result)
		}
	}
}
