package agent

import (
	"context"
	"testing"

	"github.com/zendev-sh/goai"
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
// TextResult.Text, for the StreamText path only, includes reasoning tokens
// "for backward compatibility" (see goai's own doc comment on TextResult.Text
// and StepResult.Text) - unlike GenerateText, whose Text is already
// reasoning-free. processStream must rebuild Text from Steps[i].Text so
// Process's result is consistently clean regardless of which path ran.
func TestProcessStreamStripsReasoningFromResultText(t *testing.T) {
	model := &streamingFakeModel{
		reasoning: "The user wants a greeting. I should keep it short.",
		text:      "Hi there!",
	}
	a := newTestAgent(t, model)
	a.Plugins = []*Plugin{{
		HookStreamEvent: func(context.Context, StreamEvent) {},
	}}

	result, err := a.Process(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}

	if result.Text != "Hi there!" {
		t.Fatalf("result.Text = %q, want %q (reasoning leaked into the answer text)", result.Text, "Hi there!")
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
	a.Plugins = []*Plugin{{
		HookAnswer: func(ctx context.Context, result *goai.TextResult) {
			order = append(order, "answer_hook:"+result.Text)
		},
		HookAfterChat: func(ctx context.Context, messages []provider.Message, result *goai.TextResult, skipPersist bool) {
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
