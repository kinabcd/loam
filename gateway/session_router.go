package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/kinabcd/loam/agent"
)

// SessionRouter maps (channel, target) pairs to session IDs, persisted at
// <loamPath>/channel_sessions.json (see specs/gateway.md 5.1). It is
// completely independent of agent.Store's own LAST pointer (that one is for
// the CLI's -c flag).
type SessionRouter struct {
	path  string
	store *agent.Store

	mu    sync.Mutex
	byKey map[string]string // "<channel>:<target>" -> session ID
}

// NewSessionRouter loads (or lazily initializes) the mapping file rooted at
// loamPath, using store to load/create the sessions it points at.
func NewSessionRouter(loamPath string, store *agent.Store) (*SessionRouter, error) {
	sr := &SessionRouter{
		path:  filepath.Join(loamPath, "channel_sessions.json"),
		store: store,
		byKey: map[string]string{},
	}
	data, err := os.ReadFile(sr.path)
	if err != nil {
		if os.IsNotExist(err) {
			return sr, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, &sr.byKey); err != nil {
		return nil, fmt.Errorf("gateway: parsing %s: %w", sr.path, err)
	}
	return sr, nil
}

func sessionRouterKey(channel, target string) string {
	return channel + ":" + target
}

// Lookup is a pure read: it reports whether (channel, target) has a mapped
// session, without creating one. Used by the cron Scheduler (see
// specs/gateway.md 7.2) to decide whether a job's recorded binding is still
// valid.
func (sr *SessionRouter) Lookup(channel, target string) (sessionID string, ok bool) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sessionID, ok = sr.byKey[sessionRouterKey(channel, target)]
	return sessionID, ok
}

// EnsureSession returns the session for (channel, target), creating and
// persisting a brand-new one (and the mapping entry) on first contact.
func (sr *SessionRouter) EnsureSession(channel, target string) (*agent.Session, error) {
	sr.mu.Lock()
	defer sr.mu.Unlock()

	k := sessionRouterKey(channel, target)
	if id, ok := sr.byKey[k]; ok {
		return sr.store.Load(id)
	}

	sess, err := sr.store.New()
	if err != nil {
		return nil, err
	}
	sr.byKey[k] = sess.ID
	if err := sr.persist(); err != nil {
		return nil, err
	}
	return sess, nil
}

// SetSession explicitly points (channel, target) at sessionID, overwriting
// any existing mapping. Used by the /session <id> and /session new commands
// (see specs/gateway.md 5.2).
func (sr *SessionRouter) SetSession(channel, target, sessionID string) error {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.byKey[sessionRouterKey(channel, target)] = sessionID
	return sr.persist()
}

func (sr *SessionRouter) persist() error {
	data, err := json.MarshalIndent(sr.byKey, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(sr.path, data, 0o644)
}
