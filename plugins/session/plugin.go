package session

import (
	"context"
	"log/slog"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// SessionPlugin owns <loamPath>/sessions/<id>.json end to end - the only
// thing in this package that holds a *Session across calls.
// HookBuildMessages reloads the session each turn; HookAfterChat runs compaction and Session Summary before writing back.
type SessionPlugin struct {
	triggerSize int
	model       provider.LanguageModel
	store       *Store
	session     *Session
}

// BuildMessages reloads sp.session by ID from the store before this turn's
// user message is appended. A reload failure is non-fatal: whatever's already
// in sp.session is used as-is.
func (sp *SessionPlugin) BuildMessages(ctx context.Context, messages agent.Messages) agent.Messages {
	sess, err := sp.store.Load(sp.session.ID)
	if err != nil {
		slog.Warn("session reload failed, continuing with in-memory history", "session", sp.session.ID, "error", err)
		return messages
	}
	sp.session = sess
	return sess.Messages
}

// AfterChat brings sp.session up to date with this turn's final messages,
// runs compaction and Session Summary generation, then persists it - unless
// skipPersist is true, meaning this Process call ran entirely in-memory.
func (sp *SessionPlugin) AfterChat(ctx context.Context, messages agent.Messages, result *goai.TextResult, skipPersist bool) {
	if skipPersist {
		return
	}
	sp.session.Messages = messages
	sp.maybeCompact(ctx, result)
	sp.generateSummary(ctx)
	if err := sp.store.Save(sp.session); err != nil {
		slog.Warn("session save failed", "session", sp.session.ID, "error", err)
	}
}

const compactionSystemPrompt = "你的唯一任務是把使用者提供的對話記錄整理成一份摘要，保留所有可能影響後續回答的事實、決策、程式碼片段、檔案路徑、待辦事項與目前進度；不要省略細節，但不需要逐字重複或繼續對話內容，也不要加多餘的前後綴。"

const compactionUserPrompt = "以上是完整對話記錄。請依照系統指示的規則，直接輸出這份摘要，不要做其他任何事。"

var disableThinkingOption = goai.WithProviderOptions(map[string]any{
	"thinking": map[string]any{"type": "disabled"},
})

// maybeCompact checks whether this round's context usage exceeds half of the
// agent's ContextWindow and, if so, replaces sp.session.Messages with a
// compacted summary produced by one extra LLM call.
//
// This is destructive and irreversible by design: on success the original
// per-turn history is discarded in favor of the summary text.
func (sp *SessionPlugin) maybeCompact(ctx context.Context, result *goai.TextResult) {
	if sp.triggerSize <= 0 {
		return // compaction disabled
	}
	if len(result.Steps) == 0 {
		return
	}
	last := result.Steps[len(result.Steps)-1]
	contextTokens := last.Usage.InputTokens + last.Usage.CacheReadTokens + last.Usage.CacheWriteTokens + last.Usage.OutputTokens
	if contextTokens <= sp.triggerSize {
		return
	}
	slog.Debug("compacting session", "session", sp.session.ID, "context_tokens", contextTokens, "trigger_size", sp.triggerSize)

	// The real history usually ends on an assistant/tool turn. Without a
	// trailing user message actually requesting the summary, some models
	// just continue that last turn instead of following the system prompt
	// (same issue found in generateSummary) - so a live user turn is
	// appended here too, built from a fresh slice so it never aliases
	// sp.session.Messages' backing array.
	messages := append(append(agent.Messages(nil), sp.session.Messages...), goai.UserMessage(compactionUserPrompt))
	summary, err := goai.GenerateText(ctx, sp.model,
		goai.WithSystem(compactionSystemPrompt),
		goai.WithMessages(messages...),
		goai.WithMaxSteps(1),
		disableThinkingOption,
	)
	if err != nil {
		slog.Warn("session compaction failed, keeping uncompacted history", "session", sp.session.ID, "error", err)
		return
	}

	sp.session.Messages = agent.Messages{
		goai.UserMessage("[之前的對話已自動壓縮，以下是摘要]\n" + summary.Text),
		goai.AssistantMessage("好的，我會依據這份摘要的內容繼續協助。"),
	}
}

// stripToText reduces messages to a lightweight, text-only transcript: plain
// text parts are kept, tool calls collapse to a short marker, and tool
// results / image / file attachments are dropped entirely.
//
// Dropping tool-result (role "tool") messages can leave two same-role
// messages adjacent, which most chat APIs reject, so adjacent same-role
// messages are merged into one instead of left as separate entries.
func stripToText(messages agent.Messages) agent.Messages {
	out := make(agent.Messages, 0, len(messages))
	for _, m := range messages {
		var parts []provider.Part
		for _, p := range m.Content {
			switch p.Type {
			case provider.PartText:
				if p.Text != "" {
					parts = append(parts, provider.Part{Type: provider.PartText, Text: p.Text})
				}
			case provider.PartToolCall:
				parts = append(parts, provider.Part{Type: provider.PartText, Text: "[使用了工具: " + p.ToolName + "]"})
			}
		}
		if len(parts) == 0 {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == m.Role {
			out[n-1].Content = append(out[n-1].Content, parts...)
			continue
		}
		out = append(out, provider.Message{Role: m.Role, Content: parts})
	}
	return out
}

const summarySystemPrompt = "你是對話摘要產生器。你的唯一任務是把使用者提供的對話記錄濃縮成一句極簡摘要。" +
	"規則：只輸出這一句話本身；最多 20 個字；不要換行；不要條列；不要加引號、前綴（例如「摘要：」）或任何說明；不要逐字重複或繼續對話內容；不要超過 20 個字。"

const summaryUserPrompt = "以上是完整對話記錄。請依照系統指示的規則，直接輸出這句摘要，不要做其他任何事。"

// maxSummaryLen caps Session.Summary length (in runes) as a defensive
// backstop - the prompt already asks for <=20 characters, but models don't
// always obey exactly.
const maxSummaryLen = 40

// generateSummary produces Session.Summary from a lightweight, text-only
// view of the history. Failures are logged and otherwise ignored: they must
// never interrupt Process.
func (sp *SessionPlugin) generateSummary(ctx context.Context) {
	lightMessages := stripToText(sp.session.Messages)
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
	result, err := goai.GenerateText(ctx, sp.model,
		goai.WithSystem(summarySystemPrompt),
		goai.WithMessages(messages...),
		goai.WithMaxSteps(1),
		disableThinkingOption,
	)
	if err != nil {
		slog.Warn("session summary generation failed", "session", sp.session.ID, "error", err)
		return
	}
	sp.session.Summary = oneLine(result.Text, maxSummaryLen)
}
