package agent

import (
	"strings"

	"github.com/zendev-sh/goai/provider"
)

// Messages is a conversation's message history. It carries the AppendUser
// helper so that Process (agent.go) can build a turn's messages without
// holding a full *Session.
type Messages []provider.Message

// AppendUser builds a user message from text and attachments and appends it
// to the history. text may be empty when the round only carries
// attachments.
func (m *Messages) AppendUser(text string, attachments ...Attachment) error {
	var parts []provider.Part
	if text != "" {
		parts = append(parts, provider.Part{Type: provider.PartText, Text: text})
	}
	for _, a := range attachments {
		part, err := a.toPart()
		if err != nil {
			return err
		}
		parts = append(parts, part)
	}
	*m = append(*m, provider.Message{Role: provider.RoleUser, Content: parts})
	return nil
}

// LastUserText returns the text of the most recent user message, or "" when
// the history has none.
func (m Messages) LastUserText() string {
	for i := len(m) - 1; i >= 0; i-- {
		if m[i].Role != provider.RoleUser {
			continue
		}
		var b strings.Builder
		for _, p := range m[i].Content {
			if p.Type == provider.PartText {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

// LastText returns the text of the last message, or "" when the history is
// empty or the last message carries no text.
func (m Messages) LastText() string {
	if n := len(m); n > 0 {
		var b strings.Builder
		for _, p := range m[n-1].Content {
			if p.Type == provider.PartText {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}
