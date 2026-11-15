package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// SessionPlugin owns <loamPath>/sessions/<id>.json end to end - the only
// thing in this package that holds a *Session across calls.
// HookBuildMessages reloads the session each turn; HookAfterStep compacts the
// history when context usage is high; HookAfterChat generates the Session
// summary and writes the session back.
type SessionPlugin struct {
	model   provider.LanguageModel
	store   *Store
	session *Session

	// currentPage is the page this turn's messages are being appended to;
	// it is reloaded in BuildMessages and finalized in compact().
	currentPage *Page
}

// BeforeChat saves an empty session if this one has never been saved, so it
// shows up in session lists while its first turn is still running.
func (sp *SessionPlugin) BeforeChat(ctx agent.Context, req *agent.TurnRequest) {
	if sp.store.exists(sp.session.ID) {
		return
	}
	sess, err := sp.store.Load(sp.session.ID)
	if err != nil {
		slog.Warn("session create failed", "session", sp.session.ID, "error", err)
		return
	}
	if err := sp.store.Save(sess); err != nil {
		slog.Warn("session create failed", "session", sp.session.ID, "error", err)
	}
}

// BuildMessages reloads sp.session by ID from the store before this turn's
// user message is appended. A reload failure is non-fatal: whatever's already
// in sp.session is used as-is.
func (sp *SessionPlugin) BuildMessages(ctx agent.Context, messages agent.Messages) agent.Messages {
	sess, err := sp.store.Load(sp.session.ID)
	if err != nil {
		slog.Warn("session reload failed, continuing with in-memory history", "session", sp.session.ID, "error", err)
		return messages
	}
	sp.session = sess
	sp.loadCurrentPage()
	return sess.Messages
}

// loadCurrentPage points sp.currentPage at the session's newest page,
// creating the first page when the session has none yet. A load failure
// falls back to a fresh page so recording never blocks the turn.
func (sp *SessionPlugin) loadCurrentPage() {
	if sp.session.LastPage == "" {
		sp.currentPage = &Page{
			SessionID: sp.session.ID,
			ID:        NewPageID(),
			CreatedAt: time.Now(),
		}
		return
	}
	p, err := sp.store.LoadPage(sp.session.ID, sp.session.LastPage)
	if err != nil {
		slog.Warn("page load failed, starting a fresh page", "session", sp.session.ID, "page", sp.session.LastPage, "error", err)
		sp.currentPage = &Page{
			SessionID:  sp.session.ID,
			ID:         NewPageID(),
			PrevPageID: sp.session.LastPage,
			CreatedAt:  time.Now(),
		}
		return
	}
	sp.currentPage = p
}

// compactCommand handles the "/compact" command: it compacts the history
// unconditionally (ignoring HighContextUsage) and rewrites req.InitMessages
// to the compacted history, which Process persists as this turn's final
// history, so the next turn starts from it.
func (sp *SessionPlugin) compactCommand(ctx agent.Context, req *agent.TurnRequest) string {
	if strings.TrimSpace(req.Text()) != "/compact" {
		return "Usage: /compact"
	}
	// Everything before the user's "/compact" message is the history to
	// compact.
	history := req.InitMessages[:len(req.InitMessages)-1]
	compacted, err := sp.compact(ctx, history)
	if err != nil {
		return "壓縮失敗：" + err.Error()
	}
	// Re-append the "/compact" user message so the compacted history keeps
	// alternating roles; otherwise the confirmation reply would sit right
	// after the filler assistant message.
	compacted = append(compacted, req.RequestMessage)
	req.InitMessages = compacted
	sp.session.Messages = compacted
	return "已壓縮對話歷史。"
}

// AfterChat updates sp.session with this turn's final messages (the loop's
// final history, already compacted if HookAfterStep or a "/compact" command
// fired), generates the Session Summary, then persists it.
func (sp *SessionPlugin) AfterChat(ctx agent.Context, req *agent.TurnRequest, result *agent.TurnResult) {
	sp.session.Messages = result.FinalMessages
	sp.generateSummary(ctx)
	sp.recordTurn(req, result)
	if err := sp.store.Save(sp.session); err != nil {
		slog.Warn("session save failed", "session", sp.session.ID, "error", err)
	}
}

// recordTurn appends this turn's new messages (the user message plus the
// assistant/tool round-trips) to the current page and persists it. Only the
// turn's new messages are appended - the full history would duplicate what
// the page already holds.
func (sp *SessionPlugin) recordTurn(req *agent.TurnRequest, result *agent.TurnResult) {
	if sp.currentPage == nil {
		return
	}
	var turn agent.Messages
	if req.RequestMessage.Role == provider.RoleUser {
		turn = append(turn, req.RequestMessage)
	}
	turn = append(turn, result.ResponseMessages...)
	sp.currentPage.Messages = append(sp.currentPage.Messages, turn...)
	sp.session.LastPage = sp.currentPage.ID
	if err := sp.store.SavePage(sp.currentPage); err != nil {
		slog.Warn("page save failed", "session", sp.session.ID, "page", sp.currentPage.ID, "error", err)
	}
}

// finalizePage closes the current page and starts a fresh, empty one linked
// to it. The compaction summary is not written to any page - it only lives
// in the live Session.Messages for the model.
func (sp *SessionPlugin) finalizePage() {
	if sp.currentPage == nil {
		return
	}
	sp.session.LastPage = sp.currentPage.ID
	if err := sp.store.SavePage(sp.currentPage); err != nil {
		slog.Warn("page save failed", "session", sp.session.ID, "page", sp.currentPage.ID, "error", err)
	}
	sp.currentPage = &Page{
		SessionID:  sp.session.ID,
		ID:         NewPageID(),
		PrevPageID: sp.currentPage.ID,
		CreatedAt:  time.Now(),
	}
}

// compactionPrompt asks for the summary inside a fork of the running turn,
// where the system prompt is the turn's own.
const compactionPrompt = "對話歷史即將被壓縮。請把以上對話整理成一份摘要，保留所有可能影響後續回答的事實、決策、程式碼片段、檔案路徑、待辦事項與目前進度；不要省略細節，但不需要逐字重複或繼續對話內容。" +
	"不要呼叫任何工具，不要回應使用者，也不要加多餘的前後綴，直接輸出摘要本身。"

// compactionMaxSteps leaves room for the model to recover after trying a
// tool call.
const compactionMaxSteps = 3

var errCompacting = errors.New("tools are unavailable while the conversation is being compacted; reply with the summary only")

var disableThinkingOption = goai.WithProviderOptions(map[string]any{
	"thinking": map[string]any{"type": "disabled"},
})

// AfterStep compacts the history when the agent reports high context usage.
// It is the HookAfterStep implementation: the agent computes
// info.HighContextUsage (context tokens > ContextWindow/2) and passes it in,
// so this hook no longer needs a triggerSize or the step's usage.
//
// On success it replaces the loop's history (the returned slice) and
// sp.session.Messages with a compacted summary produced by one extra LLM
// call. When the history ends on a tool result, the last assistant message
// and everything after it are kept verbatim - the model is mid tool round
// and must not lose the round-trip it is about to answer. On failure the
// history is returned unchanged.
//
// This is destructive and irreversible by design: on success the original
// per-turn history is discarded in favor of the summary text.
func (sp *SessionPlugin) AfterStep(ctx agent.Context, info agent.AfterStepInfo) agent.Messages {
	if !info.HighContextUsage {
		return info.Messages
	}
	slog.Debug("compacting session", "session", sp.session.ID, "context_tokens", info.ContextTokens)
	compacted, err := sp.compact(ctx, info.Messages)
	if err != nil {
		slog.Warn("session compaction failed, keeping uncompacted history", "session", sp.session.ID, "error", err)
		return info.Messages
	}
	sp.session.Messages = compacted
	return compacted
}

// compact summarizes messages into a compacted history via one extra LLM
// call. When the history ends on a tool result, the last assistant message
// and everything after it are kept verbatim - the model is mid tool round
// and must not lose the round-trip it is about to answer.
func (sp *SessionPlugin) compact(ctx agent.Context, messages agent.Messages) (agent.Messages, error) {
	sp.finalizePage()
	ctx.EmitBeforeCompacting(messages)

	summary, err := sp.summarize(ctx, messages)
	if err != nil {
		return nil, err
	}

	tail := agent.Messages(nil)
	if n := len(messages); n > 0 && messages[n-1].Role == provider.RoleTool {
		for i := n - 1; i >= 0; i-- {
			if messages[i].Role == provider.RoleAssistant {
				tail = messages[i:]
				break
			}
		}
	}

	var compacted agent.Messages
	compacted.AppendUser("[之前的對話已自動壓縮，以下是摘要]\n" + summary)
	if len(tail) == 0 {
		compacted.AppendAssistant("好的，我會依據這份摘要的內容繼續協助。")
	} else {
		compacted = append(compacted, tail...)
	}
	return compacted, nil
}

// summarize produces the compaction summary of messages by forking the
// running turn, so the request shares its prompt cache.
func (sp *SessionPlugin) summarize(ctx agent.Context, messages agent.Messages) (string, error) {
	turn := ctx.Turn()
	if turn == nil {
		return "", errors.New("session: compaction needs a running turn")
	}

	req := *turn
	req.Tools = denyTools(turn.Tools)
	result, err := ctx.Fork(&req, messages, compactionPrompt, compactionMaxSteps)
	if err != nil {
		return "", err
	}
	if n := len(result.Steps); n > 0 && strings.TrimSpace(result.Steps[n-1].Text) != "" {
		return result.Steps[n-1].Text, nil
	}
	return "", errors.New("session: compaction produced no summary")
}

// denyTools keeps the tools' definitions, so the prompt cache still matches,
// but refuses every call.
func denyTools(tools []agent.Tool) []agent.Tool {
	denied := make([]agent.Tool, len(tools))
	for i, t := range tools {
		t.Execute = func(ctx context.Context, input json.RawMessage) (string, error) {
			return "", errCompacting
		}
		denied[i] = t
	}
	return denied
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

// MaxSummaryLen caps a session summary's length (in runes) as a defensive
// backstop - the prompt already asks for <=20 characters, but models don't
// always obey exactly.
const MaxSummaryLen = 40

// generateSummary starts producing the session summary in the background
// from a lightweight, text-only view of the history, unless the session
// already has one. Failures are logged and otherwise ignored: they must
// never interrupt Process.
func (sp *SessionPlugin) generateSummary(ctx agent.Context) {
	id := sp.session.ID
	if sp.store.Summary(id) != "" {
		return
	}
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
	messages := agent.Messages(lightMessages)
	messages.AppendUser(summaryUserPrompt)
	bg := context.WithoutCancel(ctx)
	sp.store.background.Go(func() {
		result, err := goai.GenerateText(bg, sp.model,
			goai.WithSystem(summarySystemPrompt),
			goai.WithMessages(messages...),
			goai.WithMaxSteps(1),
			disableThinkingOption,
		)
		if err != nil {
			slog.Warn("session summary generation failed", "session", id, "error", err)
			return
		}
		if strings.TrimSpace(result.Text) == "" {
			slog.Warn("session summary generation returned no text", "session", id, "finish_reason", result.FinishReason)
			return
		}
		if err := sp.store.setSummaryIfEmpty(id, result.Text); err != nil {
			slog.Warn("session summary save failed", "session", id, "error", err)
		}
	})
}
