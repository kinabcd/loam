package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/zendev-sh/goai"
)

// ToolCall represents a single tool invocation requested by the model.
type ToolCall struct {
	// ID is a unique identifier for this tool call.
	ID string
	// Name of the tool to invoke.
	Name string
	// Emoji is the display icon of the tool; empty when it has none.
	Emoji string
	// Input is the JSON-encoded arguments.
	Input json.RawMessage
	// InputString is a human-readable rendering of Input, filled by the
	// tool's ResolveInput before HookBeforeToolCall fires.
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
	// display (e.g. in HookBeforeToolCall). Nil leaves ToolCall.InputString empty.
	ResolveInput func(ctx context.Context, input json.RawMessage) (string, error)
}

// NewTool builds a Tool from a typed input struct and a typed execute
// function. The JSON Schema is generated from In, and the raw JSON arguments
// from the model are unmarshaled into In before execute runs.
//
// In is typically a struct whose exported fields carry json and jsonschema
// tags. Use struct{} for a tool that takes no parameters.
//
// Fields tagged with json:",omitempty" are treated as optional and removed
// from the schema's required list. Descriptions are restored from the raw
// jsonschema tag, because goai truncates them at the first comma.
func NewTool[In any](name, description, emoji string, execute func(ctx context.Context, input In) (string, error)) Tool {
	return Tool{
		Name:        name,
		Description: description,
		Emoji:       emoji,
		InputSchema: refineSchema[In](),
		Execute:     ResolveInputThen(name, execute),
	}
}

// refineSchema generates the JSON Schema for In, removes fields tagged with
// json:",omitempty" from the required list, and restores descriptions that
// goai truncated at the first comma.
func refineSchema[In any]() json.RawMessage {
	schema := goai.SchemaFrom[In]()
	var s map[string]any
	if err := json.Unmarshal(schema, &s); err != nil {
		return schema
	}
	fields := map[string]fieldInfo{}
	collectFields(reflect.TypeFor[In](), fields)

	props, _ := s["properties"].(map[string]any)
	for name, prop := range props {
		info, ok := fields[name]
		if !ok {
			continue
		}
		p, _ := prop.(map[string]any)
		if info.description != "" {
			p["description"] = info.description
		}
	}

	required, _ := s["required"].([]any)
	if len(required) > 0 {
		kept := make([]any, 0, len(required))
		for _, name := range required {
			if n, ok := name.(string); ok && !fields[n].optional {
				kept = append(kept, name)
			}
		}
		if len(kept) == 0 {
			delete(s, "required")
		} else {
			s["required"] = kept
		}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return schema
	}
	return data
}

type fieldInfo struct {
	optional    bool
	description string
}

// collectFields records the json name, omitempty flag, and full description
// for each exported field, flattening embedded structs like goai does.
func collectFields(t reflect.Type, out map[string]fieldInfo) {
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			ft := f.Type
			if ft.Kind() == reflect.Ptr {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				collectFields(ft, out)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		name := f.Name
		optional := false
		if tag := f.Tag.Get("json"); tag != "" {
			parts := strings.Split(tag, ",")
			if parts[0] == "-" {
				continue
			}
			if parts[0] != "" {
				name = parts[0]
			}
			for _, opt := range parts[1:] {
				if opt == "omitempty" {
					optional = true
				}
			}
		}
		info := fieldInfo{optional: optional}
		if tag := f.Tag.Get("jsonschema"); strings.HasPrefix(tag, "description=") {
			desc := strings.TrimPrefix(tag, "description=")
			// The description may contain commas; it ends at the next
			// ", enum=" (the only other schema attribute goai supports).
			if i := strings.Index(desc, ", enum="); i >= 0 {
				desc = desc[:i]
			}
			info.description = desc
		}
		out[name] = info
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
