package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// loopHooks bundles the optional callbacks runToolLoop fires while driving the
// model. All fields are optional (nil = no-op).
type loopHooks struct {
	// onBeforeStep runs before every step's model call, including the first.
	// The returned slice REPLACES the message history for the next call -
	// this is what lets a caller both append (image promotion) and rewrite
	// (compaction) the conversation between steps, which goai's OnBeforeStep
	// hook cannot do.
	onBeforeStep func(ctx Context, step int, messages Messages) Messages

	// onStepDelta receives text/thinking deltas as they occur. Set only
	// when a plugin wants them; nil otherwise. Exactly one of thinking and
	// text is non-empty per call.
	onStepDelta func(step int, thinking string, text string)

	// onStepFinish runs after each step's stream is drained, BEFORE that step's
	// tool calls execute. Always fired.
	onStepFinish func(StepResult)

	// onBeforeToolCall runs right before each tool executes, with the resolved
	// tool and its call. Always fired, regardless of onStepDelta.
	onBeforeToolCall func(step int, tool Tool, toolCall ToolCall)

	// onAfterToolCall runs right after each tool finishes, with the full
	// ToolResult (including Error). Always fired, regardless of onStepDelta.
	onAfterToolCall func(step int, result ToolResult)

	// insertedInput, when set, returns the user messages to append after a
	// step's tool results; onInsertInput is told about each of them.
	insertedInput func() []UserInput
	onInsertInput func(step int, msg Message)

	// shrinkToolRound, when set, makes the last tool round smaller after a
	// model call overflowed the context; the call is retried once with the
	// returned history. It reports false when there is nothing to shrink.
	shrinkToolRound func(messages Messages) (Messages, bool)

	// onAfterStep runs after each step's round-trip is appended to the
	// history, including the final no-tool step. contextTokens is the step's
	// context token usage (input + cache read + cache write + output). The
	// returned slice REPLACES the history, so it can compact or rewrite it
	// before the next step (or before the turn ends).
	onAfterStep func(ctx Context, step int, messages Messages, contextTokens int) Messages
}

// contextTokens returns a step's context token usage (input + cache read +
// cache write + output).
func contextTokens(usage provider.Usage) int {
	return usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens + usage.OutputTokens
}

// runToolLoop drives the model's tool loop directly on
// provider.LanguageModel.DoStream, replacing goai.GenerateText /
// goai.StreamText with a single code path. Each step streams one model
// response; when the response requests tool calls they are executed
// sequentially (in call order) and the round trip is appended to the message
// history before the next step.
//
// The loop's final message history - possibly rewritten by onAfterStep
// (e.g. compaction) - is stored in result.FinalMessages so the caller can
// persist exactly what the model last saw.
func runToolLoop(
	ctx Context,
	model provider.LanguageModel,
	base provider.GenerateParams,
	req *TurnRequest,
	maxSteps int,
	maxImages int,
	hooks loopHooks,
) (*TurnResult, error) {
	toolMap, err := buildToolMap(req.Tools)
	if err != nil {
		return nil, err
	}

	params := base
	params.System = req.SystemPrompt
	params.Tools = goai.ToolDefinitions(toolsToGoAITools(req.Tools))

	// omitted is how many images the messages last sent left out
	var omitted int
	send := func(msgs Messages) []provider.Message {
		var limited Messages
		limited, omitted = limitImages(msgs, maxImages)
		return limited.toProvider()
	}

	// Clone so the loop's appends never mutate the caller's slice.
	msgs := append(Messages(nil), req.InitMessages...)
	params.Messages = send(msgs)
	// delta accumulates the assistant/tool round-trips produced by the loop;
	// it is independent of msgs so an onBeforeStep that replaces the history
	// (compaction) cannot corrupt the ResponseMessages delta.
	var delta Messages

	var (
		steps           []StepResult
		totalUsage      provider.Usage
		lastFinish      provider.FinishReason
		lastResponse    provider.ResponseMetadata
		lastReasoning   []Part
		lastStepHadTool bool
	)

	// partial is what a failed loop returns: the steps completed so far.
	partial := func() *TurnResult {
		result := assembleTurnResult(steps, totalUsage, lastFinish, lastResponse, delta, lastReasoning, false)
		result.ID = req.ID
		result.FinalMessages = msgs
		return result
	}

	callModel := func(step int) drainResult {
		wait := startModelWait(step, msgs, omitted)
		sr, err := model.DoStream(ctx, params)
		if err != nil {
			wait.finish("", provider.Usage{}, err)
			return drainResult{err: err}
		}
		wait.responded()
		ds := drainStep(sr.Stream, hooks.onStepDelta, step, wait)
		wait.finish(string(ds.finishReason), ds.usage, ds.err)
		return ds
	}

	for step := 1; step <= maxSteps; step++ {
		// a cancelled turn stops before another model call
		if err := ctx.Err(); err != nil {
			return partial(), err
		}
		if hooks.onBeforeStep != nil {
			msgs = hooks.onBeforeStep(ctx, step, msgs)
			params.Messages = send(msgs)
		}

		ds := callModel(step)
		// only a round this loop ran is shrunk, never the given history
		if isContextOverflow(ds.err) && lastStepHadTool && hooks.shrinkToolRound != nil {
			if shrunk, ok := hooks.shrinkToolRound(msgs); ok {
				msgs = shrunk
				params.Messages = send(msgs)
				ds = callModel(step)
			}
		}
		if ds.err != nil {
			return partial(), ds.err
		}

		for i := range ds.toolCalls {
			ds.toolCalls[i].Emoji = toolMap[ds.toolCalls[i].Name].Emoji
		}
		for i := range ds.content {
			if ds.content[i].Type == PartToolCall {
				ds.content[i].ToolEmoji = toolMap[ds.content[i].ToolName].Emoji
			}
		}

		// Guard: provider closed the stream without any meaningful chunks.
		if ds.text == "" && len(ds.toolCalls) == 0 && ds.finishReason == "" {
			break
		}

		stepResult := StepResult{
			Content:          ds.content,
			Number:           step,
			Text:             ds.text,
			Reasoning:        ds.reasoningText,
			ToolCalls:        ds.toolCalls,
			FinishReason:     ds.finishReason,
			Usage:            ds.usage,
			Sources:          ds.sources,
			Response:         ds.response,
			ProviderMetadata: ds.providerMetadata,
		}
		steps = append(steps, stepResult)
		totalUsage = addUsage(totalUsage, ds.usage)
		lastResponse = ds.response
		lastReasoning = ds.reasoning

		if hooks.onStepFinish != nil {
			hooks.onStepFinish(stepResult)
		}

		// Normalize: some providers emit an empty/wrong finish_reason alongside
		// tool calls; the presence of tool calls is authoritative.
		if len(ds.toolCalls) > 0 && ds.finishReason != provider.FinishToolCalls {
			ds.finishReason = provider.FinishToolCalls
		}
		lastFinish = ds.finishReason

		// Exit when the model stopped requesting tools.
		if ds.finishReason != provider.FinishToolCalls || len(ds.toolCalls) == 0 {
			// Append the final assistant message so the returned history
			// (and onAfterStep, when set) observes the complete history. It
			// is not added to delta because buildResponseMessages appends it
			// to ResponseMessages itself.
			msgs = appendAssistantRoundTrip(msgs, ds.text, ds.reasoning, ds.toolCalls, nil, ds.content)
			if hooks.onAfterStep != nil {
				msgs = hooks.onAfterStep(ctx, step, msgs, contextTokens(ds.usage))
				params.Messages = send(msgs)
			}
			break
		}

		toolMsgs, toolResults := executeToolsSequential(ctx, ds.toolCalls, toolMap, step, hooks)
		steps[len(steps)-1].ToolResults = toolResults
		lastStepHadTool = true

		before := len(msgs)
		msgs = appendAssistantRoundTrip(msgs, ds.text, ds.reasoning, ds.toolCalls, toolMsgs, ds.content)
		msgs = insertInput(msgs, step, hooks)
		delta = append(delta, msgs[before:]...)
		params.Messages = send(msgs)
		params.ToolChoice = ""
		if hooks.onAfterStep != nil {
			msgs = hooks.onAfterStep(ctx, step, msgs, contextTokens(ds.usage))
			params.Messages = send(msgs)
		}
	}

	stepsExhausted := len(steps) >= maxSteps && len(steps) > 0 && lastStepHadTool
	result := assembleTurnResult(steps, totalUsage, lastFinish, lastResponse, delta, lastReasoning, stepsExhausted)
	result.ID = req.ID
	result.FinalMessages = msgs
	return result, nil
}

// insertInput appends the user messages sent while the turn runs.
func insertInput(msgs Messages, step int, hooks loopHooks) Messages {
	if hooks.insertedInput == nil {
		return msgs
	}
	for _, in := range hooks.insertedInput() {
		if err := msgs.AppendUser(in.Text, in.Attachments...); err != nil {
			slog.Warn("agent: failed to insert user input", "error", err)
			continue
		}
		if hooks.onInsertInput != nil {
			hooks.onInsertInput(step, msgs[len(msgs)-1])
		}
	}
	return msgs
}

// drainStep consumes one step's chunk stream and accumulates text (ChunkText
// only), reasoning parts, complete tool calls, usage, finish reason, response
// metadata, and sources. It also forwards text/thinking deltas to
// onStepDelta as they arrive.
func drainStep(source <-chan provider.StreamChunk, onStepDelta func(step int, thinking string, text string), step int, wait *modelWait) drainResult {
	var (
		textBuf   strings.Builder
		reasoning reasoningAccumulator
		dr        drainResult
	)

	for chunk := range source {
		wait.chunk()
		switch chunk.Type {
		case provider.ChunkText:
			textBuf.WriteString(chunk.Text)
			if chunk.Text != "" && onStepDelta != nil {
				onStepDelta(step, "", chunk.Text)
			}
			if s, ok := chunk.Metadata["source"].(provider.Source); ok {
				dr.sources = append(dr.sources, s)
			}
		case provider.ChunkReasoning:
			reasoning.add(chunk)
			if chunk.Text != "" && onStepDelta != nil {
				onStepDelta(step, chunk.Text, "")
			}
			if s, ok := chunk.Metadata["source"].(provider.Source); ok {
				dr.sources = append(dr.sources, s)
			}
		case provider.ChunkToolCall:
			// Providers emit a final complete ChunkToolCall after all deltas;
			// deltas (ChunkToolCallDelta) are ignored here.
			dr.toolCalls = append(dr.toolCalls, ToolCall{
				ID:       chunk.ToolCallID,
				Name:     chunk.ToolName,
				Input:    sanitizeToolInput(chunk.ToolInput),
				Metadata: chunk.Metadata,
			})
		case provider.ChunkStepFinish:
			// Provider-internal step boundary (e.g. Anthropic thinking).
			reasoning.flush()
			dr.finishReason = chunk.FinishReason
			dr.usage = chunk.Usage
			dr.response = chunk.Response
			mergeChunkMetadata(&dr, chunk.Metadata)
		case provider.ChunkFinish:
			reasoning.flush()
			dr.content = partsFromProvider(chunk.Content)
			dr.finishReason = chunk.FinishReason
			dr.usage = chunk.Usage
			dr.response = chunk.Response
			mergeChunkMetadata(&dr, chunk.Metadata)
		case provider.ChunkError:
			dr.err = chunk.Error
			return dr
		}
	}

	dr.text = textBuf.String()
	dr.reasoning = reasoning.finish()
	dr.reasoningText = reasoningText(dr.reasoning)
	return dr
}

// mergeChunkMetadata copies sources / providerMetadata / flat metadata keys
// from a terminal chunk into the drain result.
func mergeChunkMetadata(dr *drainResult, metadata map[string]any) {
	if sources, ok := metadata["sources"].([]provider.Source); ok {
		dr.sources = append(dr.sources, sources...)
	}
	if pm, ok := metadata["providerMetadata"].(map[string]map[string]any); ok {
		dr.providerMetadata = pm
	}
	for k, v := range metadata {
		if k == "providerMetadata" || k == "sources" {
			continue
		}
		if dr.response.ProviderMetadata == nil {
			dr.response.ProviderMetadata = map[string]any{}
		}
		dr.response.ProviderMetadata[k] = v
	}
}

type drainResult struct {
	content          []Part
	text             string
	reasoning        []Part
	reasoningText    string
	toolCalls        []ToolCall
	usage            provider.Usage
	finishReason     provider.FinishReason
	sources          []provider.Source
	response         provider.ResponseMetadata
	providerMetadata map[string]map[string]any
	err              error
}

// reasoningAccumulator consolidates ChunkReasoning deltas into reasoning
// parts. loam's providers emit one contiguous reasoning block per step, so a
// single part suffices (goai splits on boundary keys for multi-block
// providers; that complexity is not needed here).
type reasoningAccumulator struct {
	text    strings.Builder
	parts   []Part
	current *Part
}

func (a *reasoningAccumulator) add(chunk provider.StreamChunk) {
	if a.current == nil {
		a.current = &Part{Type: PartReasoning, ProviderOptions: map[string]any{}}
	}
	a.text.WriteString(chunk.Text)
	a.current.Text = a.text.String()
	for k, v := range chunk.Metadata {
		if k != "source" {
			a.current.ProviderOptions[k] = v
		}
	}
}

func (a *reasoningAccumulator) flush() {
	if a.current == nil {
		return
	}
	if a.current.Text != "" || len(a.current.ProviderOptions) > 0 {
		a.parts = append(a.parts, *a.current)
	}
	a.current = nil
	a.text.Reset()
}

func (a *reasoningAccumulator) finish() []Part {
	a.flush()
	parts := a.parts
	a.parts = nil
	return parts
}

func reasoningText(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func addUsage(a, b provider.Usage) provider.Usage {
	return provider.Usage{
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		TotalTokens:      a.TotalTokens + b.TotalTokens,
		ReasoningTokens:  a.ReasoningTokens + b.ReasoningTokens,
		CacheReadTokens:  a.CacheReadTokens + b.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
	}
}

// buildToolMap indexes executable tools by name, rejecting duplicates.
func buildToolMap(tools []Tool) (map[string]Tool, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	m := make(map[string]Tool, len(tools))
	for _, t := range tools {
		if t.Name == "" {
			continue
		}
		if _, dup := m[t.Name]; dup {
			return nil, fmt.Errorf("agent: duplicate tool name %q", t.Name)
		}
		m[t.Name] = t
	}
	return m, nil
}

// executeToolsSequential runs the step's tool calls in call order and returns
// the tool-result messages plus one ToolResult per call (for StepResult).
func executeToolsSequential(
	ctx context.Context,
	calls []ToolCall,
	toolMap map[string]Tool,
	step int,
	hooks loopHooks,
) (Messages, []ToolResult) {
	msgs := make(Messages, 0, len(calls))
	results := make([]ToolResult, 0, len(calls))

	for i := range calls {
		tc := &calls[i]
		// Server-executed calls (e.g. Anthropic web_search) already ran on the
		// provider side; their result is inline on the assistant turn.
		if isProviderExecuted(*tc) {
			continue
		}

		tool, ok := toolMap[tc.Name]
		var output string
		var err error
		if !ok {
			// Surface the valid tool list so the model can self-correct.
			err = fmt.Errorf("unknown tool %q; available tools: %s", tc.Name, toolNames(toolMap))
		} else {
			if tool.ResolveInput != nil {
				if s, rerr := tool.ResolveInput(ctx, tc.Input); rerr == nil {
					tc.InputString = s
				}
			}
			if hooks.onBeforeToolCall != nil {
				hooks.onBeforeToolCall(step, tool, *tc)
			}
			output, err = runTool(ctx, tool, tc.Input)
		}

		var result ToolResult
		if err != nil {
			errStr := truncateRunes(err.Error(), 500)
			result = ToolResult{
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Output:     "error: " + errStr,
				Error:      err,
				IsError:    true,
			}
		} else {
			result = ToolResult{
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Output:     output,
			}
		}
		results = append(results, result)
		msgs.AppendTool(result)

		if hooks.onAfterToolCall != nil {
			hooks.onAfterToolCall(step, result)
		}
	}

	return mergeToolMessages(msgs), results
}

// runTool invokes a tool's Execute, converting a panic into an error so a
// misbehaving tool cannot crash the loop.
func runTool(ctx context.Context, tool Tool, input json.RawMessage) (output string, err error) {
	defer func() {
		if r := recover(); r != nil {
			output = ""
			err = fmt.Errorf("tool %q panicked: %v", tool.Name, r)
		}
	}()
	return tool.Execute(ctx, input)
}

func toolNames(m map[string]Tool) string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// sanitizeToolInput makes a model-produced tool input safe to store and to
// send back to the provider. Invalid JSON is kept as a JSON string of the raw
// text, so the tool call fails normally and the history still serializes.
func sanitizeToolInput(raw string) json.RawMessage {
	if strings.TrimSpace(raw) == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(raw)) {
		return json.RawMessage(raw)
	}
	quoted, _ := json.Marshal(raw)
	return quoted
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// appendAssistantRoundTrip appends the assistant message (reasoning parts
// first, then text, then tool-call parts) followed by the tool-result
// messages.
func appendAssistantRoundTrip(
	msgs Messages,
	text string,
	reasoning []Part,
	toolCalls []ToolCall,
	toolMsgs Messages,
	content []Part,
) Messages {
	if content != nil {
		msgs = append(msgs, Message{Role: RoleAssistant, Content: cloneParts(content), Time: time.Now()})
		return append(msgs, toolMsgs...)
	}
	var parts []Part
	for _, r := range reasoning {
		parts = append(parts, Part{
			Type:            r.Type,
			Text:            r.Text,
			ProviderOptions: cloneMeta(r.ProviderOptions),
		})
	}
	if text != "" {
		parts = append(parts, Part{Type: PartText, Text: text})
	}
	for _, tc := range toolCalls {
		parts = append(parts, Part{
			Type:            PartToolCall,
			ToolCallID:      tc.ID,
			ToolName:        tc.Name,
			ToolEmoji:       tc.Emoji,
			ToolInput:       append(json.RawMessage(nil), tc.Input...),
			ProviderOptions: cloneMeta(tc.Metadata),
		})
	}
	msgs = append(msgs, Message{Role: RoleAssistant, Content: parts, Time: time.Now()})
	return append(msgs, toolMsgs...)
}

// mergeToolMessages merges consecutive tool-role messages into one (callers
// expect parallel tool results grouped per round-trip).
func mergeToolMessages(msgs Messages) Messages {
	out := make(Messages, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == RoleTool && len(out) > 0 && out[len(out)-1].Role == RoleTool {
			last := &out[len(out)-1]
			last.Content = append(last.Content, m.Content...)
			if m.Time.After(last.Time) {
				last.Time = m.Time
			}
			continue
		}
		m.Content = append([]Part(nil), m.Content...)
		out = append(out, m)
	}
	return out
}

// buildResponseMessages returns the assistant/tool messages produced by the
// loop. When the last step had tool calls the round-trip delta already
// contains everything; otherwise the final assistant message is appended.
func buildResponseMessages(roundTripDelta Messages, lastStepHadTool bool, lastText string, lastToolCalls []ToolCall, lastReasoning []Part) Messages {
	if lastStepHadTool {
		return roundTripDelta
	}
	var parts []Part
	for _, r := range lastReasoning {
		parts = append(parts, Part{
			Type:            r.Type,
			Text:            r.Text,
			ProviderOptions: cloneMeta(r.ProviderOptions),
		})
	}
	if lastText != "" {
		parts = append(parts, Part{Type: PartText, Text: lastText})
	}
	for _, tc := range lastToolCalls {
		parts = append(parts, Part{
			Type:            PartToolCall,
			ToolCallID:      tc.ID,
			ToolName:        tc.Name,
			ToolEmoji:       tc.Emoji,
			ToolInput:       append(json.RawMessage(nil), tc.Input...),
			ProviderOptions: cloneMeta(tc.Metadata),
		})
	}
	if len(parts) == 0 {
		return roundTripDelta
	}
	return append(roundTripDelta, Message{Role: RoleAssistant, Content: parts, Time: time.Now()})
}

// assembleTurnResult builds the final *TurnResult from accumulated steps.
func assembleTurnResult(
	steps []StepResult,
	totalUsage provider.Usage,
	lastFinish provider.FinishReason,
	lastResponse provider.ResponseMetadata,
	roundTripDelta Messages,
	lastReasoning []Part,
	stepsExhausted bool,
) *TurnResult {
	if len(steps) == 0 {
		return &TurnResult{TotalUsage: totalUsage, StepsExhausted: stepsExhausted}
	}
	last := steps[len(steps)-1]

	var sources []provider.Source
	for _, s := range steps {
		sources = append(sources, s.Sources...)
	}

	return &TurnResult{
		Steps:            steps,
		TotalUsage:       totalUsage,
		FinishReason:     lastFinish,
		Response:         lastResponse,
		ProviderMetadata: last.ProviderMetadata,
		Sources:          sources,
		StepsExhausted:   stepsExhausted,
		ResponseMessages: buildResponseMessages(roundTripDelta, len(last.ToolCalls) > 0, last.Text, last.ToolCalls, lastReasoning),
	}
}

func isProviderExecuted(tc ToolCall) bool {
	if tc.Metadata == nil {
		return false
	}
	if v, ok := tc.Metadata["providerExecuted"].(bool); ok && v {
		return true
	}
	if _, ok := tc.Metadata["resultBlock"]; ok {
		return true
	}
	if _, ok := tc.Metadata["rawItem"]; ok {
		return true
	}
	return false
}

func cloneParts(parts []Part) []Part {
	out := make([]Part, len(parts))
	for i, p := range parts {
		out[i] = p
		out[i].ProviderOptions = cloneMeta(p.ProviderOptions)
		out[i].ToolInput = append(json.RawMessage(nil), p.ToolInput...)
	}
	return out
}

func cloneMeta(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
