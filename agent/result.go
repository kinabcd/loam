package agent

import (
	"github.com/zendev-sh/goai/provider"
)

// TextResult is the final result of one Process call.
type TextResult struct {
	// Text is the accumulated generated text across all steps.
	Text string

	// Reasoning is the model's accumulated thinking/reasoning text
	// across all steps. Empty when reasoning is disabled or unsupported.
	Reasoning string

	// ToolCalls requested by the model in the final step.
	ToolCalls []ToolCall

	// Steps contains results from each generation step.
	Steps []StepResult

	// TotalUsage is the aggregated token usage across all steps.
	TotalUsage provider.Usage

	// FinishReason indicates why generation stopped.
	FinishReason provider.FinishReason

	// Response contains provider metadata from the last step (ID, Model).
	Response provider.ResponseMetadata

	// ProviderMetadata contains provider-specific response data from the
	// last step (e.g. logprobs, prediction tokens).
	ProviderMetadata map[string]map[string]any

	// Sources contains citations/references extracted from the response.
	Sources []provider.Source

	// StepsExhausted is true when the tool loop terminated because MaxSteps
	// was reached while the model still requested tool calls.
	StepsExhausted bool

	// ResponseMessages contains the assistant and tool messages from all
	// generation steps; append them to the message history to continue the
	// conversation. Nil when the response has no content.
	ResponseMessages Messages
}
