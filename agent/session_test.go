package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

func TestStoreNewLoadSave(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	sess, err := store.New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if sess.ID == "" {
		t.Fatal("expected a non-empty UUIDv7 ID")
	}

	if err := sess.AppendUser("hello"); err != nil {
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

	last, err := store.Last()
	if err != nil {
		t.Fatalf("Last: %v", err)
	}
	if last.ID != sess.ID {
		t.Fatalf("Last returned %s, want %s", last.ID, sess.ID)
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

func TestStoreLastWithoutAnySessionErrors(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, err := store.Last(); err != ErrNoLastSession {
		t.Fatalf("Last: got %v, want ErrNoLastSession", err)
	}
}

func TestStoreListOrdersByUpdatedAtDescending(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	first, _ := store.New()
	first.AppendUser("first")
	if err := store.Save(first); err != nil {
		t.Fatal(err)
	}

	second, _ := store.New()
	second.AppendUser("second")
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
	sess, _ := store.New()
	sess.AppendUser("what is the weather like today")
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
	sess, _ := store.New()
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(dir, "sessions", sess.ID+".json")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected session file at %s: %v", wantPath, err)
	}
}
