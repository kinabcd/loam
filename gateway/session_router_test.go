package gateway

import (
	"testing"

	"github.com/kinabcd/loam/agent"
)

func newTestStore(t *testing.T) (*agent.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := agent.NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store, dir
}

func TestSessionRouterLookupMissThenEnsureCreates(t *testing.T) {
	store, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatalf("NewSessionRouter: %v", err)
	}

	if _, ok := sr.Lookup("telegram-main", "123"); ok {
		t.Fatal("expected no mapping before EnsureSession")
	}

	sess, err := sr.EnsureSession("telegram-main", "123")
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	id, ok := sr.Lookup("telegram-main", "123")
	if !ok || id != sess.ID {
		t.Fatalf("Lookup after EnsureSession = (%q, %v), want (%q, true)", id, ok, sess.ID)
	}
}

func TestSessionRouterEnsureSessionIsStable(t *testing.T) {
	store, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir, store)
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
	if first.ID != second.ID {
		t.Fatalf("EnsureSession returned different sessions for the same key: %s vs %s", first.ID, second.ID)
	}
}

func TestSessionRouterSetSessionOverrides(t *testing.T) {
	store, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatal(err)
	}

	other, err := store.New()
	if err != nil {
		t.Fatal(err)
	}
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

func TestSessionRouterPersistsAcrossInstances(t *testing.T) {
	store, dir := newTestStore(t)
	sr, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := sr.EnsureSession("c", "t")
	if err != nil {
		t.Fatal(err)
	}

	sr2, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatalf("NewSessionRouter (reload): %v", err)
	}
	id, ok := sr2.Lookup("c", "t")
	if !ok || id != sess.ID {
		t.Fatalf("reloaded Lookup = (%q, %v), want (%q, true)", id, ok, sess.ID)
	}
}
