package gateway

import (
	"path/filepath"
	"testing"

	"github.com/kinabcd/loam/plugins/session"
)

func newTestStore(t *testing.T) (*session.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := session.NewStore(filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store, dir
}

func TestSessionRouterLookupMissThenEnsureCreates(t *testing.T) {
	_, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatalf("NewSessionRouter: %v", err)
	}

	if _, ok := sr.Lookup("telegram-main", "123"); ok {
		t.Fatal("expected no mapping before EnsureSession")
	}

	id, err := sr.EnsureSession("telegram-main", "123")
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	lookupID, ok := sr.Lookup("telegram-main", "123")
	if !ok || lookupID != id {
		t.Fatalf("Lookup after EnsureSession = (%q, %v), want (%q, true)", lookupID, ok, id)
	}
}

func TestSessionRouterEnsureSessionIsStable(t *testing.T) {
	_, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatal(err)
	}

	first, err := sr.EnsureSession("c", "t")
	if err != nil {
		t.Fatal(err)
	}
	second, err := sr.EnsureSession("c", "t")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("EnsureSession returned different sessions for the same key: %s vs %s", first, second)
	}
}

func TestSessionRouterSetSessionOverrides(t *testing.T) {
	store, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatal(err)
	}

	other := &session.Session{ID: session.NewSessionID()}
	if err := store.Save(other); err != nil {
		t.Fatal(err)
	}

	if err := sr.SetSession("c", "t", other.ID); err != nil {
		t.Fatalf("SetSession: %v", err)
	}
	id, ok := sr.Lookup("c", "t")
	if !ok || id != other.ID {
		t.Fatalf("Lookup after SetSession = (%q, %v), want (%q, true)", id, ok, other.ID)
	}
}

func TestSessionRouterRejectsEmptyChannel(t *testing.T) {
	_, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sr.EnsureSession("", "sess-1"); err == nil {
		t.Fatal("expected EnsureSession to reject an empty channel")
	}
	if err := sr.SetSession("", "sess-1", "sess-2"); err == nil {
		t.Fatal("expected SetSession to reject an empty channel")
	}
	if _, ok := sr.Lookup("", "sess-1"); ok {
		t.Fatal("expected no mapping to be created")
	}
}

func TestSessionRouterPersistsAcrossInstances(t *testing.T) {
	_, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, err := sr.EnsureSession("c", "t")
	if err != nil {
		t.Fatal(err)
	}

	sr2, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatalf("NewSessionRouter (reload): %v", err)
	}
	lookupID, ok := sr2.Lookup("c", "t")
	if !ok || lookupID != id {
		t.Fatalf("reloaded Lookup = (%q, %v), want (%q, true)", lookupID, ok, id)
	}
}
