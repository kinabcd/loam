package agent

import (
	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// Messages is a conversation's message history. It carries the
// AppendUser/AppendResult helpers so that Process (agent.go) can build a
// turn's messages without holding a full *Session.
type Messages []provider.Message

// AppendUser builds a user message from text and attachments and appends it
// to the history. text may be empty when the round only carries
// attachments. See spec 4 step 5 / 7.6.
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

// AppendResult appends the assistant/tool messages produced by a generation
// round to the history.
func (m *Messages) AppendResult(result *goai.TextResult) {
	*m = append(*m, result.ResponseMessages...)
}
