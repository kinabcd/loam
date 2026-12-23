package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// overflowModel calls the tools in toolCalls on its first request and
// answers every later one, failing with a context overflow when the tool
// outputs sent are longer than limit.
type overflowModel struct {
	limit     int
	toolCalls []string
	inStream  bool
	requests  [][]provider.Message
}

func (m *overflowModel) ModelID() string { return "fake-overflow" }

func (m *overflowModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return nil, errors.New("not used")
}

func (m *overflowModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.requests = append(m.requests, params.Messages)
	ch := make(chan provider.StreamChunk, len(m.toolCalls)+2)
	defer close(ch)
	if len(m.requests) == 1 && len(m.toolCalls) > 0 {
		for _, name := range m.toolCalls {
			ch <- provider.StreamChunk{Type: provider.ChunkToolCall, ToolCallID: "id-" + name, ToolName: name, ToolInput: "{}"}
		}
		ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishToolCalls}
		return &provider.StreamResult{Stream: ch}, nil
	}
	size := 0
	for _, out := range toolOutputs(params.Messages) {
		size += len(out)
	}
	if size > m.limit {
		err := &goai.ContextOverflowError{Message: "prompt is too long"}
		if !m.inStream {
			return nil, err
		}
		ch <- provider.StreamChunk{Type: provider.ChunkError, Error: err}
		return &provider.StreamResult{Stream: ch}, nil
	}
	ch <- provider.StreamChunk{Type: provider.ChunkText, Text: "done"}
	ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
	return &provider.StreamResult{Stream: ch}, nil
}

func toolOutputs(msgs []provider.Message) map[string]string {
	outputs := map[string]string{}
	for _, msg := range msgs {
		for _, p := range msg.Content {
			if p.ToolOutput != "" {
				outputs[p.ToolCallID] = p.ToolOutput
			}
		}
	}
	return outputs
}

func outputTool(name, output string) Tool {
	return NewTool(name, name, "", func(ctx context.Context, _ struct{}) (string, error) { return output, nil })
}

func newOverflowAgent(t *testing.T, model provider.LanguageModel, tools ...Tool) *Agent {
	a := newTestAgent(t, model)
	a.Plugins = Plugins{{Tools: func() []Tool { return tools }}}
	return a
}

func TestOverflowMovesToolOutputsToFiles(t *testing.T) {
	long := "開頭" + strings.Repeat("x", 5000) + "結尾"
	for _, inStream := range []bool{false, true} {
		model := &overflowModel{limit: 3000, toolCalls: []string{"one", "two", "small"}, inStream: inStream}
		a := newOverflowAgent(t, model, outputTool("one", long), outputTool("two", long+"2"), outputTool("small", "ok"))
		dir := filepath.Join(a.LoamPath, "tool-output")
		os.MkdirAll(dir, 0o755)
		old := filepath.Join(dir, "old.txt")
		os.WriteFile(old, nil, 0o644)
		past := time.Now().Add(-savedOutputMaxAge - time.Hour)
		os.Chtimes(old, past, past)

		result, err := a.Process(context.Background(), "go")
		if err != nil || result.Text() != "done" {
			t.Fatalf("expected the retry to answer, got %v", err)
		}
		if len(model.requests) != 3 {
			t.Fatalf("expected one retry, got %d requests", len(model.requests))
		}

		sent := toolOutputs(model.requests[2])
		if sent["id-small"] != "ok" {
			t.Fatalf("expected the short output kept, got %q", sent["id-small"])
		}
		for id, want := range map[string]string{"id-one": long, "id-two": long + "2"} {
			if !strings.HasPrefix(sent[id], "開頭x") || !strings.Contains(sent[id], "xx結尾") || len([]rune(sent[id])) > savedOutputMinLen {
				t.Fatalf("expected the head and tail of the output, got %q", sent[id])
			}
			m := regexp.MustCompile(`full output is in (\S+\.txt),`).FindStringSubmatch(sent[id])
			if m == nil {
				t.Fatalf("expected a file path in %q", sent[id])
			}
			if data, err := os.ReadFile(m[1]); err != nil || string(data) != want {
				t.Fatalf("expected the full output in %s, err=%v", m[1], err)
			}
		}

		final := toolOutputs(result.FinalMessages.toProvider())
		if final["id-one"] != sent["id-one"] {
			t.Fatal("expected the history to keep the shortened output")
		}
		if full := toolOutputs(result.ResponseMessages.toProvider()); full["id-one"] != long {
			t.Fatal("expected ResponseMessages to keep the full output")
		}
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Fatalf("expected the old file removed, got err=%v", err)
		}
	}
}

func TestOverflowRetriesOnceAndOnlyWithSomethingToMove(t *testing.T) {
	cases := []struct {
		name     string
		output   string
		calls    []string
		limit    int
		requests int
	}{
		{"still too long", strings.Repeat("x", 5000), []string{"one"}, 10, 3},
		{"short output", strings.Repeat("x", 100), []string{"one"}, 10, 2},
		{"no tool round", "", nil, -1, 1},
	}
	for _, c := range cases {
		model := &overflowModel{limit: c.limit, toolCalls: c.calls}
		a := newOverflowAgent(t, model, outputTool("one", c.output))
		_, err := a.Process(context.Background(), "go")
		if !isContextOverflow(err) || len(model.requests) != c.requests {
			t.Errorf("%s: got %d requests, err=%v", c.name, len(model.requests), err)
		}
	}
}

func TestOverflowKeepsEdgesWhenSavingFails(t *testing.T) {
	model := &overflowModel{limit: 3000, toolCalls: []string{"one"}}
	a := newOverflowAgent(t, model, outputTool("one", strings.Repeat("x", 5000)))
	os.WriteFile(filepath.Join(a.LoamPath, "tool-output"), nil, 0o644)

	if _, err := a.Process(context.Background(), "go"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if out := toolOutputs(model.requests[2])["id-one"]; !strings.Contains(out, "could not be saved") {
		t.Fatalf("got %q", out)
	}
}
