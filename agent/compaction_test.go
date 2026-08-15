package agent

import (
	"context"
	"testing"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

func TestStripToTextKeepsPlainText(t *testing.T) {
	msgs := []provider.Message{
		goai.UserMessage("hello"),
		goai.AssistantMessage("hi there"),
	}
	got := stripToText(msgs)
	if len(got) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(got))
	}
	if got[0].Content[0].Text != "hello" || got[1].Content[0].Text != "hi there" {
		t.Fatalf("unexpected content: %+v", got)
	}
}

func TestStripToTextDropsAttachmentsAndToolResults(t *testing.T) {
	msgs := []provider.Message{
		goai.UserMessage("look at this"),
		{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartImage, URL: "data:image/png;base64,xx"}}},
		{Role: provider.RoleAssistant, Content: []provider.Part{{Type: provider.PartToolCall, ToolName: "exec", ToolCallID: "1"}}},
		{Role: provider.RoleTool, Content: []provider.Part{{Type: provider.PartToolResult, ToolCallID: "1", ToolOutput: "some huge output"}}},
		goai.AssistantMessage("done"),
	}
	got := stripToText(msgs)

	for _, m := range got {
		for _, p := range m.Content {
			if p.Type != provider.PartText {
				t.Fatalf("expected only PartText after stripping, found %v", p.Type)
			}
		}
	}

	// The image-only message contributes nothing and must be dropped
	// entirely, not left behind as an empty message.
	for _, m := range got {
		if len(m.Content) == 0 {
			t.Fatalf("stripToText must not emit empty messages: %+v", got)
		}
	}
}

func TestStripToTextMergesAdjacentSameRoleMessages(t *testing.T) {
	// Regression test: dropping a tool-result message must not leave two
	// consecutive assistant messages, which most chat APIs reject.
	msgs := []provider.Message{
		goai.UserMessage("run ls"),
		{Role: provider.RoleAssistant, Content: []provider.Part{{Type: provider.PartToolCall, ToolName: "exec", ToolCallID: "1"}}},
		{Role: provider.RoleTool, Content: []provider.Part{{Type: provider.PartToolResult, ToolCallID: "1", ToolOutput: "file1\nfile2"}}},
		goai.AssistantMessage("there are two files"),
	}
	got := stripToText(msgs)

	for i := 1; i < len(got); i++ {
		if got[i].Role == got[i-1].Role {
			t.Fatalf("found adjacent same-role messages at index %d: %+v", i, got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("expected the two assistant entries to merge into one, got %d messages: %+v", len(got), got)
	}
	if got[1].Role != provider.RoleAssistant {
		t.Fatalf("expected merged message to be assistant, got %v", got[1].Role)
	}
}

func TestStripToTextEmptyInput(t *testing.T) {
	if got := stripToText(nil); len(got) != 0 {
		t.Fatalf("expected empty result for empty input, got %+v", got)
	}
}

// Both cases below return before maybeCompact would ever call a.Model, so
// a nil Model is fine - these only test the threshold/no-steps short
// circuits, not the actual compaction LLM call (exercised end-to-end
// manually against a real provider; see spec 4.2 for the documented design).

func TestMaybeCompact_BelowThresholdDoesNothing(t *testing.T) {
	a := &Agent{ContextWindow: 1000}
	sess := &Session{ID: "s1"}
	sess.AppendUser("hello")
	a.Session = sess

	result := &goai.TextResult{
		Steps: []goai.StepResult{{Usage: provider.Usage{InputTokens: 100, OutputTokens: 50}}},
	}
	before := len(a.Session.Messages)
	a.maybeCompact(context.Background(), result)
	if len(a.Session.Messages) != before {
		t.Fatalf("expected no compaction below threshold, messages changed from %d to %d", before, len(a.Session.Messages))
	}
}

func TestMaybeCompact_NoStepsIsNoop(t *testing.T) {
	a := &Agent{ContextWindow: 100}
	sess := &Session{ID: "s1"}
	sess.AppendUser("hello")
	a.Session = sess

	result := &goai.TextResult{}
	before := len(a.Session.Messages)
	a.maybeCompact(context.Background(), result)
	if len(a.Session.Messages) != before {
		t.Fatalf("expected no-op when there are no steps")
	}
}
