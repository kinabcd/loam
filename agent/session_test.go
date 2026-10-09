package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

func TestStoreLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	sess := &Session{ID: NewSessionID()}
	if sess.ID == "" {
		t.Fatal("expected a non-empty UUIDv7 ID")
	}

	if err := sess.Messages.AppendUser("hello"); err != nil {
		t.Fatalf("AppendUser: %v", err)
	}
	if err := store.Save(sess); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := store.Load(sess.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Messages) != 1 || loaded.Messages[0].Role != provider.RoleUser {
		t.Fatalf("expected one user message, got %+v", loaded.Messages)
	}

	last, err := store.LastID()
	if err != nil {
		t.Fatalf("LastID: %v", err)
	}
	if last != sess.ID {
		t.Fatalf("LastID returned %s, want %s", last, sess.ID)
	}
}

func TestStoreLoadMissingCreatesEmptySession(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sess, err := store.Load("does-not-exist")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if sess.ID != "does-not-exist" || len(sess.Messages) != 0 {
		t.Fatalf("expected fresh empty session with requested ID, got %+v", sess)
	}
}

func TestStoreLastIDWithoutAnySessionErrors(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := store.LastID(); err != ErrNoLastSession {
		t.Fatalf("LastID: got %v, want ErrNoLastSession", err)
	}
}

func TestStoreListOrdersByUpdatedAtDescending(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	first := &Session{ID: NewSessionID()}
	first.Messages.AppendUser("first")
	if err := store.Save(first); err != nil {
		t.Fatal(err)
	}

	second := &Session{ID: NewSessionID()}
	second.Messages.AppendUser("second")
	second.UpdatedAt = first.UpdatedAt.Add(1)
	if err := store.Save(second); err != nil {
		t.Fatal(err)
	}

	metas, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(metas) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(metas))
	}
	if metas[0].ID != second.ID {
		t.Fatalf("expected most recently updated session first, got %s", metas[0].ID)
	}
}

func TestSessionMetaFallsBackToFirstUserMessage(t *testing.T) {
	dir := t.TempDir()
	store, _ := NewStore(dir)
	sess := &Session{ID: NewSessionID()}
	sess.Messages.AppendUser("what is the weather like today")
	sess.Messages = append(sess.Messages, goai.AssistantMessage("sunny"))
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}

	metas, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if metas[0].Summary != "what is the weather like today" {
		t.Fatalf("expected fallback summary from first user message, got %q", metas[0].Summary)
	}
}

func TestOneLineCollapsesNewlinesAndWhitespace(t *testing.T) {
	got := oneLine("line one\nline two\t\tline three", 100)
	if got != "line one line two line three" {
		t.Fatalf("got %q", got)
	}
}

func TestOneLineTruncatesLongInput(t *testing.T) {
	got := oneLine("abcdefghij", 5)
	if got != "abcde…" {
		t.Fatalf("got %q", got)
	}
}

func TestOneLineShortInputUnchanged(t *testing.T) {
	if got := oneLine("short", 100); got != "short" {
		t.Fatalf("got %q", got)
	}
}

func TestSessionPersistsUnderSessionsSubdir(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sess := &Session{ID: NewSessionID()}
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(dir, "sessions", sess.ID+".json")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected session file at %s: %v", wantPath, err)
	}
}
