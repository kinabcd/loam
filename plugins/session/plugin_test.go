package session

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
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

// TestSessionPluginPersistsAndReloads is a regression test for
// plugin.go: HookAfterChat must save this turn's (compacted,
// summarized) session to disk, and a *separate* Agent+SessionPlugin pointed
// at the same store/session ID - starting from a bare &Session{ID: ...},
// exactly like gateway/gateway.go's per-dispatch newAgent - must see turn
// one's history via HookBuildMessages on its very first Process call.
// Persistence has to round-trip through the store; Agent itself holds no
// session state to share between instances.
func TestSessionPluginPersistsAndReloads(t *testing.T) {
	loamPath := t.TempDir()
	sessionID := NewSessionID()

	store, err := NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	model1 := &recordingModel{reply: "Hi there!"}
	a1, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model1})
	if err != nil {
		t.Fatalf("New (agent 1): %v", err)
	}
	a1.Plugins = agent.Plugins{store.NewPlugin(sessionID, a1.ContextWindow/2, a1.Model)}

	if _, err := a1.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process (turn 1): %v", err)
	}

	model2 := &recordingModel{reply: "Second reply"}
	a2, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model2})
	if err != nil {
		t.Fatalf("New (agent 2): %v", err)
	}
	a2.Plugins = agent.Plugins{store.NewPlugin(sessionID, a2.ContextWindow/2, a2.Model)}

	if _, err := a2.Process(context.Background(), "second message"); err != nil {
		t.Fatalf("Process (turn 2): %v", err)
	}

	if len(model2.calls) == 0 {
		t.Fatalf("expected at least one model call")
	}
	// calls[0] is the main chat call; any later call is generateSummary's.
	got := model2.calls[0]
	if len(got) < 3 {
		t.Fatalf("expected turn 1's history plus this turn's message to be reloaded from disk, got %d messages: %+v", len(got), got)
	}
	if got[0].Role != provider.RoleUser || got[0].Content[0].Text != "hello" {
		t.Fatalf("expected reloaded history to start with turn 1's user message, got %+v", got[0])
	}
}

// TestSessionPluginSkipsPersistWhenSkipPersistIsSet guards the flush
// sub-agent case (see plugins/memory): AfterChat must not touch disk when
// skipPersist is true.
func TestSessionPluginSkipsPersistWhenSkipPersistIsSet(t *testing.T) {
	loamPath := t.TempDir()
	sessionID := NewSessionID()

	store, err := NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	model := &recordingModel{reply: "Hi there!"}
	a, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model, SkipPersist: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{store.NewPlugin(sessionID, a.ContextWindow/2, a.Model)}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process: %v", err)
	}

	reloaded, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(reloaded.Messages) != 0 {
		t.Fatalf("expected nothing saved to disk when skipPersist is true, found %d messages", len(reloaded.Messages))
	}
}

func TestStripToTextKeepsPlainText(t *testing.T) {
	msgs := agent.Messages{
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
	msgs := agent.Messages{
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
	msgs := agent.Messages{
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

// Both cases below return before maybeCompact would ever call sp.model,
// so a nil Model is fine - these only test the threshold/no-steps short
// circuits, not the actual compaction LLM call (exercised end-to-end
// manually against a real provider).

func TestMaybeCompact_BelowThresholdDoesNothing(t *testing.T) {
	sess := &Session{ID: "s1"}
	sess.Messages.AppendUser("hello")
	sp := &SessionPlugin{triggerSize: 1000, session: sess}

	result := &goai.TextResult{
		Steps: []goai.StepResult{{Usage: provider.Usage{InputTokens: 100, OutputTokens: 50}}},
	}
	before := len(sp.session.Messages)
	sp.maybeCompact(context.Background(), result)
	if len(sp.session.Messages) != before {
		t.Fatalf("expected no compaction below threshold, messages changed from %d to %d", before, len(sp.session.Messages))
	}
}

func TestMaybeCompact_NoStepsIsNoop(t *testing.T) {
	sess := &Session{ID: "s1"}
	sess.Messages.AppendUser("hello")
	sp := &SessionPlugin{triggerSize: 100, session: sess}

	result := &goai.TextResult{}
	before := len(sp.session.Messages)
	sp.maybeCompact(context.Background(), result)
	if len(sp.session.Messages) != before {
		t.Fatalf("expected no-op when there are no steps")
	}
}
