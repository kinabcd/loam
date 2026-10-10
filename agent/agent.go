package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// DefaultContextWindow is applied to Agent.ContextWindow when the caller
// does not set it; it feeds MemoryPlugin's flush threshold.
const DefaultContextWindow = 64000

// DefaultMaxSteps is used for Agent.MaxSteps when the caller does not set it.
const DefaultMaxSteps = 100

// Agent ties a model and a set of plugins together into a single
// conversational turn (Process). It holds no session/persistence state of
// its own - that is entirely SessionPlugin's job.
type Agent struct {
	Name          string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	ExtraOptions  []goai.Option // generation params explicitly set in config
	ContextWindow int           // > 0 always; defaulted in New
	Plugins       Plugins
	MaxSteps      int

	skipPersist bool
}

// AgentConfig is the input to New. All fields are already resolved by the
// caller; New does not re-read any config file or environment variable.
type AgentConfig struct {
	Name          string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	ExtraOptions  []goai.Option
	ContextWindow int
	Plugins       Plugins
	MaxSteps      int
	// SkipPersist, when true, tells HookAfterChat plugins to skip persisting
	// to disk (Session Summary, compaction, Store.Save). Set by
	// MemoryPlugin's flush sub-agent so it never writes back.
	SkipPersist bool
}

// New assembles an Agent from cfg, applying defaults for MaxSteps and
// ContextWindow when the caller left them unset.
func New(cfg AgentConfig) (*Agent, error) {
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	contextWindow := cfg.ContextWindow
	if contextWindow <= 0 {
		contextWindow = DefaultContextWindow
	}

	return &Agent{
		Name:          cfg.Name,
		Workspace:     cfg.Workspace,
		LoamPath:      cfg.LoamPath,
		Model:         cfg.Model,
		ExtraOptions:  cfg.ExtraOptions,
		ContextWindow: contextWindow,
		Plugins:       cfg.Plugins,
		MaxSteps:      maxSteps,
		skipPersist:   cfg.SkipPersist,
	}, nil
}

// StreamEvent is a single delta emitted while a Process call is running with
// a plugin's HookStreamEvent set.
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

// Process runs one conversational turn: builds the prompt and tool set from
// all Plugins, appends the user's message, calls the model, appends the
// response, and runs the AfterChat hooks.
func (a *Agent) Process(ctx context.Context, userInput string, attachments ...Attachment) (*goai.TextResult, error) {

	// messages exists only for the duration of this call - it's a plain
	// carrier for AppendUser/AppendResult's message-building logic, not
	// persisted state. Whatever history matters (e.g. from disk) has to
	// come in through a plugin's HookBuildMessages; SessionPlugin is the one
	// that does that.
	var messages Messages
	messages = a.Plugins.BuildMessages(ctx, messages)

	if err := messages.AppendUser(userInput, attachments...); err != nil {
		return nil, err
	}

	var result *goai.TextResult
	var skipped bool
	if resp, skip := a.Plugins.BeforeChat(ctx, messages); skip {
		result = &goai.TextResult{
			Text:             resp,
			FinishReason:     provider.FinishStop,
			ResponseMessages: []provider.Message{goai.AssistantMessage(resp)},
		}
		skipped = true
	}

	if !skipped {
		// pendingImages carries a tool's real image bytes from
		// WithOnAfterToolExecute (which strips them out of the text that
		// reaches the model/session history) to WithOnBeforeStep (which
		// promotes them into a real image part) - see both hooks' docs
		// below. Guarded by mu: goai runs a step's tool calls in parallel,
		// so multiple OnAfterToolExecute calls can write concurrently.
		var mu sync.Mutex
		pendingImages := make(map[string]string) // ToolCallID -> "data:image/...;base64,..."

		opts := append([]goai.Option{
			goai.WithSystem(a.Plugins.Prompt()),
			goai.WithMessages(messages...),
			goai.WithTools(a.Plugins.Tools()...),
			goai.WithSequentialToolExecution(),
			goai.WithMaxSteps(a.MaxSteps),
			goai.WithOnToolCallStart(func(info goai.ToolCallStartInfo) {
				slog.Debug("using tool", "tool", info.ToolName, "step", info.Step)
				a.Plugins.ToolCall(ctx, info)
			}),
			goai.WithOnStepFinish(func(step goai.StepResult) {
				a.Plugins.StepFinish(ctx, step)
			}),
			goai.WithOnAfterToolExecute(func(info goai.AfterToolExecuteInfo) goai.AfterToolExecuteResult {
				return stashImageToolResult(info, &mu, pendingImages)
			}),
			goai.WithOnBeforeStep(func(info goai.BeforeStepInfo) goai.BeforeStepResult {
				return promoteImageToolResults(info, &mu, pendingImages)
			}),
		}, a.ExtraOptions...)

		var err error
		streamHooks := a.Plugins.StreamHooks()
		if len(streamHooks) > 0 {
			sink := func(ev StreamEvent) {
				for _, h := range streamHooks {
					h(ctx, ev)
				}
			}
			result, err = a.processStream(ctx, opts, sink)
		} else {
			result, err = goai.GenerateText(ctx, a.Model, opts...)
		}
		if err != nil {
			return nil, err
		}
	}

	messages.AppendResult(result)

	a.Plugins.Answer(ctx, result)
	a.Plugins.AfterChat(ctx, messages, result, a.skipPersist)

	return result, nil
}

// stashImageToolResult runs after every tool call. When a tool returns an
// image as a data: URI, it stashes the URI in pendingImages (keyed by
// ToolCallID) and replaces the tool-result text with a short placeholder.
func stashImageToolResult(info goai.AfterToolExecuteInfo, mu *sync.Mutex, pendingImages map[string]string) goai.AfterToolExecuteResult {
	if info.Error != nil || !isImageDataURI(info.Output) {
		return goai.AfterToolExecuteResult{}
	}
	mediaType, _, _ := strings.Cut(strings.TrimPrefix(info.Output, "data:"), ";base64,")

	mu.Lock()
	pendingImages[info.ToolCallID] = info.Output
	mu.Unlock()

	return goai.AfterToolExecuteResult{
		Output: fmt.Sprintf("[%s read successfully; it is attached as an image in the next message]", mediaType),
	}
}

// promoteImageToolResults runs before each step 2+ model call. It follows a
// placeholder tool-result with a synthetic user message carrying a real
// PartImage, the only shape providers serialize as an image.
func promoteImageToolResults(info goai.BeforeStepInfo, mu *sync.Mutex, pendingImages map[string]string) goai.BeforeStepResult {
	mu.Lock()
	defer mu.Unlock()
	if len(pendingImages) == 0 {
		return goai.BeforeStepResult{}
	}

	var extra []provider.Message
	for _, msg := range info.Messages {
		if msg.Role != provider.RoleTool {
			continue
		}
		for _, part := range msg.Content {
			if part.Type != provider.PartToolResult {
				continue
			}
			dataURI, ok := pendingImages[part.ToolCallID]
			if !ok {
				continue
			}
			delete(pendingImages, part.ToolCallID)
			extra = append(extra, provider.Message{
				Role:    provider.RoleUser,
				Content: []provider.Part{{Type: provider.PartImage, URL: dataURI}},
			})
		}
	}
	return goai.BeforeStepResult{ExtraMessages: extra}
}

func isImageDataURI(s string) bool {
	return strings.HasPrefix(s, "data:image/") && strings.Contains(s, ";base64,")
}

// processStream drives goai.StreamText, forwarding text/thinking chunks and
// tool/step hook events to sink as they occur, then returns the same
// *goai.TextResult shape GenerateText would have produced.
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
