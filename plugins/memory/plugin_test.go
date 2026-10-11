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

// TestMemoryPluginAfterStepSeedsFlushSubAgentWithSnapshot is a regression
// test for the switch away from Session.Clone(): afterStep no longer reads
// any session state off *Agent (there is none), so it must seed the flush
// sub-agent's context from info.Messages itself, via a synthetic
// HookBuildMessages plugin, and that snapshot must be independent of the
// caller's slice.
func TestMemoryPluginAfterStepSeedsFlushSubAgentWithSnapshot(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	model := &recordingModel{reply: "done"}

	a, err := agent.New(agent.AgentConfig{Name: "test", Workspace: workspace, LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	plugin := NewPlugin(a, workspace, loamPath)

	messages := agent.Messages{goai.UserMessage("remember this"), goai.AssistantMessage("ok")}
	// The flush only fires when the agent reports high context usage
	// (context tokens > ContextWindow/2).
	info := agent.AfterStepInfo{
		Step:             1,
		Messages:         messages,
		ContextTokens:    40000,
		HighContextUsage: true,
	}
	plugin.HookAfterStep(context.Background(), info)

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
