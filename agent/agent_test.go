package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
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

// TestProcessCommandSkipsModel verifies that a triggered command is handled
// by its Run func: the model is not called, BeforeChat still runs (before
// the command), and the command's output becomes the turn's reply.
func TestProcessCommandSkipsModel(t *testing.T) {
	model := &streamingFakeModel{text: "should not be used"}
	a := newTestAgent(t, model)

	var order []string
	var gotInput string
	a.Plugins = Plugins{{
		HookBeforeChat: func(ctx Context, req *TurnRequest) {
			order = append(order, "before_chat")
		},
		Commands: func() []Command {
			return []Command{{
				Name:        "hello",
				Description: "greet",
				Run: func(ctx Context, req *TurnRequest) string {
					order = append(order, "command")
					gotInput = strings.TrimSpace(strings.TrimPrefix(req.Text(), "/hello"))
					return "hello " + gotInput
				},
			}}
		},
	}}

	result, err := a.Process(context.Background(), "/hello world")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(order) != 2 || order[0] != "before_chat" || order[1] != "command" {
		t.Fatalf("hook order = %v, want [before_chat command]", order)
	}
	if gotInput != "world" {
		t.Fatalf("command input = %q, want %q", gotInput, "world")
	}
	if result.Text() != "hello world" {
		t.Fatalf("result.Text() = %q, want %q", result.Text(), "hello world")
	}
}

// TestMatchCommand verifies command matching: leading slash required, first
// word only, remainder passed through, first plugin wins on duplicates.
func TestMatchCommand(t *testing.T) {
	ps := Plugins{
		{Commands: func() []Command {
			return []Command{{Name: "a", Run: func(Context, *TurnRequest) string { return "a" }}}
		}},
		{Commands: func() []Command {
			return []Command{
				{Name: "a", Run: func(Context, *TurnRequest) string { return "a2" }},
				{Name: "b", Run: func(Context, *TurnRequest) string { return "b" }},
			}
		}},
	}

	cases := []struct {
		input    string
		wantName string
		wantRest string
		wantOK   bool
	}{
		{"/a", "a", "", true},
		{"/a x y", "a", "x y", true},
		{"/a   spaced   out  ", "a", "spaced   out", true},
		{"/b", "b", "", true},
		{"a", "", "", false},
		{"a b", "", "", false},
		{"/unknown", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		cmd, rest, ok := ps.MatchCommand(tc.input)
		if ok != tc.wantOK {
			t.Fatalf("MatchCommand(%q) ok = %v, want %v", tc.input, ok, tc.wantOK)
		}
		if !ok {
			continue
		}
		if cmd.Name != tc.wantName {
			t.Fatalf("MatchCommand(%q) name = %q, want %q", tc.input, cmd.Name, tc.wantName)
		}
		if rest != tc.wantRest {
			t.Fatalf("MatchCommand(%q) rest = %q, want %q", tc.input, rest, tc.wantRest)
		}
	}

	// First plugin wins on duplicate names.
	cmd, _, _ := ps.MatchCommand("/a")
	if resp := cmd.Run(NewContext(context.Background()), &TurnRequest{}); resp != "a" {
		t.Fatal("duplicate command name: first plugin should win")
	}
}

// TestProcessCommandRewritesHistory verifies that a command's Run can
// rewrite req.InitMessages (e.g. /compact): the reply is appended to the
// rewritten history, and AfterChat sees it as the final history.
func TestProcessCommandRewritesHistory(t *testing.T) {
	a := newTestAgent(t, &streamingFakeModel{text: "unused"})

	var final Messages
	a.Plugins = Plugins{{
		Commands: func() []Command {
			return []Command{{
				Name: "compact",
				Run: func(ctx Context, req *TurnRequest) string {
					// Drop everything except the user's command message.
					req.InitMessages = Messages{req.InitMessages[len(req.InitMessages)-1]}
					return "compacted"
				},
			}}
		},
		HookAfterChat: func(ctx Context, req *TurnRequest, result *TurnResult) {
			final = result.FinalMessages
		},
	}}

	if _, err := a.Process(context.Background(), "/compact"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(final) != 2 {
		t.Fatalf("final history has %d messages, want 2: %+v", len(final), final)
	}
	if final[0].Role != provider.RoleUser || final[0].Content[0].Text != "/compact" {
		t.Fatalf("first message = %+v, want user '/compact'", final[0])
	}
	if final[1].Role != provider.RoleAssistant || final[1].Content[0].Text != "compacted" {
		t.Fatalf("second message = %+v, want assistant 'compacted'", final[1])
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

// failingModel rejects every request, like a provider answering non-200.
type failingModel struct{}

func (failingModel) ModelID() string { return "fake-fail" }

func (failingModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return nil, errors.New("provider said no")
}

func (failingModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	return nil, errors.New("provider said no")
}

// TestProcessModelErrorBecomesReply checks that a failed model call goes
// through the normal answer path: the error is the turn's assistant message,
// the answer and after-chat hooks see it, and Process still returns the error.
func TestProcessModelErrorBecomesReply(t *testing.T) {
	a := newTestAgent(t, failingModel{})
	var events []string
	var answered, recorded string
	a.Plugins = Plugins{{
		HookAnswer: func(_ Context, result *TurnResult) {
			events = append(events, "answer")
			answered = result.Text()
		},
		HookAfterChat: func(_ Context, _ *TurnRequest, result *TurnResult) {
			events = append(events, "after")
			recorded = result.ResponseMessages[0].Content[0].Text
		},
	}}

	result, err := a.Process(context.Background(), "hello")
	if err == nil || !strings.Contains(err.Error(), "provider said no") {
		t.Fatalf("Process error = %v, want the provider's error", err)
	}
	if result == nil {
		t.Fatal("Process result is nil, want the error as the reply")
	}
	if strings.Join(events, ",") != "answer,after" {
		t.Fatalf("events = %v, want [answer after]", events)
	}
	if !strings.Contains(answered, "provider said no") || answered != recorded {
		t.Fatalf("answer = %q, recorded = %q", answered, recorded)
	}
}

// TestProcessModelErrorKeepsCompletedSteps checks that when the model fails
// after earlier steps ran tools, those steps stay in the turn and the error
// reply follows them.
func TestProcessModelErrorKeepsCompletedSteps(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls},
	}}
	a := newTestAgent(t, model)
	var recorded Messages
	a.Plugins = Plugins{{
		Tools:         func() []Tool { return []Tool{echoTool()} },
		HookAfterChat: func(_ Context, _ *TurnRequest, result *TurnResult) { recorded = result.ResponseMessages },
	}}

	result, err := a.Process(context.Background(), "hello")
	if err == nil {
		t.Fatal("Process error = nil, want the model's error")
	}
	if len(result.Steps) != 2 || result.Steps[0].ToolResults[0].Output != "hi" || result.Steps[1].Number != 2 {
		t.Fatalf("steps = %+v, want the tool step then the error step", result.Steps)
	}
	// assistant tool call, tool result, error reply
	if len(recorded) != 3 || recorded[1].Role != provider.RoleTool ||
		!strings.Contains(recorded[2].Content[0].Text, "no script for call 2") {
		t.Fatalf("recorded = %+v", recorded)
	}
	last := result.FinalMessages[len(result.FinalMessages)-1]
	if last.Role != provider.RoleAssistant || len(result.FinalMessages) != 4 {
		t.Fatalf("FinalMessages = %+v", result.FinalMessages)
	}
}

// TestProcessInterrupted checks that cancelling the turn's context ends the
// turn with the steps done so far and the interrupted reply, and that the
// answer and after-chat hooks still run with a live context.
func TestProcessInterrupted(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "stop", Input: json.RawMessage(`{}`)}}, finish: provider.FinishToolCalls},
		{text: "never shown", finish: provider.FinishStop},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := NewTool("stop", "cancels the turn", "", func(context.Context, struct{}) (string, error) {
		cancel()
		return "stopped", nil
	})
	a := newTestAgent(t, model)
	var afterErr error
	a.Plugins = Plugins{{
		Tools:         func() []Tool { return []Tool{stop} },
		HookAfterChat: func(ctx Context, _ *TurnRequest, _ *TurnResult) { afterErr = ctx.Err() },
	}}

	result, err := a.Process(ctx, "hello")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Process error = %v, want context.Canceled", err)
	}
	if len(result.Steps) != 2 || result.Steps[0].ToolResults[0].Output != "stopped" || result.Steps[1].Text != InterruptedReply {
		t.Fatalf("steps = %+v, want the tool step then the interrupted reply", result.Steps)
	}
	if afterErr != nil {
		t.Fatalf("after-chat context error = %v, want a live context", afterErr)
	}
}

// TestProcessInsertedInput checks that user messages sent while the turn
// runs go out after the step's tool results, are recorded with the turn, and
// reach HookInsertInput.
func TestProcessInsertedInput(t *testing.T) {
	model := &scriptedStreamModel{scripts: []streamScript{
		{toolCalls: []ToolCall{{ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`)}}, finish: provider.FinishToolCalls},
		{text: "done", finish: provider.FinishStop},
	}}
	pending := []string{"also check this"}
	a := newTestAgent(t, model)
	a.InsertedInput = func() []string {
		out := pending
		pending = nil
		return out
	}
	var inserted []string
	a.Plugins = Plugins{{
		Tools:           func() []Tool { return []Tool{echoTool()} },
		HookInsertInput: func(_ Context, step int, text string) { inserted = append(inserted, strconv.Itoa(step)+":"+text) },
	}}

	result, err := a.Process(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if strings.Join(inserted, ",") != "1:also check this" {
		t.Fatalf("inserted = %v", inserted)
	}
	// the second call sees: user, assistant tool call, tool result, inserted user
	sent := model.seenMessages[1]
	if n := len(sent); n != 4 || sent[2].Role != provider.RoleTool || sent[3].Role != provider.RoleUser ||
		sent[3].Content[0].Text != "also check this" {
		t.Fatalf("second call messages = %+v", sent)
	}
	// recorded: assistant tool call, tool result, inserted user, final answer
	rm := result.ResponseMessages
	if len(rm) != 4 || rm[2].Role != provider.RoleUser || rm[3].Content[0].Text != "done" {
		t.Fatalf("ResponseMessages = %+v", rm)
	}
}

// paramsRecordingModel replies with fixed text and records every request.
type paramsRecordingModel struct {
	calls []provider.GenerateParams
}

func (m *paramsRecordingModel) ModelID() string { return "fake-params" }

func (m *paramsRecordingModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	m.calls = append(m.calls, params)
	return &provider.GenerateResult{Text: "ok", FinishReason: provider.FinishStop}, nil
}

func (m *paramsRecordingModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.calls = append(m.calls, params)
	ch := make(chan provider.StreamChunk, 2)
	ch <- provider.StreamChunk{Type: provider.ChunkText, Text: "ok"}
	ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
	close(ch)
	return &provider.StreamResult{Stream: ch}, nil
}

func TestForkReusesTurnPrefixWithoutHooks(t *testing.T) {
	model := &paramsRecordingModel{}
	a := newTestAgent(t, model)
	hooked := false
	a.Plugins = Plugins{{
		Prompt:         func() string { return "plugin prompt" },
		HookBeforeChat: func(ctx Context, req *TurnRequest) { hooked = true },
		HookStepFinish: func(ctx Context, step StepResult) { hooked = true },
		HookAfterStep:  func(ctx Context, info AfterStepInfo) Messages { hooked = true; return info.Messages },
		HookAfterChat:  func(ctx Context, req *TurnRequest, result *TurnResult) { hooked = true },
		HookBuildMessages: func(ctx Context, messages Messages) Messages {
			hooked = true
			return messages
		},
	}}

	tool := NewTool("noop", "does nothing", "", func(ctx context.Context, in struct{}) (string, error) { return "", nil })
	req := &TurnRequest{SystemPrompt: "turn prompt", Tools: []Tool{tool}}
	var history Messages
	history.AppendUser("hi")
	history.AppendAssistant("hello")

	if _, err := a.Fork(context.Background(), req, history, "save notes", 3); err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if hooked {
		t.Fatalf("expected Fork to run no plugin hooks")
	}
	if len(model.calls) != 1 {
		t.Fatalf("expected one model call, got %d", len(model.calls))
	}
	got := model.calls[0]
	if got.System != "turn prompt" {
		t.Fatalf("expected the turn's system prompt, got %q", got.System)
	}
	if len(got.Tools) != 1 || got.Tools[0].Name != "noop" {
		t.Fatalf("expected the turn's tools, got %+v", got.Tools)
	}
	if len(got.Messages) != 3 || got.Messages[0].Content[0].Text != "hi" || got.Messages[2].Content[0].Text != "save notes" {
		t.Fatalf("expected history followed by the prompt, got %+v", got.Messages)
	}
	if len(history) != 2 {
		t.Fatalf("Fork must not modify the caller's history, got %d messages", len(history))
	}
}

func TestProcessLogsWhyTurnFinished(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	echo := NewTool("echo", "echo", "", func(ctx context.Context, in struct {
		Text string `json:"text"`
	}) (string, error) {
		return in.Text, nil
	})
	cases := []struct {
		name   string
		model  provider.LanguageModel
		steps  int
		input  string
		reason string
	}{
		{"stop", &streamingFakeModel{text: "hi"}, 0, "hello", "stop"},
		{"max_steps", &toolCallFakeModel{}, 1, "hello", "max_steps"},
		{"error", failingModel{}, 0, "hello", "error"},
		{"command", &streamingFakeModel{}, 0, "/ping", "command"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf.Reset()
			a := newTestAgent(t, c.model)
			if c.steps > 0 {
				a.MaxSteps = c.steps
			}
			a.Plugins = Plugins{{
				Tools: func() []Tool { return []Tool{echo} },
				Commands: func() []Command {
					return []Command{{Name: "ping", Run: func(ctx Context, req *TurnRequest) string { return "pong" }}}
				},
			}}
			a.Process(context.Background(), c.input)

			var entry map[string]any
			for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				var e map[string]any
				if json.Unmarshal([]byte(line), &e) == nil && e["msg"] == "turn finished" {
					entry = e
				}
			}
			if entry == nil {
				t.Fatalf("expected a turn finished log, got %q", buf.String())
			}
			if entry["reason"] != c.reason {
				t.Fatalf("reason = %v, want %q", entry["reason"], c.reason)
			}
			if _, hasErr := entry["error"]; hasErr != (c.reason == "error") {
				t.Fatalf("error attr present = %v for reason %q", hasErr, c.reason)
			}
		})
	}
}
