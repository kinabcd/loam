package session

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/zendev-sh/goai/provider"
)

func TestStorePageRoundTrip(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessionID := NewSessionID()
	page := &Page{
		SessionID: sessionID,
		ID:        NewPageID(),
		CreatedAt: time.Now(),
	}
	if err := page.Messages.AppendUser("hello"); err != nil {
		t.Fatalf("AppendUser: %v", err)
	}
	page.Messages.AppendAssistant("hi")

	if err := store.SavePage(page); err != nil {
		t.Fatalf("SavePage: %v", err)
	}
	wantPath := filepath.Join(store.dir, sessionID, page.ID+".json")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected page file at %s: %v", wantPath, err)
	}

	loaded, err := store.LoadPage(sessionID, page.ID)
	if err != nil {
		t.Fatalf("LoadPage: %v", err)
	}
	if loaded.ID != page.ID || loaded.SessionID != sessionID || len(loaded.Messages) != 2 {
		t.Fatalf("unexpected loaded page: %+v", loaded)
	}
}

func TestStorePagesFollowsPrevChainChronologically(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessionID := NewSessionID()

	first := &Page{SessionID: sessionID, ID: NewPageID(), CreatedAt: time.Now()}
	second := &Page{SessionID: sessionID, ID: NewPageID(), PrevPageID: first.ID, CreatedAt: time.Now()}
	third := &Page{SessionID: sessionID, ID: NewPageID(), PrevPageID: second.ID, CreatedAt: time.Now()}
	for _, p := range []*Page{first, second, third} {
		if err := store.SavePage(p); err != nil {
			t.Fatalf("SavePage: %v", err)
		}
	}
	sess := &Session{ID: sessionID, LastPage: third.ID}
	if err := store.Save(sess); err != nil {
		t.Fatalf("Save: %v", err)
	}

	pages, err := store.Pages(sessionID)
	if err != nil {
		t.Fatalf("Pages: %v", err)
	}
	if len(pages) != 3 {
		t.Fatalf("expected 3 pages, got %d", len(pages))
	}
	if pages[0].ID != first.ID || pages[1].ID != second.ID || pages[2].ID != third.ID {
		t.Fatalf("expected chronological order, got %s, %s, %s", pages[0].ID, pages[1].ID, pages[2].ID)
	}
}

func TestStorePagesWithoutLastPageIsEmpty(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessionID := NewSessionID()
	if err := store.Save(&Session{ID: sessionID}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	pages, err := store.Pages(sessionID)
	if err != nil {
		t.Fatalf("Pages: %v", err)
	}
	if len(pages) != 0 {
		t.Fatalf("expected no pages, got %d", len(pages))
	}
}

func TestStoreListSkipsPageDirectories(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessionID := NewSessionID()
	if err := store.Save(&Session{ID: sessionID}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	page := &Page{SessionID: sessionID, ID: NewPageID(), CreatedAt: time.Now()}
	if err := store.SavePage(page); err != nil {
		t.Fatalf("SavePage: %v", err)
	}

	metas, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(metas) != 1 || metas[0].ID != sessionID {
		t.Fatalf("expected only the session itself, got %+v", metas)
	}
}

func TestSessionPluginRecordsTurnsOnPage(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessionID := NewSessionID()

	model := &recordingModel{reply: "Hi there!"}
	a, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: t.TempDir(), Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{store.NewPlugin(sessionID, a.Model)}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process (turn 1): %v", err)
	}
	if _, err := a.Process(context.Background(), "second"); err != nil {
		t.Fatalf("Process (turn 2): %v", err)
	}

	sess, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if sess.LastPage == "" {
		t.Fatal("expected LastPage to be set")
	}
	pages, err := store.Pages(sessionID)
	if err != nil {
		t.Fatalf("Pages: %v", err)
	}
	if len(pages) != 1 {
		t.Fatalf("expected 1 page, got %d", len(pages))
	}
	roles := make([]provider.Role, 0, len(pages[0].Messages))
	for _, m := range pages[0].Messages {
		roles = append(roles, m.Role)
	}
	want := []provider.Role{provider.RoleUser, provider.RoleAssistant, provider.RoleUser, provider.RoleAssistant}
	if len(roles) != len(want) {
		t.Fatalf("expected roles %v, got %v", want, roles)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("expected roles %v, got %v", want, roles)
		}
	}
}

func TestSessionPluginCompactionStartsNewPage(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessionID := NewSessionID()

	model := &recordingModel{reply: "Hi there!"}
	a, err := agent.New(agent.AgentConfig{Name: "test", LoamPath: t.TempDir(), Model: model})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Plugins = agent.Plugins{store.NewPlugin(sessionID, a.Model)}

	if _, err := a.Process(context.Background(), "hello"); err != nil {
		t.Fatalf("Process (turn 1): %v", err)
	}
	sess, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	firstPageID := sess.LastPage
	if firstPageID == "" {
		t.Fatal("expected LastPage after turn 1")
	}

	if _, err := a.Process(context.Background(), "/compact"); err != nil {
		t.Fatalf("Process (/compact): %v", err)
	}

	sess, err = store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if sess.LastPage == firstPageID {
		t.Fatal("expected compaction to start a new page")
	}
	pages, err := store.Pages(sessionID)
	if err != nil {
		t.Fatalf("Pages: %v", err)
	}
	if len(pages) != 2 {
		t.Fatalf("expected 2 pages, got %d", len(pages))
	}
	if pages[0].ID != firstPageID || pages[1].ID != sess.LastPage {
		t.Fatalf("unexpected page order: %s, %s", pages[0].ID, pages[1].ID)
	}
	if pages[1].PrevPageID != firstPageID {
		t.Fatalf("expected new page to link to %s, got %s", firstPageID, pages[1].PrevPageID)
	}
	// The new page holds only the /compact turn: user command + reply.
	if len(pages[1].Messages) != 2 {
		t.Fatalf("expected 2 messages on the new page, got %d", len(pages[1].Messages))
	}
	if pages[1].Messages[0].Role != provider.RoleUser || pages[1].Messages[1].Role != provider.RoleAssistant {
		t.Fatalf("unexpected roles on the new page: %+v", pages[1].Messages)
	}
}
