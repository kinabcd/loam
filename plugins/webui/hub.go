package webui

import "sync"

// sseEvent is one event pushed to a session's subscribers.
type sseEvent struct {
	Type string
	Data any
}

// stepState is one generation step of an in-progress turn: the streamed
// text plus the tools executed in that step, in order.
type stepState struct {
	Text  string     `json:"text"`
	Tools []viewTool `json:"tools"`
}

// turnState is the in-progress turn of one session, kept in memory so a
// browser that (re)connects mid-turn can restore the view.
type turnState struct {
	User     string      `json:"user"`
	Steps    []stepState `json:"steps"`
	Answered bool        `json:"answered"`
}

// globalKey is the subscriber key for events about all sessions (rather
// than one), such as a session starting or finishing work.
const globalKey = "*"

// hub fans out SSE events to subscribers, keyed by session ID. All agents'
// sessions share this single hub.
type hub struct {
	mu    sync.Mutex
	subs  map[string]map[chan sseEvent]struct{}
	turns map[string]*turnState
}

func newHub() *hub {
	return &hub{
		subs:  make(map[string]map[chan sseEvent]struct{}),
		turns: make(map[string]*turnState),
	}
}

// subscribe registers a new subscriber for sessionID and returns its event
// channel. The channel is buffered; a slow consumer drops events rather
// than blocking the publisher. If a turn is in progress, the first message
// on the channel is a "state" event carrying the current turnState.
func (h *hub) subscribe(sessionID string) chan sseEvent {
	ch := make(chan sseEvent, 256)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[sessionID] == nil {
		h.subs[sessionID] = make(map[chan sseEvent]struct{})
	}
	h.subs[sessionID][ch] = struct{}{}
	if ts := h.turns[sessionID]; ts != nil {
		cp := *ts
		cp.Steps = make([]stepState, len(ts.Steps))
		for i := range ts.Steps {
			cp.Steps[i].Text = ts.Steps[i].Text
			cp.Steps[i].Tools = append([]viewTool(nil), ts.Steps[i].Tools...)
		}
		ch <- sseEvent{Type: "state", Data: cp}
	}
	return ch
}

// setTurn starts a new in-progress turn for sessionID.
func (h *hub) setTurn(sessionID, user string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turns[sessionID] = &turnState{User: user}
}

// step returns the in-progress turn's stepState for step, padding with
// empty steps if needed. The caller must hold h.mu.
func (h *hub) step(sessionID string, step int) *stepState {
	ts := h.turns[sessionID]
	if ts == nil {
		return nil
	}
	for len(ts.Steps) < step {
		ts.Steps = append(ts.Steps, stepState{})
	}
	return &ts.Steps[step-1]
}

// appendTurnText appends streamed text to the in-progress turn's step.
func (h *hub) appendTurnText(sessionID string, step int, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.step(sessionID, step); s != nil {
		s.Text += text
	}
}

// addTurnTool records a tool call on the in-progress turn's step.
func (h *hub) addTurnTool(sessionID string, step int, tool viewTool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.step(sessionID, step); s != nil {
		s.Tools = append(s.Tools, tool)
	}
}

// finishTurnTool fills in a tool's output on the in-progress turn.
func (h *hub) finishTurnTool(sessionID, id, output string, isError bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[sessionID]
	if ts == nil {
		return
	}
	for si := range ts.Steps {
		for ti := range ts.Steps[si].Tools {
			if ts.Steps[si].Tools[ti].ID == id {
				ts.Steps[si].Tools[ti].Output = output
				ts.Steps[si].Tools[ti].IsError = isError
				return
			}
		}
	}
}

// markAnswered records that the model has finished answering the
// in-progress turn.
func (h *hub) markAnswered(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ts := h.turns[sessionID]; ts != nil {
		ts.Answered = true
	}
}

// hasTurn reports whether sessionID has a turn in progress.
func (h *hub) hasTurn(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turns[sessionID] != nil
}

// clearTurn removes the in-progress turn of sessionID.
func (h *hub) clearTurn(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.turns, sessionID)
}

func (h *hub) unsubscribe(sessionID string, ch chan sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if subs := h.subs[sessionID]; subs != nil {
		delete(subs, ch)
		if len(subs) == 0 {
			delete(h.subs, sessionID)
		}
	}
}

// publish sends ev to every subscriber of sessionID, dropping it for any
// subscriber whose buffer is full.
func (h *hub) publish(sessionID string, ev sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[sessionID] {
		select {
		case ch <- ev:
		default:
		}
	}
}
