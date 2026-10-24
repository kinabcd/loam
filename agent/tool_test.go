package agent

import (
	"context"
	"encoding/json"
	"testing"
)

type toolSchemaInput struct {
	Required string `json:"required"`
	Optional string `json:"optional,omitempty"`
	Count    int    `json:"count,omitempty"`
}

func TestNewToolSchemaOptionalFields(t *testing.T) {
	tool := NewTool("test", "test tool", "🧪", func(ctx context.Context, in toolSchemaInput) (string, error) {
		return "", nil
	})

	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "required" {
		t.Fatalf("required = %v, want [required]", schema.Required)
	}
}

type toolSchemaCommaInput struct {
	A string `json:"a" jsonschema:"description=First part, second part, third part"`
}

func TestNewToolSchemaKeepsCommasInDescription(t *testing.T) {
	tool := NewTool("test", "test tool", "🧪", func(ctx context.Context, in toolSchemaCommaInput) (string, error) {
		return "", nil
	})

	var schema struct {
		Properties struct {
			A struct {
				Description string `json:"description"`
			} `json:"a"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	want := "First part, second part, third part"
	if schema.Properties.A.Description != want {
		t.Fatalf("description = %q, want %q", schema.Properties.A.Description, want)
	}
}

type toolSchemaEnumInput struct {
	Mode string `json:"mode,omitempty" jsonschema:"description=Search mode, plain or regex, enum=plain|regex"`
}

func TestNewToolSchemaKeepsEnumAndCommaDescription(t *testing.T) {
	tool := NewTool("test", "test tool", "🧪", func(ctx context.Context, in toolSchemaEnumInput) (string, error) {
		return "", nil
	})

	var schema struct {
		Properties struct {
			Mode struct {
				Description string   `json:"description"`
				Enum        []string `json:"enum"`
			} `json:"mode"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	if want := "Search mode, plain or regex"; schema.Properties.Mode.Description != want {
		t.Fatalf("description = %q, want %q", schema.Properties.Mode.Description, want)
	}
	if want := []string{"plain", "regex"}; len(schema.Properties.Mode.Enum) != len(want) || schema.Properties.Mode.Enum[0] != want[0] || schema.Properties.Mode.Enum[1] != want[1] {
		t.Fatalf("enum = %v, want %v", schema.Properties.Mode.Enum, want)
	}
}

type toolSchemaAllOptional struct {
	A string `json:"a,omitempty"`
}

func TestNewToolSchemaNoRequiredWhenAllOptional(t *testing.T) {
	tool := NewTool("test", "test tool", "🧪", func(ctx context.Context, in toolSchemaAllOptional) (string, error) {
		return "", nil
	})

	var schema map[string]any
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	if _, ok := schema["required"]; ok {
		t.Fatalf("schema should not have required: %s", tool.InputSchema)
	}
}
