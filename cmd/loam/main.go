package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/internal/slogext"
)

var (
	version   = "dev"
	gitCommit string
	buildTime string
	goVersion string
)

func printVersion() {
	v := version
	if gitCommit != "" {
		v += fmt.Sprintf(" (git: %s)", gitCommit)
	}
	fmt.Printf("%s\n", v)
	if buildTime != "" {
		fmt.Printf("  Build: %s\n", buildTime)
	}
	if goVersion != "" {
		fmt.Printf("  Go: %s\n", goVersion)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func main() {
	// --gateway must be the very first argument; it switches to an entirely
	// different flag set and run mode (see specs/gateway.md 8).
	if len(os.Args) > 1 && os.Args[1] == "--gateway" {
		runGateway(os.Args[2:])
		return
	}

	configDir, err := os.UserConfigDir()
	if err != nil {
		slog.Error("Error getting user config dir", "err", err)
		os.Exit(1)
	}
	loamConfigDir := filepath.Join(configDir, "loam")

	configDirFlag := flag.String("config_dir", loamConfigDir, "Path to config directory")
	versionFlag := flag.Bool("version", false, "Print version information")
	debugFlag := flag.Bool("debug", false, "Enable debug mode")
	workspaceFlag := flag.String("workspace", "", "Path to the workspace directory (default: current directory)")
	loamPathFlag := flag.String("loam-path", "", "Path to loam's state directory - sessions, MEMORY.md, memory/, SOUL.md, skills (default: <workspace>/.loam)")
	modelFlag := flag.String("model", "", "Model to use, as <provider>/<model> (default: the \"model\" field in config.json)")
	modeFlag := flag.String("mode", "text", "Output mode: text, json, or stream-jsonl")
	sessionFlag := flag.String("session", "", "Session ID to use or create")
	continueFlag := flag.Bool("c", false, "Continue the last-used session")
	listFlag := flag.Bool("r", false, "List sessions and exit")
	flag.Parse()

	if *versionFlag {
		printVersion()
		flag.Usage()
		os.Exit(0)
	}

	var logLevel slog.Level = slog.LevelInfo
	if *debugFlag {
		logLevel = slog.LevelDebug
		slog.Info("🔍 Debug mode enabled")
	}
	slog.SetDefault(slog.New(slogext.NewTagHandler(os.Stderr, logLevel)))

	exclusive := 0
	for _, set := range []bool{*sessionFlag != "", *continueFlag, *listFlag} {
		if set {
			exclusive++
		}
	}
	if exclusive > 1 {
		fatal("error: -session, -c, and -r are mutually exclusive")
	}
	switch *modeFlag {
	case "text", "json", "stream-jsonl":
	default:
		fatal("error: -mode must be one of: text, json, stream-jsonl")
	}

	workspace := *workspaceFlag
	if workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			fatal("error: cannot determine current directory: %v", err)
		}
		workspace = wd
	}
	loamPath := *loamPathFlag
	if loamPath == "" {
		loamPath = filepath.Join(workspace, ".loam")
	}

	store, err := agent.NewStore(loamPath)
	if err != nil {
		fatal("error: cannot open session store: %v", err)
	}

	if *listFlag {
		metas, err := store.List()
		if err != nil {
			fatal("error: cannot list sessions: %v", err)
		}
		printSessions(metas, *modeFlag)
		return
	}

	cfgPath := filepath.Join(*configDirFlag, "config.json")
	cfg, err := agent.LoadConfig(cfgPath)
	if err != nil {
		fatal("error: %v", err)
	}
	providerCfg, modelCfg, err := cfg.Resolve(*modelFlag)
	if err != nil {
		fatal("error: %v", err)
	}
	model, err := agent.BuildModel(providerCfg, modelCfg.ID)
	if err != nil {
		fatal("error: %v", err)
	}

	var sessionID string
	switch {
	case *continueFlag:
		id, lastErr := store.LastID()
		if lastErr != nil {
			fatal("error: cannot load session: %v", lastErr)
		}
		sessionID = id
	case *sessionFlag != "":
		sessionID = *sessionFlag
	default:
		sessionID = agent.NewSessionID()
	}

	userInput, attachments, err := agent.ParseArgs(flag.Args())
	if err != nil {
		fatal("error: %v", err)
	}

	a, err := agent.New(agent.AgentConfig{
		Name:          "loam",
		Workspace:     workspace,
		LoamPath:      loamPath,
		Model:         model,
		ExtraOptions:  agent.BuildExtraOptions(modelCfg),
		ContextWindow: modelCfg.ContextWindow,
		MaxSteps:      cfg.MaxSteps,
		Plugins: []*agent.Plugin{
			agent.NewAgentsMdPlugin(workspace),
			agent.NewSoulPlugin(loamPath),
			agent.NewSkillsPlugin(workspace, loamPath),
			agent.NewExecPlugin(workspace),
			agent.NewFsPlugin(workspace),
			agent.NewSearchPlugin(workspace),
		},
	})
	if err != nil {
		fatal("error: cannot create agent: %v", err)
	}
	a.Plugins = append(a.Plugins,
		agent.NewSessionPlugin(a, loamPath, sessionID),
		agent.NewMemoryPlugin(a, workspace, loamPath),
	)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	switch *modeFlag {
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
			fatal("error: %v", err)
		}
		printLine(out, resultJSON(sessionID, result))
	case "json":
		result, err := a.Process(ctx, userInput, attachments...)
		if err != nil {
			fatal("error: %v", err)
		}
		data, _ := json.Marshal(resultJSON(sessionID, result))
		fmt.Println(string(data))
	default:
		result, err := a.Process(ctx, userInput, attachments...)
		if err != nil {
			fatal("error: %v", err)
		}
		fmt.Println(result.Text)
	}
}

func printLine(w *bufio.Writer, v any) {
	data, _ := json.Marshal(v)
	w.Write(data)
	w.WriteByte('\n')
	w.Flush()
}

// --- JSON output shapes (see spec 7.2, 7.3, 7.4) ---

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
	shape := streamEventJSONShape{
		Type:         ev.Type,
		Step:         ev.Step,
		Delta:        ev.Delta,
		ToolCallID:   ev.ToolCallID,
		Name:         ev.ToolName,
		Input:        ev.Input,
		Output:       ev.Output,
		IsError:      ev.IsError,
		FinishReason: ev.FinishReason,
	}
	if ev.Type == "step_finish" {
		u := toUsageJSON(ev.Usage)
		shape.Usage = &u
	}
	return shape
}

type sessionMetaJSON struct {
	ID           string `json:"id"`
	UpdatedAt    string `json:"updated_at"`
	Summary      string `json:"summary"`
	MessageCount int    `json:"message_count"`
}

func printSessions(metas []agent.SessionMeta, mode string) {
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
