package agent

import (
	"encoding/json"

	"github.com/zendev-sh/goai/provider"
)

// StreamEvent is a single delta emitted while a Process call is running
// with a plugin's HookStreamEvent set. Consumers switch on ev.(type).
type StreamEvent interface {
	// private is a marker method to prevent external implementations.
	private()
}

type streamEventType struct{}

func (streamEventType) private() {}

// StreamTextDeltaEvent is a chunk of the model's answer text.
type StreamTextDeltaEvent struct {
	streamEventType
	Step  int
	Delta string
}

// StreamThinkingDeltaEvent is a chunk of the model's reasoning text.
type StreamThinkingDeltaEvent struct {
	streamEventType
	Step  int
	Delta string
}

// StreamToolCallEvent is emitted when a tool call starts.
type StreamToolCallEvent struct {
	streamEventType
	Step       int
	ToolCallID string
	ToolName   string
	Input      json.RawMessage
}

// StreamToolResultEvent is emitted when a tool call finishes.
type StreamToolResultEvent struct {
	streamEventType
	Step       int
	ToolCallID string
	ToolName   string
	Output     string
	IsError    bool
}

// StreamStepFinishEvent is emitted when a generation step finishes.
type StreamStepFinishEvent struct {
	streamEventType
	Step         int
	FinishReason string
	Usage        provider.Usage
}
