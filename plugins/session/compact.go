package session

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/zendev-sh/goai"

	"github.com/kinabcd/loam/agent"
)

const (
	summaryHeader = "[之前的對話已自動壓縮，以下是摘要]\n"
	summaryAck    = "好的，我會依據這份摘要的內容繼續協助。"
	droppedHead   = "[之前的對話太長，無法產生摘要，已捨棄]"
)

// When the history is too long to summarize, tool outputs longer than
// keptToolOutputLen keep only their first and last toolOutputEdgeLen
// characters.
const (
	keptToolOutputLen = 1000
	toolOutputEdgeLen = 250
)

// compactedHead returns the text that stands for messages in the compacted
// history. Each fallback runs only when the previous one overflowed the
// model's context:
//  1. summarize the history as it is, sharing the turn's prompt cache
//  2. summarize it with long tool outputs and images replaced by placeholders
//  3. summarize that in chunks, each with the summary so far
//  4. drop it
func (sp *SessionPlugin) compactedHead(ctx agent.Context, messages agent.Messages) (string, error) {
	summary, err := sp.summarize(ctx, messages)
	if isContextOverflow(err) {
		slog.Warn("compaction overflowed, summarizing without large tool outputs and images", "session", sp.session.ID)
		stripped := stripLargeParts(messages)
		summary, err = sp.summarize(ctx, stripped)
		if isContextOverflow(err) {
			slog.Warn("compaction overflowed, summarizing in chunks", "session", sp.session.ID)
			summary, err = sp.summarizeInChunks(ctx, stripped)
		}
		if isContextOverflow(err) {
			slog.Warn("compaction overflowed, dropping the history", "session", sp.session.ID, "error", err)
			return droppedHead, nil
		}
	}
	if err != nil {
		return "", err
	}
	return summaryHeader + summary, nil
}

func isContextOverflow(err error) bool {
	var overflow *goai.ContextOverflowError
	return errors.As(err, &overflow)
}

// stripLargeParts returns a copy of messages with long tool outputs trimmed,
// and images and files replaced by placeholders.
func stripLargeParts(messages agent.Messages) agent.Messages {
	out := make(agent.Messages, len(messages))
	for i, msg := range messages {
		msg.Content = slices.Clone(msg.Content)
		for j, p := range msg.Content {
			switch {
			case p.Type == agent.PartToolResult:
				msg.Content[j].ToolOutput = trimToolOutput(p.ToolOutput)
			case p.Type == agent.PartImage || p.Type == agent.PartFile:
				text := fmt.Sprintf("[%s omitted to fit the context]", p.Type)
				if p.Path != "" {
					text = fmt.Sprintf("[%s %s omitted to fit the context]", p.Type, p.Path)
				}
				msg.Content[j] = agent.Part{Type: agent.PartText, Text: text}
			}
		}
		out[i] = msg
	}
	return out
}

func trimToolOutput(output string) string {
	runes := []rune(output)
	if len(runes) <= keptToolOutputLen {
		return output
	}
	omitted := len(runes) - 2*toolOutputEdgeLen
	return string(runes[:toolOutputEdgeLen]) +
		fmt.Sprintf("\n[... %d characters omitted to fit the context ...]\n", omitted) +
		string(runes[len(runes)-toolOutputEdgeLen:])
}

// summarizeInChunks summarizes messages a chunk at a time, each chunk
// together with the summary of the chunks before it. A chunk that overflows
// is halved; a chunk that cannot be split any further fails the whole
// summary.
func (sp *SessionPlugin) summarizeInChunks(ctx agent.Context, messages agent.Messages) (string, error) {
	summary := ""
	for start := 0; start < len(messages); {
		end := len(messages)
		for {
			s, err := sp.summarize(ctx, withSummary(summary, messages[start:end]))
			if err == nil {
				summary = s
				break
			}
			if !isContextOverflow(err) {
				return "", err
			}
			if end = halfChunkEnd(messages, start, end); end < 0 {
				return "", err
			}
		}
		slog.Info("compaction chunk summarized", "session", sp.session.ID, "messages", end-start, "remaining", len(messages)-end)
		start = end
	}
	return summary, nil
}

// withSummary puts the summary of the earlier chunks in front of chunk.
func withSummary(summary string, chunk agent.Messages) agent.Messages {
	if summary == "" {
		return chunk
	}
	var history agent.Messages
	history.AppendUser(summaryHeader + summary)
	if chunk[0].Role == agent.RoleUser {
		history.AppendAssistant(summaryAck)
	}
	return append(history, chunk...)
}

// halfChunkEnd returns where a chunk starting at start should end to be
// about half of messages[start:end], or -1 when it cannot be made shorter.
// A chunk never ends inside a tool round, so a tool call keeps its result.
func halfChunkEnd(messages agent.Messages, start, end int) int {
	target := start + (end-start)/2
	best := -1
	for i := start + 1; i < end; i++ {
		if messages[i].Role == agent.RoleTool {
			continue
		}
		if i <= target || best < 0 {
			best = i
		}
		if i >= target {
			break
		}
	}
	return best
}
