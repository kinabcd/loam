package webui

import (
	"sync"
	"time"
)

// sseEvent is one event pushed to subscribers. Key is the session ID the
// event is about (globalKey for all-session events). Session events carry
// their subtype in Data["type"].
type sseEvent struct {
	Type string
	Key  string
	Data any
}

// turnBase is where the session's persisted history stood when a turn
// started, so the history shown during the turn excludes the turn itself.
type turnBase struct {
	Page  string
	Count int
}

// turnState is the in-progress turn of one session, kept in memory so a
// browser that (re)connects mid-turn can restore the view. Messages holds
// everything the turn has produced so far, in order, user messages included.
type turnState struct {
	ID       string        `json:"id"`
	Messages []viewMessage `json:"messages"`
	Answered bool          `json:"answered"`

	base  turnBase
	steps map[int]int // generation step -> index of its assistant message
}

func (ts *turnState) clone() *turnState {
	cp := &turnState{ID: ts.ID, Answered: ts.Answered, base: ts.base}
	cp.Messages = make([]viewMessage, len(ts.Messages))
	for i, m := range ts.Messages {
		cp.Messages[i] = m
		cp.Messages[i].ToolCalls = append([]viewTool(nil), m.ToolCalls...)
	}
	return cp
}

// stepIndex returns the index of the assistant message for a generation
// step, creating it on first use.
func (ts *turnState) stepIndex(step int) int {
	if i, ok := ts.steps[step]; ok {
		return i
	}
	ts.Messages = append(ts.Messages, viewMessage{Role: "assistant", Time: time.Now()})
	ts.steps[step] = len(ts.Messages) - 1
	return len(ts.Messages) - 1
}

// globalKey is the subscriber key for events about all sessions (rather
// than one), such as the session list.
const globalKey = "*"

// sessionKey identifies a session in the hub and in its event name.
func sessionKey(agentName, sessionID string) string {
	return agentName + "/" + sessionID
}

// sessionEventPrefix starts the name of a session's event stream; all of a
// session's events share the one name, told apart by their "type".
const sessionEventPrefix = "session:"

// globalEvents are the event names every connection receives from the moment
// it is established, so they are not lost before its first listen request.
var globalEvents = []string{"sessions"}

// eventName is the SSE event name of an event: all events of one session
// share {sessionEventPrefix}{sessionKey}, global ones keep their plain type.
func eventName(sessionID, typ string) string {
	if sessionID == globalKey {
		return typ
	}
	return sessionEventPrefix + sessionID
}

// sessionEvent builds a session event of the given subtype.
func sessionEvent(typ string, fields map[string]any) sseEvent {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["type"] = typ
	return sseEvent{Type: typ, Data: fields}
}

// hubConn is one multiplexed SSE connection. dead is closed when the hub
// gives up on it because its buffer overflowed; the connection must then be
// closed so the browser reconnects and receives everything afresh.
type hubConn struct {
	id     string
	events chan sseEvent
	dead   chan struct{}
	kill   sync.Once

	listenSeq int64 // sequence number of the newest accepted listen request
}

// hub fans out SSE events to subscribers, keyed by event name. All agents'
// sessions share this single hub.
type hub struct {
	mu         sync.Mutex
	subs       map[string]map[*hubConn]struct{}
	turns      map[string]*turnState
	gens       map[string]uint64 // sessionID -> count of turn starts and ends
	conns      map[string]*hubConn
	connEvents map[string]map[string]struct{}
}

func newHub() *hub {
	return &hub{
		subs:       make(map[string]map[*hubConn]struct{}),
		turns:      make(map[string]*turnState),
		gens:       make(map[string]uint64),
		conns:      make(map[string]*hubConn),
		connEvents: make(map[string]map[string]struct{}),
	}
}

func turnEvent(ts *turnState) sseEvent {
	var turn any
	if ts != nil {
		turn = ts
	}
	return sessionEvent("turn", map[string]any{"turn": turn})
}

// startTurn begins the in-progress turn of sessionID with the user's message.
func (h *hub) startTurn(sessionID, turnID string, user viewMessage, base turnBase) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if user.Time.IsZero() {
		user.Time = time.Now()
	}
	ts := &turnState{
		ID:       turnID,
		Messages: []viewMessage{user},
		base:     base,
		steps:    make(map[int]int),
	}
	h.turns[sessionID] = ts
	h.gens[sessionID]++
	h.publishLocked(sessionID, turnEvent(ts))
}

// appendTurnText adds streamed assistant text to the turn's step.
func (h *hub) appendTurnText(sessionID string, step int, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	i := ts.stepIndex(step)
	ts.Messages[i].Text += text
	h.publishLocked(sessionID, sessionEvent("delta", map[string]any{
		"turn": ts.ID, "index": i, "role": "assistant", "text": text, "time": ts.Messages[i].Time,
	}))
}

// appendTurnThinking adds streamed thinking to the turn's step.
func (h *hub) appendTurnThinking(sessionID string, step int, thinking string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	i := ts.stepIndex(step)
	ts.Messages[i].Thinking += thinking
	h.publishLocked(sessionID, sessionEvent("delta", map[string]any{
		"turn": ts.ID, "index": i, "role": "assistant", "thinking": thinking, "time": ts.Messages[i].Time,
	}))
}

// addTurnUser adds a user message inserted into the turn.
func (h *hub) addTurnUser(sessionID string, user viewMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	if user.Time.IsZero() {
		user.Time = time.Now()
	}
	ts.Messages = append(ts.Messages, user)
	h.publishLocked(sessionID, sessionEvent("delta", map[string]any{
		"turn": ts.ID, "index": len(ts.Messages) - 1, "role": "user", "text": user.Text,
		"images": user.Images, "files": user.Files, "time": user.Time,
	}))
}

// addTurnTool records a tool call on the turn's step.
func (h *hub) addTurnTool(sessionID string, step int, tool viewTool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	i := ts.stepIndex(step)
	ts.Messages[i].ToolCalls = append(ts.Messages[i].ToolCalls, tool)
	h.publishLocked(sessionID, sessionEvent("tool-call", map[string]any{
		"turn": ts.ID, "index": i, "tool": tool, "time": ts.Messages[i].Time,
	}))
}

// finishTurnTool fills in a tool's output on the turn.
func (h *hub) finishTurnTool(sessionID, id, output string, isError bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	for i := range ts.Messages {
		for j := range ts.Messages[i].ToolCalls {
			t := &ts.Messages[i].ToolCalls[j]
			if t.ID != id {
				continue
			}
			t.Output = output
			t.IsError = isError
			t.Shown = shownFile(t.Name, output, isError)
			h.publishLocked(sessionID, sessionEvent("tool-result", map[string]any{
				"turn": ts.ID, "index": i, "id": id, "output": output, "is_error": isError, "shown": t.Shown,
			}))
			return
		}
	}
}

// markAnswered records that the model has finished answering the turn.
func (h *hub) markAnswered(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	ts.Answered = true
	h.publishLocked(sessionID, sessionEvent("answer", map[string]any{"turn": ts.ID}))
}

// finishTurn ends the in-progress turn, handing browsers the messages the
// session store recorded for it.
func (h *hub) finishTurn(sessionID string, messages []viewMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	delete(h.turns, sessionID)
	h.gens[sessionID]++
	h.publishLocked(sessionID, sessionEvent("turn-done", map[string]any{
		"turn": ts.ID, "messages": messages,
	}))
}

// hasTurn reports whether sessionID has a turn in progress.
func (h *hub) hasTurn(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turns[sessionID] != nil
}

// sendTurn sends c the session's current turn (null when none) and returns
// a copy of it with the generation it belongs to.
func (h *hub) sendTurn(c *hubConn, sessionID string) (*turnState, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var cp *turnState
	if ts := h.turns[sessionID]; ts != nil {
		cp = ts.clone()
	}
	ev := turnEvent(cp)
	ev.Key = sessionID
	h.sendLocked(c, ev)
	return cp, h.gens[sessionID]
}

// sendIfGen sends ev to c only when no turn started or ended since gen was
// read, and reports whether it did.
func (h *hub) sendIfGen(c *hubConn, sessionID string, gen uint64, ev sseEvent) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gens[sessionID] != gen {
		return false
	}
	ev.Key = sessionID
	h.sendLocked(c, ev)
	return true
}

// subscribeConn registers a multiplexed connection. It starts out receiving
// the global events; session events are set via setConnEvents.
func (h *hub) subscribeConn(id string) *hubConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := &hubConn{id: id, events: make(chan sseEvent, 256), dead: make(chan struct{})}
	h.conns[id] = c
	set := make(map[string]struct{}, len(globalEvents))
	for _, n := range globalEvents {
		h.subscribeLocked(n, c)
		set[n] = struct{}{}
	}
	h.connEvents[id] = set
	return c
}

// setConnEvents updates the event names a connection listens to; the global
// events are always kept. seq numbers the requests of one connection: one
// that is not newer than the last accepted is ignored, so a late old request
// cannot overwrite a newer one. It returns the connection and the names
// newly subscribed to, whose current state the caller must send; the
// connection is nil when it is gone.
func (h *hub) setConnEvents(id string, seq int64, names []string) (*hubConn, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.conns[id]
	if !ok {
		return nil, nil
	}
	select {
	case <-c.dead:
		return nil, nil
	default:
	}
	if seq <= c.listenSeq {
		return c, nil
	}
	c.listenSeq = seq
	old := h.connEvents[id]
	if old == nil {
		old = make(map[string]struct{})
	}
	new := make(map[string]struct{}, len(names)+len(globalEvents))
	for _, n := range globalEvents {
		new[n] = struct{}{}
	}
	for _, n := range names {
		if n == "" {
			continue
		}
		new[n] = struct{}{}
	}
	var added []string
	for n := range new {
		if _, was := old[n]; was {
			continue
		}
		h.subscribeLocked(n, c)
		added = append(added, n)
	}
	for n := range old {
		if _, keep := new[n]; !keep {
			h.unsubscribeLocked(n, c)
		}
	}
	h.connEvents[id] = new
	return c, added
}

// subscribeLocked adds c to name's subscribers. The caller must hold h.mu.
func (h *hub) subscribeLocked(name string, c *hubConn) {
	if h.subs[name] == nil {
		h.subs[name] = make(map[*hubConn]struct{})
	}
	h.subs[name][c] = struct{}{}
}

// unsubscribeLocked removes c from name's subscribers. The caller must hold
// h.mu.
func (h *hub) unsubscribeLocked(name string, c *hubConn) {
	if subs := h.subs[name]; subs != nil {
		delete(subs, c)
		if len(subs) == 0 {
			delete(h.subs, name)
		}
	}
}

// dropLocked unsubscribes c from everything and marks it dead. The caller
// must hold h.mu.
func (h *hub) dropLocked(c *hubConn) {
	for n := range h.connEvents[c.id] {
		h.unsubscribeLocked(n, c)
	}
	c.kill.Do(func() { close(c.dead) })
}

func (h *hub) unsubscribeConn(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.conns[id]
	if !ok {
		return
	}
	for n := range h.connEvents[id] {
		h.unsubscribeLocked(n, c)
	}
	delete(h.conns, id)
	delete(h.connEvents, id)
}

// sendLocked queues ev for c, dropping c when its buffer is full. The caller
// must hold h.mu.
func (h *hub) sendLocked(c *hubConn, ev sseEvent) {
	select {
	case c.events <- ev:
	default:
		h.dropLocked(c)
	}
}

// send queues ev for c alone.
func (h *hub) send(c *hubConn, ev sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendLocked(c, ev)
}

// namesMatching returns the event names that have subscribers and satisfy
// match.
func (h *hub) namesMatching(match func(name string) bool) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var names []string
	for n := range h.subs {
		if match(n) {
			names = append(names, n)
		}
	}
	return names
}

// publish sends ev to every subscriber of its event name.
func (h *hub) publish(sessionID string, ev sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(sessionID, ev)
}

// publishLocked sends ev to every subscriber of its event name. A subscriber
// whose buffer is full is dropped, since it can no longer be brought up to
// date by events alone; its connection closes and the browser reconnects.
// The caller must hold h.mu.
func (h *hub) publishLocked(sessionID string, ev sseEvent) {
	ev.Key = sessionID
	for c := range h.subs[eventName(sessionID, ev.Type)] {
		h.sendLocked(c, ev)
	}
}
