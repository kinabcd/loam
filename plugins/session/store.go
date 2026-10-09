package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai/provider"
)

// ErrNoLastSession is returned by Store.LastID when no session has been used
// yet (the LAST pointer file does not exist).
var ErrNoLastSession = errors.New("session: no last session recorded")

// Store manages the on-disk collection of sessions under its storePath
// (callers pass <loamPath>/sessions).
type Store struct {
	dir string
}

// NewStore creates a Store rooted at storePath, creating the directory if
// it does not already exist.
func NewStore(storePath string) (*Store, error) {
	if err := os.MkdirAll(storePath, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: storePath}, nil
}

// NewPlugin returns the session persistence Plugin for the session
// identified by sessionID (a fresh, unsaved ID is fine - see Store.Load).
// triggerSize is the token count at which compaction triggers (the caller
// should pass contextWindow/2). model is used for compaction and summary
// generation. It must NOT be added to a flush sub-agent's Plugins (see
// agent/plugin_memory.go) - that Agent has no session of its own to load or
// save.
func (st *Store) NewPlugin(sessionID string, triggerSize int, model provider.LanguageModel) *agent.Plugin {
	sp := &SessionPlugin{triggerSize: triggerSize, model: model, store: st, session: &Session{ID: sessionID}}
	return &agent.Plugin{
		HookBuildMessages: sp.BuildMessages,
		HookAfterChat:     sp.AfterChat,
	}
}

func (st *Store) path(id string) string {
	return filepath.Join(st.dir, id+".json")
}

func (st *Store) lastPath() string {
	return filepath.Join(st.dir, "LAST")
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

// LastID returns the ID of the most recently used session, as recorded by
// Save. It returns ErrNoLastSession if no session has ever been saved.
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
