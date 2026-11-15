package agent

import (
	"github.com/zendev-sh/goai/provider"
)

// StepResult is the result of a single generation step in the tool loop.
type StepResult struct {
	// Content preserves ordered provider output for replay when supplied.
	Content []provider.Part

	// Number is the 1-based step index.
	Number int

	// Text generated in this step (excludes reasoning tokens).
	Text string

	// Reasoning is the consolidated thinking/reasoning text for this step.
	Reasoning string

	// ToolCalls requested in this step.
	ToolCalls []ToolCall

	// ToolResults contains one entry per completed ToolCall in this step,
	// matching ToolCalls element-for-element. Empty when the step had no
	// tool calls.
	ToolResults []ToolResult

	// FinishReason for this step.
	FinishReason provider.FinishReason

	// Usage for this step.
	Usage provider.Usage

	// Response contains provider metadata for this step (ID, Model).
	Response provider.ResponseMetadata

	// ProviderMetadata contains provider-specific response data for this step.
	ProviderMetadata map[string]map[string]any

	// Sources contains citations/references from this step.
	Sources []provider.Source
}

// AfterStepInfo carries the state passed to a plugin's HookAfterStep after
// each step's round-trip is appended to the history.
type AfterStepInfo struct {
	// Step is the 1-based index of the step that just finished.
	Step int
	// Messages is the current message history, including this step's
	// round-trip. The hook's return value replaces it.
	Messages Messages
	// ContextTokens is this step's context token usage (input + cache read +
	// cache write + output).
	ContextTokens int
	// HighContextUsage reports whether ContextTokens leaves less than two
	// MaxOutputTokens of the agent's ContextWindow, so compacting still has
	// room for a fork such as the memory flush. Plugins can use it to decide
	// whether to compact.
	HighContextUsage bool
}
