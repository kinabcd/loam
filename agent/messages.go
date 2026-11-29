package agent

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/zendev-sh/goai/provider"
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type PartType string

const (
	PartText       PartType = "text"
	PartReasoning  PartType = "reasoning"
	PartImage      PartType = "image"
	PartToolCall   PartType = "tool-call"
	PartToolResult PartType = "tool-result"
	PartFile       PartType = "file"
)

type Message struct {
	Role    Role   `json:"role"`
	Content []Part `json:"content,omitempty"`
	// Time is when the message was created. Only a user message's time is
	// shown to the model.
	Time time.Time `json:"time,omitzero"`
}

// timePrefix renders t in the zone it was recorded in, so a saved message
// always reads the same to the model.
func timePrefix(t time.Time) string {
	return t.Format("[2006-01-02 15:04 Mon -07:00]")
}

// Part is a single content element within a message. Type determines which
// of the other fields are set.
type Part struct {
	Type PartType `json:"type"`

	// Text is the content of a PartText or PartReasoning.
	Text string `json:"text,omitempty"`

	// URL is the data URI of a PartImage or PartFile.
	URL       string `json:"url,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Filename  string `json:"filename,omitempty"`
	// Path is the file a PartImage or PartFile was read from. Such a part is
	// stored without its URL, which is read again from the file when the
	// history is loaded, so the file must stay.
	Path string `json:"path,omitempty"`

	// ToolCallID and ToolName identify the call of a PartToolCall and the
	// call a PartToolResult answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	// ToolEmoji is the display icon of a PartToolCall's tool; empty when
	// the tool has none or the history predates the field.
	ToolEmoji  string          `json:"tool_emoji,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	ToolOutput string          `json:"tool_output,omitempty"`

	// ProviderOptions carries provider-specific data that must be sent back
	// unchanged (e.g. a reasoning signature).
	ProviderOptions map[string]any `json:"provider_options,omitempty"`
}

// MarshalJSON leaves out the URL of a part read from a file.
func (p Part) MarshalJSON() ([]byte, error) {
	type plain Part
	if p.Path != "" {
		p.URL = ""
	}
	return json.Marshal(plain(p))
}

// UnmarshalJSON also accepts the field names used by histories saved before
// Part had its own JSON names.
func (p *Part) UnmarshalJSON(data []byte) error {
	type plain Part
	v := struct {
		*plain
		MediaType       *string          `json:"MediaType"`
		ToolCallID      *string          `json:"ToolCallID"`
		ToolName        *string          `json:"ToolName"`
		ToolInput       *json.RawMessage `json:"ToolInput"`
		ToolOutput      *string          `json:"ToolOutput"`
		ProviderOptions *map[string]any  `json:"ProviderOptions"`
	}{
		plain:           (*plain)(p),
		MediaType:       &p.MediaType,
		ToolCallID:      &p.ToolCallID,
		ToolName:        &p.ToolName,
		ToolInput:       &p.ToolInput,
		ToolOutput:      &p.ToolOutput,
		ProviderOptions: &p.ProviderOptions,
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if string(p.ToolInput) == "null" {
		p.ToolInput = nil
	}
	return nil
}

func (p Part) toProvider() provider.Part {
	return provider.Part{
		Type:            provider.PartType(p.Type),
		Text:            p.Text,
		URL:             p.URL,
		MediaType:       p.MediaType,
		Filename:        p.Filename,
		ToolCallID:      p.ToolCallID,
		ToolName:        p.ToolName,
		ToolInput:       p.ToolInput,
		ToolOutput:      p.ToolOutput,
		ProviderOptions: p.ProviderOptions,
	}
}

func partsFromProvider(parts []provider.Part) []Part {
	if parts == nil {
		return nil
	}
	out := make([]Part, len(parts))
	for i, p := range parts {
		out[i] = Part{
			Type:            PartType(p.Type),
			Text:            p.Text,
			URL:             p.URL,
			MediaType:       p.MediaType,
			Filename:        p.Filename,
			ToolCallID:      p.ToolCallID,
			ToolName:        p.ToolName,
			ToolInput:       p.ToolInput,
			ToolOutput:      p.ToolOutput,
			ProviderOptions: p.ProviderOptions,
		}
	}
	return out
}

// Messages is a conversation's message history.
type Messages []Message

// loadFiles returns the messages with the URL of every part read from a file
// filled in again. A part whose file cannot be read becomes a text part
// saying so.
func (m Messages) loadFiles() Messages {
	out := slices.Clone(m)
	for i := range out {
		if !slices.ContainsFunc(out[i].Content, Part.needsLoad) {
			continue
		}
		out[i].Content = slices.Clone(out[i].Content)
		for j, p := range out[i].Content {
			if !p.needsLoad() {
				continue
			}
			kind := attachmentKindFile
			if p.Type == PartImage {
				kind = attachmentKindImage
			}
			part, err := Attachment{Path: p.Path, MediaType: p.MediaType, Kind: kind}.toPart()
			if err != nil {
				slog.Warn("agent: failed to load attachment", "path", p.Path, "error", err)
				part = Part{Type: PartText, Text: "[attachment unavailable: " + p.Path + "]"}
			}
			out[i].Content[j] = part
		}
	}
	return out
}

// needsLoad reports whether the part was stored without the file it was
// read from.
func (p Part) needsLoad() bool {
	return p.URL == "" && p.Path != "" && (p.Type == PartImage || p.Type == PartFile)
}

func (m Messages) toProvider() []provider.Message {
	out := make([]provider.Message, len(m))
	for i, msg := range m {
		parts := make([]provider.Part, 0, len(msg.Content)+1)
		if msg.Role == RoleUser && !msg.Time.IsZero() {
			parts = append(parts, provider.Part{Type: provider.PartType(PartText), Text: timePrefix(msg.Time)})
		}
		for _, p := range msg.Content {
			parts = append(parts, p.toProvider())
		}
		out[i] = provider.Message{Role: provider.Role(msg.Role), Content: parts}
	}
	return out
}

// AppendUser builds a user message from text and attachments and appends it
// to the history. text may be empty when the round only carries
// attachments.
func (m *Messages) AppendUser(text string, attachments ...Attachment) error {
	var parts []Part
	if text != "" {
		parts = append(parts, Part{Type: PartText, Text: text})
	}
	for _, a := range attachments {
		part, err := a.toPart()
		if err != nil {
			return err
		}
		parts = append(parts, part)
	}
	*m = append(*m, Message{Role: RoleUser, Content: parts, Time: time.Now()})
	return nil
}

// AppendAssistant appends an assistant message with the given text and
// tool calls.
func (m *Messages) AppendAssistant(text string, toolCalls ...ToolCall) {
	m.appendAssistant("", text, toolCalls)
}

// AppendAssistantWithReason appends an assistant message carrying a
// reasoning part before the text and tool calls.
func (m *Messages) AppendAssistantWithReason(text string, reason string, toolCalls ...ToolCall) {
	m.appendAssistant(reason, text, toolCalls)
}

func (m *Messages) appendAssistant(reason, text string, toolCalls []ToolCall) {
	var parts []Part
	if reason != "" {
		parts = append(parts, Part{Type: PartReasoning, Text: reason})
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
	*m = append(*m, Message{Role: RoleAssistant, Content: parts, Time: time.Now()})
}

// AppendTool appends one tool-result message per ToolResult.
func (m *Messages) AppendTool(results ...ToolResult) {
	for _, r := range results {
		*m = append(*m, Message{
			Role: RoleTool,
			Time: time.Now(),
			Content: []Part{{
				Type:       PartToolResult,
				ToolCallID: r.ToolCallID,
				ToolName:   r.ToolName,
				ToolOutput: r.Output,
			}},
		})
	}
}

// LastUserText returns the text of the most recent user message, or "" when
// the history has none.
func (m Messages) LastUserText() string {
	for i := len(m) - 1; i >= 0; i-- {
		if m[i].Role != RoleUser {
			continue
		}
		var b strings.Builder
		for _, p := range m[i].Content {
			if p.Type == PartText {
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
			if p.Type == PartText {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}
