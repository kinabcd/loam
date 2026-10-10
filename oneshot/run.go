package oneshot

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/plugins/agentsmd"
	"github.com/kinabcd/loam/plugins/exec"
	"github.com/kinabcd/loam/plugins/fs"
	"github.com/kinabcd/loam/plugins/memory"
	"github.com/kinabcd/loam/plugins/session"
	"github.com/kinabcd/loam/plugins/skills"
	"github.com/kinabcd/loam/plugins/soul"
	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// Options holds the parsed CLI parameters for a oneshot run.
type Options struct {
	ConfigDir string
	Workspace string
	LoamPath  string
	Model     string
	Mode      string
	Session   string
	Continue  bool
	List      bool
	Args      []string
}

// Run executes a oneshot agent session. It returns an error on failure;
// the caller is responsible for printing the error and exiting.
func Run(ctx context.Context, opts Options) error {
	workspace := opts.Workspace
	if workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("cannot determine current directory: %w", err)
		}
		workspace = wd
	}
	loamPath := opts.LoamPath
	if loamPath == "" {
		loamPath = filepath.Join(workspace, ".loam")
	}

	store, err := session.NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		return fmt.Errorf("cannot open session store: %w", err)
	}

	if opts.List {
		metas, err := store.List()
		if err != nil {
			return fmt.Errorf("cannot list sessions: %w", err)
		}
		printSessions(metas, opts.Mode)
		return nil
	}

	cfgPath := filepath.Join(opts.ConfigDir, "config.json")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	providerCfg, modelCfg, err := cfg.Resolve(opts.Model)
	if err != nil {
		return err
	}
	model, err := BuildModel(providerCfg, modelCfg.ID)
	if err != nil {
		return err
	}

	var sessionID string
	switch {
	case opts.Continue:
		id, lastErr := store.LastID()
		if lastErr != nil {
			return fmt.Errorf("cannot load session: %w", lastErr)
		}
		sessionID = id
	case opts.Session != "":
		sessionID = opts.Session
	default:
		sessionID = session.NewSessionID()
	}

	userInput, attachments, err := agent.ParseArgs(opts.Args)
	if err != nil {
		return err
	}

	a, err := agent.New(agent.AgentConfig{
		Name:          "loam",
		Workspace:     workspace,
		LoamPath:      loamPath,
		Model:         model,
		ExtraOptions:  BuildExtraOptions(modelCfg),
		ContextWindow: modelCfg.ContextWindow,
		MaxSteps:      cfg.MaxSteps,
		Plugins: []*agent.Plugin{
			agentsmd.NewPlugin(workspace),
			soul.NewPlugin(loamPath),
			skills.NewPlugin(workspace, loamPath),
			exec.NewPlugin(workspace),
			fs.NewPlugin(workspace),
			store.NewPlugin(sessionID, modelCfg.ContextWindow/2, model),
		},
	})
	if err != nil {
		return fmt.Errorf("cannot create agent: %w", err)
	}
	a.Plugins = append(a.Plugins,
		memory.NewPlugin(a, workspace, loamPath),
	)

	switch opts.Mode {
	case "stream-jsonl":
		out := bufio.NewWriter(os.Stdout)
		defer out.Flush()
		a.Plugins = append(a.Plugins, &agent.Plugin{
			HookStreamEvent: func(ctx context.Context, ev agent.StreamEvent) {
				printLine(out, streamEventJSON(ev))
			},
		})
		result, err := a.Process(ctx, userInput, attachments...)
		if err != nil {
			out.Flush()
			return err
		}
		printLine(out, resultJSON(sessionID, result))
	case "json":
		result, err := a.Process(ctx, userInput, attachments...)
		if err != nil {
			return err
		}
		data, _ := json.Marshal(resultJSON(sessionID, result))
		fmt.Println(string(data))
	default:
		result, err := a.Process(ctx, userInput, attachments...)
		if err != nil {
			return err
		}
		fmt.Println(result.Text)
	}
	return nil
}

func printLine(w *bufio.Writer, v any) {
	data, _ := json.Marshal(v)
	w.Write(data)
	w.WriteByte('\n')
	w.Flush()
}

// --- JSON output shapes ---

type usageJSON struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	TotalTokens      int `json:"total_tokens"`
	ReasoningTokens  int `json:"reasoning_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

func toUsageJSON(u provider.Usage) usageJSON {
	return usageJSON{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		TotalTokens:      u.TotalTokens,
		ReasoningTokens:  u.ReasoningTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
}

type toolCallJSON struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type toolResultJSON struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Output     string `json:"output"`
	IsError    bool   `json:"is_error"`
}

type stepJSON struct {
	Number       int              `json:"number"`
	Text         string           `json:"text"`
	Thinking     string           `json:"thinking"`
	FinishReason string           `json:"finish_reason"`
	ToolCalls    []toolCallJSON   `json:"tool_calls"`
	ToolResults  []toolResultJSON `json:"tool_results"`
	Usage        usageJSON        `json:"usage"`
}

type textResultJSON struct {
	Type         string     `json:"type"`
	SessionID    string     `json:"session_id"`
	Text         string     `json:"text"`
	Thinking     string     `json:"thinking"`
	FinishReason string     `json:"finish_reason"`
	Steps        []stepJSON `json:"steps"`
	Usage        usageJSON  `json:"usage"`
}

func resultJSON(sessionID string, result *goai.TextResult) *textResultJSON {
	steps := make([]stepJSON, 0, len(result.Steps))
	for _, s := range result.Steps {
		toolCalls := make([]toolCallJSON, 0, len(s.ToolCalls))
		for _, tc := range s.ToolCalls {
			toolCalls = append(toolCalls, toolCallJSON{ID: tc.ID, Name: tc.Name, Input: tc.Input})
		}
		toolResults := make([]toolResultJSON, 0, len(s.ToolResults))
		for _, tr := range s.ToolResults {
			toolResults = append(toolResults, toolResultJSON{
				ToolCallID: tr.ToolCallID,
				Name:       tr.ToolName,
				Output:     tr.Output,
				IsError:    tr.IsError,
			})
		}
		steps = append(steps, stepJSON{
			Number:       s.Number,
			Text:         s.Text,
			Thinking:     s.Reasoning,
			FinishReason: string(s.FinishReason),
			ToolCalls:    toolCalls,
			ToolResults:  toolResults,
			Usage:        toUsageJSON(s.Usage),
		})
	}
	return &textResultJSON{
		Type:         "result",
		SessionID:    sessionID,
		Text:         result.Text,
		Thinking:     result.Reasoning,
		FinishReason: string(result.FinishReason),
		Steps:        steps,
		Usage:        toUsageJSON(result.TotalUsage),
	}
}

type streamEventJSONShape struct {
	Type         string          `json:"type"`
	Step         int             `json:"step,omitempty"`
	Delta        string          `json:"delta,omitempty"`
	ToolCallID   string          `json:"tool_call_id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Input        json.RawMessage `json:"input,omitempty"`
	Output       string          `json:"output,omitempty"`
	IsError      bool            `json:"is_error,omitempty"`
	FinishReason string          `json:"finish_reason,omitempty"`
	Usage        *usageJSON      `json:"usage,omitempty"`
}

func streamEventJSON(ev agent.StreamEvent) streamEventJSONShape {
	switch e := ev.(type) {
	case agent.StreamTextDeltaEvent:
		return streamEventJSONShape{Type: "text_delta", Step: e.Step, Delta: e.Delta}
	case agent.StreamThinkingDeltaEvent:
		return streamEventJSONShape{Type: "thinking_delta", Step: e.Step, Delta: e.Delta}
	case agent.StreamToolCallEvent:
		return streamEventJSONShape{Type: "tool_call", Step: e.Step, ToolCallID: e.ToolCallID, Name: e.ToolName, Input: e.Input}
	case agent.StreamToolResultEvent:
		return streamEventJSONShape{Type: "tool_result", Step: e.Step, ToolCallID: e.ToolCallID, Name: e.ToolName, Output: e.Output, IsError: e.IsError}
	case agent.StreamStepFinishEvent:
		u := toUsageJSON(e.Usage)
		return streamEventJSONShape{Type: "step_finish", Step: e.Step, FinishReason: e.FinishReason, Usage: &u}
	default: // unreachable: StreamEvent is sealed
		return streamEventJSONShape{}
	}
}

type sessionMetaJSON struct {
	ID           string `json:"id"`
	UpdatedAt    string `json:"updated_at"`
	Summary      string `json:"summary"`
	MessageCount int    `json:"message_count"`
}

func printSessions(metas []session.SessionMeta, mode string) {
	if mode == "json" {
		out := make([]sessionMetaJSON, 0, len(metas))
		for _, m := range metas {
			out = append(out, sessionMetaJSON{
				ID:           m.ID,
				UpdatedAt:    m.UpdatedAt.Format(time.RFC3339),
				Summary:      m.Summary,
				MessageCount: m.MessageCount,
			})
		}
		data, _ := json.Marshal(out)
		fmt.Println(string(data))
		return
	}
	for _, m := range metas {
		fmt.Printf("%s\t%s\t%s\n", m.ID, m.UpdatedAt.Format(time.RFC3339), m.Summary)
	}
}
