package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/plugins/session"
	"github.com/zendev-sh/goai/provider"
)

// syncBuffer is a bytes.Buffer safe for concurrent Write (from replyTo's
// goroutine) and String (from the test goroutine polling for output).
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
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

// newTestGatewayAgent builds a minimal *Agent (bypassing GatewayConfig/
// newGatewayAgent entirely) so agent/scheduler tests don't need a real
// provider config - just a fake model and a scratch workspace. The test ends
// only after the agent's turns do, since they save to the workspace after
// replying.
func newTestGatewayAgent(t *testing.T, model *fakeModel) *Agent {
	t.Helper()
	workspace := t.TempDir()
	loamPath := filepath.Join(workspace, ".loam")

	store, err := session.NewStore(filepath.Join(loamPath, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	sessions, err := NewSessionRouter(loamPath)
	if err != nil {
		t.Fatalf("NewSessionRouter: %v", err)
	}

	ga := &Agent{
		Name:          "test-agent",
		Channels:      []string{"test"},
		Workspace:     workspace,
		LoamPath:      loamPath,
		Model:         model,
		ContextWindow: 64000,
		Store:         store,
		Sessions:      sessions,
		shared:        newAgentShared(),
	}
	t.Cleanup(func() {
		waitFor(t, 5*time.Second, func() bool {
			ga.shared.mu.Lock()
			defer ga.shared.mu.Unlock()
			return len(ga.shared.turns) == 0
		})
	})
	return ga
}

func TestAgentCommands(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "hi"})

	names := make(map[string]bool)
	for _, c := range ga.Commands() {
		names[c.Name] = true
	}
	for _, want := range []string{"exec", "compact"} {
		if !names[want] {
			t.Errorf("Commands() missing %q; got %v", want, names)
		}
	}
}

func TestAgentStartListensOnBoundChannels(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "hello there"})
	out := &syncBuffer{}
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), out)
	ga.channelsByName = map[string]Channel{"test": ch}

	if err := ga.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	ch.Inject(InboundMessage{ChannelName: "test", Sender: "tester", Target: "tester", Content: "hi"})

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "hello there") })
}

func TestAgentStartForwardsMediaToAgent(t *testing.T) {
	model := &fakeModel{reply: "nice photo"}
	ga := newTestGatewayAgent(t, model)
	out := &syncBuffer{}
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), out)
	ga.channelsByName = map[string]Channel{"test": ch}

	if err := ga.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	const imageDataURI = "data:image/jpeg;base64,/9j/fake"
	ch.Inject(InboundMessage{
		ChannelName: "test",
		Sender:      "tester",
		Target:      "tester",
		Content:     "what is this",
		Media:       []string{imageDataURI},
	})

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(out.String(), "nice photo") })

	var sawImage bool
	for _, params := range model.allParams() {
		for _, msg := range params.Messages {
			for _, part := range msg.Content {
				if part.Type == provider.PartImage && part.URL == imageDataURI {
					sawImage = true
				}
			}
		}
	}
	if !sawImage {
		t.Fatalf("expected some call to the model to include the inbound image part, got %+v", model.allParams())
	}
}

func TestAgentStartDifferentChatsGetIndependentSessions(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "ack"})
	out := &syncBuffer{}
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), out)
	ga.channelsByName = map[string]Channel{"test": ch}
	if err := ga.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	ch.Inject(InboundMessage{ChannelName: "test", Sender: "alice", Target: "alice", Content: "hi"})
	ch.Inject(InboundMessage{ChannelName: "test", Sender: "bob", Target: "bob", Content: "hi"})

	waitFor(t, 2*time.Second, func() bool {
		_, aliceOK := ga.Sessions.Lookup("test", "alice")
		_, bobOK := ga.Sessions.Lookup("test", "bob")
		return aliceOK && bobOK
	})

	aliceID, _ := ga.Sessions.Lookup("test", "alice")
	bobID, _ := ga.Sessions.Lookup("test", "bob")
	if aliceID == bobID {
		t.Fatalf("expected independent sessions per chat, both got %q", aliceID)
	}
}

// TestAgentStartDraftShowsToolOutput verifies that while the agent is working,
// the draft (not the final message) shows each tool call's output. The fake
// model emits an exec tool call whose output carries a distinctive marker;
// only the draft renderer includes tool output, so finding the marker in the
// output proves the draft showed the tool result.
func TestAgentStartDraftShowsToolOutput(t *testing.T) {
	const marker = "DRAFT_TOOL_OUTPUT_MARKER"
	execInput, _ := json.Marshal(map[string]string{"command": "echo " + marker})
	model := &fakeModel{
		reply:    "done",
		toolCall: &agent.ToolCall{ID: "call_1", Name: "exec", Input: execInput},
	}
	ga := newTestGatewayAgent(t, model)
	out := &syncBuffer{}
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), out)
	ga.channelsByName = map[string]Channel{"test": ch}

	if err := ga.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	ch.Inject(InboundMessage{ChannelName: "test", Sender: "tester", Target: "tester", Content: "run it"})

	// The marker only ever appears in a draft: the final message renderer
	// (renderTestMessage) prints tool names, not their output. So waiting for
	// the marker proves the draft showed the tool result.
	waitFor(t, 5*time.Second, func() bool { return strings.Contains(out.String(), marker) })

	s := out.String()
	if !strings.Contains(s, "done") {
		t.Fatalf("expected final reply in output, got %q", s)
	}
}

// TestAgentBackgroundJobNotifies verifies that a background exec job, once
// finished, is reported back to the conversation that started it.
func TestAgentBackgroundJobNotifies(t *testing.T) {
	const marker = "BACKGROUND_JOB_MARKER"
	execInput, _ := json.Marshal(map[string]any{"command": "sleep 0.2; echo " + marker, "background": true})
	model := &fakeModel{
		reply:    "done",
		toolCall: &agent.ToolCall{ID: "call_1", Name: "exec", Input: execInput},
	}
	ga := newTestGatewayAgent(t, model)
	defer ga.KillJobs()
	ch := newFakeConsoleChannel("test", "tester", strings.NewReader(""), io.Discard)
	ga.channelsByName = map[string]Channel{"test": ch}

	if err := ga.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ch.Inject(InboundMessage{ChannelName: "test", Sender: "tester", Target: "tester", Content: "start it"})

	waitFor(t, 5*time.Second, func() bool {
		for _, params := range model.allParams() {
			for _, msg := range params.Messages {
				for _, part := range msg.Content {
					if msg.Role == provider.RoleUser && strings.Contains(part.Text, "[background job 1 finished]") && strings.Contains(part.Text, marker) {
						return true
					}
				}
			}
		}
		return false
	})
}

// TestDispatchInternalMessageUsesTargetAsSessionID verifies the reserved
// empty-ChannelName path: the Target is used directly as the session ID (no
// SessionRouter entry is created) and the no-op channel is used, so the
// reply is not written to any real channel.
func TestDispatchInternalMessageUsesTargetAsSessionID(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{reply: "internal reply"})
	ga.channelsByName = map[string]Channel{"test": newFakeConsoleChannel("test", "tester", strings.NewReader(""), io.Discard)}

	const sessionID = "internal-session-123"
	ga.Dispatch(context.Background(), InboundMessage{ChannelName: "", Target: sessionID, Content: "hi"})

	// The session file is created under the Target ID, not a router-generated one.
	if _, err := os.Stat(filepath.Join(ga.LoamPath, "sessions", sessionID+".json")); err != nil {
		t.Fatalf("expected session file for internal session ID: %v", err)
	}
	// No router entry was created for the internal message.
	if _, ok := ga.Sessions.Lookup("", sessionID); ok {
		t.Fatalf("expected no SessionRouter entry for internal message")
	}
}

// blockingModel's first stream waits until its context is cancelled; the
// other calls fail at once.
type blockingModel struct {
	started chan struct{}
	once    sync.Once
}

func (m *blockingModel) ModelID() string { return "blocking" }

func (m *blockingModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return nil, errors.New("not scripted")
}

func (m *blockingModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	first := false
	m.once.Do(func() { first = true })
	if !first {
		return nil, errors.New("not scripted")
	}
	close(m.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCancelTurn(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{})
	model := &blockingModel{started: make(chan struct{})}
	ga.Model = model

	if ga.CancelTurn("s1") {
		t.Fatal("CancelTurn with no turn running = true")
	}
	done := make(chan struct{})
	go func() {
		ga.Dispatch(context.Background(), InboundMessage{Target: "s1", Content: "hi"})
		close(done)
	}()
	<-model.started
	if !ga.CancelTurn("s1") {
		t.Fatal("CancelTurn with a turn running = false")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Dispatch did not return after CancelTurn")
	}
	if ga.CancelTurn("s1") {
		t.Fatal("CancelTurn after the turn ended = true")
	}

	sess, err := ga.Store.Load("s1")
	if err != nil {
		t.Fatal(err)
	}
	last := sess.Messages[len(sess.Messages)-1]
	if last.Role != agent.RoleAssistant || last.Content[0].Text != agent.InterruptedReply {
		t.Fatalf("last saved message = %+v, want the interrupted reply", last)
	}
}

// replyModel answers each stream with the next reply; the first waits for
// release.
type replyModel struct {
	replies []string
	started chan struct{}
	release chan struct{}

	mu    sync.Mutex
	calls int
}

func (m *replyModel) ModelID() string { return "replies" }

func (m *replyModel) DoGenerate(ctx context.Context, params provider.GenerateParams) (*provider.GenerateResult, error) {
	return nil, errors.New("not scripted")
}

func (m *replyModel) DoStream(ctx context.Context, params provider.GenerateParams) (*provider.StreamResult, error) {
	m.mu.Lock()
	n := m.calls
	m.calls++
	m.mu.Unlock()
	if n >= len(m.replies) {
		return nil, errors.New("not scripted")
	}
	if n == 0 {
		close(m.started)
		<-m.release
	}
	ch := make(chan provider.StreamChunk, 2)
	ch <- provider.StreamChunk{Type: provider.ChunkText, Text: m.replies[n]}
	ch <- provider.StreamChunk{Type: provider.ChunkFinish, FinishReason: provider.FinishStop}
	close(ch)
	return &provider.StreamResult{Stream: ch}, nil
}

func TestInsertInputAfterLastStepBecomesNextMessage(t *testing.T) {
	ga := newTestGatewayAgent(t, &fakeModel{})
	model := &replyModel{replies: []string{"first", "second"}, started: make(chan struct{}), release: make(chan struct{})}
	ga.Model = model

	if ga.InsertInput("s1", agent.UserInput{Text: "too early"}) {
		t.Fatal("InsertInput with no turn running = true")
	}
	done := make(chan struct{})
	go func() {
		ga.Dispatch(context.Background(), InboundMessage{Target: "s1", Content: "hi"})
		close(done)
	}()
	<-model.started
	if !ga.InsertInput("s1", agent.UserInput{Text: "later"}) {
		t.Fatal("InsertInput with a turn running = false")
	}
	close(model.release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Dispatch did not return")
	}
	if ga.InsertInput("s1", agent.UserInput{Text: "after"}) {
		t.Fatal("InsertInput after the turns ended = true")
	}

	sess, err := ga.Store.Load("s1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range sess.Messages {
		got = append(got, string(m.Role)+":"+m.Content[0].Text)
	}
	want := "user:hi,assistant:first,user:later,assistant:second"
	if strings.Join(got, ",") != want {
		t.Fatalf("saved messages = %v, want %s", got, want)
	}
}
