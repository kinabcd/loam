package session

import (
	"time"
	"uuid"

	"github.com/kinabcd/loam/agent"
)

// Page is one segment of a session's conversation: the messages recorded
// between two compactions. Pages form a linked list via PrevPageID so the
// full history survives compaction, which rewrites Session.Messages.
type Page struct {
	SessionID  string         `json:"session_id"`
	ID         string         `json:"id"`
	PrevPageID string         `json:"prev_page_id"` // 空字串＝第一頁
	CreatedAt  time.Time      `json:"created_at"`
	Messages   agent.Messages `json:"messages"`
}

// NewPageID returns a fresh UUIDv7 page ID, same style as NewSessionID.
func NewPageID() string {
	return uuid.NewV7().String()
}
