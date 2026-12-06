package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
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
func (c *noopChannel) Send(ctx context.Context, target string, msg gateway.OutboundMessage) error {
	return nil
}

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
	// load the config from a file so that config changes can be saved
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "gateway.json")
	if err := os.WriteFile(cfgPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, err = gateway.LoadConfig(cfgPath); err != nil {
		t.Fatal(err)
	}
	g, err := gateway.New(cfg, &gateway.Plugin{ChannelProviders: func() []gateway.ChannelProvider {
		return []gateway.ChannelProvider{noopChannelProvider{}}
	}})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	ga := g.Agents()[0]
	ga.Model = &fakeModel{reply: "ok"}
	s := &server{gw: g, hub: newHub(), notifyAgents: func() {}}
	s.watcher = newWatcher(s)
	return s, ga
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
				{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: fmt.Sprintf("msg %d", i)}}},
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

var subscribeSeq, listenSeq atomic.Int64

// nextSeq returns a listen sequence number newer than any before it.
func nextSeq() int64 { return listenSeq.Add(1) }

// subscribeTest subscribes a fresh connection to a single event name.
func subscribeTest(h *hub, name string) chan sseEvent {
	id := fmt.Sprintf("test-%d", subscribeSeq.Add(1))
	h.subscribeConn(id)
	c, _ := h.setConnEvents(id, nextSeq(), []string{name})
	return c.events
}

// recvEvent returns the next event of the given type on ch (skipping other
// types, such as the global sessions events), failing the test if none
// arrives.
func recvEvent(t *testing.T, ch chan sseEvent, typ string) sseEvent {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == typ {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a %q event", typ)
			return sseEvent{}
		}
	}
}

// eventData returns an event's payload map.
func eventData(t *testing.T, ev sseEvent) map[string]any {
	t.Helper()
	m, ok := ev.Data.(map[string]any)
	if !ok {
		t.Fatalf("event %s data = %T, want map", ev.Type, ev.Data)
	}
	return m
}

func noEvents(t *testing.T, ch chan sseEvent) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("got event %+v, want none", ev)
	default:
	}
}

func TestHubPublishSubscribe(t *testing.T) {
	h := newHub()
	ch := subscribeTest(h, "session:s1")
	h.publish("s1", sessionEvent("delta", map[string]any{"text": "hi"}))
	h.publish("s2", sessionEvent("delta", map[string]any{"text": "other"})) // different session: ignored
	ev := <-ch
	if d := eventData(t, ev); d["type"] != "delta" || d["text"] != "hi" {
		t.Fatalf("got %+v, want delta/hi", ev)
	}
	noEvents(t, ch)
}

func TestHubPublishDropsConnWhenFull(t *testing.T) {
	h := newHub()
	ch := subscribeTest(h, "session:s1")
	for i := 0; i < cap(ch); i++ {
		h.publish("s1", sessionEvent("delta", map[string]any{"text": i}))
	}
	done := make(chan struct{})
	go func() {
		h.publish("s1", sessionEvent("delta", map[string]any{"text": "overflow"}))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish blocked on a full subscriber buffer")
	}
}

func TestHubTurnLifecycleEvents(t *testing.T) {
	h := newHub()
	ch := subscribeTest(h, "session:s1")
	h.startTurn("s1", "t1", viewMessage{Role: "user", Text: "hello"}, turnBase{})
	d := eventData(t, <-ch)
	turn := d["turn"].(*turnState)
	if d["type"] != "turn" || turn.ID != "t1" || len(turn.Messages) != 1 || turn.Messages[0].Role != "user" || turn.Messages[0].Text != "hello" {
		t.Fatalf("turn event = %+v", d)
	}
	h.appendTurnText("s1", 1, "wor")
	h.appendTurnText("s1", 1, "ld")
	h.addTurnTool("s1", 1, viewTool{ID: "tc1", Name: "bash", Emoji: "💻", Input: "ls"})
	h.finishTurnTool("s1", "tc1", "ok", false)
	h.appendTurnText("s1", 2, "next")
	h.markAnswered("s1")

	d = eventData(t, <-ch)
	if d["type"] != "delta" || d["index"] != 1 || d["role"] != "assistant" || d["text"] != "wor" || d["turn"] != "t1" {
		t.Fatalf("first delta = %+v", d)
	}
	if d = eventData(t, <-ch); d["index"] != 1 || d["text"] != "ld" {
		t.Fatalf("second delta = %+v", d)
	}
	if d = eventData(t, <-ch); d["type"] != "tool-call" || d["index"] != 1 || d["tool"].(viewTool).ID != "tc1" {
		t.Fatalf("tool-call = %+v", d)
	}
	if d = eventData(t, <-ch); d["type"] != "tool-result" || d["index"] != 1 || d["id"] != "tc1" || d["output"] != "ok" || d["is_error"] != false {
		t.Fatalf("tool-result = %+v", d)
	}
	if d = eventData(t, <-ch); d["type"] != "delta" || d["index"] != 2 || d["text"] != "next" {
		t.Fatalf("step 2 delta = %+v", d)
	}
	if d = eventData(t, <-ch); d["type"] != "answer" {
		t.Fatalf("answer = %+v", d)
	}

	done := []viewMessage{{Role: "user", Text: "hello"}, {Role: "assistant", Text: "world"}}
	h.finishTurn("s1", done)
	d = eventData(t, <-ch)
	if d["type"] != "turn-done" || d["turn"] != "t1" || !reflect.DeepEqual(d["messages"], done) {
		t.Fatalf("turn-done = %+v", d)
	}
	if h.hasTurn("s1") {
		t.Fatal("turn still in progress after finishTurn")
	}
}

// An inserted user message goes after the step's assistant message, and the
// next step's text starts a new assistant message after it.
func TestHubTurnInsertedUser(t *testing.T) {
	h := newHub()
	ch := subscribeTest(h, "session:s1")
	h.startTurn("s1", "t1", viewMessage{Role: "user", Text: "hello"}, turnBase{})
	<-ch
	h.appendTurnText("s1", 1, "a")
	h.addTurnUser("s1", viewMessage{Role: "user", Text: "more"})
	h.appendTurnText("s1", 2, "b")
	<-ch
	if d := eventData(t, <-ch); d["type"] != "delta" || d["index"] != 2 || d["role"] != "user" || d["text"] != "more" {
		t.Fatalf("user delta = %+v", d)
	}
	if d := eventData(t, <-ch); d["index"] != 3 || d["role"] != "assistant" || d["text"] != "b" {
		t.Fatalf("step 2 delta = %+v", d)
	}
}

func TestHubSendTurnSnapshot(t *testing.T) {
	h := newHub()
	c := h.subscribeConn("c1")
	h.startTurn("s1", "t1", viewMessage{Role: "user", Text: "hello"}, turnBase{})
	h.appendTurnText("s1", 1, "world")
	h.addTurnTool("s1", 1, viewTool{ID: "tc1", Name: "bash"})
	h.finishTurnTool("s1", "tc1", "ok", true)
	h.appendTurnText("s1", 2, "next")

	ts, gen := h.sendTurn(c, "s1")
	got := eventData(t, <-c.events)["turn"].(*turnState)
	if got.ID != "t1" || len(got.Messages) != 3 || got.Messages[1].Text != "world" || got.Messages[2].Text != "next" {
		t.Fatalf("snapshot = %+v", got)
	}
	if tc := got.Messages[1].ToolCalls; len(tc) != 1 || tc[0].Output != "ok" || !tc[0].IsError {
		t.Fatalf("snapshot tools = %+v", tc)
	}
	// the snapshot is a copy: later mutations must not leak into it
	h.appendTurnText("s1", 1, " more")
	if ts.Messages[1].Text != "world" || got.Messages[1].Text != "world" {
		t.Fatalf("snapshot mutated: %q", ts.Messages[1].Text)
	}
	if gen == 0 {
		t.Fatal("generation not advanced by startTurn")
	}
}

func TestHubSendTurnWithoutTurnIsNull(t *testing.T) {
	h := newHub()
	c := h.subscribeConn("c1")
	if ts, _ := h.sendTurn(c, "s1"); ts != nil {
		t.Fatalf("got turn %+v, want nil", ts)
	}
	if d := eventData(t, <-c.events); d["type"] != "turn" || d["turn"] != nil {
		t.Fatalf("got %+v, want turn event with null turn", d)
	}
	h.startTurn("s1", "t1", viewMessage{Role: "user", Text: "hi"}, turnBase{})
	h.finishTurn("s1", nil)
	h.sendTurn(c, "s1")
	for ev := range c.events {
		if d := eventData(t, ev); d["type"] == "turn" && d["turn"] == nil {
			return
		}
		if len(c.events) == 0 {
			break
		}
	}
	t.Fatal("no null turn event after the turn finished")
}

func TestHubTurnMutationsWithoutTurnAreNoOps(t *testing.T) {
	h := newHub()
	ch := subscribeTest(h, "session:s1")
	h.appendTurnText("s1", 1, "x")
	h.addTurnTool("s1", 1, viewTool{ID: "t1"})
	h.finishTurnTool("s1", "t1", "out", false)
	h.markAnswered("s1")
	h.finishTurn("s1", nil)
	noEvents(t, ch)
}

func TestHubSendIfGen(t *testing.T) {
	h := newHub()
	c := h.subscribeConn("c1")
	_, gen := h.sendTurn(c, "s1")
	<-c.events
	ev := sessionEvent("history", nil)
	if !h.sendIfGen(c, "s1", gen, ev) {
		t.Fatal("sendIfGen refused with an unchanged generation")
	}
	<-c.events
	h.startTurn("s1", "t1", viewMessage{Role: "user", Text: "hi"}, turnBase{})
	if h.sendIfGen(c, "s1", gen, ev) {
		t.Fatal("sendIfGen sent although a turn started")
	}
	_, gen = h.sendTurn(c, "s1")
	h.finishTurn("s1", nil)
	if h.sendIfGen(c, "s1", gen, ev) {
		t.Fatal("sendIfGen sent although the turn ended")
	}
}

func TestHubConnGlobalEventsAlwaysDelivered(t *testing.T) {
	h := newHub()
	ch := h.subscribeConn("c1").events
	// received before any listen request
	h.publish(globalKey, sseEvent{Type: "sessions", Data: 1})
	if ev := <-ch; ev.Type != "sessions" {
		t.Fatalf("got %+v, want sessions", ev)
	}
	// and kept when the listen set omits them
	h.setConnEvents("c1", nextSeq(), []string{"session:s1"})
	h.publish(globalKey, sseEvent{Type: "sessions", Data: 2})
	if ev := <-ch; ev.Type != "sessions" {
		t.Fatalf("got %+v, want sessions", ev)
	}
}

func TestHubDropsConnWhenBufferFull(t *testing.T) {
	h := newHub()
	c := h.subscribeConn("c1")
	c2 := h.subscribeConn("c2")
	for i := 0; i < cap(c.events); i++ {
		h.publish(globalKey, sseEvent{Type: "sessions", Data: i})
		<-c2.events
	}
	select {
	case <-c.dead:
		t.Fatal("conn dropped before its buffer overflowed")
	default:
	}
	h.publish(globalKey, sseEvent{Type: "sessions", Data: "overflow"})
	select {
	case <-c.dead:
	default:
		t.Fatal("conn not dropped after its buffer overflowed")
	}
	// the dropped conn cannot be re-subscribed; only c2 still receives
	if got, _ := h.setConnEvents("c1", nextSeq(), []string{"session:s1"}); got != nil {
		t.Fatal("setConnEvents on a dropped connection succeeded")
	}
	if n := len(h.subs["sessions"]); n != 1 {
		t.Fatalf("got %d subscribers left, want 1", n)
	}
	h.unsubscribeConn("c1")
}

func TestHubSetConnEventsReportsNewNames(t *testing.T) {
	h := newHub()
	h.subscribeConn("c1")
	c, added := h.setConnEvents("c1", nextSeq(), []string{"session:s1", "session:s2", "other"})
	if c == nil {
		t.Fatal("setConnEvents on a live connection failed")
	}
	slices.Sort(added)
	if !slices.Equal(added, []string{"other", "session:s1", "session:s2"}) {
		t.Fatalf("added = %v, want [other session:s1 session:s2]", added)
	}
	// unchanged names are not new
	if _, added = h.setConnEvents("c1", nextSeq(), []string{"session:s1", "session:s3"}); !slices.Equal(added, []string{"session:s3"}) {
		t.Fatalf("added = %v, want [session:s3]", added)
	}
	// dropping and re-adding reports it again
	h.setConnEvents("c1", nextSeq(), nil)
	if _, added = h.setConnEvents("c1", nextSeq(), []string{"session:s1"}); !slices.Equal(added, []string{"session:s1"}) {
		t.Fatalf("added = %v, want [session:s1]", added)
	}
	// and a dropped name stops receiving
	h.setConnEvents("c1", nextSeq(), nil)
	h.publish("s1", sessionEvent("delta", nil))
	noEvents(t, h.conns["c1"].events)
	if got, _ := h.setConnEvents("nope", nextSeq(), []string{"x"}); got != nil {
		t.Fatal("setConnEvents on an unknown connection succeeded")
	}
}

func TestHubSetConnEventsIgnoresStaleRequests(t *testing.T) {
	h := newHub()
	h.subscribeConn("c1")
	if _, added := h.setConnEvents("c1", 5, []string{"session:s1"}); !slices.Equal(added, []string{"session:s1"}) {
		t.Fatalf("added = %v, want [session:s1]", added)
	}
	// an older request arriving late must not undo the newer one
	for _, seq := range []int64{4, 5} {
		c, added := h.setConnEvents("c1", seq, []string{"session:s2"})
		if c == nil || len(added) != 0 {
			t.Fatalf("seq %d: got conn=%v added=%v, want the request ignored", seq, c != nil, added)
		}
	}
	if _, ok := h.connEvents["c1"]["session:s1"]; !ok {
		t.Fatalf("subscriptions = %v, want session:s1 kept", h.connEvents["c1"])
	}
	if _, ok := h.connEvents["c1"]["session:s2"]; ok {
		t.Fatal("stale request was applied")
	}
	if _, added := h.setConnEvents("c1", 6, []string{"session:s2"}); !slices.Equal(added, []string{"session:s2"}) {
		t.Fatalf("added = %v, want [session:s2]", added)
	}
}

func TestHubUnsubscribeConn(t *testing.T) {
	h := newHub()
	ch := h.subscribeConn("c1").events
	h.setConnEvents("c1", nextSeq(), []string{"session:s1"})
	h.unsubscribeConn("c1")
	h.publish("s1", sessionEvent("delta", nil))
	h.publish(globalKey, sseEvent{Type: "sessions"})
	if len(ch) != 0 {
		t.Fatalf("got %d events after unsubscribe, want 0", len(ch))
	}
	if len(h.subs) != 0 || len(h.conns) != 0 || len(h.connEvents) != 0 {
		t.Fatalf("hub leaked state: subs=%d conns=%d connEvents=%d", len(h.subs), len(h.conns), len(h.connEvents))
	}
}

func TestHandleStreamListenValidation(t *testing.T) {
	s, _ := newTestServer(t)
	s.hub.subscribeConn("c1")
	post := func(body string) int {
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/stream", strings.NewReader(body)))
		return rec.Code
	}
	if code := post(`{"names":["a"]}`); code != http.StatusBadRequest {
		t.Fatalf("missing id: got %d, want 400", code)
	}
	if code := post(`{"id":"c1","names":["a"]}`); code != http.StatusBadRequest {
		t.Fatalf("missing seq: got %d, want 400", code)
	}
	if code := post(`{"id":"nope","seq":1,"names":["a"]}`); code != http.StatusNotFound {
		t.Fatalf("unknown id: got %d, want 404", code)
	}
	names := make([]string, maxListenNames+1)
	for i := range names {
		names[i] = fmt.Sprintf("n%d", i)
	}
	b, _ := json.Marshal(map[string]any{"id": "c1", "seq": 1, "names": names})
	if code := post(string(b)); code != http.StatusBadRequest {
		t.Fatalf("too many names: got %d, want 400", code)
	}
	long := strings.Repeat("x", maxListenNameLen+1)
	if code := post(`{"id":"c1","seq":1,"names":["` + long + `"]}`); code != http.StatusBadRequest {
		t.Fatalf("long name: got %d, want 400", code)
	}
	if code := post(`{"id":"c1","seq":1,"names":["s1:delta"]}`); code != http.StatusOK {
		t.Fatalf("valid: got %d, want 200", code)
	}
}

func TestAgentsView(t *testing.T) {
	s, ga := newTestServer(t)
	seedPages(t, ga, "sess-1", 1)
	s.hub.startTurn(sessionKey("test-agent", "sess-1"), "t1", viewMessage{Role: "user", Text: "hi"}, turnBase{})
	out := s.agentsView()
	if len(out) != 1 {
		t.Fatalf("got %d agents, want 1", len(out))
	}
	if out[0].Name != "test-agent" {
		t.Fatalf("got agent name %v", out[0].Name)
	}
	if len(out[0].Sessions) != 1 {
		t.Fatalf("got %d sessions, want 1", len(out[0].Sessions))
	}
	if got := out[0].Sessions[0]; got.ID != "sess-1" || !got.Working {
		t.Fatalf("got session %+v, want sess-1 working", got)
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

func TestHandleSetAgentConfig(t *testing.T) {
	s, ga := newTestServer(t)
	put := func(body string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPut, "/api/agents/test-agent/config", strings.NewReader(body)))
		return res
	}

	loamPath := t.TempDir()
	res := put(`{"model":"p/m","max_steps":3,"workspace":"` + ga.Workspace + `","loam_path":"` + loamPath + `"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body.String())
	}
	var out agentInfo
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.MaxSteps != 3 || out.LoamPath != loamPath || out.Config.LoamPath != loamPath {
		t.Fatalf("got %+v", out)
	}
	if len(out.Models) != 1 || out.Models[0].Selector != "p/m" {
		t.Fatalf("models: %+v", out.Models)
	}

	if now := s.gw.Agents()[0]; now == ga || now.LoamPath != loamPath {
		t.Fatalf("agent not replaced: %+v", now)
	}

	if res := put(`{"model":"p/nope","workspace":"/w"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("unknown model: got %d, want 400", res.Code)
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
		SessionID: "sess-2",
		ID:        "page-1",
		Messages: agent.Messages{
			{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "a"}}},
			{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "b"}}},
			{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "c"}}},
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
	p := &session.Page{
		SessionID: "sess-1",
		ID:        "page-1",
		Messages: agent.Messages{
			{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "run it"}}},
			{Role: agent.RoleAssistant, Content: []agent.Part{
				{Type: agent.PartReasoning, Text: "let me look"},
				{Type: agent.PartToolCall, ToolCallID: "tc1", ToolName: "exec", ToolEmoji: "⚡️", ToolInput: json.RawMessage(`{"cmd":"ls"}`)},
			}},
			{Role: agent.RoleTool, Content: []agent.Part{
				{Type: agent.PartToolResult, ToolCallID: "tc1", ToolOutput: "file.txt"},
			}},
			{Role: agent.RoleAssistant, Content: []agent.Part{{Type: agent.PartText, Text: "done"}}},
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
	// the history leaves out the thinking and the tool's input and output
	tool := tools[0].(map[string]any)
	if tool["name"] != "exec" || tool["emoji"] != "⚡️" || tool["is_error"] != false || tool["input"] != nil || tool["output"] != nil {
		t.Fatalf("got tool %v", tool)
	}
	if assistant["thinking"] != nil || assistant["has_thinking"] != true {
		t.Fatalf("got assistant %v", assistant)
	}
	detail := assistant["detail"].(map[string]any)
	if detail["page"] != "page-1" || detail["index"] != float64(1) {
		t.Fatalf("got detail %v", detail)
	}
	final := msgs[2].(map[string]any)
	if final["text"] != "done" || final["detail"] != nil {
		t.Fatalf("got final message %v", final)
	}

	// and the message endpoint gives them back
	full := getJSON(t, s.handler(), "/api/agents/test-agent/sessions/sess-1/pages/page-1/messages/1")
	tool = full["tool_calls"].([]any)[0].(map[string]any)
	if full["thinking"] != "let me look" || tool["output"] != "file.txt" || tool["input"] != "{\n  \"cmd\": \"ls\"\n}" {
		t.Fatalf("got full message %v", full)
	}
	for path, want := range map[string]int{
		"/api/agents/test-agent/sessions/sess-1/pages/page-1/messages/3":      http.StatusNotFound,
		"/api/agents/test-agent/sessions/sess-1/pages/page-1/messages/x":      http.StatusBadRequest,
		"/api/agents/test-agent/sessions/sess-1/pages/nope/messages/0":        http.StatusNotFound,
		"/api/agents/test-agent/sessions/sess-1/pages/..%2Fsess-1/messages/0": http.StatusBadRequest,
	} {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != want {
			t.Errorf("GET %s: got %d, want %d", path, res.Code, want)
		}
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

	// Images must have been uploaded.
	res = httptest.NewRecorder()
	s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/sessions/sess-1/messages", strings.NewReader(`{"images":["/etc/a.png"]}`)))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("image outside media: got %d, want 400", res.Code)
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

func TestHandleUpload(t *testing.T) {
	s, ga := newTestServer(t)
	upload := func(name string, body []byte) (int, string) {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/media?name="+url.QueryEscape(name), bytes.NewReader(body)))
		var out struct{ Path string }
		json.Unmarshal(res.Body.Bytes(), &out)
		return res.Code, out.Path
	}
	var png bytes.Buffer
	if err := pngEncode(&png); err != nil {
		t.Fatal(err)
	}

	code, p1 := upload("../x.png", png.Bytes())
	if code != http.StatusCreated {
		t.Fatalf("upload: got %d", code)
	}
	dir, _ := filepath.Abs(filepath.Join(ga.LoamPath, "media"))
	if filepath.Dir(p1) != dir || !strings.HasSuffix(p1, "-x.png") {
		t.Fatalf("path = %s, want x.png in %s", p1, dir)
	}
	if _, p2 := upload("x.png", png.Bytes()); p2 == p1 {
		t.Fatalf("second upload reused %s", p1)
	}
	_, txt := upload("notes.txt", []byte("hello"))

	send := func(body any) int {
		b, _ := json.Marshal(body)
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/sessions/sess-1/insert", bytes.NewReader(b)))
		return res.Code
	}
	if code := send(map[string]any{"images": []string{txt}}); code != http.StatusBadRequest {
		t.Fatalf("non-image as image: got %d, want 400", code)
	}
	// a valid image passes validation and only fails for lack of a turn
	if code := send(map[string]any{"images": []string{p1}}); code != http.StatusConflict {
		t.Fatalf("image insert: got %d, want 409", code)
	}
}

func TestHandleMedia(t *testing.T) {
	s, ga := newTestServer(t)
	dir := filepath.Join(ga.LoamPath, "media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, _ = filepath.Abs(dir)
	os.WriteFile(filepath.Join(dir, "a.png"), []byte("img"), 0o644)
	os.WriteFile(filepath.Join(dir, "page.html"), []byte("<script></script>"), 0o644)
	outside := filepath.Join(ga.LoamPath, "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o644)
	os.Symlink(outside, filepath.Join(dir, "link.txt"))

	get := func(p string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/agents/test-agent/media?path="+url.QueryEscape(p), nil))
		return res
	}
	if res := get(filepath.Join(dir, "a.png")); res.Code != http.StatusOK || res.Body.String() != "img" || res.Header().Get("Content-Disposition") != "" {
		t.Fatalf("image: %d %q %v", res.Code, res.Body.String(), res.Header())
	}
	if res := get(filepath.Join(dir, "page.html")); res.Code != http.StatusOK || !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("non-image must download: %d %v", res.Code, res.Header())
	}
	for _, p := range []string{outside, filepath.Join(dir, "..", "secret.txt"), "a.png", dir} {
		if res := get(p); res.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d, want 400", p, res.Code)
		}
	}
	if res := get(filepath.Join(dir, "link.txt")); res.Code == http.StatusOK {
		t.Fatalf("symlink out of media was served: %q", res.Body.String())
	}
}

func TestRenderMessagesShownFile(t *testing.T) {
	msgs := agent.Messages{
		{Role: agent.RoleAssistant, Content: []agent.Part{
			{Type: agent.PartToolCall, ToolCallID: "tc1", ToolName: "show_to_user"},
			{Type: agent.PartToolCall, ToolCallID: "tc2", ToolName: "show_to_user"},
		}},
		{Role: agent.RoleTool, Content: []agent.Part{
			{Type: agent.PartToolResult, ToolCallID: "tc1", ToolOutput: "shown to the user: /m/a.png"},
			{Type: agent.PartToolResult, ToolCallID: "tc2", ToolOutput: "error: missing"},
		}},
	}
	tools := renderMessages(msgs)[0].ToolCalls
	if sh := tools[0].Shown; sh == nil || sh.Path != "/m/a.png" || !sh.Image {
		t.Fatalf("shown = %+v", sh)
	}
	if tools[1].Shown != nil {
		t.Fatalf("failed call shown %+v", tools[1].Shown)
	}
}

func pngEncode(w io.Writer) error {
	return png.Encode(w, image.NewRGBA(image.Rect(0, 0, 2, 2)))
}

func TestHandleCancelTurn(t *testing.T) {
	s, _ := newTestServer(t)
	post := func(path string) int {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, path, nil))
		return res.Code
	}
	if code := post("/api/agents/test-agent/sessions/sess-1/cancel"); code != http.StatusConflict {
		t.Fatalf("no turn running: got %d, want 409", code)
	}
	if code := post("/api/agents/nope/sessions/sess-1/cancel"); code != http.StatusNotFound {
		t.Fatalf("unknown agent: got %d, want 404", code)
	}
}

func TestHandleInsertInput(t *testing.T) {
	s, _ := newTestServer(t)
	post := func(body string) int {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/api/agents/test-agent/sessions/sess-1/insert", strings.NewReader(body)))
		return res.Code
	}
	if code := post(`{"content":" "}`); code != http.StatusBadRequest {
		t.Fatalf("empty content: got %d, want 400", code)
	}
	if code := post(`{"content":"hi"}`); code != http.StatusConflict {
		t.Fatalf("no turn running: got %d, want 409", code)
	}
}

func TestHandleStreamSSE(t *testing.T) {
	s, _ := newTestServer(t)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/stream", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer res.Body.Close()

	sc := bufio.NewScanner(res.Body)
	// readEvent returns the next event's name and payload, skipping blank
	// and retry lines.
	readEvent := func() (string, json.RawMessage) {
		t.Helper()
		for {
			waitFor(t, 2*time.Second, func() bool { return sc.Scan() })
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var ev struct {
				Event string          `json:"event"`
				Data  json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
				t.Fatalf("bad event line %q: %v", line, err)
			}
			return ev.Event, ev.Data
		}
	}

	name, data := readEvent()
	if name != "id" {
		t.Fatalf("first event %q, want id", name)
	}
	var connID string
	if err := json.Unmarshal(data, &connID); err != nil || connID == "" {
		t.Fatalf("id data %s: %v", data, err)
	}
	// the session list arrives right after connecting
	name, data = readEvent()
	if name != "sessions" || !strings.Contains(string(data), `"name":"test-agent"`) {
		t.Fatalf("got %q %s, want sessions listing test-agent", name, data)
	}

	// subscribe this connection to sess-1: it gets the current turn (none)
	// and the history (empty, nothing is persisted)
	listen := httptest.NewRequest(http.MethodPost, "/api/stream", strings.NewReader(`{"id":"`+connID+`","seq":1,"names":["session:sess-1"]}`))
	listen.Header.Set("Content-Type", "application/json")
	lres := httptest.NewRecorder()
	s.handler().ServeHTTP(lres, listen)
	if lres.Code != http.StatusOK {
		t.Fatalf("POST stream listen: got %d, want 200: %s", lres.Code, lres.Body.String())
	}
	name, data = readEvent()
	if name != "session:sess-1" || !strings.Contains(string(data), `"type":"turn"`) || !strings.Contains(string(data), `"turn":null`) {
		t.Fatalf("got %q %s, want a turn event with no turn", name, data)
	}
	name, data = readEvent()
	if name != "session:sess-1" || !strings.Contains(string(data), `"type":"history"`) {
		t.Fatalf("got %q %s, want a history event", name, data)
	}

	s.hub.publish("sess-1", sessionEvent("delta", map[string]any{"text": "hi"}))
	name, data = readEvent()
	if name != "session:sess-1" || !strings.Contains(string(data), `"type":"delta"`) || !strings.Contains(string(data), `"text":"hi"`) {
		t.Fatalf("got %q %s, want a delta with text hi", name, data)
	}
}

func TestSendHistoryExcludesRunningTurn(t *testing.T) {
	s, ga := newTestServer(t)
	ids := seedPages(t, ga, "sess-1", 2) // two pages, one user message each
	c := s.hub.subscribeConn("c1")
	key := sessionKey(ga.Name, "sess-1")
	s.hub.setConnEvents("c1", nextSeq(), []string{sessionEventPrefix + key})

	// no turn: the whole persisted history, after a null turn
	s.sendHistory(c, key)
	if d := eventData(t, recvEvent(t, c.events, "turn")); d["turn"] != nil {
		t.Fatalf("turn = %v, want nil", d["turn"])
	}
	d := eventData(t, recvEvent(t, c.events, "history"))
	if n := len(d["pages"].([]historyPage)); n != 2 {
		t.Fatalf("got %d pages, want 2", n)
	}

	// a turn started when the history ended at the first page: the running
	// turn's persisted messages (here the second page) are left out
	s.hub.startTurn(key, "t1", viewMessage{Role: "user", Text: "hi"}, turnBase{Page: ids[0], Count: 1})
	s.sendHistory(c, key)
	if d := eventData(t, recvEvent(t, c.events, "turn")); d["turn"] == nil {
		t.Fatal("turn = nil, want the running turn")
	}
	d = eventData(t, recvEvent(t, c.events, "history"))
	pages := d["pages"].([]historyPage)
	if len(pages) != 1 || pages[0].ID != ids[0] {
		t.Fatalf("got pages %+v, want only %s", pages, ids[0])
	}
}

func TestStreamPluginPublishesTurn(t *testing.T) {
	s, ga := newTestServer(t)
	id := "sess-1"
	if err := ga.Store.Save(&session.Session{ID: id}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p := &Plugin{hub: s.hub, srv: s}
	sp := p.newStreamPlugin(ga)
	ch := subscribeTest(p.hub, sessionEventPrefix+sessionKey(ga.Name, id)) // also receives sessions
	ctx := agent.NewContext(gateway.WithChannelContext(context.Background(), "", id))
	user := agent.Message{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "hi"}}}
	req := &agent.TurnRequest{ID: "turn-1", RequestMessage: user}

	sp.HookBeforeChat(ctx, req)
	d := eventData(t, recvEvent(t, ch, "turn"))
	if turn := d["turn"].(*turnState); turn.ID != "turn-1" || turn.Messages[0].Text != "hi" {
		t.Fatalf("turn event = %+v", turn)
	}
	ev := recvEvent(t, ch, "sessions")
	if !sessionWorking(ev.Data.([]agentView), id) {
		t.Fatalf("got %+v, want sessions with %s working", ev, id)
	}

	sp.HookStepDelta(ctx, 1, "", "hello")
	if d := eventData(t, recvEvent(t, ch, "delta")); d["text"] != "hello" || d["index"] != 1 {
		t.Fatalf("delta = %+v", d)
	}

	reply := agent.Message{Role: agent.RoleAssistant, Content: []agent.Part{{Type: agent.PartText, Text: "hello"}}}
	result := &agent.TurnResult{ID: "turn-1", ResponseMessages: agent.Messages{reply}}
	sp.HookAfterChat(ctx, req, result)
	done := eventData(t, recvEvent(t, ch, "turn-done"))
	if done["turn"] != "turn-1" {
		t.Fatalf("done turn = %v, want turn-1", done["turn"])
	}
	// done carries exactly what the history API renders for the persisted turn
	want := renderMessages(agent.Messages{user, reply})
	if !reflect.DeepEqual(done["messages"], want) {
		t.Fatalf("done messages = %+v, want %+v", done["messages"], want)
	}
	ev = recvEvent(t, ch, "sessions")
	if sessionWorking(ev.Data.([]agentView), id) {
		t.Fatalf("got %+v, want sessions with %s idle", ev, id)
	}
}

func sessionWorking(agents []agentView, id string) bool {
	for _, a := range agents {
		for _, s := range a.Sessions {
			if s.ID == id {
				return s.Working
			}
		}
	}
	return false
}

func TestRenderMessagesFoldsToolResults(t *testing.T) {
	msgs := agent.Messages{
		{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "run it"}}},
		{Role: agent.RoleAssistant, Content: []agent.Part{
			{Type: agent.PartToolCall, ToolCallID: "tc1", ToolName: "exec", ToolEmoji: "⚡️", ToolInput: json.RawMessage(`{"cmd":"ls"}`)},
		}},
		{Role: agent.RoleTool, Content: []agent.Part{
			{Type: agent.PartToolResult, ToolCallID: "tc1", ToolOutput: "error: boom"},
		}},
		{Role: agent.RoleAssistant, Content: []agent.Part{{Type: agent.PartText, Text: "sorry"}}},
	}
	out := renderMessages(msgs)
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

func TestRenderMessagesKeepsAttachments(t *testing.T) {
	msgs := agent.Messages{
		{Role: agent.RoleUser, Content: []agent.Part{
			{Type: agent.PartText, Text: "look"},
			{Type: agent.PartImage, URL: "data:image/png;base64,AAAA"},
			{Type: agent.PartImage, URL: "data:image/png;base64,CCCC", Path: "/m/b.png"},
			{Type: agent.PartFile, MediaType: "application/pdf", URL: "data:application/pdf;base64,BBBB"},
		}},
	}
	out := renderMessages(msgs)
	if len(out) != 1 || out[0].Text != "look" {
		t.Fatalf("got %+v", out)
	}
	if len(out[0].Images) != 2 || out[0].Images[0].URL != "data:image/png;base64,AAAA" || out[0].Images[1].Path != "/m/b.png" {
		t.Fatalf("got images %v", out[0].Images)
	}
	if len(out[0].Files) != 1 || out[0].Files[0].MediaType != "application/pdf" {
		t.Fatalf("got files %+v", out[0].Files)
	}
}

func TestRenderMessagesKeepsThinking(t *testing.T) {
	msgs := agent.Messages{
		{Role: agent.RoleAssistant, Content: []agent.Part{
			{Type: agent.PartReasoning, Text: "let me look"},
			{Type: agent.PartToolCall, ToolCallID: "tc1", ToolName: "exec"},
		}},
		{Role: agent.RoleAssistant, Content: []agent.Part{{Type: agent.PartReasoning, Text: "only thought"}}},
	}
	out := renderMessages(msgs)
	if len(out) != 2 || out[0].Thinking != "let me look" || out[1].Thinking != "only thought" {
		t.Fatalf("expected each message's thinking, got %+v", out)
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
	req := &agent.TurnRequest{RequestMessage: agent.Message{Role: agent.RoleUser, Content: []agent.Part{{Type: agent.PartText, Text: "hi"}}}}

	// Internal message: Target is the session ID.
	ctx := agent.NewContext(gateway.WithChannelContext(context.Background(), "", id))
	sp.HookBeforeChat(ctx, req)
	if ts := p.hub.turns[sessionKey(ga.Name, id)]; ts == nil || len(ts.Messages) == 0 || ts.Messages[0].Text != "hi" {
		t.Fatalf("internal: turn not recorded under %q: %+v", id, p.hub.turns)
	}

	// Channel message: (channel, target) resolves to the session ID.
	ctx = agent.NewContext(gateway.WithChannelContext(context.Background(), "c", "alice"))
	sp.HookBeforeChat(ctx, req)
	if ts := p.hub.turns[sessionKey(ga.Name, id)]; ts == nil {
		t.Fatalf("channel: turn not recorded under %q: %+v", id, p.hub.turns)
	}

	// Unknown (channel, target): no turn is recorded under a real session.
	ctx = agent.NewContext(gateway.WithChannelContext(context.Background(), "c", "nobody"))
	sp.HookBeforeChat(ctx, req)
	for sid := range p.hub.turns {
		if sid != sessionKey(ga.Name, "") && sid != sessionKey(ga.Name, id) {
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

func TestSessionsEventsAreDebounced(t *testing.T) {
	s, ga := newTestServer(t)
	if err := ga.Store.Save(&session.Session{ID: "s1"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	p := &Plugin{hub: s.hub, srv: s}
	ch := subscribeTest(p.hub, "unused")
	for i := 0; i < 5; i++ {
		p.hookSessionUpdate(nil, "s1")
	}
	recvEvent(t, ch, "sessions")
	time.Sleep(3 * sessionsDebounce)
	if len(ch) != 0 {
		t.Fatalf("got %d extra events, want the updates coalesced into one", len(ch))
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

	s.hub.startTurn(sessionKey("test-agent", "sess-1"), "t1", viewMessage{Role: "user", Text: "hi"}, turnBase{})
	if code := del(base + "sess-1"); code != http.StatusConflict {
		t.Fatalf("working session: status %d, want 409", code)
	}
	s.hub.finishTurn(sessionKey("test-agent", "sess-1"), nil)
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

func TestHandleCreateAndDeleteAgent(t *testing.T) {
	s, _ := newTestServer(t)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
		return res
	}
	home := t.TempDir()
	t.Setenv("HOME", home)

	res := do(http.MethodPost, "/api/agents", "")
	if res.Code != http.StatusCreated {
		t.Fatalf("create: got %d: %s", res.Code, res.Body.String())
	}
	var created agentInfo
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Name != newAgentName || created.Config.Model != "p/m" ||
		created.Workspace != filepath.Join(home, ".loam", "workspace", created.ID) {
		t.Fatalf("created: %+v", created)
	}

	// the name changes without the key changing
	res = do(http.MethodPut, "/api/agents/"+created.ID+"/config", `{"name":" Helper ","model":"p/m","workspace":"`+created.Workspace+`"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("rename: got %d: %s", res.Code, res.Body.String())
	}
	var renamed agentInfo
	if err := json.Unmarshal(res.Body.Bytes(), &renamed); err != nil {
		t.Fatal(err)
	}
	if renamed.ID != created.ID || renamed.Name != "Helper" || renamed.Config.Name != "Helper" {
		t.Fatalf("renamed: %+v", renamed)
	}

	res = do(http.MethodGet, "/api/agents", "")
	var list struct {
		Agents []agentSummary `json:"agents"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Agents) != 2 || list.Agents[0].ID != created.ID || list.Agents[0].Name != "Helper" || list.Agents[0].Model != "p/m" {
		t.Fatalf("list: %+v", list)
	}
	if view := s.agentsView(); len(view) != 2 || view[0].ID != created.ID || view[0].Name != "Helper" {
		t.Fatalf("agents view: %+v", view)
	}

	if res := do(http.MethodDelete, "/api/agents/"+created.ID, ""); res.Code != http.StatusNoContent {
		t.Fatalf("delete: got %d: %s", res.Code, res.Body.String())
	}
	if res := do(http.MethodDelete, "/api/agents/"+created.ID, ""); res.Code != http.StatusNotFound {
		t.Fatalf("delete again: got %d, want 404", res.Code)
	}
	if len(s.gw.Agents()) != 1 {
		t.Fatalf("agents: %d, want 1", len(s.gw.Agents()))
	}
}

func TestHandleProviders(t *testing.T) {
	s, _ := newTestServer(t)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		s.handler().ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
		return res
	}

	res := do(http.MethodPut, "/api/providers/q", `{"type":"anthropic","api_key":"secret","models":[{"name":"big","id":"claude-big","context_window":5000,"temperature":0.5}]}`)
	if res.Code != http.StatusOK {
		t.Fatalf("add: got %d: %s", res.Code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), "secret") {
		t.Fatalf("response leaks the API key: %s", res.Body.String())
	}
	// no api_key in the body keeps the saved one
	res = do(http.MethodPut, "/api/providers/q", `{"type":"anthropic","response_timeout":900,"idle_timeout":120,"models":[{"name":"big","id":"claude-big2","max_images":6}]}`)
	if res.Code != http.StatusOK {
		t.Fatalf("update: got %d: %s", res.Code, res.Body.String())
	}
	q := s.gw.Providers()["q"]
	if q.ResponseTimeout != 900 || q.IdleTimeout != 120 {
		t.Fatalf("timeouts not saved: %+v", q)
	}
	if q.Models["big"].MaxImages != 6 {
		t.Fatalf("max_images not saved: %+v", q.Models["big"])
	}
	var view providerView
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil || view.ResponseTimeout != 900 || view.IdleTimeout != 120 || view.Models[0].MaxImages != 6 {
		t.Fatalf("returned provider: %+v, %v", view, err)
	}
	if res := do(http.MethodPut, "/api/providers/q", `{"type":"anthropic","response_timeout":-1,"models":[]}`); res.Code != http.StatusBadRequest {
		t.Fatalf("negative timeout: got %d, want 400", res.Code)
	}
	if q.APIKey != "secret" || q.Models["big"].ID != "claude-big2" || q.Models["big"].Temperature != nil {
		t.Fatalf("saved provider: %+v", q)
	}

	if res := do(http.MethodPost, "/api/providers", `{"name":" fresh "}`); res.Code != http.StatusCreated {
		t.Fatalf("create: got %d: %s", res.Code, res.Body.String())
	}
	if fresh, ok := s.gw.Providers()["fresh"]; !ok || fresh.Type != providerTypes[0] || len(fresh.Models) != 0 {
		t.Fatalf("created provider: %+v", fresh)
	}
	if res := do(http.MethodPost, "/api/providers", `{"name":"fresh"}`); res.Code != http.StatusConflict {
		t.Fatalf("create existing: got %d, want 409", res.Code)
	}
	if res := do(http.MethodPost, "/api/providers", `{"name":"a/b"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("create with a bad name: got %d, want 400", res.Code)
	}
	if res := do(http.MethodDelete, "/api/providers/fresh", ""); res.Code != http.StatusNoContent {
		t.Fatalf("delete created: got %d", res.Code)
	}

	res = do(http.MethodGet, "/api/providers", "")
	var list struct {
		Providers              []providerView `json:"providers"`
		Types                  []string       `json:"types"`
		DefaultResponseTimeout int            `json:"default_response_timeout"`
		DefaultIdleTimeout     int            `json:"default_idle_timeout"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.DefaultResponseTimeout != 600 || list.DefaultIdleTimeout != 300 {
		t.Fatalf("default timeouts: %+v", list)
	}
	if len(list.Providers) != 2 || list.Providers[1].Name != "q" || !list.Providers[1].HasAPIKey || len(list.Types) == 0 {
		t.Fatalf("list: %+v", list)
	}
	if strings.Contains(res.Body.String(), "secret") {
		t.Fatalf("list leaks the API key: %s", res.Body.String())
	}

	for name, body := range map[string]string{
		"bad type":         `{"type":"nope"}`,
		"duplicate model":  `{"type":"anthropic","models":[{"name":"a","id":"x"},{"name":"a","id":"y"}]}`,
		"model without id": `{"type":"anthropic","models":[{"name":"a"}]}`,
		"negative images":  `{"type":"anthropic","models":[{"name":"a","id":"x","max_images":-1}]}`,
	} {
		if res := do(http.MethodPut, "/api/providers/r", body); res.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d, want 400", name, res.Code)
		}
	}
	// the model the agent uses cannot go away
	if res := do(http.MethodPut, "/api/providers/p", `{"type":"openai-compat","base_url":"http://127.0.0.1:0","models":[]}`); res.Code != http.StatusBadRequest {
		t.Fatalf("dropping a model in use: got %d, want 400", res.Code)
	}

	if res := do(http.MethodDelete, "/api/providers/p", ""); res.Code != http.StatusConflict {
		t.Fatalf("delete in use: got %d, want 409", res.Code)
	}
	if res := do(http.MethodDelete, "/api/providers/q", ""); res.Code != http.StatusNoContent {
		t.Fatalf("delete: got %d: %s", res.Code, res.Body.String())
	}
	if res := do(http.MethodDelete, "/api/providers/q", ""); res.Code != http.StatusNotFound {
		t.Fatalf("delete again: got %d, want 404", res.Code)
	}
}
