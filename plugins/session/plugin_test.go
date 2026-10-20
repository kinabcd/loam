package session

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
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
	a1.Plugins = agent.Plugins{store.NewPlugin(sessionID, a1.Model)}

	if _, err := a1.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process (turn 1): %v", err)
	}

	model2 := &recordingModel{reply: "Second reply"}
	a2, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model2})
	if err != nil {
		t.Fatalf("New (agent 2): %v", err)
	}
	a2.Plugins = agent.Plugins{store.NewPlugin(sessionID, a2.Model)}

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

// TestAfterStep_LowContextUsageIsNoop verifies that when the agent reports
// low context usage, AfterStep returns the history unchanged and never calls
// the model.
func TestAfterStep_LowContextUsageIsNoop(t *testing.T) {
	sess := &Session{ID: "s1"}
	sess.Messages.AppendUser("hello")
	sp := &SessionPlugin{model: &recordingModel{reply: "summary"}, session: sess}

	in := agent.Messages{goai.UserMessage("hello"), goai.AssistantMessage("hi")}
	out := sp.AfterStep(agent.NewContext(context.Background()), agent.AfterStepInfo{
		Step:             1,
		Messages:         in,
		ContextTokens:    100,
		HighContextUsage: false,
	})
	if len(out) != len(in) {
		t.Fatalf("expected history unchanged, got %d messages", len(out))
	}
	if len(sp.session.Messages) != 1 {
		t.Fatalf("expected session history untouched, got %d messages", len(sp.session.Messages))
	}
}

// TestAfterStep_HighContextUsageCompacts verifies that when the agent reports
// high context usage, AfterStep replaces both the returned history and
// sp.session.Messages with the compacted summary.
func TestAfterStep_HighContextUsageCompacts(t *testing.T) {
	sess := &Session{ID: "s1"}
	sess.Messages.AppendUser("hello")
	model := &recordingModel{reply: "the summary"}
	sp := &SessionPlugin{model: model, session: sess}

	in := agent.Messages{goai.UserMessage("hello"), goai.AssistantMessage("hi")}
	out := sp.AfterStep(agent.NewContext(context.Background()), agent.AfterStepInfo{
		Step:             1,
		Messages:         in,
		ContextTokens:    100000,
		HighContextUsage: true,
	})
	if len(out) != 2 {
		t.Fatalf("expected compacted history of 2 messages, got %d: %+v", len(out), out)
	}
	if out[0].Role != provider.RoleUser || !strings.Contains(out[0].Content[0].Text, "the summary") {
		t.Fatalf("expected compacted user message to contain the summary, got %+v", out[0])
	}
	if len(sp.session.Messages) != 2 {
		t.Fatalf("expected session history to be replaced with compacted history, got %d messages", len(sp.session.Messages))
	}
	if len(model.calls) != 1 {
		t.Fatalf("expected exactly one compaction LLM call, got %d", len(model.calls))
	}
}

// TestAfterStep_HighContextUsageKeepsToolRoundTail verifies that when the
// history ends on a tool result, the last assistant message and everything
// after it are kept verbatim after the summary.
func TestAfterStep_HighContextUsageKeepsToolRoundTail(t *testing.T) {
	sess := &Session{ID: "s1"}
	model := &recordingModel{reply: "the summary"}
	sp := &SessionPlugin{model: model, session: sess}

	in := agent.Messages{
		goai.UserMessage("hello"),
		goai.AssistantMessage("let me check"),
		{Role: provider.RoleAssistant, Content: []provider.Part{{Type: provider.PartToolCall, ToolName: "exec", ToolCallID: "1"}}},
		{Role: provider.RoleTool, Content: []provider.Part{{Type: provider.PartToolResult, ToolCallID: "1", ToolOutput: "out"}}},
	}
	out := sp.AfterStep(agent.NewContext(context.Background()), agent.AfterStepInfo{
		Step:             1,
		Messages:         in,
		ContextTokens:    100000,
		HighContextUsage: true,
	})
	if len(out) != 3 {
		t.Fatalf("expected summary + 2 kept messages, got %d: %+v", len(out), out)
	}
	if out[0].Role != provider.RoleUser || !strings.Contains(out[0].Content[0].Text, "the summary") {
		t.Fatalf("expected first message to be the compacted summary, got %+v", out[0])
	}
	if !reflect.DeepEqual(out[1], in[2]) || !reflect.DeepEqual(out[2], in[3]) {
		t.Fatalf("expected the last assistant message and tool result kept verbatim, got %+v", out[1:])
	}
	if len(sp.session.Messages) != 3 {
		t.Fatalf("expected session history to hold the compacted history, got %d messages", len(sp.session.Messages))
	}
}

// compactingModel streams a fixed reply with usage high enough to trip
// HighContextUsage, and answers DoGenerate (compaction/summary) with a
// fixed summary.
type compactingModel struct {
	reply   string
	summary string
}

func (m *compactingModel) ModelID() string { return "fake-compacting" }

func (m *compactingModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return &provider.GenerateResult{Text: m.summary, FinishReason: provider.FinishStop}, nil
}

func (m *compactingModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	ch := make(chan provider.StreamChunk, 2)
	ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.reply}
	ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop, Usage: provider.Usage{InputTokens: 120000}}
	close(ch)
	return &provider.StreamResult{Stream: ch}, nil
}

// TestAfterChatReceivesCompactedHistory verifies that when HookAfterStep
// compacts the loop's history, AfterChat persists the compacted history -
// not the full transcript.
func TestAfterChatReceivesCompactedHistory(t *testing.T) {
	loamPath := t.TempDir()
	sessionID := NewSessionID()

	store, err := NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	model := &compactingModel{reply: "hi", summary: "the summary"}
	a, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{store.NewPlugin(sessionID, a.Model)}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process: %v", err)
	}

	sess, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(sess.Messages) != 2 {
		t.Fatalf("expected persisted compacted history of 2 messages, got %d: %+v", len(sess.Messages), sess.Messages)
	}
	if sess.Messages[0].Role != provider.RoleUser || !strings.Contains(sess.Messages[0].Content[0].Text, "the summary") {
		t.Fatalf("expected persisted history to start with the compacted summary, got %+v", sess.Messages[0])
	}
}

func TestIsCompactCommand(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"/compact", true},
		{"  /compact  ", true},
		{"/compact extra", false},
		{"/compactx", false},
		{"hello", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isCompactCommand(tt.input); got != tt.want {
			t.Fatalf("isCompactCommand(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

// TestBeforeChatCompact verifies that "/compact" compacts the session
// unconditionally and saves it, so the next turn starts from the compacted
// history. The model is called only for the compaction, not for a reply.
func TestBeforeChatCompact(t *testing.T) {
	loamPath := t.TempDir()
	sessionID := NewSessionID()

	store, err := NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	model := &recordingModel{reply: "the summary"}
	a, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{store.NewPlugin(sessionID, a.Model)}

	// Seed a multi-message history.
	if _, err := a.Process(context.Background(), "first"); err != nil {
		t.Fatalf("Process (seed): %v", err)
	}
	if _, err := a.Process(context.Background(), "second"); err != nil {
		t.Fatalf("Process (seed 2): %v", err)
	}

	// Reset the call count so we can count only the /compact turn's calls.
	model.calls = nil

	result, err := a.Process(context.Background(), "/compact")
	if err != nil {
		t.Fatalf("Process (/compact): %v", err)
	}
	if !strings.Contains(result.Text, "已壓縮") {
		t.Fatalf("expected a compaction confirmation reply, got %q", result.Text)
	}
	// Two LLM calls: the compaction itself, plus AfterChat's summary
	// generation (the /compact turn is persisted like any other turn).
	if len(model.calls) != 2 {
		t.Fatalf("expected 2 LLM calls (compaction + summary), got %d", len(model.calls))
	}

	sess, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// [user summary, assistant filler, user "/compact", assistant reply]
	if len(sess.Messages) != 4 {
		t.Fatalf("expected persisted compacted history of 4 messages, got %d: %+v", len(sess.Messages), sess.Messages)
	}
	if !strings.Contains(sess.Messages[0].Content[0].Text, "the summary") {
		t.Fatalf("expected persisted history to start with the compacted summary, got %+v", sess.Messages[0])
	}
	// The "/compact" user message is re-appended so the confirmation reply
	// doesn't sit right after the filler assistant message.
	for i := 1; i < len(sess.Messages); i++ {
		if sess.Messages[i].Role == provider.RoleAssistant && sess.Messages[i-1].Role == provider.RoleAssistant {
			t.Fatalf("expected no two adjacent assistant messages, got %+v", sess.Messages)
		}
	}

	// The next turn must start from the compacted history, not the full one.
	model.calls = nil
	if _, err := a.Process(context.Background(), "next"); err != nil {
		t.Fatalf("Process (next): %v", err)
	}
	if len(model.calls) == 0 {
		t.Fatalf("expected a model call for the next turn")
	}
	got := model.calls[0]
	if len(got) != 5 {
		t.Fatalf("expected compacted history (4) + this turn's message (1) = 5, got %d: %+v", len(got), got)
	}
	if !strings.Contains(got[0].Content[0].Text, "the summary") {
		t.Fatalf("expected next turn to start from the compacted summary, got %+v", got[0])
	}
}

// TestBeforeChatNonCompactPassesThrough verifies that non-command input is
// not intercepted: no compaction happens and the model is called normally.
func TestBeforeChatNonCompactPassesThrough(t *testing.T) {
	loamPath := t.TempDir()
	sessionID := NewSessionID()

	store, err := NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	model := &recordingModel{reply: "hi"}
	a, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{store.NewPlugin(sessionID, a.Model)}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(model.calls) == 0 {
		t.Fatalf("expected the model to be called for a normal message")
	}
}
