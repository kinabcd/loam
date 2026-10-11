package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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
	onBeforeStep func(ctx context.Context, step int, messages []provider.Message) []provider.Message

	// onStreamEvent receives StreamEvents (text/thinking deltas, tool
	// call/result, step finish) as they occur. Set only when a plugin wants
	// them; nil otherwise.
	onStreamEvent func(StreamEvent)

	// onStepFinish runs after each step's stream is drained, BEFORE that step's
	// tool calls execute (goai's OnStepFinish). Always fired.
	onStepFinish func(goai.StepResult)

	// onToolCall runs right before each tool executes (goai's OnToolCallStart).
	// Always fired, regardless of onStreamEvent.
	onToolCall func(goai.ToolCallStartInfo)

	// onAfterTool runs after each tool executes, before the tool-result message
	// is built. A non-empty return value replaces the output (used to stash
	// image data URIs and substitute a placeholder).
	onAfterTool func(toolCallID, toolName, output string, err error) string

	// onAfterStep runs after each step's round-trip is appended to the
	// history, including the final no-tool step. contextTokens is the step's
	// context token usage (input + cache read + cache write + output). The
	// returned slice REPLACES the history, so it can compact or rewrite it
	// before the next step (or before the turn ends).
	onAfterStep func(ctx context.Context, step int, messages []provider.Message, contextTokens int) []provider.Message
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
// The returned *goai.TextResult mirrors the shape goai's own tool loop
// produces (Steps, TotalUsage, ResponseMessages, ...), so existing consumers
// (gateway, oneshot, session/memory plugins) work unchanged. The second
// return value is the loop's final message history - possibly rewritten by
// onAfterStep (e.g. compaction) - so the caller can persist exactly what the
// model last saw.
func runToolLoop(
	ctx context.Context,
	model provider.LanguageModel,
	params provider.GenerateParams,
	tools []goai.Tool,
	maxSteps int,
	hooks loopHooks,
) (*goai.TextResult, []provider.Message, error) {
	toolMap, err := buildToolMap(tools)
	if err != nil {
		return nil, nil, err
	}

	// Clone so the loop's appends never mutate the caller's slice.
	msgs := append([]provider.Message(nil), params.Messages...)
	// delta accumulates the assistant/tool round-trips produced by the loop;
	// it is independent of msgs so an onBeforeStep that replaces the history
	// (compaction) cannot corrupt the ResponseMessages delta.
	var delta []provider.Message

	var (
		steps           []goai.StepResult
		totalUsage      provider.Usage
		lastFinish      provider.FinishReason
		lastResponse    provider.ResponseMetadata
		lastReasoning   []provider.Part
		lastStepHadTool bool
	)

	for step := 1; step <= maxSteps; step++ {
		if hooks.onBeforeStep != nil {
			msgs = hooks.onBeforeStep(ctx, step, msgs)
			params.Messages = msgs
		}

		sr, err := model.DoStream(ctx, params)
		if err != nil {
			return nil, nil, err
		}
		ds := drainStep(sr.Stream, hooks.onStreamEvent, step)
		if ds.err != nil {
			return nil, nil, ds.err
		}

		// Guard: provider closed the stream without any meaningful chunks.
		if ds.text == "" && len(ds.toolCalls) == 0 && ds.finishReason == "" {
			break
		}

		stepResult := goai.StepResult{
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
		if hooks.onStreamEvent != nil {
			hooks.onStreamEvent(StreamStepFinishEvent{Step: step, FinishReason: string(ds.finishReason), Usage: ds.usage})
		}

		// Normalize: some providers emit an empty/wrong finish_reason alongside
		// tool calls; the presence of tool calls is authoritative.
		if len(ds.toolCalls) > 0 && ds.finishReason != provider.FinishToolCalls {
			ds.finishReason = provider.FinishToolCalls
		}
		lastFinish = ds.finishReason

		// Exit when the model stopped requesting tools. Provider-defined
		// (server-executed) tools may return finish_reason=tool-calls with no
		// client tool calls; keep looping so the model can finish.
		if ds.finishReason != provider.FinishToolCalls ||
			(len(ds.toolCalls) == 0 && !hasProviderDefinedTools(tools)) {
			// Append the final assistant message so the returned history
			// (and onAfterStep, when set) observes the complete history. It
			// is not added to delta because buildResponseMessages appends it
			// to ResponseMessages itself.
			msgs = appendAssistantRoundTrip(msgs, ds.text, ds.reasoning, ds.toolCalls, nil, ds.content)
			if hooks.onAfterStep != nil {
				msgs = hooks.onAfterStep(ctx, step, msgs, contextTokens(ds.usage))
				params.Messages = msgs
			}
			break
		}

		toolMsgs, toolResults := executeToolsSequential(ctx, ds.toolCalls, toolMap, step, hooks)
		steps[len(steps)-1].ToolResults = toolResults
		lastStepHadTool = true

		before := len(msgs)
		msgs = appendAssistantRoundTrip(msgs, ds.text, ds.reasoning, ds.toolCalls, toolMsgs, ds.content)
		delta = append(delta, msgs[before:]...)
		params.Messages = msgs
		params.ToolChoice = ""
		if hooks.onAfterStep != nil {
			msgs = hooks.onAfterStep(ctx, step, msgs, contextTokens(ds.usage))
			params.Messages = msgs
		}
	}

	stepsExhausted := len(steps) >= maxSteps && len(steps) > 0 && lastStepHadTool
	result := assembleTextResult(steps, totalUsage, lastFinish, lastResponse, delta, lastReasoning, stepsExhausted)
	return result, msgs, nil
}

// drainStep consumes one step's chunk stream and accumulates the same state
// goai's drainStep does: text (ChunkText only), reasoning parts, complete tool
// calls, usage, finish reason, response metadata, and sources. It also
// forwards text/thinking deltas to onStreamEvent as they arrive.
func drainStep(source <-chan provider.StreamChunk, onStreamEvent func(StreamEvent), step int) drainResult {
	var (
		textBuf   strings.Builder
		reasoning reasoningAccumulator
		dr        drainResult
	)

	for chunk := range source {
		switch chunk.Type {
		case provider.ChunkText:
			textBuf.WriteString(chunk.Text)
			if chunk.Text != "" && onStreamEvent != nil {
				onStreamEvent(StreamTextDeltaEvent{Step: step, Delta: chunk.Text})
			}
			if s, ok := chunk.Metadata["source"].(provider.Source); ok {
				dr.sources = append(dr.sources, s)
			}
		case provider.ChunkReasoning:
			reasoning.add(chunk)
			if chunk.Text != "" && onStreamEvent != nil {
				onStreamEvent(StreamThinkingDeltaEvent{Step: step, Delta: chunk.Text})
			}
			if s, ok := chunk.Metadata["source"].(provider.Source); ok {
				dr.sources = append(dr.sources, s)
			}
		case provider.ChunkToolCall:
			// Providers emit a final complete ChunkToolCall after all deltas;
			// deltas (ChunkToolCallDelta) are ignored here.
			dr.toolCalls = append(dr.toolCalls, provider.ToolCall{
				ID:       chunk.ToolCallID,
				Name:     chunk.ToolName,
				Input:    json.RawMessage(chunk.ToolInput),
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
			dr.content = chunk.Content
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
// from a terminal chunk into the drain result, matching goai's handling.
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
	content          []provider.Part
	text             string
	reasoning        []provider.Part
	reasoningText    string
	toolCalls        []provider.ToolCall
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
	parts   []provider.Part
	current *provider.Part
}

func (a *reasoningAccumulator) add(chunk provider.StreamChunk) {
	if a.current == nil {
		a.current = &provider.Part{Type: provider.PartReasoning, ProviderOptions: map[string]any{}}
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

func (a *reasoningAccumulator) finish() []provider.Part {
	a.flush()
	parts := a.parts
	a.parts = nil
	return parts
}

func reasoningText(parts []provider.Part) string {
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
func buildToolMap(tools []goai.Tool) (map[string]goai.Tool, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	m := make(map[string]goai.Tool, len(tools))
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
	calls []provider.ToolCall,
	toolMap map[string]goai.Tool,
	step int,
	hooks loopHooks,
) ([]provider.Message, []provider.ToolResult) {
	msgs := make([]provider.Message, 0, len(calls))
	results := make([]provider.ToolResult, 0, len(calls))

	for _, tc := range calls {
		// Server-executed calls (e.g. Anthropic web_search) already ran on the
		// provider side; their result is inline on the assistant turn.
		if isProviderExecuted(tc) {
			continue
		}

		tool, ok := toolMap[tc.Name]
		var output string
		var err error
		if !ok {
			// Surface the valid tool list so the model can self-correct.
			err = fmt.Errorf("unknown tool %q; available tools: %s", tc.Name, toolNames(toolMap))
		} else {
			if hooks.onToolCall != nil {
				hooks.onToolCall(goai.ToolCallStartInfo{ToolCallID: tc.ID, ToolName: tc.Name, Step: step, Input: tc.Input})
			}
			if hooks.onStreamEvent != nil {
				hooks.onStreamEvent(StreamToolCallEvent{Step: step, ToolCallID: tc.ID, ToolName: tc.Name, Input: tc.Input})
			}
			output, err = runTool(ctx, tool, tc.Input)
		}

		if hooks.onAfterTool != nil {
			if replaced := hooks.onAfterTool(tc.ID, tc.Name, output, err); replaced != "" {
				output = replaced
			}
		}

		if err != nil {
			errStr := truncateRunes(err.Error(), 500)
			results = append(results, provider.ToolResult{
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Output:     "error: " + errStr,
				Error:      err,
				IsError:    true,
			})
			msgs = append(msgs, goai.ToolMessage(tc.ID, tc.Name, "error: "+errStr))
		} else {
			results = append(results, provider.ToolResult{
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Output:     output,
			})
			msgs = append(msgs, goai.ToolMessage(tc.ID, tc.Name, output))
		}

		if hooks.onStreamEvent != nil {
			hooks.onStreamEvent(StreamToolResultEvent{Step: step, ToolCallID: tc.ID, ToolName: tc.Name, Output: output, IsError: err != nil})
		}
	}

	return mergeToolMessages(msgs), results
}

// runTool invokes a tool's Execute, converting a panic into an error so a
// misbehaving tool cannot crash the loop.
func runTool(ctx context.Context, tool goai.Tool, input json.RawMessage) (output string, err error) {
	defer func() {
		if r := recover(); r != nil {
			output = ""
			err = fmt.Errorf("tool %q panicked: %v", tool.Name, r)
		}
	}()
	return tool.Execute(ctx, input)
}

func toolNames(m map[string]goai.Tool) string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	return strings.Join(names, ", ")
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
// messages, matching goai's appendToolRoundTrip.
func appendAssistantRoundTrip(
	msgs []provider.Message,
	text string,
	reasoning []provider.Part,
	toolCalls []provider.ToolCall,
	toolMsgs []provider.Message,
	content []provider.Part,
) []provider.Message {
	if content != nil {
		msgs = append(msgs, provider.Message{Role: provider.RoleAssistant, Content: cloneParts(content)})
		return append(msgs, toolMsgs...)
	}
	var parts []provider.Part
	for _, r := range reasoning {
		parts = append(parts, provider.Part{
			Type:            r.Type,
			Text:            r.Text,
			ProviderOptions: cloneMeta(r.ProviderOptions),
		})
	}
	if text != "" {
		parts = append(parts, provider.Part{Type: provider.PartText, Text: text})
	}
	for _, tc := range toolCalls {
		parts = append(parts, provider.Part{
			Type:            provider.PartToolCall,
			ToolCallID:      tc.ID,
			ToolName:        tc.Name,
			ToolInput:       append(json.RawMessage(nil), tc.Input...),
			ProviderOptions: cloneMeta(tc.Metadata),
		})
	}
	msgs = append(msgs, provider.Message{Role: provider.RoleAssistant, Content: parts})
	return append(msgs, toolMsgs...)
}

// mergeToolMessages merges consecutive tool-role messages into one, matching
// goai's mergeToolMessages (callers expect parallel tool results grouped per
// round-trip).
func mergeToolMessages(msgs []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == provider.RoleTool && len(out) > 0 && out[len(out)-1].Role == provider.RoleTool {
			out[len(out)-1].Content = append(out[len(out)-1].Content, m.Content...)
			continue
		}
		out = append(out, provider.Message{Role: m.Role, Content: append([]provider.Part(nil), m.Content...)})
	}
	return out
}

// buildResponseMessages returns the assistant/tool messages produced by the
// loop. When the last step had tool calls the round-trip delta already
// contains everything; otherwise the final assistant message is appended.
func buildResponseMessages(roundTripDelta []provider.Message, lastStepHadTool bool, lastText string, lastToolCalls []provider.ToolCall, lastReasoning []provider.Part) []provider.Message {
	if lastStepHadTool {
		return roundTripDelta
	}
	var parts []provider.Part
	for _, r := range lastReasoning {
		parts = append(parts, provider.Part{
			Type:            r.Type,
			Text:            r.Text,
			ProviderOptions: cloneMeta(r.ProviderOptions),
		})
	}
	if lastText != "" {
		parts = append(parts, provider.Part{Type: provider.PartText, Text: lastText})
	}
	for _, tc := range lastToolCalls {
		parts = append(parts, provider.Part{
			Type:            provider.PartToolCall,
			ToolCallID:      tc.ID,
			ToolName:        tc.Name,
			ToolInput:       append(json.RawMessage(nil), tc.Input...),
			ProviderOptions: cloneMeta(tc.Metadata),
		})
	}
	if len(parts) == 0 {
		return roundTripDelta
	}
	return append(roundTripDelta, provider.Message{Role: provider.RoleAssistant, Content: parts})
}

// assembleTextResult builds the final *goai.TextResult from accumulated
// steps, mirroring goai's buildTextResult.
func assembleTextResult(
	steps []goai.StepResult,
	totalUsage provider.Usage,
	lastFinish provider.FinishReason,
	lastResponse provider.ResponseMetadata,
	roundTripDelta []provider.Message,
	lastReasoning []provider.Part,
	stepsExhausted bool,
) *goai.TextResult {
	if len(steps) == 0 {
		return &goai.TextResult{TotalUsage: totalUsage, StepsExhausted: stepsExhausted}
	}
	last := steps[len(steps)-1]

	var text, reasoning strings.Builder
	var sources []provider.Source
	for _, s := range steps {
		text.WriteString(s.Text)
		reasoning.WriteString(s.Reasoning)
		sources = append(sources, s.Sources...)
	}

	return &goai.TextResult{
		Text:             text.String(),
		Reasoning:        reasoning.String(),
		ToolCalls:        last.ToolCalls,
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

func hasProviderDefinedTools(tools []goai.Tool) bool {
	for _, t := range tools {
		if t.ProviderDefinedType != "" {
			return true
		}
	}
	return false
}

func isProviderExecuted(tc provider.ToolCall) bool {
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

func cloneParts(parts []provider.Part) []provider.Part {
	out := make([]provider.Part, len(parts))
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
