package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// DefaultContextWindow is applied to Agent.ContextWindow when the caller
// does not set it; it feeds MemoryPlugin's flush threshold.
const DefaultContextWindow = 131072

const DefaultMaxOutputTokens = 16384

// DefaultMaxSteps is used for Agent.MaxSteps when the caller does not set it.
const DefaultMaxSteps = 100

// Agent ties a model and a set of plugins together into a single
// conversational turn (Process). It holds no session/persistence state of
// its own - that is entirely SessionPlugin's job.
type Agent struct {
	Name      string
	Workspace string
	LoamPath  string
	Model     provider.LanguageModel
	Params    provider.GenerateParams // generation params explicitly set in config
	Plugins   Plugins

	ContextWindow   int // > 0 always; defaulted in New
	MaxOutputTokens int // > 0 always; defaulted in New
	MaxSteps        int
}

// AgentConfig is the input to New. All fields are already resolved by the
// caller; New does not re-read any config file or environment variable.
type AgentConfig struct {
	Name          string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	Params        provider.GenerateParams
	ContextWindow int
	Plugins       Plugins
	MaxSteps      int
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
	maxOutput := cfg.Params.MaxOutputTokens
	if maxOutput <= 0 {
		maxOutput = DefaultMaxOutputTokens
	}

	return &Agent{
		Name:      cfg.Name,
		Workspace: cfg.Workspace,
		LoamPath:  cfg.LoamPath,
		Model:     cfg.Model,
		Params:    cfg.Params,
		Plugins:   cfg.Plugins,

		ContextWindow:   contextWindow,
		MaxOutputTokens: maxOutput,
		MaxSteps:        maxSteps,
	}, nil
}

// Process runs one conversational turn: builds the prompt and tool set from
// all Plugins, appends the user's message, calls the model, appends the
// response, and runs the AfterChat hooks.
func (a *Agent) Process(parentCtx context.Context, userInput string, attachments ...Attachment) (*goai.TextResult, error) {
	ctx := &agentContext{Context: parentCtx, agent: a}
	// messages exists only for the duration of this call - it's a plain
	// carrier for building the turn's initial history, not persisted state.
	// Whatever history matters (e.g. from disk) has to come in through a
	// plugin's HookBuildMessages; SessionPlugin is the one that does that.
	var messages Messages
	messages = a.Plugins.BuildMessages(ctx, messages)

	if err := messages.AppendUser(userInput, attachments...); err != nil {
		return nil, err
	}

	var result *goai.TextResult
	var finalMessages Messages
	if resp, skip := a.Plugins.BeforeChat(ctx, messages); skip {
		result = &goai.TextResult{
			Text:             resp,
			FinishReason:     provider.FinishStop,
			Steps:            []goai.StepResult{{Number: 1, Text: resp}},
			ResponseMessages: Messages{goai.AssistantMessage(resp)},
		}
		finalMessages = append(append(Messages(nil), messages...), result.ResponseMessages...)
	} else {
		// pendingImages carries a tool's real image bytes from onAfterTool
		// (which strips them out of the text that reaches the model/session
		// history) to onAfterStep (which promotes them into a real image
		// part). Guarded by mu for safety even though the loop runs tool
		// calls sequentially.
		var mu sync.Mutex
		pendingImages := make(map[string]string) // ToolCallID -> "data:image/...;base64,..."

		tools := a.Plugins.Tools()

		params := a.Params
		params.Messages = append(Messages(nil), messages...)
		params.System = a.Plugins.Prompt()
		params.Tools = goai.ToolDefinitions(tools)

		var err error
		result, finalMessages, err = runToolLoop(ctx, a.Model, params, tools, a.MaxSteps, loopHooks{
			onBeforeStep: func(ctx Context, step int, msgs []provider.Message) []provider.Message {
				return a.Plugins.BeforeStep(ctx, step, msgs)
			},
			onStreamEvent: func(ev StreamEvent) { a.Plugins.StreamEvent(ctx, ev) },
			onStepFinish: func(step goai.StepResult) {
				a.Plugins.StepFinish(ctx, step)
			},
			onToolCall: func(info goai.ToolCallStartInfo) {
				slog.Debug("using tool", "tool", info.ToolName, "step", info.Step)
				a.Plugins.ToolCall(ctx, info)
			},
			onAfterTool: func(toolCallID, toolName, output string, err error) string {
				return stashImageToolResult(toolCallID, toolName, output, err, &mu, pendingImages)
			},
			onAfterStep: func(ctx Context, step int, msgs []provider.Message, contextTokens int) []provider.Message {
				info := AfterStepInfo{
					Step:             step,
					Messages:         promoteImageToolResults(msgs, &mu, pendingImages),
					ContextTokens:    contextTokens,
					HighContextUsage: contextTokens >= a.ContextWindow-a.MaxOutputTokens,
				}
				return a.Plugins.AfterStep(ctx, info)
			},
		})
		if err != nil {
			return nil, err
		}
		finalMessages = append(Messages(nil), finalMessages...)
	}

	a.Plugins.Answer(ctx, result)
	a.Plugins.AfterChat(ctx, finalMessages, result)

	return result, nil
}

// stashImageToolResult runs after every tool call. When a tool returns an
// image as a data: URI, it stashes the URI in pendingImages (keyed by
// ToolCallID) and returns a short placeholder that replaces the tool-result
// text. Returns "" when the output should be left untouched.
func stashImageToolResult(toolCallID, toolName, output string, err error, mu *sync.Mutex, pendingImages map[string]string) string {
	if err != nil || !isImageDataURI(output) {
		return ""
	}
	mediaType, _, _ := strings.Cut(strings.TrimPrefix(output, "data:"), ";base64,")

	mu.Lock()
	pendingImages[toolCallID] = output
	mu.Unlock()

	return fmt.Sprintf("[%s read successfully; it is attached as an image in the next message]", mediaType)
}

// promoteImageToolResults runs after each step's round-trip is appended to
// the history. It appends a synthetic user message carrying a real PartImage
// after each placeholder tool-result, the only shape providers serialize as
// an image. The returned slice replaces the history for the next model call.
func promoteImageToolResults(msgs []provider.Message, mu *sync.Mutex, pendingImages map[string]string) []provider.Message {
	mu.Lock()
	defer mu.Unlock()
	if len(pendingImages) == 0 {
		return msgs
	}

	out := make([]provider.Message, 0, len(msgs)+len(pendingImages))
	for _, msg := range msgs {
		out = append(out, msg)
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
			out = append(out, provider.Message{
				Role:    provider.RoleUser,
				Content: []provider.Part{{Type: provider.PartImage, URL: dataURI}},
			})
		}
	}
	return out
}

func isImageDataURI(s string) bool {
	return strings.HasPrefix(s, "data:image/") && strings.Contains(s, ";base64,")
}
