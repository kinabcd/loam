package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai/provider"
)

var ErrNoLastSession = errors.New("session: no last session recorded")

// Store manages the on-disk collection of sessions under its dir (callers
// pass <loamPath>/sessions).
type Store struct {
	dir string

	// background tracks work (summary generation) that outlives the turn
	// that started it.
	background sync.WaitGroup

	// summaryMu serializes summary writes so a generated summary cannot
	// overwrite one set in between.
	summaryMu sync.Mutex

	onUpdate func(sessionID string)
}

// NewStore creates a Store rooted at storePath, creating the directory if
// missing.
func NewStore(storePath string) (*Store, error) {
	if err := os.MkdirAll(storePath, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: storePath}, nil
}

// SetOnUpdate registers fn to be called after a session's saved data (turn,
// summary) changes. It must be set before the Store is used, and fn may be
// called from background goroutines.
func (st *Store) SetOnUpdate(fn func(sessionID string)) {
	st.onUpdate = fn
}

func (st *Store) notifyUpdate(sessionID string) {
	if st.onUpdate != nil {
		st.onUpdate(sessionID)
	}
}

// Wait blocks until all background work started by this Store's plugins has
// finished. Short-lived processes should call it before exiting so a
// summary being generated is not lost.
func (st *Store) Wait() {
	st.background.Wait()
}

// NewPlugin returns the session persistence Plugin for the session
// identified by sessionID (a fresh, unsaved ID is fine). model is used
// for compaction and summary generation.
//
// It must NOT be added to a flush sub-agent's Plugins - that Agent has no
// session of its own to load or save.
func (st *Store) NewPlugin(sessionID string, model provider.LanguageModel) *agent.Plugin {
	sp := &SessionPlugin{model: model, store: st, session: &Session{ID: sessionID}}
	return &agent.Plugin{
		HookBeforeChat:    sp.BeforeChat,
		HookBuildMessages: sp.BuildMessages,
		HookAfterStep:     sp.AfterStep,
		HookAfterChat:     sp.AfterChat,
		Commands: func() []agent.Command {
			return []agent.Command{{
				Name:        "compact",
				Description: "compact the conversation history: /compact",
				Run:         sp.compactCommand,
			}}
		},
	}
}

func (st *Store) path(id string) string {
	return filepath.Join(st.dir, id+".json")
}

func (st *Store) lastPath() string {
	return filepath.Join(st.dir, "LAST")
}

func (st *Store) summaryPath(sessionID string) string {
	return filepath.Join(st.dir, sessionID, "summary.txt")
}

func (st *Store) pagePath(sessionID, pageID string) string {
	return filepath.Join(st.dir, sessionID, pageID+".json")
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

// exists reports whether the session has been saved.
func (st *Store) exists(id string) bool {
	_, err := os.Stat(st.path(id))
	return err == nil
}

// LastID returns ErrNoLastSession if no session has ever been saved.
func (st *Store) LastID() (string, error) {
	data, err := os.ReadFile(st.lastPath())
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoLastSession
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// Save persists the session to disk and records it as the last-used one.
func (st *Store) Save(sess *Session) error {
	sess.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(st.path(sess.ID), data, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(st.lastPath(), []byte(sess.ID), 0o644); err != nil {
		return err
	}
	st.notifyUpdate(sess.ID)
	return nil
}

// Summary returns the session's summary, or "" if it has none.
func (st *Store) Summary(sessionID string) string {
	data, err := os.ReadFile(st.summaryPath(sessionID))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SetSummary replaces the session's summary, flattened to a single line and
// capped at MaxSummaryLen runes. An empty summary lets it be regenerated
// after the next turn.
func (st *Store) SetSummary(sessionID, summary string) error {
	st.summaryMu.Lock()
	err := st.writeSummary(sessionID, summary)
	st.summaryMu.Unlock()
	if err == nil {
		st.notifyUpdate(sessionID)
	}
	return err
}

// setSummaryIfEmpty is SetSummary that leaves an existing summary alone.
func (st *Store) setSummaryIfEmpty(sessionID, summary string) error {
	st.summaryMu.Lock()
	if st.Summary(sessionID) != "" {
		st.summaryMu.Unlock()
		return nil
	}
	err := st.writeSummary(sessionID, summary)
	st.summaryMu.Unlock()
	if err == nil {
		st.notifyUpdate(sessionID)
	}
	return err
}

func (st *Store) writeSummary(sessionID, summary string) error {
	if err := os.MkdirAll(filepath.Join(st.dir, sessionID), 0o755); err != nil {
		return err
	}
	return os.WriteFile(st.summaryPath(sessionID), []byte(oneLine(summary, MaxSummaryLen)), 0o644)
}

// Delete removes the session and everything stored for it (pages, summary).
// Deleting a session that does not exist is not an error.
func (st *Store) Delete(sessionID string) error {
	if err := os.RemoveAll(filepath.Join(st.dir, sessionID)); err != nil {
		return err
	}
	if err := os.Remove(st.path(sessionID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if id, err := st.LastID(); err == nil && id == sessionID {
		if err := os.Remove(st.lastPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	st.notifyUpdate(sessionID)
	return nil
}

// LoadPage reads one page of a session from disk.
func (st *Store) LoadPage(sessionID, pageID string) (*Page, error) {
	data, err := os.ReadFile(st.pagePath(sessionID, pageID))
	if err != nil {
		return nil, err
	}
	var p Page
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	if p.Messages == nil {
		p.Messages = agent.Messages{}
	}
	return &p, nil
}

// SavePage writes one page to disk, creating the session's page directory
// if missing.
func (st *Store) SavePage(p *Page) error {
	if p.Messages == nil {
		p.Messages = agent.Messages{}
	}
	if err := os.MkdirAll(filepath.Join(st.dir, p.SessionID), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(st.pagePath(p.SessionID, p.ID), data, 0o644)
}

// Pages returns the session's pages in chronological order, following the
// PrevPageID chain from Load(sessionID).LastPage back to the first page.
// A session without a LastPage has no pages.
func (st *Store) Pages(sessionID string) ([]*Page, error) {
	sess, err := st.Load(sessionID)
	if err != nil {
		return nil, err
	}
	var pages []*Page
	for id := sess.LastPage; id != ""; {
		p, err := st.LoadPage(sessionID, id)
		if err != nil {
			return nil, err
		}
		pages = append(pages, p)
		id = p.PrevPageID
	}
	for i, j := 0, len(pages)-1; i < j; i, j = i+1, j-1 {
		pages[i], pages[j] = pages[j], pages[i]
	}
	return pages, nil
}

// List returns metadata for every session, newest first.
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
		summary := st.Summary(id)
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
