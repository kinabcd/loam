package session

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zendev-sh/goai/provider"
)

func TestStoreLoadSaveRoundTrip(t *testing.T) {
	store, err := NewStore(t.TempDir())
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
	store, err := NewStore(t.TempDir())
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
	store, _ := NewStore(t.TempDir())
	sess := &Session{ID: NewSessionID()}
	sess.Messages.AppendUser("what is the weather like today")
	sess.Messages.AppendAssistant("sunny")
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

func TestSessionPersistsUnderStorePath(t *testing.T) {
	storePath := t.TempDir()
	store, err := NewStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	sess := &Session{ID: NewSessionID()}
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(storePath, sess.ID+".json")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected session file at %s: %v", wantPath, err)
	}
}

func TestSummaryRoundTrip(t *testing.T) {
	st, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if got := st.Summary("s1"); got != "" {
		t.Fatalf("expected empty summary, got %q", got)
	}
	if err := st.SetSummary("s1", "line one\nline two"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	if got := st.Summary("s1"); got != "line one line two" {
		t.Fatalf("got %q, want flattened summary", got)
	}
	if _, err := os.Stat(filepath.Join(st.dir, "s1", "summary.txt")); err != nil {
		t.Fatalf("summary.txt not written: %v", err)
	}
}

func TestSetSummaryIfEmptyKeepsExisting(t *testing.T) {
	st, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.setSummaryIfEmpty("s1", "generated"); err != nil {
		t.Fatalf("setSummaryIfEmpty: %v", err)
	}
	if got := st.Summary("s1"); got != "generated" {
		t.Fatalf("got %q, want generated", got)
	}
	if err := st.SetSummary("s1", "edited"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	if err := st.setSummaryIfEmpty("s1", "generated again"); err != nil {
		t.Fatalf("setSummaryIfEmpty: %v", err)
	}
	if got := st.Summary("s1"); got != "edited" {
		t.Fatalf("got %q, want edited summary kept", got)
	}
}

func TestOnUpdateCalledOnSaveAndSummary(t *testing.T) {
	st, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	var got []string
	st.SetOnUpdate(func(id string) { got = append(got, id) })

	if err := st.Save(&Session{ID: "s1"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := st.SetSummary("s1", "title"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	// an existing summary is left alone, so nothing changed
	if err := st.setSummaryIfEmpty("s1", "other"); err != nil {
		t.Fatalf("setSummaryIfEmpty: %v", err)
	}
	if !reflect.DeepEqual(got, []string{"s1", "s1"}) {
		t.Fatalf("updates = %v, want [s1 s1]", got)
	}
}

func TestDeleteRemovesSessionData(t *testing.T) {
	st, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := st.Save(&Session{ID: "s1"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := st.SetSummary("s1", "title"); err != nil {
		t.Fatalf("SetSummary: %v", err)
	}
	if err := st.SavePage(&Page{SessionID: "s1", ID: "p1"}); err != nil {
		t.Fatalf("SavePage: %v", err)
	}
	var updated []string
	st.SetOnUpdate(func(id string) { updated = append(updated, id) })

	if err := st.Delete("s1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	metas, err := st.List()
	if err != nil || len(metas) != 0 {
		t.Fatalf("List after delete = %v, %v; want empty", metas, err)
	}
	if _, err := os.Stat(filepath.Join(st.dir, "s1")); !os.IsNotExist(err) {
		t.Fatalf("session dir still exists: %v", err)
	}
	if _, err := st.LastID(); err != ErrNoLastSession {
		t.Fatalf("LastID after deleting the last session = %v, want ErrNoLastSession", err)
	}
	if !reflect.DeepEqual(updated, []string{"s1"}) {
		t.Fatalf("updates = %v, want [s1]", updated)
	}
	if err := st.Delete("s1"); err != nil {
		t.Fatalf("Delete of missing session: %v", err)
	}
}
