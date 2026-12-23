package memory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zendev-sh/goai/provider"

	"github.com/kinabcd/loam/agent"
)

// recordingModel is a non-streaming fake that returns a fixed reply and
// records every request, in call order.
type recordingModel struct {
	reply string
	calls []provider.GenerateParams
}

func (m *recordingModel) ModelID() string { return "fake-record" }

func (m *recordingModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	m.calls = append(m.calls, params)
	return &provider.GenerateResult{Text: m.reply, FinishReason: provider.FinishStop}, nil
}

func (m *recordingModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.calls = append(m.calls, params)
	ch := make(chan provider.StreamChunk, 2)
	ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.reply}
	ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
	close(ch)
	return &provider.StreamResult{Stream: ch}, nil
}

func echoTool(name string) agent.Tool {
	return agent.NewTool(name, name, "", func(ctx context.Context, in struct {
		Path string `json:"path"`
	}) (string, error) {
		return "ran " + name, nil
	})
}

func TestMemoryPluginFlushForksTurn(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	model := &recordingModel{reply: "done"}
	a, err := agent.New(agent.AgentConfig{Name: "test", Workspace: workspace, LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	compacted := false
	a.Plugins = agent.Plugins{
		{Tools: func() []agent.Tool { return []agent.Tool{echoTool("exec"), echoTool("write")} }},
		NewPlugin(workspace, loamPath, "s1"),
		{HookAfterStep: func(ctx agent.Context, info agent.AfterStepInfo) agent.Messages {
			if !compacted {
				compacted = true
				ctx.EmitBeforeCompacting(info.Messages)
			}
			return info.Messages
		}},
	}

	if _, err := a.Process(context.Background(), "remember this"); err != nil {
		t.Fatalf("Process: %v", err)
	}

	if len(model.calls) != 2 {
		t.Fatalf("expected the turn and its flush to call the model, got %d calls", len(model.calls))
	}
	turn, flush := model.calls[0], model.calls[1]
	if flush.System != turn.System {
		t.Fatalf("expected the flush to reuse the turn's system prompt, got %q", flush.System)
	}
	if len(flush.Tools) != 2 || flush.Tools[0].Name != "exec" || flush.Tools[1].Name != "write" {
		t.Fatalf("expected the turn's tools in order, got %+v", flush.Tools)
	}
	if len(flush.Messages) != 3 || flush.Messages[0].Content[1].Text != "remember this" || flush.Messages[1].Content[0].Text != "done" {
		t.Fatalf("expected the turn's history followed by the flush prompt, got %+v", flush.Messages)
	}
}

func TestMemoryPluginFlushToolsOnlyTouchMemoryFiles(t *testing.T) {
	workspace := t.TempDir()
	loamPath := filepath.Join(workspace, ".loam")
	mp := &MemoryPlugin{workspace: workspace, loamPath: loamPath, memoryDir: filepath.Join(loamPath, "memory")}
	tools := mp.guardTools([]agent.Tool{echoTool("exec"), echoTool("write"), echoTool("read")})

	cases := []struct {
		tool    int
		path    string
		allowed bool
	}{
		{0, filepath.Join(loamPath, "MEMORY.md"), false},
		{1, filepath.Join(loamPath, "MEMORY.md"), true},
		{1, ".loam/memory/2026-11/2026-11-15.md", true},
		{2, filepath.Join(loamPath, "memory", "2026-11", "2026-11-14.md"), true},
		{1, filepath.Join(workspace, "main.go"), false},
		{1, filepath.Join(loamPath, "memory", "..", "SOUL.md"), false},
		{1, filepath.Join(loamPath, "memory"), false},
	}
	for _, c := range cases {
		input, _ := json.Marshal(map[string]string{"path": c.path})
		_, err := tools[c.tool].Execute(context.Background(), input)
		if (err == nil) != c.allowed {
			t.Errorf("%s %s: expected allowed=%v, got err=%v", tools[c.tool].Name, c.path, c.allowed, err)
		}
	}
}

func TestMemoryPluginPromptKeepsSnapshotUntilCompacting(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	memoryFile := filepath.Join(loamPath, "MEMORY.md")
	os.WriteFile(memoryFile, []byte("old fact"), 0o644)

	plugin := NewPlugin(workspace, loamPath, "s1")
	first := plugin.Prompt()
	if !strings.Contains(first, "old fact") {
		t.Fatalf("expected the prompt to include MEMORY.md, got %q", first)
	}

	os.WriteFile(memoryFile, []byte("new fact"), 0o644)
	// a rebuilt plugin for the same session must still see the snapshot
	if got := NewPlugin(workspace, loamPath, "s1").Prompt(); got != first {
		t.Fatalf("expected the snapshot to stay unchanged, got %q", got)
	}
	if got := NewPlugin(workspace, loamPath, "s2").Prompt(); !strings.Contains(got, "new fact") {
		t.Fatalf("expected another session to take its own snapshot, got %q", got)
	}

	var messages agent.Messages
	messages.AppendUser("hi")
	messages.AppendAssistant("ok")
	plugin.HookBeforeCompacting(agent.NewContext(context.Background()), messages)
	if got := plugin.Prompt(); !strings.Contains(got, "new fact") {
		t.Fatalf("expected a fresh snapshot after compacting, got %q", got)
	}
}

func TestMemoryPluginCleansOldSnapshots(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	cacheDir := filepath.Join(loamPath, "memory-cache")
	os.MkdirAll(cacheDir, 0o755)
	oldFile := filepath.Join(cacheDir, "old.md")
	recentFile := filepath.Join(cacheDir, "recent.md")
	os.WriteFile(oldFile, nil, 0o644)
	os.WriteFile(recentFile, nil, 0o644)
	old := time.Now().Add(-snapshotMaxAge - time.Hour)
	os.Chtimes(oldFile, old, old)

	NewPlugin(workspace, loamPath, "s1").Prompt()

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected the old snapshot to be removed, got err=%v", err)
	}
	if _, err := os.Stat(recentFile); err != nil {
		t.Fatalf("expected the recent snapshot to be kept, got err=%v", err)
	}
}

func lastUserTexts(params provider.GenerateParams) []string {
	var texts []string
	msg := params.Messages[len(params.Messages)-1]
	for _, p := range msg.Content {
		texts = append(texts, p.Text)
	}
	return texts
}

func hasReminder(texts []string) bool {
	for _, t := range texts {
		if strings.Contains(t, "<system-reminder>") {
			return true
		}
	}
	return false
}

func TestMemoryPluginRemindsOnceWhenMemoryChanges(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	memoryFile := filepath.Join(loamPath, "MEMORY.md")
	os.WriteFile(memoryFile, []byte("old fact"), 0o644)

	model := &recordingModel{reply: "ok"}
	a, err := agent.New(agent.AgentConfig{Name: "test", Workspace: workspace, LoamPath: loamPath, Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{NewPlugin(workspace, loamPath, "s1")}

	if _, err := a.Process(context.Background(), "first"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if hasReminder(lastUserTexts(model.calls[0])) {
		t.Fatalf("expected no reminder while MEMORY.md is unchanged")
	}

	os.WriteFile(memoryFile, []byte("new fact"), 0o644)
	modified := time.Date(2026, 12, 23, 13, 47, 0, 0, time.Local)
	os.Chtimes(memoryFile, modified, modified)
	result, err := a.Process(context.Background(), "second")
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !hasReminder(lastUserTexts(model.calls[1])) {
		t.Fatalf("expected a reminder after MEMORY.md changed, got %q", lastUserTexts(model.calls[1]))
	}
	if !strings.Contains(strings.Join(lastUserTexts(model.calls[1]), ""), "modified at 2026-12-23 13:47") {
		t.Fatalf("expected the reminder to give the modification time, got %q", lastUserTexts(model.calls[1]))
	}
	if strings.Contains(model.calls[1].System, "new fact") {
		t.Fatalf("expected the system prompt to keep the snapshot")
	}
	if !hasReminder([]string{result.FinalMessages[0].Content[len(result.FinalMessages[0].Content)-1].Text}) {
		t.Fatalf("expected the reminder to stay in the history")
	}

	if _, err := a.Process(context.Background(), "third"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if hasReminder(lastUserTexts(model.calls[2])) {
		t.Fatalf("expected the reminder only once per change")
	}
}

func TestMemoryPluginNoReminderForOwnWrites(t *testing.T) {
	workspace := t.TempDir()
	loamPath := t.TempDir()
	memoryFile := filepath.Join(loamPath, "MEMORY.md")
	os.WriteFile(memoryFile, []byte("old fact"), 0o644)

	plugin := NewPlugin(workspace, loamPath, "s1")
	plugin.Prompt()
	ctx := agent.NewContext(context.Background())
	input, _ := json.Marshal(map[string]string{"path": memoryFile})
	plugin.HookBeforeToolCall(ctx, 1, agent.Tool{Name: "edit"}, agent.ToolCall{ID: "c1", Name: "edit", Input: input})
	os.WriteFile(memoryFile, []byte("new fact"), 0o644)
	plugin.HookAfterToolCall(ctx, 1, agent.ToolResult{ToolCallID: "c1", ToolName: "edit"})

	var messages agent.Messages
	messages.AppendUser("hi")
	req := &agent.TurnRequest{RequestMessage: messages[0], InitMessages: messages}
	plugin.HookBeforeChat(ctx, req)
	if len(req.InitMessages[0].Content) != 1 {
		t.Fatalf("expected no reminder for the session's own change, got %+v", req.InitMessages[0].Content)
	}
}
