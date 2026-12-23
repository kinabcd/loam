package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"uuid"

	"github.com/zendev-sh/goai/provider"
)

// DefaultContextWindow is applied to Agent.ContextWindow when the caller
// does not set it; it feeds the compaction threshold.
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
	MaxImages       int // how many images of the history are sent; 0 means all

	// InsertedInput, when set, returns the user messages to insert into the
	// running turn; see AgentConfig.InsertedInput.
	InsertedInput func() []UserInput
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
	// MaxImages is how many images of the history are sent to the model;
	// older ones are left out. 0 means all.
	MaxImages int
	// InsertedInput returns the user messages sent while the turn runs. It
	// is called once a step's tool results are in, and what it returns is
	// appended after them and goes out with the next step.
	InsertedInput func() []UserInput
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
		MaxImages:       cfg.MaxImages,
		InsertedInput:   cfg.InsertedInput,
	}, nil
}

// InterruptedReply ends a turn whose context was cancelled. It stays in the
// history, so it tells the model why its work stopped.
const InterruptedReply = "（使用者中斷了這個回合）"

// Process runs one conversational turn: builds the prompt and tool set from
// all Plugins, appends the user's message, calls the model, appends the
// response, and runs the AfterChat hooks.
func (a *Agent) Process(parentCtx context.Context, userInput string, attachments ...Attachment) (*TurnResult, error) {
	ctx := &agentContext{Context: parentCtx, agent: a}
	// messages exists only for the duration of this call - it's a plain
	// carrier for building the turn's initial history, not persisted state.
	// Whatever history matters (e.g. from disk) has to come in through a
	// plugin's HookBuildMessages; SessionPlugin is the one that does that.
	var messages Messages
	messages = a.Plugins.BuildMessages(ctx, messages).loadFiles()

	if err := messages.AppendUser(userInput, attachments...); err != nil {
		return nil, err
	}

	req := &TurnRequest{
		ID:             uuid.NewV7().String(),
		RequestMessage: messages[len(messages)-1],
		InitMessages:   messages,
		SystemPrompt:   a.Plugins.Prompt(),
		Tools:          a.Plugins.Tools(),
	}
	ctx.turn = req

	var result *TurnResult
	var runErr error
	var reason string
	// BeforeChat runs for every turn, including triggered commands, and may
	// rewrite req.InitMessages (e.g. compaction).
	a.Plugins.BeforeChat(ctx, req)

	// A triggered command is handled directly, skipping the model call. Run
	// may rewrite req.InitMessages (e.g. /compact); the reply is appended to
	// whatever it leaves there.
	if cmd, _, ok := a.Plugins.MatchCommand(userInput); ok {
		result = a.finishDirectReply(ctx, req, cmd.Run(ctx, req))
		reason = "command"
	} else {
		var err error
		result, err = runToolLoop(ctx, a.Model, a.Params, req, a.MaxSteps, a.MaxImages, loopHooks{
			onBeforeStep: func(ctx Context, step int, msgs Messages) Messages {
				return a.Plugins.BeforeStep(ctx, step, msgs)
			},
			onStepDelta: func(step int, thinking string, text string) {
				a.Plugins.StepDelta(ctx, step, thinking, text)
			},
			onStepFinish: func(step StepResult) {
				a.Plugins.StepFinish(ctx, step)
			},
			onBeforeToolCall: func(step int, tool Tool, toolCall ToolCall) {
				slog.Debug("using tool", "tool", toolCall.Name, "step", step, "input", toolCall.InputString)
				a.Plugins.BeforeToolCall(ctx, step, tool, toolCall)
			},
			insertedInput:   a.InsertedInput,
			shrinkToolRound: a.saveToolOutputs,
			onInsertInput: func(step int, msg Message) {
				a.Plugins.InsertInput(ctx, step, msg)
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
					HighContextUsage: contextTokens >= a.ContextWindow-2*a.MaxOutputTokens,
				}
				return a.Plugins.AfterStep(ctx, info)
			},
		})
		if errors.Is(parentCtx.Err(), context.Canceled) {
			// interrupted: the turn ends here with what it has done, and the
			// rest of it (answering, recording) must not be cancelled too
			ctx = &agentContext{Context: context.WithoutCancel(parentCtx), agent: a, turn: req}
			result = a.finishReply(ctx, req, result, InterruptedReply)
			runErr = context.Canceled
			reason = "interrupted"
		} else if err != nil {
			// the failure becomes the turn's reply, so plugins treat it like
			// any other answer (shown, recorded) and the caller still gets
			// the error
			result = a.finishReply(ctx, req, result, "發生錯誤："+err.Error())
			runErr = err
			reason = "error"
		} else if result.StepsExhausted {
			reason = "max_steps"
		} else {
			reason = string(result.FinishReason)
		}
	}

	a.Plugins.Answer(ctx, result)
	a.Plugins.AfterChat(ctx, req, result)

	a.logTurnFinished(req, result, reason, runErr)
	return result, runErr
}

// logTurnFinished logs why the turn ended and its total token usage.
func (a *Agent) logTurnFinished(req *TurnRequest, result *TurnResult, reason string, err error) {
	if reason == "" {
		reason = "empty"
	}
	u := result.TotalUsage
	attrs := []any{
		"agent", a.Name,
		"turn", req.ID,
		"reason", reason,
		"steps", len(result.Steps),
		"input_tokens", u.InputTokens,
		"cache_read_tokens", u.CacheReadTokens,
		"cache_write_tokens", u.CacheWriteTokens,
		"output_tokens", u.OutputTokens,
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		attrs = append(attrs, "error", err)
	}
	slog.Info("turn finished", attrs...)
}

// Fork runs prompt on top of history with req's exact system prompt and
// tools, so the request shares the turn's prompt cache. No plugin hooks run
// and nothing is recorded.
//   - req: the turn to fork from; pass a copy with wrapped Tools to limit what
//     the fork may do, keeping each tool's definition unchanged
//   - history: the messages the turn last sent to the model
func (a *Agent) Fork(ctx context.Context, req *TurnRequest, history Messages, prompt string, maxSteps int) (*TurnResult, error) {
	messages := slices.Clone(history)
	if err := messages.AppendUser(prompt); err != nil {
		return nil, err
	}
	forkReq := &TurnRequest{
		ID:             uuid.NewV7().String(),
		RequestMessage: messages[len(messages)-1],
		InitMessages:   messages,
		SystemPrompt:   req.SystemPrompt,
		Tools:          req.Tools,
	}
	return runToolLoop(&agentContext{Context: ctx}, a.Model, a.Params, forkReq, maxSteps, a.MaxImages, loopHooks{})
}

// finishDirectReply builds a single-step TurnResult for a reply that skips
// the model call (a triggered command). The reply is appended to
// req.InitMessages, which the command may have rewritten.
func (a *Agent) finishDirectReply(ctx Context, req *TurnRequest, resp string) *TurnResult {
	return a.finishReply(ctx, req, nil, resp)
}

// finishReply ends the turn with resp as one more assistant step. prior is the
// work already done this turn and is kept; nil starts from req.InitMessages.
func (a *Agent) finishReply(ctx Context, req *TurnRequest, prior *TurnResult, resp string) *TurnResult {
	var result TurnResult
	var messages Messages
	if prior != nil {
		result = *prior
		messages = slices.Clone(prior.FinalMessages)
	} else {
		messages = a.Plugins.BeforeStep(ctx, 1, slices.Clone(req.InitMessages))
	}
	step := len(result.Steps) + 1
	a.Plugins.StepDelta(ctx, step, "", resp)
	stepResult := StepResult{Number: step, Text: resp, FinishReason: provider.FinishStop}
	a.Plugins.StepFinish(ctx, stepResult)
	var respMsgs Messages
	respMsgs.AppendAssistant(resp)
	result.ID = req.ID
	result.FinishReason = provider.FinishStop
	result.Steps = append(slices.Clone(result.Steps), stepResult)
	result.ResponseMessages = append(slices.Clone(result.ResponseMessages), respMsgs...)
	result.FinalMessages = a.Plugins.AfterStep(ctx, AfterStepInfo{
		Step:     step,
		Messages: append(messages, respMsgs...),
	})
	return &result
}

// attachImageToolResults turns image data URIs in tool results into
// attachments: the tool output is replaced with a short placeholder and the
// image is re-attached as a synthetic user message, which is the only shape
// providers serialize as an image.
func attachImageToolResults(msgs Messages) Messages {
	var out Messages
	for _, msg := range msgs {
		if msg.Role != RoleTool {
			out = append(out, msg)
			continue
		}
		var promoted Messages
		for i, part := range msg.Content {
			if part.Type != PartToolResult {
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
