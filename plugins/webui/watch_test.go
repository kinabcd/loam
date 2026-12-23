package webui

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatcherReportsChanges(t *testing.T) {
	s, ga := newTestServer(t)
	path := filepath.Join(ga.Workspace, "a.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileName := fileEventPrefix + ga.ID + "/a.txt"
	dirName := dirEventPrefix + ga.ID + "/."
	c := s.hub.subscribeConn("c1")
	_, added := s.hub.setConnEvents("c1", nextSeq(), []string{fileName, dirName})
	if len(added) != 2 {
		t.Fatalf("added = %v", added)
	}

	// a new listener gets the current state at once
	s.watcher.sendCurrent(c, fileName)
	ev := recvEvent(t, c.events, fileName)
	version := ev.Data.(map[string]any)["version"].(string)
	if version == "" {
		t.Fatal("existing file reported without a version")
	}

	// a change made before the first check is not lost
	if err := os.WriteFile(path, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.watcher.check()
	seen := recvEventsByType(t, c.events, 2)
	changed := seen[fileName]["version"]
	if changed == version || changed == "" {
		t.Fatalf("version after change = %v", changed)
	}
	if _, ok := seen[dirName]; !ok {
		t.Fatalf("got %v, want a %q event", seen, dirName)
	}
	noEvents(t, c.events)

	// later checks report only changes
	s.watcher.check()
	noEvents(t, c.events)
	if err := os.WriteFile(path, []byte("changed again"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.watcher.check()
	if got := recvEvent(t, c.events, fileName).Data.(map[string]any)["version"]; got == changed || got == "" {
		t.Fatalf("version after second change = %v", got)
	}
	noEvents(t, c.events)

	// removing the file empties its version and changes the listing
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.watcher.check()
	seen = recvEventsByType(t, c.events, 2)
	if seen[fileName]["version"] != "" {
		t.Fatalf("removed file = %v", seen[fileName])
	}
	if entries, ok := seen[dirName]["entries"].([]fileEntry); !ok || len(entries) != 1 || entries[0].Name != ".loam" {
		t.Fatalf("listing = %v", seen[dirName])
	}

	// names nobody listens to are no longer checked
	s.hub.setConnEvents("c1", nextSeq(), nil)
	s.watcher.check()
	if len(s.watcher.last) != 0 {
		t.Fatalf("still tracking %v", s.watcher.last)
	}
}

// recvEventsByType receives n events and returns their payloads by event
// type, since one check sends its events in no set order.
func recvEventsByType(t *testing.T, ch chan sseEvent, n int) map[string]map[string]any {
	t.Helper()
	deadline := time.After(2 * time.Second)
	seen := map[string]map[string]any{}
	for range n {
		select {
		case ev := <-ch:
			seen[ev.Type] = ev.Data.(map[string]any)
		case <-deadline:
			t.Fatalf("timed out after %d of %d events: %v", len(seen), n, seen)
		}
	}
	return seen
}

func TestWatchStateRejectsEscapes(t *testing.T) {
	s, ga := newTestServer(t)
	for _, name := range []string{
		fileEventPrefix + ga.ID + "/../x",
		dirEventPrefix + ga.ID + "/..",
		dirEventPrefix + "nope/.",
	} {
		if _, state := s.watchState(name); state != "" {
			t.Fatalf("%s: state = %q, want none", name, state)
		}
	}
}
