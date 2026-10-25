package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/zendev-sh/goai/provider"
)

// streamingFakeModel emits a reasoning chunk followed by a text chunk, then
// finishes - simulating a provider (e.g. the loquat qwen3 endpoint) that
// returns reasoning_content separately from content.
type streamingFakeModel struct {
	reasoning string
	text      string
}

func (m *streamingFakeModel) ModelID() string { return "fake-stream" }

func (m *streamingFakeModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return &provider.GenerateResult{Text: m.text, FinishReason: provider.FinishStop}, nil
}

func (m *streamingFakeModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	ch := make(chan provider.StreamChunk, 3)
	go func() {
		defer close(ch)
		ch <- provider.StreamChunk{Type: provider.ChunkReasoning, Text: m.reasoning}
		ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.text}
		ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
	}()
	return &provider.StreamResult{Stream: ch}, nil
}

func newTestAgent(t *testing.T, model provider.LanguageModel) *Agent {
	t.Helper()
	loamPath := t.TempDir()
	a, err := New(AgentConfig{Name: "test", LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

// TestProcessStreamStripsReasoningFromResultText is a regression test for the
// bug found via live manual testing against the loquat endpoint: replies sent
// through the gateway's Telegram/console channels started with a visible
// "thinking" preamble ahead of the real answer. Root cause: goai's
// TurnResult.Text, for the StreamText path only, includes reasoning tokens
// "for backward compatibility" (see goai's own doc comment on TurnResult.Text
// and StepResult.Text) - unlike GenerateText, whose Text is already
// reasoning-free. processStream must rebuild Text from Steps[i].Text so
// Process's result is consistently clean regardless of which path ran.
func TestProcessStreamStripsReasoningFromResultText(t *testing.T) {
	model := &streamingFakeModel{
		reasoning: "The user wants a greeting. I should keep it short.",
		text:      "Hi there!",
	}
	a := newTestAgent(t, model)
	a.Plugins = Plugins{{
		HookStepDelta: func(Context, int, string, string) {},
	}}

	result, err := a.Process(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}

	if result.Text() != "Hi there!" {
		t.Fatalf("result.Text() = %q, want %q (reasoning leaked into the answer text)", result.Text(), "Hi there!")
	}
}

// TestProcessAnswerHookFiresBeforeAfterChat is a regression test for the
// requested fix: a caller (gateway/router.go's replyTo) must be able to send
// the reply to the user before Process runs its housekeeping - in
// particular before AfterChat, since MemoryPlugin's AfterChat can spawn a
// multi-second sub-agent call. HookAnswer must fire with the final
// (reasoning-stripped) text before any HookAfterChat plugin runs.
func TestProcessAnswerHookFiresBeforeAfterChat(t *testing.T) {
	model := &streamingFakeModel{text: "Hi there!"}
	a := newTestAgent(t, model)

	var order []string
	a.Plugins = Plugins{{
		HookAnswer: func(ctx Context, result *TurnResult) {
			order = append(order, "answer_hook:"+result.Text())
		},
		HookAfterChat: func(ctx Context, req *TurnRequest, result *TurnResult) {
			order = append(order, "after_chat")
		},
	}}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process: %v", err)
	}

	if len(order) != 2 || order[0] != "answer_hook:Hi there!" || order[1] != "after_chat" {
		t.Fatalf("hook/AfterChat order = %v, want [answer_hook:Hi there! after_chat]", order)
	}
}

// TestProcessBeforeChatSkipAfterChatGetsFullHistory verifies that when
// BeforeChat skips the model call, AfterChat still receives the full
// transcript: the user message plus the synthetic assistant reply.
func TestProcessBeforeChatSkipAfterChatGetsFullHistory(t *testing.T) {
	a := newTestAgent(t, &streamingFakeModel{text: "unused"})

	var got Messages
	var gotReq *TurnRequest
	a.Plugins = Plugins{{
		HookBeforeChat: func(ctx Context, req *TurnRequest) (string, bool) {
			return "skipped reply", true
		},
		HookAfterChat: func(ctx Context, req *TurnRequest, result *TurnResult) {
			got = result.FinalMessages
			gotReq = req
		},
	}}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("AfterChat got %d messages, want 2: %+v", len(got), got)
	}
	if got[0].Role != provider.RoleUser || got[0].Content[0].Text != "hello" {
		t.Fatalf("first message = %+v, want user 'hello'", got[0])
	}
	if got[1].Role != provider.RoleAssistant || got[1].Content[0].Text != "skipped reply" {
		t.Fatalf("second message = %+v, want assistant 'skipped reply'", got[1])
	}
	if gotReq.RequestMessage.Role != provider.RoleUser || gotReq.RequestMessage.Content[0].Text != "hello" {
		t.Fatalf("RequestMessage = %+v, want user 'hello'", gotReq.RequestMessage)
	}
}

// TestBeforeChatRunsAllHooksAfterSkip verifies that a skip=true from an
// earlier hook does not stop later hooks from running, and that the first
// skip's response is the one returned.
func TestBeforeChatRunsAllHooksAfterSkip(t *testing.T) {
	var secondRan bool
	ps := Plugins{
		{HookBeforeChat: func(ctx Context, req *TurnRequest) (string, bool) {
			return "first skip", true
		}},
		{HookBeforeChat: func(ctx Context, req *TurnRequest) (string, bool) {
			secondRan = true
			return "second skip", true
		}},
	}

	resp, skip := ps.BeforeChat(&agentContext{Context: context.Background()}, &TurnRequest{})
	if !skip {
		t.Fatal("skip = false, want true")
	}
	if resp != "first skip" {
		t.Fatalf("resp = %q, want %q", resp, "first skip")
	}
	if !secondRan {
		t.Fatal("second hook did not run after first hook skipped")
	}
}

// toolCallFakeModel drives the tool loop via DoStream: the first model call
// requests a call to the "echo" tool, the second (after the tool result is
// appended) returns the final text. This is the minimal shape needed to make
// Process actually execute a tool, so HookBeforeToolCall fires for real.
type toolCallFakeModel struct {
	mu     sync.Mutex
	calls  int
	toolID string
}

func (m *toolCallFakeModel) ModelID() string { return "fake-toolcall" }

func (m *toolCallFakeModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.mu.Unlock()
	if n == 1 {
		return &provider.GenerateResult{
			ToolCalls: []provider.ToolCall{{
				ID:    "call_1",
				Name:  "echo",
				Input: json.RawMessage(`{"text":"hi"}`),
			}},
			FinishReason: provider.FinishToolCalls,
		}, nil
	}
	return &provider.GenerateResult{Text: "done", FinishReason: provider.FinishStop}, nil
}

func (m *toolCallFakeModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.mu.Unlock()

	ch := make(chan provider.StreamChunk, 4)
	go func() {
		defer close(ch)
		if n == 1 {
			ch <- provider.StreamChunk{Type: provider.ChunkToolCall, ToolCallID: "call_1", ToolName: "echo", ToolInput: `{"text":"hi"}`}
			ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishToolCalls}
		} else {
			ch <- provider.StreamChunk{Type: provider.ChunkText, Text: "done"}
			ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
		}
	}()
	return &provider.StreamResult{Stream: ch}, nil
}

// TestProcessToolCallHookFires verifies that a plugin's HookBeforeToolCall is
// invoked (with the tool name and input) right before the tool executes, on
// the non-streaming path. This is the hook the gateway's Telegram reply
// plugin will use to show the user which tool the agent is running.
func TestProcessToolCallHookFires(t *testing.T) {
	model := &toolCallFakeModel{}
	a := newTestAgent(t, model)

	var mu sync.Mutex
	var gotSteps []int
	var gotCalls []ToolCall
	a.Plugins = Plugins{
		{
			Tools: func() []Tool {
				return []Tool{NewTool("echo", "echo back", "",
					func(ctx context.Context, in struct {
						Text string `json:"text"`
					}) (string, error) {
						return in.Text, nil
					})}
			},
			HookBeforeToolCall: func(ctx Context, step int, tool Tool, toolCall ToolCall) {
				mu.Lock()
				gotSteps = append(gotSteps, step)
				gotCalls = append(gotCalls, toolCall)
				mu.Unlock()
			},
		},
	}

	if _, err := a.Process(context.Background(), "say hi"); err != nil {
		t.Fatalf("Process: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotCalls) != 1 {
		t.Fatalf("HookBeforeToolCall fired %d times, want 1: %+v", len(gotCalls), gotCalls)
	}
	if gotSteps[0] != 1 {
		t.Fatalf("Step = %d, want 1", gotSteps[0])
	}
	if gotCalls[0].Name != "echo" {
		t.Fatalf("Name = %q, want %q", gotCalls[0].Name, "echo")
	}
	if string(gotCalls[0].Input) != `{"text":"hi"}` {
		t.Fatalf("Input = %s, want %s", gotCalls[0].Input, `{"text":"hi"}`)
	}
}

// TestProcessStepResultToolCallInputString verifies that ResolveInput's
// output lands on StepResult.ToolCalls (not just the HookBeforeToolCall copy).
func TestProcessStepResultToolCallInputString(t *testing.T) {
	model := &toolCallFakeModel{}
	a := newTestAgent(t, model)

	tool := NewTool("echo", "echo back", "",
		func(ctx context.Context, in struct {
			Text string `json:"text"`
		}) (string, error) {
			return in.Text, nil
		})
	tool.ResolveInput = ResolveInputThen("echo", func(ctx context.Context, in struct {
		Text string `json:"text"`
	}) (string, error) {
		return in.Text, nil
	})

	a.Plugins = Plugins{
		{
			Tools: func() []Tool { return []Tool{tool} },
		},
	}

	result, err := a.Process(context.Background(), "say hi")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}

	if len(result.Steps) < 1 || len(result.Steps[0].ToolCalls) != 1 {
		t.Fatalf("step 1 has %d tool calls, want 1: %+v", len(result.Steps[0].ToolCalls), result.Steps)
	}
	if got := result.Steps[0].ToolCalls[0].InputString; got != "hi" {
		t.Fatalf("InputString = %q, want %q", got, "hi")
	}
}

// TestProcessStepFinishHookFires verifies that a plugin's HookStepFinish is
// invoked once per generation step, on the non-streaming path. toolCallFakeModel
// produces two steps (a tool-call step, then a final-text step), so the hook
// must fire twice with the correct step numbers.
func TestProcessStepFinishHookFires(t *testing.T) {
	model := &toolCallFakeModel{}
	a := newTestAgent(t, model)

	var mu sync.Mutex
	var steps []StepResult
	a.Plugins = Plugins{
		{
			Tools: func() []Tool {
				return []Tool{NewTool("echo", "echo back", "",
					func(ctx context.Context, in struct {
						Text string `json:"text"`
					}) (string, error) {
						return in.Text, nil
					})}
			},
			HookStepFinish: func(ctx Context, step StepResult) {
				mu.Lock()
				steps = append(steps, step)
				mu.Unlock()
			},
		},
	}

	if _, err := a.Process(context.Background(), "say hi"); err != nil {
		t.Fatalf("Process: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(steps) != 2 {
		t.Fatalf("HookStepFinish fired %d times, want 2: %+v", len(steps), steps)
	}
	if steps[0].Number != 1 || steps[1].Number != 2 {
		t.Fatalf("step numbers = [%d %d], want [1 2]", steps[0].Number, steps[1].Number)
	}
	// Step 1 requested the tool call; step 2 produced the final text.
	if len(steps[0].ToolCalls) != 1 || steps[0].ToolCalls[0].Name != "echo" {
		t.Fatalf("step 1 ToolCalls = %+v, want one call to echo", steps[0].ToolCalls)
	}
	if steps[1].Text != "done" {
		t.Fatalf("step 2 Text = %q, want %q", steps[1].Text, "done")
	}
}
