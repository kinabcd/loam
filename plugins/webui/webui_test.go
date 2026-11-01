package webui

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/oneshot"
	"github.com/kinabcd/loam/plugins/session"
	"github.com/zendev-sh/goai/provider"
)

// fakeModel is a minimal provider.LanguageModel that always returns reply.
type fakeModel struct{ reply string }

func (m *fakeModel) ModelID() string { return "fake" }

func (m *fakeModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return &provider.GenerateResult{
		Text:         m.reply,
		FinishReason: provider.FinishStop,
		Usage:        provider.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
	}, nil
}

func (m *fakeModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	ch := make(chan provider.StreamChunk, 2)
	go func() {
		defer close(ch)
		ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.reply}
		ch <- provider.StreamChunk{
			Type:         provider.ChunkFinish,
			FinishReason: provider.FinishStop,
			Usage:        provider.Usage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2},
		}
	}()
	return &provider.StreamResult{Stream: ch}, nil
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

// noopChannel is a Channel that does nothing; it exists only so
// gateway.New has a channel to bind the test agent to.
type noopChannel struct{ name string }

func (c *noopChannel) Name() string { return c.name }
func (c *noopChannel) Listen(ctx context.Context, callback func(gateway.InboundMessage)) error {
	<-ctx.Done()
	return nil
}
func (c *noopChannel) Send(ctx context.Context, target string, msg gateway.OutboundMessage) error { return nil }

type noopChannelProvider struct{}

func (noopChannelProvider) Type() string { return "noop" }
func (noopChannelProvider) New(name string, cc gateway.ChannelConfig) (gateway.Channel, error) {
	return &noopChannel{name: name}, nil
}

// newTestServer builds a server backed by one agent with a scratch
// workspace. The agent's model is swapped for a fakeModel so no real API
// call is ever made.
func newTestServer(t *testing.T) (*server, *gateway.Agent) {
	t.Helper()
	workspace := t.TempDir()
	cfg := &gateway.GatewayConfig{
		Providers: map[string]oneshot.ProviderConfig{
			"p": {Type: "openai-compat", BaseURL: "http://127.0.0.1:0", Models: map[string]oneshot.ModelConfig{"m": {ID: "fake"}}},
		},
		Channels: map[string]gateway.ChannelConfig{"c": {Type: "noop"}},
		Agents: map[string]gateway.GatewayAgentConfig{
			"test-agent": {Channels: []string{"c"}, Model: "p/m", Workspace: workspace, MaxSteps: 8},
		},
	}
	g, err := gateway.New(cfg, &gateway.Plugin{ChannelProviders: func() []gateway.ChannelProvider {
		return []gateway.ChannelProvider{noopChannelProvider{}}
	}})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	ga := g.Agents()[0]
	ga.Model = &fakeModel{reply: "ok"}
	return &server{gw: g, hub: newHub(), emojis: make(map[string]map[string]string)}, ga
}

// seedPages saves n pages for sessionID, each with one user message, and
// links them into the session's page chain.
func seedPages(t *testing.T, ga *gateway.Agent, sessionID string, n int) []string {
	t.Helper()
	var ids []string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("page-%d", i)
		ids = append(ids, id)
		p := &session.Page{
			SessionID:  sessionID,
			ID:         id,
			PrevPageID: "",
			Messages: agent.Messages{
				{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: fmt.Sprintf("msg %d", i)}}},
			},
		}
		if i > 0 {
			p.PrevPageID = ids[i-1]
		}
		if err := ga.Store.SavePage(p); err != nil {
			t.Fatalf("SavePage: %v", err)
		}
	}
	sess, err := ga.Store.Load(sessionID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sess.LastPage = ids[n-1]
	if err := ga.Store.Save(sess); err != nil {
		t.Fatalf("Save: %v", err)
	}
	return ids
}

func getJSON(t *testing.T, h http.Handler, path string) map[string]any {
	t.Helper()
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d, want 200: %s", path, res.Code, res.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s: bad JSON: %v", path, err)
	}
	return out
}

func getJSONList(t *testing.T, h http.Handler, path string) []map[string]any {
	t.Helper()
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d, want 200: %s", path, res.Code, res.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s: bad JSON: %v", path, err)
	}
	return out
}

func TestHubPublishSubscribe(t *testing.T) {
	h := newHub()
	ch := h.subscribe("s1")
	h.publish("s1", sseEvent{Type: "delta", Data: "hi"})
	h.publish("s2", sseEvent{Type: "delta", Data: "other"}) // different session: ignored
	ev, ok := <-ch
	if !ok || ev.Type != "delta" || ev.Data != "hi" {
		t.Fatalf("got %+v (ok=%v), want delta/hi", ev, ok)
	}
	if len(ch) != 0 {
		t.Fatalf("expected no leftover events, got %d", len(ch))
	}
}

func TestHubUnsubscribe(t *testing.T) {
	h := newHub()
	ch := h.subscribe("s1")
	h.unsubscribe("s1", ch)
	h.publish("s1", sseEvent{Type: "delta", Data: "hi"})
	select {
	case ev := <-ch:
		t.Fatalf("unsubscribed channel received %+v", ev)
	default:
	}
}

func TestHubPublishDropsWhenFull(t *testing.T) {
	h := newHub()
	ch := h.subscribe("s1")
	for i := 0; i < cap(ch); i++ {
		h.publish("s1", sseEvent{Type: "delta", Data: i})
	}
	done := make(chan struct{})
	go func() {
		h.publish("s1", sseEvent{Type: "delta", Data: "overflow"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish blocked on a full subscriber buffer")
	}
}

// firstState returns the first event on ch, which must be a "state" event
// carrying the current turnState.
func firstState(t *testing.T, ch chan sseEvent) *turnState {
	t.Helper()
	ev, ok := <-ch
	if !ok || ev.Type != "state" {
		t.Fatalf("first event = %+v (ok=%v), want state", ev, ok)
	}
	ts, ok := ev.Data.(turnState)
	if !ok {
		t.Fatalf("state data = %T, want turnState", ev.Data)
	}
	return &ts
}

func TestHubSubscribeSeedsState(t *testing.T) {
	h := newHub()
	h.setTurn("s1", "hello")
	h.appendTurnText("s1", 1, "world")
	h.addTurnTool("s1", 1, viewTool{ID: "t1", Name: "bash", Emoji: "💻", Input: "ls"})
	h.finishTurnTool("s1", "t1", "ok", false)
	h.appendTurnText("s1", 2, "next")

	ch := h.subscribe("s1")
	ts := firstState(t, ch)
	if ts.User != "hello" {
		t.Fatalf("got user=%q, want hello", ts.User)
	}
	if len(ts.Steps) != 2 {
		t.Fatalf("got %d steps, want 2", len(ts.Steps))
	}
	if ts.Steps[0].Text != "world" {
		t.Fatalf("step 1 text = %q, want world", ts.Steps[0].Text)
	}
	if len(ts.Steps[0].Tools) != 1 || ts.Steps[0].Tools[0].ID != "t1" || ts.Steps[0].Tools[0].Output != "ok" || ts.Steps[0].Tools[0].IsError {
		t.Fatalf("got tools %+v", ts.Steps[0].Tools)
	}
	if ts.Steps[1].Text != "next" {
		t.Fatalf("step 2 text = %q, want next", ts.Steps[1].Text)
	}
	// the seeded state is a copy: later mutations must not leak into it
	h.appendTurnText("s1", 1, " more")
	if ts.Steps[0].Text != "world" {
		t.Fatalf("seeded state mutated: %q", ts.Steps[0].Text)
	}
}

func TestHubSubscribeNoStateWithoutTurn(t *testing.T) {
	h := newHub()
	ch := h.subscribe("s1")
	select {
	case ev := <-ch:
		t.Fatalf("got event %+v, want none", ev)
	default:
	}
	h.setTurn("s1", "hello")
	h.clearTurn("s1")
	ch2 := h.subscribe("s1")
	select {
	case ev := <-ch2:
		t.Fatalf("got event %+v after clearTurn, want none", ev)
	default:
	}
}

func TestHubTurnMutationsWithoutTurnAreNoOps(t *testing.T) {
	h := newHub()
	h.appendTurnText("s1", 1, "x")
	h.addTurnTool("s1", 1, viewTool{ID: "t1"})
	h.finishTurnTool("s1", "t1", "out", false)
	h.clearTurn("s1")
	ch := h.subscribe("s1")
	select {
	case ev := <-ch:
		t.Fatalf("got event %+v, want none", ev)
	default:
	}
}

func TestHandleAgents(t *testing.T) {
	s, ga := newTestServer(t)
	seedPages(t, ga, "sess-1", 1)
	out := getJSONList(t, s.handler(), "/api/agents")
	if len(out) != 1 {
		t.Fatalf("got %d agents, want 1", len(out))
	}
	if out[0]["name"] != "test-agent" {
		t.Fatalf("got agent name %v", out[0]["name"])
	}
	sessions := out[0]["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("got %d sessions, want 1", len(sessions))
	}
	if sessions[0].(map[string]any)["id"] != "sess-1" {
		t.Fatalf("got session %v", sessions[0])
	}
}

func TestHandleAgent(t *testing.T) {
	s, _ := newTestServer(t)
	out := getJSON(t, s.handler(), "/api/agents/test-agent")
	if out["name"] != "test-agent" || out["model"] != "fake" {
		t.Fatalf("got %v", out)
	}
	res := httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/agents/nope", nil))
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown agent: got %d, want 404", res.Code)
	}
}

func TestHandleHistoryPagination(t *testing.T) {
	s, ga := newTestServer(t)
	ids := seedPages(t, ga, "sess-1", 5)

	// Each seeded page has one step, so limit=3 returns the three newest
	// pages, oldest first.
	out := getJSON(t, s.handler(), "/api/agents/test-agent/sessions/sess-1/history?limit=3")
	pages := out["pages"].([]any)
	if len(pages) != 3 {
		t.Fatalf("got %d pages, want 3", len(pages))
	}
	if pages[0].(map[string]any)["id"] != ids[2] || pages[2].(map[string]any)["id"] != ids[4] {
		t.Fatalf("got page order %v..%v, want %s..%s", pages[0], pages[2], ids[2], ids[4])
	}
	if out["has_more"] != true {
		t.Fatalf("want has_more=true")
	}

	// Cursor: before=page-2 returns the two pages before it.
	out = getJSON(t, s.handler(), "/api/agents/test-agent/sessions/sess-1/history?before="+ids[2])
	pages = out["pages"].([]any)
	if len(pages) != 2 {
		t.Fatalf("got %d pages, want 2", len(pages))
	}
	if pages[0].(map[string]any)["id"] != ids[0] || pages[1].(map[string]any)["id"] != ids[1] {
		t.Fatalf("got page order %v..%v, want %s..%s", pages[0], pages[1], ids[0], ids[1])
	}
	if out["has_more"] != false {
		t.Fatalf("want has_more=false")
	}

	// A page with more steps than the limit is still returned whole.
	p := &session.Page{
		SessionID:  "sess-2",
		ID:         "page-1",
		Messages: agent.Messages{
			{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "a"}}},
			{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "b"}}},
			{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "c"}}},
		},
	}
	if err := ga.Store.SavePage(p); err != nil {
		t.Fatalf("SavePage: %v", err)
	}
	sess, err := ga.Store.Load("sess-2")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sess.LastPage = "page-1"
	if err := ga.Store.Save(sess); err != nil {
		t.Fatalf("Save: %v", err)
	}
	out = getJSON(t, s.handler(), "/api/agents/test-agent/sessions/sess-2/history?limit=2")
	pages = out["pages"].([]any)
	if len(pages) != 1 {
		t.Fatalf("got %d pages, want 1", len(pages))
	}
	if got := len(pages[0].(map[string]any)["messages"].([]any)); got != 3 {
		t.Fatalf("got %d steps, want 3", got)
	}
	if out["has_more"] != false {
		t.Fatalf("want has_more=false")
	}

	// Unknown cursor is a 404.
	res := httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/agents/test-agent/sessions/sess-1/history?before=nope", nil))
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown before: got %d, want 404", res.Code)
	}

	// Bad limit is a 400.
	res = httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/agents/test-agent/sessions/sess-1/history?limit=abc", nil))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("bad limit: got %d, want 400", res.Code)
	}
}

func TestHandleHistoryRendersToolCalls(t *testing.T) {
	s, ga := newTestServer(t)
	s.emojis["test-agent"] = map[string]string{"exec": "⚡️"}
	p := &session.Page{
		SessionID: "sess-1",
		ID:        "page-1",
		Messages: agent.Messages{
			{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "run it"}}},
			{Role: provider.RoleAssistant, Content: []provider.Part{
				{Type: provider.PartToolCall, ToolCallID: "tc1", ToolName: "exec", ToolInput: json.RawMessage(`{"cmd":"ls"}`)},
			}},
			{Role: provider.RoleTool, Content: []provider.Part{
				{Type: provider.PartToolResult, ToolCallID: "tc1", ToolOutput: "file.txt"},
			}},
			{Role: provider.RoleAssistant, Content: []provider.Part{{Type: provider.PartText, Text: "done"}}},
		},
	}
	if err := ga.Store.SavePage(p); err != nil {
		t.Fatalf("SavePage: %v", err)
	}
	sess, _ := ga.Store.Load("sess-1")
	sess.LastPage = "page-1"
	if err := ga.Store.Save(sess); err != nil {
		t.Fatalf("Save: %v", err)
	}

	out := getJSON(t, s.handler(), "/api/agents/test-agent/sessions/sess-1/history")
	pages := out["pages"].([]any)
	msgs := pages[0].(map[string]any)["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3: %v", len(msgs), msgs)
	}
	assistant := msgs[1].(map[string]any)
	tools := assistant["tool_calls"].([]any)
	if len(tools) != 1 {
		t.Fatalf("got %d tool calls, want 1", len(tools))
	}
	tool := tools[0].(map[string]any)
	if tool["name"] != "exec" || tool["emoji"] != "⚡️" || tool["output"] != "file.txt" || tool["is_error"] != false {
		t.Fatalf("got tool %v", tool)
	}
	if msgs[2].(map[string]any)["text"] != "done" {
		t.Fatalf("got final message %v", msgs[2])
	}
}

func TestHandleCreateSession(t *testing.T) {
	s, _ := newTestServer(t)
	res := httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/sessions", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", res.Code, res.Body.String())
	}
	var out map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	if out["id"] == "" {
		t.Fatal("empty session id")
	}
}

func TestHandleSendMessage(t *testing.T) {
	s, ga := newTestServer(t)

	// Empty content is a 400.
	res := httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/sessions/sess-1/messages", strings.NewReader(`{"content":"  "}`)))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("empty content: got %d, want 400", res.Code)
	}

	// A valid message dispatches asynchronously and creates the session file.
	res = httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/sessions/sess-1/messages", strings.NewReader(`{"content":"hi"}`)))
	if res.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", res.Code, res.Body.String())
	}
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(ga.LoamPath, "sessions", "sess-1.json"))
		return err == nil
	})
}

func TestHandleEventsSSE(t *testing.T) {
	s, _ := newTestServer(t)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/sessions/sess-1/events", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer res.Body.Close()

	sc := bufio.NewScanner(res.Body)
	readLine := func() string {
		waitFor(t, 2*time.Second, func() bool { return sc.Scan() })
		return sc.Text()
	}
	if line := readLine(); line != "event: connected" {
		t.Fatalf("first line %q, want connected", line)
	}
	readLine() // data: {}
	readLine() // blank line

	s.hub.publish("sess-1", sseEvent{Type: "delta", Data: map[string]any{"text": "hi"}})
	if line := readLine(); line != "event: delta" {
		t.Fatalf("got %q, want delta", line)
	}
	data := readLine()
	if !strings.HasPrefix(data, "data: ") || !strings.Contains(data, `"text":"hi"`) {
		t.Fatalf("got data line %q", data)
	}
}

func TestStreamPluginPublishesWorking(t *testing.T) {
	_, ga := newTestServer(t)
	id, err := ga.Sessions.EnsureSession("c", "alice")
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	p := &Plugin{hub: newHub()}
	sp := p.newStreamPlugin(ga)
	ch := p.hub.subscribe(globalKey)
	ctx := agent.NewContext(gateway.WithChannelContext(context.Background(), "", id))
	req := &agent.TurnRequest{RequestMessage: provider.Message{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "hi"}}}}

	sp.HookBeforeChat(ctx, req)
	if ev := <-ch; ev.Type != "working" || ev.Data.(map[string]any)["working"] != true {
		t.Fatalf("got %+v, want working=true", ev)
	}
	sp.HookAfterChat(ctx, req, &agent.TurnResult{})
	if ev := <-ch; ev.Type != "working" || ev.Data.(map[string]any)["working"] != false {
		t.Fatalf("got %+v, want working=false", ev)
	}
}

func TestRenderMessagesFoldsToolResults(t *testing.T) {
	emojis := map[string]string{"exec": "⚡️"}
	msgs := agent.Messages{
		{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "run it"}}},
		{Role: provider.RoleAssistant, Content: []provider.Part{
			{Type: provider.PartToolCall, ToolCallID: "tc1", ToolName: "exec", ToolInput: json.RawMessage(`{"cmd":"ls"}`)},
		}},
		{Role: provider.RoleTool, Content: []provider.Part{
			{Type: provider.PartToolResult, ToolCallID: "tc1", ToolOutput: "error: boom"},
		}},
		{Role: provider.RoleAssistant, Content: []provider.Part{{Type: provider.PartText, Text: "sorry"}}},
	}
	out := renderMessages(msgs, emojis)
	if len(out) != 3 {
		t.Fatalf("got %d messages, want 3", len(out))
	}
	tool := out[1].ToolCalls[0]
	if tool.Output != "error: boom" || !tool.IsError {
		t.Fatalf("got tool %+v", tool)
	}
	if out[1].Text != "" {
		t.Fatalf("tool-call message should have no text, got %q", out[1].Text)
	}
}


func TestToolInputString(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{"plain object", json.RawMessage(`{"cmd":"ls"}`), "{\n  \"cmd\": \"ls\"\n}"},
		{"wrapped string", json.RawMessage(`"{\"cmd\":\"ls\"}"`), "{\n  \"cmd\": \"ls\"\n}"},
		{"invalid json", json.RawMessage(`{oops`), `{oops`},
		{"empty", json.RawMessage(``), ``},
	}
	for _, c := range cases {
		if got := toolInputString(c.raw); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestStreamPluginSessionID verifies the stream plugin resolves the session
// ID from the channel context: internal messages carry the session ID in
// Target, channel messages are resolved via the SessionRouter.
func TestStreamPluginSessionID(t *testing.T) {
	_, ga := newTestServer(t)
	id, err := ga.Sessions.EnsureSession("c", "alice")
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}

	p := &Plugin{hub: newHub()}
	sp := p.newStreamPlugin(ga)
	req := &agent.TurnRequest{RequestMessage: provider.Message{Role: provider.RoleUser, Content: []provider.Part{{Type: provider.PartText, Text: "hi"}}}}

	// Internal message: Target is the session ID.
	ctx := agent.NewContext(gateway.WithChannelContext(context.Background(), "", id))
	sp.HookBeforeChat(ctx, req)
	if ts := p.hub.turns[id]; ts == nil || ts.User != "hi" {
		t.Fatalf("internal: turn not recorded under %q: %+v", id, p.hub.turns)
	}

	// Channel message: (channel, target) resolves to the session ID.
	ctx = agent.NewContext(gateway.WithChannelContext(context.Background(), "c", "alice"))
	sp.HookBeforeChat(ctx, req)
	if ts := p.hub.turns[id]; ts == nil {
		t.Fatalf("channel: turn not recorded under %q: %+v", id, p.hub.turns)
	}

	// Unknown (channel, target): no turn is recorded under a real session.
	ctx = agent.NewContext(gateway.WithChannelContext(context.Background(), "c", "nobody"))
	sp.HookBeforeChat(ctx, req)
	for sid := range p.hub.turns {
		if sid != "" && sid != id {
			t.Fatalf("unknown target: unexpected turn under %q", sid)
		}
	}
}

func TestHandleSetSummary(t *testing.T) {
	s, ga := newTestServer(t)
	h := s.handler()
	id := "sess-1"

	put := func(path, body string) int {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	base := "/api/agents/" + ga.Name + "/sessions/"
	if code := put(base+id+"/summary", `{"summary":"my title"}`); code != http.StatusNoContent {
		t.Fatalf("PUT summary: status %d", code)
	}
	if got := ga.Store.Summary(id); got != "my title" {
		t.Fatalf("summary = %q, want %q", got, "my title")
	}
	if code := put(base+"../summary", `{"summary":"x"}`); code == http.StatusNoContent {
		t.Fatalf("path traversal id accepted")
	}
	if code := put("/api/agents/nope/sessions/"+id+"/summary", `{"summary":"x"}`); code != http.StatusNotFound {
		t.Fatalf("unknown agent: status %d, want 404", code)
	}
}

func TestHookSessionUpdatePublishes(t *testing.T) {
	p := &Plugin{hub: newHub()}
	ch := p.hub.subscribe(globalKey)
	p.hookSessionUpdate(nil, "s1")
	ev := <-ch
	if ev.Type != "session" || ev.Data.(map[string]any)["session"] != "s1" {
		t.Fatalf("got %+v, want session event for s1", ev)
	}
}

func TestHandleDeleteSession(t *testing.T) {
	s, ga := newTestServer(t)
	h := s.handler()
	if err := ga.Store.Save(&session.Session{ID: "sess-1"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	del := func(path string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
		return rec.Code
	}
	base := "/api/agents/" + ga.Name + "/sessions/"

	s.hub.setTurn("sess-1", "hi")
	if code := del(base + "sess-1"); code != http.StatusConflict {
		t.Fatalf("working session: status %d, want 409", code)
	}
	s.hub.clearTurn("sess-1")
	if code := del(base + "sess-1"); code != http.StatusNoContent {
		t.Fatalf("delete: status %d, want 204", code)
	}
	if metas, _ := ga.Store.List(); len(metas) != 0 {
		t.Fatalf("session still listed: %+v", metas)
	}
	if code := del("/api/agents/nope/sessions/sess-1"); code != http.StatusNotFound {
		t.Fatalf("unknown agent: status %d, want 404", code)
	}
}
