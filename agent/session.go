package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// ErrNoLastSession is returned by Store.Last when no session has been used yet
// (the LAST pointer file does not exist).
var ErrNoLastSession = errors.New("agent: no last session recorded")

// Session holds a single conversation's persisted state.
type Session struct {
	ID        string             `json:"id"`
	CreatedAt time.Time          `json:"created_at"`
	UpdatedAt time.Time          `json:"updated_at"`
	Summary   string             `json:"summary"`
	Messages  []provider.Message `json:"messages"`
}

// AppendUser builds a user message from text and attachments and appends it
// to the session history. text may be empty when the round only carries
// attachments. See spec 4 step 5 / 7.6.
func (s *Session) AppendUser(text string, attachments ...Attachment) error {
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
	s.Messages = append(s.Messages, provider.Message{Role: provider.RoleUser, Content: parts})
	return nil
}

// AppendResult appends the assistant/tool messages produced by a generation
// round to the session history.
func (s *Session) AppendResult(result *goai.TextResult) {
	s.Messages = append(s.Messages, result.ResponseMessages...)
}

// Clone returns a deep-enough copy of the session for use by a one-off
// sub-agent (e.g. the MemoryPlugin flush agent) without aliasing the live
// Messages slice.
func (s *Session) Clone() *Session {
	clone := &Session{
		ID:        s.ID,
		CreatedAt: s.CreatedAt,
		UpdatedAt: s.UpdatedAt,
		Summary:   s.Summary,
		Messages:  make([]provider.Message, len(s.Messages)),
	}
	copy(clone.Messages, s.Messages)
	return clone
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

// Store manages the on-disk collection of sessions under
// <loamPath>/sessions.
type Store struct {
	dir string
}

// NewStore creates a Store rooted at <loamPath>/sessions, creating the
// directory if it does not already exist.
func NewStore(loamPath string) (*Store, error) {
	dir := filepath.Join(loamPath, "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func (st *Store) path(id string) string {
	return filepath.Join(st.dir, id+".json")
}

func (st *Store) lastPath() string {
	return filepath.Join(st.dir, "LAST")
}

// New creates a brand-new, empty session with a UUIDv7 ID. It is not
// persisted until Save is called.
func (st *Store) New() (*Session, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &Session{ID: id.String(), CreatedAt: now, UpdatedAt: now}, nil
}

// Load reads the session with the given ID from disk. If no such session
// file exists, a brand-new empty session using that exact ID is returned
// (not an error) so that `-session <id>` can double as "create if missing".
func (st *Store) Load(id string) (*Session, error) {
	data, err := os.ReadFile(st.path(id))
	if errors.Is(err, os.ErrNotExist) {
		now := time.Now()
		return &Session{ID: id, CreatedAt: now, UpdatedAt: now}, nil
	}
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Last loads the most recently used session, as recorded by Save. It
// returns ErrNoLastSession if no session has ever been saved.
func (st *Store) Last() (*Session, error) {
	data, err := os.ReadFile(st.lastPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoLastSession
	}
	if err != nil {
		return nil, err
	}
	id := string(data)
	return st.Load(id)
}

// Save persists the session to disk and records it as the last-used session.
func (st *Store) Save(sess *Session) error {
	sess.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(st.path(sess.ID), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(st.lastPath(), []byte(sess.ID), 0o644)
}

// List returns metadata for every session, newest (by UpdatedAt) first.
func (st *Store) List() ([]SessionMeta, error) {
	entries, err := os.ReadDir(st.dir)
	if err != nil {
		return nil, err
	}
	metas := make([]SessionMeta, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		id := e.Name()[:len(e.Name())-len(".json")]
		sess, err := st.Load(id)
		if err != nil {
			continue
		}
		summary := sess.Summary
		if summary == "" {
			summary = sess.firstUserText(80)
		}
		metas = append(metas, SessionMeta{
			ID:           sess.ID,
			UpdatedAt:    sess.UpdatedAt,
			Summary:      summary,
			MessageCount: len(sess.Messages),
		})
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].UpdatedAt.After(metas[j].UpdatedAt) })
	return metas, nil
}
