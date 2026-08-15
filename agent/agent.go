package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// Agent ties a model, a persisted session and a set of plugins together into
// a single conversational turn (Process). See spec 4.
type Agent struct {
	Name          string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	ExtraOptions  []goai.Option // generation params explicitly set in config (see 6.5)
	ContextWindow int           // > 0 always; defaulted in New (see 4.2)
	Session       *Session
	Plugins       []*Plugin
	MaxSteps      int

	store *Store

	// skipPersist, when true, makes Process operate entirely in-memory: no
	// save to disk, no Session Summary, no compaction. Set by MemoryPlugin's
	// flush sub-agent (see plugin_memory.go), which clones the real
	// session's messages for context but must never write back to the real
	// session's file - Session.ID is shared with the parent purely so the
	// sub-agent's system prompt/tools see identical context; persisting it
	// would silently overwrite the real conversation with the flush turn.
	skipPersist bool
}

// AgentConfig is the input to New. Workspace/LoamPath are already resolved
// absolute paths, Model/ExtraOptions/ContextWindow are already the result of
// BuildModel/BuildExtraOptions (see 6.4, 6.5); New does not re-read any
// config file or environment variable.
type AgentConfig struct {
	Name          string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	ExtraOptions  []goai.Option
	ContextWindow int
	Session       *Session
	Plugins       []*Plugin
	MaxSteps      int
}

// New assembles an Agent from cfg, applying defaults for MaxSteps and
// ContextWindow when the caller left them unset.
func New(cfg AgentConfig) (*Agent, error) {
	store, err := NewStore(cfg.LoamPath)
	if err != nil {
		return nil, err
	}

	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	contextWindow := cfg.ContextWindow
	if contextWindow <= 0 {
		contextWindow = DefaultContextWindow
	}

	session := cfg.Session
	if session == nil {
		session, err = store.New()
		if err != nil {
			return nil, err
		}
	}

	return &Agent{
		Name:          cfg.Name,
		Workspace:     cfg.Workspace,
		LoamPath:      cfg.LoamPath,
		Model:         cfg.Model,
		ExtraOptions:  cfg.ExtraOptions,
		ContextWindow: contextWindow,
		Session:       session,
		Plugins:       cfg.Plugins,
		MaxSteps:      maxSteps,
		store:         store,
	}, nil
}

// StreamEvent is a single delta emitted while a Process call is running with
// a stream sink attached (see WithStreamSink, and spec 7.3's per-line
// `type` values).
type StreamEvent struct {
	Type         string
	Step         int
	Delta        string // text_delta / thinking_delta
	ToolCallID   string // tool_call / tool_result
	ToolName     string
	Input        json.RawMessage // tool_call
	Output       string          // tool_result
	IsError      bool            // tool_result
	FinishReason string          // step_finish
	Usage        provider.Usage  // step_finish
}

type streamSinkKey struct{}

// WithStreamSink attaches a callback that Process will invoke with live
// StreamEvents (text/thinking deltas, tool calls/results, step boundaries)
// instead of running a single blocking goai.GenerateText call. Used by
// cmd/loam's -mode stream-jsonl (see spec 7.3); text/json mode should not set
// this, so Process takes the simpler goai.GenerateText path (see spec 3.1).
func WithStreamSink(ctx context.Context, sink func(StreamEvent)) context.Context {
	return context.WithValue(ctx, streamSinkKey{}, sink)
}

func streamSinkFromContext(ctx context.Context) func(StreamEvent) {
	sink, _ := ctx.Value(streamSinkKey{}).(func(StreamEvent))
	return sink
}

type answerHookKey struct{}

// WithAnswerHook attaches a callback that Process invokes as soon as the
// model's answer is appended to the session - before compaction, summary
// generation, persistence, and AfterChat hooks run. Callers that want to
// react to the answer as fast as possible (e.g. gateway/router.go sending
// the reply to a channel before AfterChat's memory-flush sub-agent runs,
// which can take several seconds) should use this instead of waiting for
// Process to return; Process still runs its housekeeping and returns
// synchronously afterward, so callers that don't need the early signal (the
// CLI) are unaffected.
func WithAnswerHook(ctx context.Context, hook func(*goai.TextResult)) context.Context {
	return context.WithValue(ctx, answerHookKey{}, hook)
}

func answerHookFromContext(ctx context.Context) func(*goai.TextResult) {
	hook, _ := ctx.Value(answerHookKey{}).(func(*goai.TextResult))
	return hook
}

// withoutInternalHooks returns a context with the stream sink and answer
// hook both removed. Internal housekeeping calls (Session Summary,
// Compaction, the memory-flush sub-agent) must never trigger either - a
// stream sink would leak their own text/tool events into e.g. -mode
// stream-jsonl (spec 4.1, 4.2), and an answer hook would make the
// memory-flush sub-agent's own Process call re-fire the caller's "send the
// reply" callback with the flush turn's irrelevant result.
func withoutInternalHooks(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, streamSinkKey{}, (func(StreamEvent))(nil))
	return context.WithValue(ctx, answerHookKey{}, (func(*goai.TextResult))(nil))
}

// Process runs one conversational turn: builds the system prompt and tool
// set from all Plugins, appends the user's message (with any attachments),
// calls the model (directly, or via the stream sink path), appends the
// response, runs compaction/summary housekeeping, persists the session, and
// runs AfterChat hooks. See spec 4.
func (a *Agent) Process(ctx context.Context, userInput string, attachments ...Attachment) (*goai.TextResult, error) {
	var sysPrompt strings.Builder
	var tools []goai.Tool
	for _, p := range a.Plugins {
		if p.Prompt != nil {
			if s := p.Prompt(); s != "" {
				sysPrompt.WriteString(s)
				sysPrompt.WriteString("\n\n")
			}
		}
		if p.Tools != nil {
			tools = append(tools, p.Tools()...)
		}
	}

	for _, p := range a.Plugins {
		if p.BuildMessages != nil {
			a.Session.Messages = p.BuildMessages(ctx, a.Session.Messages)
		}
	}

	if err := a.Session.AppendUser(userInput, attachments...); err != nil {
		return nil, err
	}

	var result *goai.TextResult
	var skipped bool
	for _, p := range a.Plugins {
		if p.BeforeChat == nil {
			continue
		}
		if resp, skip := p.BeforeChat(ctx, a.Session.Messages); skip {
			result = &goai.TextResult{
				Text:             resp,
				FinishReason:     provider.FinishStop,
				ResponseMessages: []provider.Message{goai.AssistantMessage(resp)},
			}
			skipped = true
			break
		}
	}

	if !skipped {
		opts := append([]goai.Option{
			goai.WithSystem(sysPrompt.String()),
			goai.WithMessages(a.Session.Messages...),
			goai.WithTools(tools...),
			goai.WithMaxSteps(a.MaxSteps),
		}, a.ExtraOptions...)

		var err error
		if sink := streamSinkFromContext(ctx); sink != nil {
			result, err = a.processStream(ctx, opts, sink)
		} else {
			result, err = goai.GenerateText(ctx, a.Model, opts...)
		}
		if err != nil {
			return nil, err
		}
	}

	a.Session.AppendResult(result)

	if hook := answerHookFromContext(ctx); hook != nil {
		hook(result)
	}

	if a.skipPersist {
		afterChatCtx := withoutInternalHooks(ctx)
		for _, p := range a.Plugins {
			if p.AfterChat != nil {
				p.AfterChat(afterChatCtx, result)
			}
		}
		return result, nil
	}

	a.maybeCompact(ctx, result)
	a.generateSummary(ctx)

	if err := a.store.Save(a.Session); err != nil {
		return nil, err
	}

	afterChatCtx := withoutInternalHooks(ctx)
	for _, p := range a.Plugins {
		if p.AfterChat != nil {
			p.AfterChat(afterChatCtx, result)
		}
	}

	return result, nil
}

// processStream drives goai.StreamText, forwarding text/thinking chunks and
// tool/step hook events to sink as they occur, then returns the same
// *goai.TextResult shape GenerateText would have produced (see spec 3.1).
func (a *Agent) processStream(ctx context.Context, opts []goai.Option, sink func(StreamEvent)) (*goai.TextResult, error) {
	opts = append(opts,
		goai.WithOnToolCallStart(func(info goai.ToolCallStartInfo) {
			sink(StreamEvent{Type: "tool_call", Step: info.Step, ToolCallID: info.ToolCallID, ToolName: info.ToolName, Input: info.Input})
		}),
		goai.WithOnToolCall(func(info goai.ToolCallInfo) {
			sink(StreamEvent{Type: "tool_result", Step: info.Step, ToolCallID: info.ToolCallID, ToolName: info.ToolName, Output: info.Output, IsError: info.Error != nil})
		}),
		goai.WithOnStepFinish(func(step goai.StepResult) {
			sink(StreamEvent{Type: "step_finish", Step: step.Number, FinishReason: string(step.FinishReason), Usage: step.Usage})
		}),
	)

	stream, err := goai.StreamText(ctx, a.Model, opts...)
	if err != nil {
		return nil, err
	}

	currentStep := 1
	for chunk := range stream.Stream() {
		switch chunk.Type {
		case provider.ChunkText:
			if chunk.Text != "" {
				sink(StreamEvent{Type: "text_delta", Step: currentStep, Delta: chunk.Text})
			}
		case provider.ChunkReasoning:
			if chunk.Text != "" {
				sink(StreamEvent{Type: "thinking_delta", Step: currentStep, Delta: chunk.Text})
			}
		case provider.ChunkStepFinish:
			if src, _ := chunk.Metadata["stepSource"].(string); src == "goai" {
				currentStep++
			}
		}
	}

	result := stream.Result()
	if err := stream.Err(); err != nil {
		return nil, err
	}

	// goai quirk: for StreamText, TextResult.Text includes reasoning tokens
	// for backward compatibility (unlike GenerateText, where it's already
	// text-only) - see the goai.TextResult.Text doc comment. Left as-is, this
	// leaks the model's thinking straight into whatever the caller sends the
	// user (observed live: Telegram replies started with a visible reasoning
	// preamble like "The user is requesting a one-sentence reply..." ahead of
	// the real answer). Steps[i].Text is documented as reasoning-free, so
	// rebuild Text from that instead, matching GenerateText's behavior.
	var clean strings.Builder
	for _, s := range result.Steps {
		clean.WriteString(s.Text)
	}
	result.Text = clean.String()

	return result, nil
}

const summarySystemPrompt = "你是對話摘要產生器。你的唯一任務是把使用者提供的對話記錄濃縮成一句極簡摘要。" +
	"規則：只輸出這一句話本身；最多 20 個字；不要換行；不要條列；不要加引號、前綴（例如「摘要：」）或任何說明；不要逐字重複或繼續對話內容；不要超過 20 個字。"

const summaryUserPrompt = "以上是完整對話記錄。請依照系統指示的規則，直接輸出這句摘要，不要做其他任何事。"

// maxSummaryLen caps Session.Summary length (in runes) as a defensive
// backstop - the prompt above already asks for <=20 characters, but models
// don't always obey exactly, and this also guarantees -r's one-line text
// output (see spec 7.4) never wraps regardless of what the model returns.
const maxSummaryLen = 40

// generateSummary produces Session.Summary from a lightweight, text-only
// view of the history (see spec 4.1). Failures are logged and otherwise
// ignored: they must never interrupt Process.
func (a *Agent) generateSummary(ctx context.Context) {
	lightMessages := stripToText(a.Session.Messages)
	if len(lightMessages) == 0 {
		return
	}
	// lightMessages ends on whichever role the real conversation ended on
	// (usually assistant). Without a trailing user turn actually asking for
	// the summary, some models just continue the assistant's last message
	// (or ignore the system prompt outright) instead of answering it -
	// found by testing: the "summary" came back as the start of the
	// model's own previous long answer. Appending an explicit user request
	// gives the model a live turn to respond to.
	messages := append(lightMessages, goai.UserMessage(summaryUserPrompt))
	result, err := goai.GenerateText(withoutInternalHooks(ctx), a.Model,
		goai.WithSystem(summarySystemPrompt),
		goai.WithMessages(messages...),
		goai.WithMaxSteps(1),
		disableThinkingOption,
	)
	if err != nil {
		slog.Warn("session summary generation failed", "session", a.Session.ID, "error", err)
		return
	}
	a.Session.Summary = oneLine(result.Text, maxSummaryLen)
}
