package webui

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// Event names a browser listens to for changes of workspace files:
// {fileEventPrefix}{agent}/{path} and {dirEventPrefix}{agent}/{path}, with
// path relative to the workspace and "." for its root.
const (
	fileEventPrefix = "file:"
	dirEventPrefix  = "dir:"
)

const watchInterval = time.Second

// watcher checks the workspace files and directories browsers listen to and
// tells them when one changes.
type watcher struct {
	s *server
	// mu keeps a state sent to one connection from overtaking a newer one
	// published to all
	mu   sync.Mutex
	last map[string]string // event name -> last published state
}

func newWatcher(s *server) *watcher {
	return &watcher{s: s, last: make(map[string]string)}
}

func isWatchEvent(name string) bool {
	return strings.HasPrefix(name, fileEventPrefix) || strings.HasPrefix(name, dirEventPrefix)
}

// run checks the watched names until ctx is done.
func (w *watcher) run(ctx context.Context) {
	t := time.NewTicker(watchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.check()
		}
	}
}

// check publishes the watched names whose state changed since the last check.
func (w *watcher) check() {
	names := w.s.hub.namesMatching(isWatchEvent)
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		seen[name] = struct{}{}
		data, state := w.s.watchState(name)
		prev, known := w.last[name]
		w.last[name] = state
		// a name seen for the first time is sent again, since it may have
		// changed after its listener was sent the state on subscribing
		if !known || prev != state {
			w.s.hub.publish(globalKey, sseEvent{Type: name, Data: data})
		}
	}
	for name := range w.last {
		if _, ok := seen[name]; !ok {
			delete(w.last, name)
		}
	}
}

// sendCurrent sends c the current state of a name it just subscribed to, so
// a change made before it subscribed is not missed.
func (w *watcher) sendCurrent(c *hubConn, name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, _ := w.s.watchState(name)
	w.s.hub.send(c, sseEvent{Type: name, Key: globalKey, Data: data})
}

// watchState returns the event payload for a watched name and a string that
// changes whenever the payload does.
//   - file: {"version": v}, with v "" when the file is missing
//   - dir: {"entries": [...]}, or {"missing": true} when it cannot be listed
func (s *server) watchState(name string) (any, string) {
	if rest, ok := strings.CutPrefix(name, fileEventPrefix); ok {
		version := ""
		if root, rel, ok := s.watchRoot(rest); ok {
			if info, err := root.Stat(rel); err == nil && !info.IsDir() {
				version = fileVersion(info)
			}
			root.Close()
		}
		return map[string]any{"version": version}, version
	}
	rest, _ := strings.CutPrefix(name, dirEventPrefix)
	root, rel, ok := s.watchRoot(rest)
	if !ok {
		return map[string]any{"missing": true}, ""
	}
	defer root.Close()
	entries, err := listDir(root, rel)
	if err != nil {
		return map[string]any{"missing": true}, ""
	}
	b, _ := json.Marshal(entries)
	return map[string]any{"entries": entries}, string(b)
}

// watchRoot opens the workspace of "{agent}/{path}" and returns the path in
// it. The caller closes the root.
func (s *server) watchRoot(target string) (*os.Root, string, bool) {
	agentID, rel, _ := strings.Cut(target, "/")
	rel = strings.Trim(rel, "/")
	if rel == "" {
		rel = "."
	}
	if !fs.ValidPath(rel) {
		return nil, "", false
	}
	ga, ok := s.agentByID(agentID)
	if !ok {
		return nil, "", false
	}
	root, err := os.OpenRoot(ga.Workspace)
	if err != nil {
		return nil, "", false
	}
	return root, path.Clean(rel), true
}

// listDir lists a workspace directory, directories first.
func listDir(root *os.Root, rel string) ([]fileEntry, error) {
	dir, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	items, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	entries := make([]fileEntry, 0, len(items))
	for _, it := range items {
		isDir := it.IsDir()
		if it.Type()&fs.ModeSymlink != 0 {
			// a symlink counts as what it points to, if that stays inside
			if info, err := root.Stat(path.Join(rel, it.Name())); err == nil {
				isDir = info.IsDir()
			}
		}
		entries = append(entries, fileEntry{Name: it.Name(), IsDir: isDir})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}
