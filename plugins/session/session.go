package session

import (
	"strings"
	"time"
	"uuid"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai/provider"
)

// Session holds a single conversation's persisted state.
type Session struct {
	ID        string         `json:"id"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	Summary   string         `json:"summary"`
	Messages  agent.Messages `json:"messages"`
}

// NewSessionID returns a fresh UUIDv7 session ID. It does not touch disk or
// otherwise create a Session - callers that only need an ID to hand to
// something like SessionPlugin (see plugin.go) shouldn't have to go
// through a Store at all; Store.Load already handles "create if missing"
// for whatever ID actually gets used.
func NewSessionID() string {
	return uuid.NewV7().String()
}

// firstUserText returns the text of the first PartText found in the first
// user message, truncated to maxLen runes. Used as a fallback when Summary
// is empty (see spec 7.4).
func (s *Session) firstUserText(maxLen int) string {
	for _, m := range s.Messages {
		if m.Role != provider.RoleUser {
			continue
		}
		for _, p := range m.Content {
			if p.Type == provider.PartText && p.Text != "" {
				return oneLine(p.Text, maxLen)
			}
		}
	}
	return ""
}

// oneLine collapses s to a single line (newlines/tabs become spaces, runs of
// whitespace collapse to one) and truncates it to at most maxLen runes. Used
// for anything that ends up as a single row in -r's text output (Session
// Summary and the first-user-message fallback), which must not contain
// embedded newlines.
func oneLine(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > maxLen {
		return string(r[:maxLen]) + "…"
	}
	return s
}

// SessionMeta is the summary information returned by Store.List, used by -r.
type SessionMeta struct {
	ID           string    `json:"id"`
	UpdatedAt    time.Time `json:"updated_at"`
	Summary      string    `json:"summary"`
	MessageCount int       `json:"message_count"`
}
