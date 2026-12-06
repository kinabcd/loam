package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/zendev-sh/goai/provider"
)

// streamScript is one model call's worth of chunks.
type streamScript struct {
	reasoning string
	text      string
	toolCalls []ToolCall
	finish    provider.FinishReason
	usage     provider.Usage
}

// scriptedStreamModel is a provider.LanguageModel fake whose DoStream returns
// a pre-scripted chunk sequence per call (call 1 -> scripts[0], ...). It is
// the DoStream-based counterpart of toolCallFakeModel, used to test
// runToolLoop directly.
type scriptedStreamModel struct {
	mu           sync.Mutex
	calls        int
	scripts      []streamScript
	seenMessages [][]provider.Message
}

func (m *scriptedStreamModel) ModelID() string { return "fake-scripted" }

func (m *scriptedStreamModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *scriptedStreamModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.mu.Lock()
	n := m.calls
	m.calls++
	m.seenMessages = append(m.seenMessages, append([]provider.Message(nil), params.Messages...))
	m.mu.Unlock()
	if n >= len(m.scripts) {
		return nil, fmt.Errorf("scriptedStreamModel: no script for call %d", n+1)
	}
	s := m.scripts[n]
	ch := make(chan provider.StreamChunk, 16)
	go func() {
		defer close(ch)
		if s.reasoning != "" {
			ch <- provider.StreamChunk{Type: provider.ChunkReasoning, Text: s.reasoning}
		}
		if s.text != "" {
			ch <- provider.StreamChunk{Type: provider.ChunkText, Text: s.text}
		}
		for _, tc := range s.toolCalls {
			ch <- provider.StreamChunk{
				Type:       provider.ChunkToolCall,
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				ToolInput:  string(tc.Input),
			}
		}
		ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: s.finish, Usage: s.usage}
	}()
	return &provider.StreamResult{Stream: ch}, nil
}

func echoTool() Tool {
	return NewTool("echo", "echo back", "",
		func(ctx context.Context, in struct {
			Text string `json:"text"`
		}) (string, error) {
			return in.Text, nil
		})
}

func baseParams() provider.GenerateParams {
	return provider.GenerateParams{}
}

func baseReq(tools ...Tool) *TurnRequest {
	return &TurnRequest{InitMessages: Messages{
		{Role: RoleUser, Content: []Part{{Type: PartText, Text: "say hi"}}},
	}, Tools: tools}
}

// TestRunToolLoopMultiStep verifies the core loop: step 1 requests a tool
// call, the tool runs, the round trip is appended, and step 2 produces the
// final answer.
func TestRunToolLoopMultiStep(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls, usage: provider.Usage{InputTokens: 10, OutputTokens: 5}},
		{text: "done", finish: provider.FinishStop, usage: provider.Usage{InputTokens: 20, OutputTokens: 2}},
	}}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if model.calls != 2 {
		t.Fatalf("model called %d times, want 2", model.calls)
	}
	// FinalMessages is the complete transcript: initial user message,
	// the tool round trip, and the final assistant message.
	if len(result.FinalMessages) != 4 {
		t.Fatalf("len(FinalMessages) = %d, want 4: %+v", len(result.FinalMessages), result.FinalMessages)
	}
	if result.FinalMessages[3].Role != RoleAssistant || result.FinalMessages[3].Content[0].Text != "done" {
		t.Fatalf("FinalMessages must end with the final assistant message, got %+v", result.FinalMessages[3])
	}
	if result.Text() != "done" {
		t.Fatalf("Text = %q, want %q", result.Text(), "done")
	}
	if len(result.Steps) != 2 {
		t.Fatalf("len(Steps) = %d, want 2", len(result.Steps))
	}
	if result.TotalUsage.InputTokens != 30 || result.TotalUsage.OutputTokens != 7 {
		t.Fatalf("TotalUsage = %+v, want input 30 / output 7", result.TotalUsage)
	}
	if result.FinishReason != provider.FinishStop {
		t.Fatalf("FinishReason = %q, want %q", result.FinishReason, provider.FinishStop)
	}
	if result.StepsExhausted {
		t.Fatal("StepsExhausted = true, want false")
	}

	// Step 1 must carry the executed tool result.
	if len(result.Steps[0].ToolResults) != 1 || result.Steps[0].ToolResults[0].Output != "hi" {
		t.Fatalf("step 1 ToolResults = %+v, want one result with output %q", result.Steps[0].ToolResults, "hi")
	}

	// ResponseMessages: assistant (tool call) + tool message + final assistant.
	rm := result.ResponseMessages
	if len(rm) != 3 {
		t.Fatalf("len(ResponseMessages) = %d, want 3: %+v", len(rm), rm)
	}
	if rm[0].Role != RoleAssistant {
		t.Fatalf("ResponseMessages[0].Role = %q, want assistant", rm[0].Role)
	}
	foundToolCall := false
	for _, p := range rm[0].Content {
		if p.Type == PartToolCall && p.ToolName == "echo" && p.ToolCallID == "call_1" {
			foundToolCall = true
		}
	}
	if !foundToolCall {
		t.Fatalf("ResponseMessages[0] missing tool-call part: %+v", rm[0].Content)
	}
	if rm[1].Role != RoleTool {
		t.Fatalf("ResponseMessages[1].Role = %q, want tool", rm[1].Role)
	}
	if len(rm[1].Content) != 1 || rm[1].Content[0].Type != PartToolResult || rm[1].Content[0].ToolOutput != "hi" {
		t.Fatalf("ResponseMessages[1] = %+v, want one tool-result part with output %q", rm[1].Content, "hi")
	}
	if rm[2].Role != RoleAssistant || rm[2].Content[0].Text != "done" {
		t.Fatalf("ResponseMessages[2] = %+v, want final assistant message", rm[2])
	}
}

// TestRunToolLoopSequentialOrder verifies tool calls execute in call order
// (always-sequential decision).
func TestRunToolLoopSequentialOrder(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{
			{ID: "call_a", Name: "echo", Input: json.RawMessage(`{"text":"a"}`)},
			{ID: "call_b", Name: "echo", Input: json.RawMessage(`{"text":"b"}`)},
		}, finish: provider.FinishToolCalls},
		{text: "ok", finish: provider.FinishStop},
	}}

	var mu sync.Mutex
	var order []string
	tools := []Tool{
		NewTool("echo", "echo back", "",
			func(ctx context.Context, in struct {
				Text string `json:"text"`
			}) (string, error) {
				mu.Lock()
				order = append(order, in.Text)
				mu.Unlock()
				return in.Text, nil
			})}

	if _, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(tools...), 10, 0, loopHooks{}); err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "a" || order[1] != "b" {
		t.Fatalf("tool execution order = %v, want [a b]", order)
	}
}

// TestRunToolLoopErrorTruncation verifies tool errors are truncated to 500
// runes with an ellipsis before being fed back to the model.
func TestRunToolLoopErrorTruncation(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "boom", Input: json.RawMessage(`{}`)}}, finish: provider.FinishToolCalls},
		{text: "ok", finish: provider.FinishStop},
	}}
	longErr := strings.Repeat("x", 600)
	tools := []Tool{
		NewTool("boom", "always fails", "",
			func(ctx context.Context, in struct{}) (string, error) {
				return "", fmt.Errorf("%s", longErr)
			})}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(tools...), 10, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}

	tr := result.Steps[0].ToolResults[0]
	if !tr.IsError {
		t.Fatal("ToolResults[0].IsError = false, want true")
	}
	want := "error: " + strings.Repeat("x", 500) + "..."
	if tr.Output != want {
		t.Fatalf("ToolResults[0].Output len = %d, want %d (500 runes + prefix + ellipsis)", len(tr.Output), len(want))
	}

	// The tool message fed back to the model carries the same truncated text.
	rm := result.ResponseMessages
	if len(rm) != 3 || rm[1].Role != RoleTool {
		t.Fatalf("ResponseMessages = %+v, want assistant + tool + final assistant", rm)
	}
	if rm[1].Content[0].ToolOutput != want {
		t.Fatalf("tool message output len = %d, want %d", len(rm[1].Content[0].ToolOutput), len(want))
	}
}

// TestRunToolLoopStepsExhausted verifies the loop stops at maxSteps and flags
// StepsExhausted when the last step still requested tools.
func TestRunToolLoopStepsExhausted(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "c1", Name: "echo", Input: json.RawMessage(`{"text":"1"}`)}}, finish: provider.FinishToolCalls},
		{toolCalls: []ToolCall{{ID: "c2", Name: "echo", Input: json.RawMessage(`{"text":"2"}`)}}, finish: provider.FinishToolCalls},
		{toolCalls: []ToolCall{{ID: "c3", Name: "echo", Input: json.RawMessage(`{"text":"3"}`)}}, finish: provider.FinishToolCalls},
	}}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 3, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if !result.StepsExhausted {
		t.Fatal("StepsExhausted = false, want true")
	}
	if len(result.Steps) != 3 {
		t.Fatalf("len(Steps) = %d, want 3", len(result.Steps))
	}
	if model.calls != 3 {
		t.Fatalf("model called %d times, want 3", model.calls)
	}
}

// TestRunToolLoopReasoningExcludedFromText verifies reasoning chunks never
// leak into Text, and that the final assistant message in ResponseMessages
// keeps the reasoning part (for providers that require it on replay).
func TestRunToolLoopReasoningExcludedFromText(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{reasoning: "thinking hard", text: "final answer", finish: provider.FinishStop},
	}}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(), 10, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if result.Text() != "final answer" {
		t.Fatalf("Text = %q, want %q", result.Text(), "final answer")
	}
	if result.Reasoning() != "thinking hard" {
		t.Fatalf("Reasoning = %q, want %q", result.Reasoning(), "thinking hard")
	}

	rm := result.ResponseMessages
	if len(rm) != 1 || rm[0].Role != RoleAssistant {
		t.Fatalf("ResponseMessages = %+v, want one assistant message", rm)
	}
	var hasReasoning, hasText bool
	for _, p := range rm[0].Content {
		if p.Type == PartReasoning && p.Text == "thinking hard" {
			hasReasoning = true
		}
		if p.Type == PartText && p.Text == "final answer" {
			hasText = true
		}
	}
	if !hasReasoning || !hasText {
		t.Fatalf("ResponseMessages[0] = %+v, want reasoning + text parts", rm[0].Content)
	}
}

// TestRunToolLoopBeforeStepReplacesHistory verifies onBeforeStep can REPLACE
// the message history (compaction) between steps, and that the
// ResponseMessages delta is unaffected by the replacement.
func TestRunToolLoopOnBeforeStepReplacesHistory(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls},
		{text: "done", finish: provider.FinishStop},
	}}

	// Capture the messages the model actually receives on each call.
	model.mu.Lock()
	model.seenMessages = make([][]provider.Message, 0, 2)
	model.mu.Unlock()

	hooks := loopHooks{
		onBeforeStep: func(ctx Context, step int, messages Messages) Messages {
			// Compact: drop everything and keep only a summary.
			return Messages{
				{Role: RoleUser, Content: []Part{{Type: PartText, Text: "[compacted] user asked to say hi"}}},
			}
		},
	}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, hooks)
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if result.Text() != "done" {
		t.Fatalf("Text = %q, want %q", result.Text(), "done")
	}

	model.mu.Lock()
	// Step 2's input must be the compacted history, not the full round trip.
	if len(model.seenMessages) != 2 {
		t.Fatalf("model saw %d calls, want 2", len(model.seenMessages))
	}
	seen := model.seenMessages[1]
	model.mu.Unlock()
	if len(seen) != 1 || seen[0].Content[0].Text != "[compacted] user asked to say hi" {
		t.Fatalf("step 2 saw %d messages: %+v, want the compacted history", len(seen), seen)
	}

	// The ResponseMessages delta must still contain the full round trip
	// (assistant tool-call + tool result), independent of the compaction.
	rm := result.ResponseMessages
	if len(rm) != 3 || rm[0].Role != RoleAssistant || rm[1].Role != RoleTool || rm[2].Role != RoleAssistant {
		t.Fatalf("ResponseMessages = %+v, want assistant + tool + final assistant", rm)
	}
}

// TestRunToolLoopOnAfterStepFiresEveryStep verifies onAfterStep fires after
// every step (including the final no-tool step), sees the complete history
// (the final assistant message is appended before it runs), and can REPLACE
// the history for the next step.
func TestRunToolLoopOnAfterStepFiresEveryStep(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls},
		{text: "done", finish: provider.FinishStop},
	}}

	model.mu.Lock()
	model.seenMessages = make([][]provider.Message, 0, 2)
	model.mu.Unlock()

	var mu sync.Mutex
	var firedSteps []int
	var finalStepRoles []Role
	hooks := loopHooks{
		onAfterStep: func(ctx Context, step int, messages Messages, contextTokens int) Messages {
			mu.Lock()
			firedSteps = append(firedSteps, step)
			if step == 2 {
				for _, m := range messages {
					finalStepRoles = append(finalStepRoles, m.Role)
				}
			}
			mu.Unlock()
			// Compact on the tool step: the next step must see this instead.
			if step == 1 {
				return Messages{
					{Role: RoleUser, Content: []Part{{Type: PartText, Text: "[compacted]"}}},
				}
			}
			return messages
		},
	}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, hooks)
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if result.Text() != "done" {
		t.Fatalf("Text = %q, want %q", result.Text(), "done")
	}

	mu.Lock()
	if len(firedSteps) != 2 || firedSteps[0] != 1 || firedSteps[1] != 2 {
		t.Fatalf("onAfterStep fired for steps %v, want [1 2]", firedSteps)
	}
	// On the final step the hook must see the final assistant message.
	if len(finalStepRoles) != 2 || finalStepRoles[0] != RoleUser || finalStepRoles[1] != RoleAssistant {
		t.Fatalf("final step saw roles %v, want [user assistant]", finalStepRoles)
	}
	mu.Unlock()

	// Step 2's input must be the compacted history from step 1's onAfterStep.
	model.mu.Lock()
	if len(model.seenMessages) != 2 {
		t.Fatalf("model saw %d calls, want 2", len(model.seenMessages))
	}
	seen := model.seenMessages[1]
	model.mu.Unlock()
	if len(seen) != 1 || seen[0].Content[0].Text != "[compacted]" {
		t.Fatalf("step 2 saw %d messages: %+v, want the compacted history", len(seen), seen)
	}

	// ResponseMessages is independent of onAfterStep's replacement.
	rm := result.ResponseMessages
	if len(rm) != 3 || rm[0].Role != RoleAssistant || rm[1].Role != RoleTool || rm[2].Role != RoleAssistant {
		t.Fatalf("ResponseMessages = %+v, want assistant + tool + final assistant", rm)
	}
}

// TestRunToolLoopOnAfterStepContextTokens verifies the onAfterStep hook's
// contextTokens parameter reports the step's context token usage (input +
// cache read + cache write + output). HighContextUsage is computed by the
// Agent layer, not the loop.
func TestRunToolLoopOnAfterStepContextTokens(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{text: "done", finish: provider.FinishStop, usage: provider.Usage{InputTokens: 60, CacheReadTokens: 10, CacheWriteTokens: 5, OutputTokens: 2}},
	}}

	var mu sync.Mutex
	var tokens int
	hooks := loopHooks{
		onAfterStep: func(ctx Context, step int, messages Messages, contextTokens int) Messages {
			mu.Lock()
			tokens = contextTokens
			mu.Unlock()
			return messages
		},
	}

	if _, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(), 10, 0, hooks); err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	mu.Lock()
	if tokens != 77 {
		t.Fatalf("ContextTokens = %d, want 77 (60+10+5+2)", tokens)
	}
	mu.Unlock()
}

// TestRunToolLoopEmitsStepDeltas verifies the onStepDelta callback and the
// tool hooks receive the full event sequence in order: text deltas, step
// finish, tool call, tool result.
func TestRunToolLoopEmitsStepDeltas(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{reasoning: "think", text: "let me check", toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls},
		{text: "done", finish: provider.FinishStop},
	}}

	var mu sync.Mutex
	var events []string
	record := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}
	hooks := loopHooks{
		onStepDelta: func(step int, thinking string, text string) {
			if thinking != "" {
				record("thinking:" + thinking)
			} else {
				record("text:" + text)
			}
		},
		onStepFinish: func(sr StepResult) {
			record("stepfinish:" + string(sr.FinishReason))
		},
		onBeforeToolCall: func(step int, tool Tool, tc ToolCall) {
			record("toolcall:" + tc.Name)
		},
		onAfterToolCall: func(step int, tr ToolResult) {
			record("toolresult:" + tr.Output)
		},
	}

	if _, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, hooks); err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"thinking:think",
		"text:let me check",
		"stepfinish:tool-calls",
		"toolcall:echo",
		"toolresult:hi",
		"text:done",
		"stepfinish:stop",
	}
	if len(events) != len(want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("events[%d] = %q, want %q (full: %v)", i, events[i], want[i], events)
		}
	}
}

// TestRunToolLoopUnknownTool verifies an unknown tool name produces an error
// tool result (so the model can self-correct) instead of aborting the loop.
func TestRunToolLoopUnknownTool(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "nope", Input: json.RawMessage(`{}`)}}, finish: provider.FinishToolCalls},
		{text: "ok", finish: provider.FinishStop},
	}}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	tr := result.Steps[0].ToolResults[0]
	if !tr.IsError {
		t.Fatal("ToolResults[0].IsError = false, want true")
	}
	if !strings.Contains(tr.Output, `unknown tool "nope"`) || !strings.Contains(tr.Output, "echo") {
		t.Fatalf("ToolResults[0].Output = %q, want unknown-tool error listing available tools", tr.Output)
	}
}

// TestRunToolLoopOnAfterToolCall verifies onAfterToolCall fires once per
// tool with the full ToolResult, including the error case.
func TestRunToolLoopOnAfterToolCall(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{
			{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)},
			{ID: "call_2", Name: "nope", Input: json.RawMessage(`{}`)},
		}, finish: provider.FinishToolCalls},
		{text: "ok", finish: provider.FinishStop},
	}}

	var got []ToolResult
	hooks := loopHooks{
		onAfterToolCall: func(step int, result ToolResult) {
			got = append(got, result)
		},
	}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, hooks)
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("onAfterToolCall fired %d times, want 2", len(got))
	}
	if got[0].ToolCallID != "call_1" || got[0].ToolName != "echo" || got[0].Output != "hi" || got[0].IsError {
		t.Fatalf("got[0] = %+v, want successful echo result", got[0])
	}
	if got[1].ToolCallID != "call_2" || !got[1].IsError || got[1].Error == nil {
		t.Fatalf("got[1] = %+v, want error result with Error set", got[1])
	}
	// The hook must observe the same results that end up on the step.
	if len(result.Steps[0].ToolResults) != 2 {
		t.Fatalf("Steps[0].ToolResults = %d, want 2", len(result.Steps[0].ToolResults))
	}
}

// TestRunToolLoopInvalidToolInput checks that a tool call whose input is not
// valid JSON still produces a history that serializes, and the tool call
// fails as an error result.
func TestRunToolLoopInvalidToolInput(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text": "cut off`)}}, finish: provider.FinishToolCalls},
		{text: "ok", finish: provider.FinishStop},
	}}

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(echoTool()), 10, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if !result.Steps[0].ToolResults[0].IsError {
		t.Fatal("ToolResults[0].IsError = false, want true")
	}
	if _, err := json.Marshal(result.FinalMessages); err != nil {
		t.Fatalf("FinalMessages does not serialize: %v", err)
	}
	if _, err := json.Marshal(result.ResponseMessages); err != nil {
		t.Fatalf("ResponseMessages does not serialize: %v", err)
	}
}

func TestRunToolLoopRecordsToolEmoji(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls},
		{text: "done", finish: provider.FinishStop},
	}}
	tool := echoTool()
	tool.Emoji = "📣"

	result, err := runToolLoop(&agentContext{Context: context.Background()}, model, baseParams(), baseReq(tool), 10, 0, loopHooks{})
	if err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}
	if got := result.Steps[0].ToolCalls[0].Emoji; got != "📣" {
		t.Fatalf("step tool call emoji = %q, want 📣", got)
	}
	if got := result.ResponseMessages[0].Content[0].ToolEmoji; got != "📣" {
		t.Fatalf("recorded part emoji = %q, want 📣", got)
	}
}
