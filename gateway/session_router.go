package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/kinabcd/loam/plugins/session"
)

// SessionRouter maps (channel, target) pairs to session IDs, persisted at
// <loamPath>/channel_sessions.json. It is completely independent of
// session.Store's own LAST pointer (that one is for the CLI's -c flag).
type SessionRouter struct {
	path string

	mu    sync.Mutex
	byKey map[string]string // "<channel>:<target>" -> session ID
}

// NewSessionRouter loads the mapping file rooted at loamPath, creating it
// if missing.
func NewSessionRouter(loamPath string) (*SessionRouter, error) {
	sr := &SessionRouter{
		path:  filepath.Join(loamPath, "channel_sessions.json"),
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
// session, without creating one. Used by the cron Scheduler to decide
// whether a job's recorded binding is still valid.
func (sr *SessionRouter) Lookup(channel, target string) (sessionID string, ok bool) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sessionID, ok = sr.byKey[sessionRouterKey(channel, target)]
	return sessionID, ok
}

// EnsureSession returns the session ID for (channel, target), creating and
// persisting a brand-new one (and the mapping entry) on first contact. It
// never touches the session files themselves. Only channel-bound chats
// (non-empty channel) can be mapped.
func (sr *SessionRouter) EnsureSession(channel, target string) (string, error) {
	if channel == "" {
		return "", fmt.Errorf("gateway: cannot map a session for an empty channel")
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()

	k := sessionRouterKey(channel, target)
	id, ok := sr.byKey[k]
	if !ok {
		id = session.NewSessionID()
		sr.byKey[k] = id
		if err := sr.persist(); err != nil {
			return "", err
		}
	}
	return id, nil
}

// SetSession points (channel, target) at sessionID, overwriting any existing
// mapping. Only channel-bound chats (non-empty channel) can be mapped.
func (sr *SessionRouter) SetSession(channel, target, sessionID string) error {
	if channel == "" {
		return fmt.Errorf("gateway: cannot map a session for an empty channel")
	}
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
