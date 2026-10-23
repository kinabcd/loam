package agent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/zendev-sh/goai"
)

// ToolCall represents a single tool invocation requested by the model.
type ToolCall struct {
	// ID is a unique identifier for this tool call.
	ID string
	// Name of the tool to invoke.
	Name string
	// Input is the JSON-encoded arguments.
	Input json.RawMessage
	// InputString is a human-readable rendering of Input, filled by the
	// tool's ResolveInput before HookToolCall fires.
	InputString string
	// Metadata carries provider-specific data that must be preserved across
	// tool round-trips (e.g., Google's thoughtSignature).
	Metadata map[string]any
}

// Tool is a tool the model can call during generation.
type Tool struct {
	// Name is the tool's identifier.
	Name string
	// Description explains what the tool does.
	Description string
	// Emoji is a short icon for display (e.g. "✏️").
	Emoji string
	// InputSchema is the JSON Schema for the tool's input parameters.
	InputSchema json.RawMessage
	// DeferLoading marks this tool for on-demand loading via a tool search
	// tool. The zero value keeps the tool loaded upfront.
	DeferLoading bool
	// Execute runs the tool with the given JSON input and returns the result
	// text. Both the return value and error string are forwarded to the model
	// as a tool result message.
	Execute func(ctx context.Context, input json.RawMessage) (string, error)
	// ResolveInput renders the raw JSON input as a human-readable string for
	// display (e.g. in HookToolCall). Nil leaves ToolCall.InputString empty.
	ResolveInput func(ctx context.Context, input json.RawMessage) (string, error)
}

// NewTool builds a Tool from a typed input struct and a typed execute
// function. The JSON Schema is generated from In, and the raw JSON arguments
// from the model are unmarshaled into In before execute runs.
//
// In is typically a struct whose exported fields carry json and jsonschema
// tags. Use struct{} for a tool that takes no parameters.
func NewTool[In any](name, description, emoji string, execute func(ctx context.Context, input In) (string, error)) Tool {
	return Tool{
		Name:        name,
		Description: description,
		Emoji:       emoji,
		InputSchema: goai.SchemaFrom[In](),
		Execute:     ResolveInputThen(name, execute),
	}
}

func ResolveInputThen[In any](
	name string, execute func(ctx context.Context, input In) (string, error),
) func(ctx context.Context, raw json.RawMessage) (string, error) {
	return func(ctx context.Context, raw json.RawMessage) (string, error) {
		var in In
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return "", fmt.Errorf("tool %q: invalid input: %w", name, err)
			}
		}
		return execute(ctx, in)
	}
}

// toolsToGoAITools converts loam Tools to goai Tools for the model API.
func toolsToGoAITools(tools []Tool) []goai.Tool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]goai.Tool, 0, len(tools))
	for _, t := range tools {
		out = append(out, goai.Tool{
			Name:         t.Name,
			Description:  t.Description,
			InputSchema:  t.InputSchema,
			DeferLoading: t.DeferLoading,
			Execute:      t.Execute,
		})
	}
	return out
}

// ToolResult represents the outcome of executing a single tool call.
type ToolResult struct {
	// ToolCallID matches the ID of the originating ToolCall.
	ToolCallID string
	// ToolName is the name of the tool that was invoked.
	ToolName string
	// Output is the stringified result sent to the model. For failed calls
	// this is "error: <message>".
	Output string
	// Error is the error returned by the tool's Execute function. Nil on
	// success.
	Error error
	// IsError is a convenience boolean equivalent to Error != nil.
	IsError bool
}
