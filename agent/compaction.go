package agent

import (
	"context"
	"log/slog"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

const compactionSystemPrompt = "你的唯一任務是把使用者提供的對話記錄整理成一份摘要，保留所有可能影響後續回答的事實、決策、程式碼片段、檔案路徑、待辦事項與目前進度；不要省略細節，但不需要逐字重複或繼續對話內容，也不要加多餘的前後綴。"

const compactionUserPrompt = "以上是完整對話記錄。請依照系統指示的規則，直接輸出這份摘要，不要做其他任何事。"

var disableThinkingOption = goai.WithProviderOptions(map[string]any{
	"thinking": map[string]any{"type": "disabled"},
})

// maybeCompact checks whether this round's context usage exceeds half of
// a.ContextWindow and, if so, replaces a.Session.Messages with a compacted
// summary produced by one extra LLM call. See spec 4.2.
//
// This is destructive and irreversible by design (spec 4.2): on success the
// original per-turn history, including full tool call/result detail and any
// attachment bytes, is discarded in favor of the summary text.
func (a *Agent) maybeCompact(ctx context.Context, result *goai.TextResult) {
	if len(result.Steps) == 0 {
		return
	}
	last := result.Steps[len(result.Steps)-1]
	contextTokens := last.Usage.InputTokens + last.Usage.CacheReadTokens + last.Usage.CacheWriteTokens + last.Usage.OutputTokens
	if contextTokens <= a.ContextWindow/2 {
		return
	}

	// The real history usually ends on an assistant/tool turn. Without a
	// trailing user message actually requesting the summary, some models
	// just continue that last turn instead of following the system prompt
	// (same issue found in generateSummary) - so a live user turn is
	// appended here too, built from a fresh slice so it never aliases
	// a.Session.Messages' backing array.
	messages := append(append([]provider.Message(nil), a.Session.Messages...), goai.UserMessage(compactionUserPrompt))
	summary, err := goai.GenerateText(withoutInternalHooks(ctx), a.Model,
		goai.WithSystem(compactionSystemPrompt),
		goai.WithMessages(messages...),
		goai.WithMaxSteps(1),
		disableThinkingOption,
	)
	if err != nil {
		slog.Warn("session compaction failed, keeping uncompacted history", "session", a.Session.ID, "error", err)
		return
	}

	a.Session.Messages = []provider.Message{
		goai.UserMessage("[之前的對話已自動壓縮，以下是摘要]\n" + summary.Text),
		goai.AssistantMessage("好的，我會依據這份摘要的內容繼續協助。"),
	}
}

// stripToText reduces messages to a lightweight, text-only transcript: plain
// text parts are kept, tool calls collapse to a short marker, and tool
// results / image / file attachments are dropped entirely. Used by the
// Session Summary generation (spec 4.1) so that call stays cheap even when
// the real history carries large attachments or verbose tool output.
//
// Dropping tool-result (role "tool") messages can leave two same-role
// messages adjacent - e.g. an assistant tool-call marker immediately
// followed by the assistant's next-step text, with the tool-result message
// that used to sit between them now gone. Most chat APIs (including the
// openai-compat endpoint) reject a transcript with repeated consecutive
// roles, so adjacent same-role messages are merged into one instead of left
// as separate entries.
func stripToText(messages []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, len(messages))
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
