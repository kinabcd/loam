package agent

import (
	"context"
	"fmt"
	"log/slog"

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
func (a *Agent) Process(parentCtx context.Context, userInput string, attachments ...Attachment) (*TextResult, error) {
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

	var result *TextResult
	var finalMessages Messages
	// BeforeChat may rewrite the history (e.g. compaction); the returned
	// messages replace it for both the model call and the persisted history.
	messages, resp, skip := a.Plugins.BeforeChat(ctx, messages)
	if skip {
		var respMsgs Messages
		respMsgs.AppendAssistant(resp)
		result = &TextResult{
			Text:             resp,
			FinishReason:     provider.FinishStop,
			Steps:            []StepResult{{Number: 1, Text: resp}},
			ResponseMessages: respMsgs,
		}
		finalMessages = append(append(Messages(nil), messages...), result.ResponseMessages...)
	} else {
		tools := a.Plugins.Tools()

		params := a.Params
		params.Messages = append(Messages(nil), messages...)
		params.System = a.Plugins.Prompt()
		params.Tools = goai.ToolDefinitions(toolsToGoAITools(tools))

		var err error
		result, finalMessages, err = runToolLoop(ctx, a.Model, params, tools, a.MaxSteps, loopHooks{
			onBeforeStep: func(ctx Context, step int, msgs Messages) Messages {
				return a.Plugins.BeforeStep(ctx, step, msgs)
			},
			onStepDelta: func(step int, thinking string, text string) {
				a.Plugins.StepDelta(ctx, step, thinking, text)
			},
			onStepFinish: func(step StepResult) {
				a.Plugins.StepFinish(ctx, step)
			},
			onToolCall: func(step int, toolCall ToolCall) {
				slog.Debug("using tool", "tool", toolCall.Name, "step", step, "input", toolCall.InputString)
				a.Plugins.ToolCall(ctx, step, toolCall)
			},
			onAfterToolCall: func(step int, result ToolResult) {
				slog.Debug("finished tool", "tool", result.ToolName, "step", step, "output", truncateRunes(result.Output, 100))
				a.Plugins.AfterToolCall(ctx, step, result)
			},
			onAfterStep: func(ctx Context, step int, msgs Messages, contextTokens int) Messages {
				info := AfterStepInfo{
					Step:             step,
					Messages:         attachImageToolResults(msgs),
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

// attachImageToolResults turns image data URIs in tool results into
// attachments: the tool output is replaced with a short placeholder and the
// image is re-attached as a synthetic user message, which is the only shape
// providers serialize as an image.
func attachImageToolResults(msgs Messages) Messages {
	var out Messages
	for _, msg := range msgs {
		if msg.Role != provider.RoleTool {
			out = append(out, msg)
			continue
		}
		var promoted Messages
		for i, part := range msg.Content {
			if part.Type != provider.PartToolResult {
				continue
			}
			att, ok := MediaToAttachment(part.ToolOutput)
			if !ok {
				continue
			}
			if err := promoted.AppendUser("", att); err != nil {
				slog.Warn("agent: failed to build attachment part", "error", err)
				continue
			}
			msg.Content[i].ToolOutput = fmt.Sprintf("[%s read successfully; it is attached as an image in the next message]", att.MediaType)
		}
		out = append(out, msg)
		out = append(out, promoted...)
	}
	return out
}
