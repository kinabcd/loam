package agent

import (
	"strings"

	"github.com/zendev-sh/goai/provider"
)

// TurnRequest carries the user's input and the built message history into
// the chat hooks.
type TurnRequest struct {
	// ID is a UUIDv7 identifying this turn; TurnResult carries the same ID.
	ID string

	// RequestMessage is the user message that started this turn.
	RequestMessage provider.Message

	// InitMessages is the initial history including RequestMessage. BeforeChat
	// hooks may rewrite it; it is immutable once the tool loop starts. The
	// turn's final history lives in TurnResult.FinalMessages.
	InitMessages Messages

	// SystemPrompt is the system prompt assembled from all plugins.
	SystemPrompt string

	// Tools are the tools available to the model this turn.
	Tools []Tool
}

// Text returns the text of the request message.
func (r *TurnRequest) Text() string {
	var b strings.Builder
	for _, p := range r.RequestMessage.Content {
		if p.Type == provider.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// TurnResult is the final result of one Process call.
type TurnResult struct {
	// ID is the UUIDv7 of the turn; same value as TurnRequest.ID.
	ID string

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

	// FinalMessages is the turn's final message history - the initial
	// history plus this turn's round trips, possibly rewritten by hooks
	// (e.g. compaction).
	FinalMessages Messages

	// ResponseMessages contains the assistant and tool messages from all
	// generation steps; append them to the message history to continue the
	// conversation. Nil when the response has no content.
	ResponseMessages Messages
}

// Text returns the accumulated generated text across all steps.
func (r *TurnResult) Text() string {
	var b strings.Builder
	for _, s := range r.Steps {
		b.WriteString(s.Text)
	}
	return b.String()
}

// Reasoning returns the model's accumulated thinking/reasoning text across
// all steps. Empty when reasoning is disabled or unsupported.
func (r *TurnResult) Reasoning() string {
	var b strings.Builder
	for _, s := range r.Steps {
		b.WriteString(s.Reasoning)
	}
	return b.String()
}
