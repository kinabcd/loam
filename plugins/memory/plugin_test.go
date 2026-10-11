package memory

import (
	"context"
	"testing"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"

	"github.com/kinabcd/loam/agent"
)

// recordingModel is a non-streaming fake that returns a fixed reply and
// records the Messages it was called with, in call order.
type recordingModel struct {
	reply string
	calls [][]provider.Message
}

func (m *recordingModel) ModelID() string { return "fake-record" }

func (m *recordingModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	m.calls = append(m.calls, params.Messages)
	return &provider.GenerateResult{Text: m.reply, FinishReason: provider.FinishStop}, nil
}

func (m *recordingModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.calls = append(m.calls, params.Messages)
	ch := make(chan provider.StreamChunk, 2)
	ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.reply}
	ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
	close(ch)
	return &provider.StreamResult{Stream: ch}, nil
}

// TestMemoryPluginAfterChatSeedsFlushSubAgentWithSnapshot is a regression
// test for the switch away from Session.Clone(): AfterChat no longer reads
// any session state off *Agent (there is none), so it must seed the flush
// sub-agent's context from the messages parameter itself, via a synthetic
// HookBuildMessages plugin, and that snapshot must be independent of the
// caller's slice.
func TestMemoryPluginAfterChatSeedsFlushSubAgentWithSnapshot(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	model := &recordingModel{reply: "done"}

	a, err := agent.New(agent.AgentConfig{Name: "test", Workspace: workspace, LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	plugin := NewPlugin(a, workspace, loamPath)

	messages := agent.Messages{goai.UserMessage("remember this"), goai.AssistantMessage("ok")}
	// The flush only fires once this turn's context usage exceeds
	// ContextWindow/2 (default 64000/2 = 32000), so report a Step whose
	// usage clears that bar.
	result := &goai.TextResult{
		Text:  "ok",
		Steps: []goai.StepResult{{Usage: provider.Usage{InputTokens: 40000}}},
	}
	plugin.HookAfterChat(context.Background(), messages, result, false)

	if len(model.calls) == 0 {
		t.Fatalf("expected the flush sub-agent to call the model at least once")
	}
	got := model.calls[0]
	if len(got) < 2 || got[0].Content[0].Text != "remember this" {
		t.Fatalf("expected the flush sub-agent's first call to include the snapshotted messages, got %+v", got)
	}

	// Mutating the caller's slice afterward must never reach the sub-agent's
	// already-captured snapshot.
	messages[0] = goai.UserMessage("mutated")
	if got[0].Content[0].Text != "remember this" {
		t.Fatalf("snapshot aliased the caller's messages slice: %+v", got[0])
	}
}

// TestMemoryPluginAfterChatSkipsWhenSkipPersistIsSet guards against the
// flush sub-agent recursing into another flush of its own.
func TestMemoryPluginAfterChatSkipsWhenSkipPersistIsSet(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	model := &recordingModel{reply: "done"}

	a, err := agent.New(agent.AgentConfig{Name: "test", Workspace: workspace, LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	plugin := NewPlugin(a, workspace, loamPath)

	messages := agent.Messages{goai.UserMessage("remember this"), goai.AssistantMessage("ok")}
	plugin.HookAfterChat(context.Background(), messages, &goai.TextResult{Text: "ok"}, true)

	if len(model.calls) != 0 {
		t.Fatalf("expected no flush sub-agent when skipPersist is true, got %d model calls", len(model.calls))
	}
}
