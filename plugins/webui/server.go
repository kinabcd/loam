package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/plugins/session"
	"github.com/zendev-sh/goai/provider"
)

// defaultHistoryLimit is how many steps one history request returns when
// the limit parameter is absent.
const defaultHistoryLimit = 30

// maxHistoryLimit caps the limit parameter so a single request cannot pull
// an unbounded amount of history.
const maxHistoryLimit = 200

// server holds the state the HTTP handlers need.
type server struct {
	gw  *gateway.Gateway
	hub *hub

	emojisMu sync.Mutex
	emojis   map[string]map[string]string // agent name -> tool name -> emoji
}

// newServer creates the server state for the web UI.
func (p *Plugin) newServer(g *gateway.Gateway) *server {
	return &server{
		gw:     g,
		hub:    p.hub,
		emojis: make(map[string]map[string]string),
	}
}

// handler builds the HTTP handler for the web UI server.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agents", s.handleAgents)
	mux.HandleFunc("GET /api/agents/{name}", s.handleAgent)
	mux.HandleFunc("GET /api/agents/{name}/sessions/{id}/history", s.handleHistory)
	mux.HandleFunc("POST /api/agents/{name}/sessions", s.handleCreateSession)
	mux.HandleFunc("POST /api/agents/{name}/sessions/{id}/messages", s.handleSendMessage)
	mux.HandleFunc("PUT /api/agents/{name}/sessions/{id}/summary", s.handleSetSummary)
	mux.HandleFunc("DELETE /api/agents/{name}/sessions/{id}", s.handleDeleteSession)
	mux.HandleFunc("GET /api/sessions/{id}/events", s.handleEvents)
	mux.HandleFunc("GET /api/events", s.handleGlobalEvents)
	mux.Handle("GET /", http.FileServer(http.FS(webRoot)))
	return mux
}

// recordEmojis stores the agent's tool emojis for history rendering.
func (s *server) recordEmojis(ga *gateway.Agent, ag *agent.Agent) {
	m := make(map[string]string)
	for _, t := range ag.Plugins.Tools() {
		m[t.Name] = t.Emoji
	}
	s.emojisMu.Lock()
	s.emojis[ga.Name] = m
	s.emojisMu.Unlock()
}

func (s *server) emojisFor(agentName string) map[string]string {
	s.emojisMu.Lock()
	defer s.emojisMu.Unlock()
	return s.emojis[agentName]
}

func (s *server) agentByName(name string) (*gateway.Agent, bool) {
	for _, ga := range s.gw.Agents() {
		if ga.Name == name {
			return ga, true
		}
	}
	return nil, false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("webui: failed to encode response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// handleAgents lists every agent with its sessions.
func (s *server) handleAgents(w http.ResponseWriter, r *http.Request) {
	type agentSession struct {
		ID           string    `json:"id"`
		UpdatedAt    time.Time `json:"updated_at"`
		Summary      string    `json:"summary"`
		MessageCount int       `json:"message_count"`
		Working      bool      `json:"working"`
	}
	type agentInfo struct {
		Name     string         `json:"name"`
		Sessions []agentSession `json:"sessions"`
	}
	out := make([]agentInfo, 0, len(s.gw.Agents()))
	for _, ga := range s.gw.Agents() {
		metas, err := ga.Store.List()
		if err != nil {
			slog.Warn("webui: failed to list sessions", "agent", ga.Name, "error", err)
			metas = nil
		}
		sessions := make([]agentSession, 0, len(metas))
		for _, m := range metas {
			sessions = append(sessions, agentSession{
				ID:           m.ID,
				UpdatedAt:    m.UpdatedAt,
				Summary:      m.Summary,
				MessageCount: m.MessageCount,
				Working:      s.hub.hasTurn(m.ID),
			})
		}
		out = append(out, agentInfo{Name: ga.Name, Sessions: sessions})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAgent returns one agent's info.
func (s *server) handleAgent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ga, ok := s.agentByName(name)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+name)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":           ga.Name,
		"model":          ga.Model.ModelID(),
		"context_window": ga.ContextWindow,
		"max_steps":      ga.MaxSteps,
		"workspace":      ga.Workspace,
	})
}

// historyPage is one page of conversation history in the shape the frontend
// renders: user/assistant blocks with tool calls attached.
type historyPage struct {
	ID        string        `json:"id"`
	CreatedAt time.Time     `json:"created_at"`
	Messages  []viewMessage `json:"messages"`
}

// viewMessage is a rendered message: text plus, for assistant messages, the
// tool calls made in that message.
type viewMessage struct {
	Role      string     `json:"role"`
	Text      string     `json:"text,omitempty"`
	ToolCalls []viewTool `json:"tool_calls,omitempty"`
}

// viewTool is one tool execution: the tag (emoji + name) plus the expandable
// input/output.
type viewTool struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Emoji   string `json:"emoji"`
	Input   string `json:"input,omitempty"`
	Output  string `json:"output,omitempty"`
	IsError bool   `json:"is_error"`
}

// handleHistory returns a window of the session's pages, oldest-first, with
// cursor pagination via the before parameter. The window is capped by step
// count, so the returned step count may slightly exceed the limit.
func (s *server) handleHistory(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByName(name)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+name)
		return
	}

	q := r.URL.Query()
	before := q.Get("before")
	limit := defaultHistoryLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "invalid limit: "+v)
			return
		}
		if n > maxHistoryLimit {
			n = maxHistoryLimit
		}
		limit = n
	}

	// start is the newest page to include; without before it is the
	// session's last page.
	start := ""
	if before != "" {
		p, err := ga.Store.LoadPage(sessionID, before)
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "unknown page: "+before)
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load page: "+err.Error())
			return
		}
		start = p.PrevPageID
	} else {
		sess, err := ga.Store.Load(sessionID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load session: "+err.Error())
			return
		}
		start = sess.LastPage
	}

	emojis := s.emojisFor(name)
	out := make([]historyPage, 0)
	steps := 0
	id := start
	for id != "" && steps < limit {
		p, err := ga.Store.LoadPage(sessionID, id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load page: "+err.Error())
			return
		}
		msgs := renderMessages(p.Messages, emojis)
		steps += len(msgs)
		out = append(out, historyPage{
			ID:        p.ID,
			CreatedAt: p.CreatedAt,
			Messages:  msgs,
		})
		id = p.PrevPageID
	}
	slices.Reverse(out)
	writeJSON(w, http.StatusOK, map[string]any{
		"pages":    out,
		"has_more": id != "",
	})
}

// renderMessages converts raw provider messages into the view shape. User
// messages become text blocks; assistant messages split into text plus tool
// calls; tool-result messages are folded into their matching tool call.
func renderMessages(messages agent.Messages, emojis map[string]string) []viewMessage {
	out := make([]viewMessage, 0, len(messages))
	// toolIndex maps a tool call ID to the (message, tool) position in out
	// so a later tool-result message can fill in the output.
	toolIndex := map[string][2]int{}
	for _, m := range messages {
		switch m.Role {
		case provider.RoleUser:
			out = append(out, viewMessage{Role: "user", Text: partText(m.Content)})
		case provider.RoleAssistant:
			var texts []string
			var tools []viewTool
			for _, part := range m.Content {
				switch part.Type {
				case provider.PartText:
					if part.Text != "" {
						texts = append(texts, part.Text)
					}
				case provider.PartToolCall:
					emoji := emojis[part.ToolName]
					if emoji == "" {
						emoji = "🔧"
					}
					tools = append(tools, viewTool{
						ID:    part.ToolCallID,
						Name:  part.ToolName,
						Emoji: emoji,
						Input: toolInputString(part.ToolInput),
					})
					toolIndex[part.ToolCallID] = [2]int{len(out), len(tools) - 1}
				}
			}
			if len(texts) == 0 && len(tools) == 0 {
				continue
			}
			out = append(out, viewMessage{
				Role:      "assistant",
				Text:      strings.Join(texts, "\n"),
				ToolCalls: tools,
			})
		case provider.RoleTool:
			for _, part := range m.Content {
				if part.Type != provider.PartToolResult {
					continue
				}
				pos, ok := toolIndex[part.ToolCallID]
				if !ok {
					continue
				}
				tool := &out[pos[0]].ToolCalls[pos[1]]
				tool.Output = part.ToolOutput
				if strings.HasPrefix(part.ToolOutput, "error: ") {
					tool.IsError = true
				}
			}
		}
	}
	return out
}

// partText joins the text parts of a message.
func partText(parts []provider.Part) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == provider.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// toolInputString renders a tool call's JSON input for display. Some models
// wrap the arguments in a JSON string, so unwrap one level when the raw
// value is a quoted string. The result is re-marshaled with indentation so
// escape sequences like \u0026 are normalized and the output is readable.
func toolInputString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, `"`) {
		var inner string
		if err := json.Unmarshal(raw, &inner); err == nil {
			s = inner
		}
	}
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return s
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return s
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// handleCreateSession creates a new session for the agent.
func (s *server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.agentByName(name); !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+name)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": session.NewSessionID()})
}

// handleSetSummary replaces the session's summary; an empty summary lets it
// be regenerated after the next turn.
func (s *server) handleSetSummary(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByName(name)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+name)
		return
	}
	if sessionID == "." || sessionID == ".." {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	var body struct {
		Summary string `json:"summary"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if err := ga.Store.SetSummary(sessionID, body.Summary); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save summary: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteSession deletes a session that is not working.
func (s *server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByName(name)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+name)
		return
	}
	if sessionID == "." || sessionID == ".." {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if s.hub.hasTurn(sessionID) {
		writeError(w, http.StatusConflict, "session is working")
		return
	}
	if err := ga.Store.Delete(sessionID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete session: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSendMessage dispatches a message to the session on the internal
// (empty-channel) path and returns immediately; the result streams back via
// SSE.
func (s *server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByName(name)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+name)
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if strings.TrimSpace(body.Content) == "" {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	go ga.Dispatch(context.Background(), gateway.InboundMessage{
		ChannelName: "",
		Target:      sessionID,
		Content:     body.Content,
	})
	// the user message reaches the browsers via the stream plugin's
	// HookBeforeChat, which covers messages from every channel
	w.WriteHeader(http.StatusAccepted)
}

// handleEvents streams the session's events as SSE.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.streamEvents(w, r, r.PathValue("id"))
}

// handleGlobalEvents streams events about all sessions as SSE.
func (s *server) handleGlobalEvents(w http.ResponseWriter, r *http.Request) {
	s.streamEvents(w, r, globalKey)
}

func (s *server) streamEvents(w http.ResponseWriter, r *http.Request, sessionID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.hub.subscribe(sessionID)
	defer s.hub.unsubscribe(sessionID, ch)

	fmt.Fprint(w, "event: connected\ndata: {}\n\n")
	flusher.Flush()

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		case ev := <-ch:
			data, err := json.Marshal(ev.Data)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}
