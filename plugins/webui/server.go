package webui

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/plugins/session"
)

// defaultHistoryLimit is how many steps one history request returns when
// the limit parameter is absent.
const defaultHistoryLimit = 30

// maxHistoryLimit caps the limit parameter so a single request cannot pull
// an unbounded amount of history.
const maxHistoryLimit = 200

// server holds the state the HTTP handlers need.
type server struct {
	gw      *gateway.Gateway
	hub     *hub
	watcher *watcher
	// tells browsers the agent list changed
	notifyAgents func()
}

// newServer creates the server state for the web UI.
func (p *Plugin) newServer(g *gateway.Gateway) *server {
	s := &server{
		gw:           g,
		hub:          p.hub,
		notifyAgents: p.notifySessions,
	}
	s.watcher = newWatcher(s)
	return s
}

// handler builds the HTTP handler for the web UI server.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agents", s.handleAgents)
	mux.HandleFunc("POST /api/agents", s.handleCreateAgent)
	mux.HandleFunc("GET /api/agents/{agent}", s.handleAgent)
	mux.HandleFunc("DELETE /api/agents/{agent}", s.handleDeleteAgent)
	mux.HandleFunc("GET /api/providers", s.handleProviders)
	mux.HandleFunc("POST /api/providers", s.handleCreateProvider)
	mux.HandleFunc("PUT /api/providers/{name}", s.handleSetProvider)
	mux.HandleFunc("DELETE /api/providers/{name}", s.handleDeleteProvider)
	mux.HandleFunc("PUT /api/agents/{agent}/config", s.handleSetAgentConfig)
	mux.HandleFunc("GET /api/agents/{agent}/sessions/{id}/history", s.handleHistory)
	mux.HandleFunc("GET /api/agents/{agent}/sessions/{id}/pages/{page}/messages/{index}", s.handleMessage)
	mux.HandleFunc("POST /api/agents/{agent}/sessions", s.handleCreateSession)
	mux.HandleFunc("POST /api/agents/{agent}/sessions/{id}/messages", s.handleSendMessage)
	mux.HandleFunc("POST /api/agents/{agent}/sessions/{id}/cancel", s.handleCancelTurn)
	mux.HandleFunc("POST /api/agents/{agent}/sessions/{id}/insert", s.handleInsertInput)
	mux.HandleFunc("PUT /api/agents/{agent}/sessions/{id}/summary", s.handleSetSummary)
	mux.HandleFunc("DELETE /api/agents/{agent}/sessions/{id}", s.handleDeleteSession)
	mux.HandleFunc("POST /api/agents/{agent}/media", s.handleUpload)
	mux.HandleFunc("GET /api/agents/{agent}/media", s.handleMedia)
	mux.HandleFunc("GET /api/agents/{agent}/files", s.handleListFiles)
	mux.HandleFunc("GET /api/agents/{agent}/file", s.handleReadFile)
	mux.HandleFunc("GET /api/agents/{agent}/file/raw", s.handleRawFile)
	mux.HandleFunc("PUT /api/agents/{agent}/file", s.handleWriteFile)
	mux.HandleFunc("GET /api/stream", s.handleStream)
	mux.HandleFunc("POST /api/stream", s.handleStreamListen)
	mux.Handle("GET /", http.FileServer(http.FS(webRoot)))
	return mux
}

func (s *server) agentByID(id string) (*gateway.Agent, bool) {
	for _, ga := range s.gw.Agents() {
		if ga.ID == id {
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

// sessionView is one session in the list shown in the sidebar.
type sessionView struct {
	ID           string    `json:"id"`
	UpdatedAt    time.Time `json:"updated_at"`
	Summary      string    `json:"summary"`
	MessageCount int       `json:"message_count"`
	Working      bool      `json:"working"`
}

// agentView is one agent with its sessions.
type agentView struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Sessions []sessionView `json:"sessions"`
}

// agentsView lists every agent with its sessions, sorted by name.
func (s *server) agentsView() []agentView {
	out := make([]agentView, 0, len(s.gw.Agents()))
	for _, ga := range s.gw.Agents() {
		metas, err := ga.Store.List()
		if err != nil {
			slog.Warn("webui: failed to list sessions", "agent", ga.ID, "error", err)
			metas = nil
		}
		sessions := make([]sessionView, 0, len(metas))
		for _, m := range metas {
			sessions = append(sessions, sessionView{
				ID:           m.ID,
				UpdatedAt:    m.UpdatedAt,
				Summary:      m.Summary,
				MessageCount: m.MessageCount,
				Working:      s.hub.hasTurn(sessionKey(ga.ID, m.ID)),
			})
		}
		out = append(out, agentView{ID: ga.ID, Name: ga.Name, Sessions: sessions})
	}
	slices.SortFunc(out, func(a, b agentView) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	return out
}

// agentConfigView is the editable part of an agent's config; zero values
// mean the default.
type agentConfigView struct {
	Name      string `json:"name"`
	Model     string `json:"model"`
	MaxSteps  int    `json:"max_steps"`
	Workspace string `json:"workspace"`
	LoamPath  string `json:"loam_path"`
}

// agentInfo is one agent's running settings plus its saved config.
type agentInfo struct {
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	Model         string                `json:"model"`
	ContextWindow int                   `json:"context_window"`
	MaxSteps      int                   `json:"max_steps"`
	Workspace     string                `json:"workspace"`
	LoamPath      string                `json:"loam_path"`
	Config        agentConfigView       `json:"config"`
	Models        []gateway.ModelOption `json:"models"`
	// defaults applied when the config leaves a value unset
	DefaultContextWindow int `json:"default_context_window"`
	DefaultMaxSteps      int `json:"default_max_steps"`
}

func (s *server) agentInfo(ga *gateway.Agent) agentInfo {
	ac, _ := s.gw.AgentConfig(ga.ID)
	return agentInfo{
		ID:            ga.ID,
		Name:          ga.Name,
		Model:         ga.Model.ModelID(),
		ContextWindow: cmp.Or(ga.ContextWindow, agent.DefaultContextWindow),
		MaxSteps:      cmp.Or(ga.MaxSteps, agent.DefaultMaxSteps),
		Workspace:     ga.Workspace,
		LoamPath:      ga.LoamPath,
		Config: agentConfigView{
			Name:      ac.Name,
			Model:     ac.Model,
			MaxSteps:  ac.MaxSteps,
			Workspace: ac.Workspace,
			LoamPath:  ac.LoamPath,
		},
		Models:               s.gw.Models(),
		DefaultContextWindow: agent.DefaultContextWindow,
		DefaultMaxSteps:      agent.DefaultMaxSteps,
	}
}

// handleAgent returns one agent's info.
func (s *server) handleAgent(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	writeJSON(w, http.StatusOK, s.agentInfo(ga))
}

// handleSetAgentConfig saves the agent's config and returns its updated info.
func (s *server) handleSetAgentConfig(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	if _, ok := s.agentByID(agentID); !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	var body agentConfigView
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	ac, _ := s.gw.AgentConfig(agentID)
	ac.Name = strings.TrimSpace(body.Name)
	ac.Model = body.Model
	ac.MaxSteps = body.MaxSteps
	ac.Workspace = body.Workspace
	ac.LoamPath = body.LoamPath
	if err := s.gw.UpdateAgentConfig(agentID, ac); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.notifyAgents()
	// the agent was replaced by one built from the new config
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	writeJSON(w, http.StatusOK, s.agentInfo(ga))
}

// historyPage is one page of conversation history in the shape the frontend
// renders: user/assistant blocks with tool calls attached.
type historyPage struct {
	ID        string        `json:"id"`
	CreatedAt time.Time     `json:"created_at"`
	Messages  []viewMessage `json:"messages"`
}

// viewMessage is a rendered message: text plus, for user messages, the
// attachments, and for assistant messages, the model's thinking and the tool
// calls made in that message.
type viewMessage struct {
	Role      string      `json:"role"`
	Text      string      `json:"text,omitempty"`
	Images    []viewImage `json:"images,omitempty"`
	Files     []viewFile  `json:"files,omitempty"`
	Thinking  string      `json:"thinking,omitempty"`
	ToolCalls []viewTool  `json:"tool_calls,omitempty"`
	Time      time.Time   `json:"time,omitzero"`

	// set when the thinking and the tools' input and output were left out,
	// to be read through handleMessage
	HasThinking bool       `json:"has_thinking,omitempty"`
	Detail      *detailRef `json:"detail,omitempty"`
}

// detailRef locates a message whose details were left out: its index among
// the rendered messages of its page.
type detailRef struct {
	Page  string `json:"page"`
	Index int    `json:"index"`
}

// viewImage is an image attached to a user message: the file it was read
// from (in the media directory for uploads), or else its data URI.
type viewImage struct {
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
}

// viewFile is a non-image attachment of a user message; its content is not
// sent to the browser.
type viewFile struct {
	MediaType string `json:"media_type,omitempty"`
	Filename  string `json:"filename,omitempty"`
}

// viewTool is one tool execution: the tag (emoji + name) plus the expandable
// input/output.
type viewTool struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Emoji   string     `json:"emoji,omitempty"`
	Input   string     `json:"input,omitempty"`
	Output  string     `json:"output,omitempty"`
	IsError bool       `json:"is_error"`
	Shown   *viewShown `json:"shown,omitempty"`
}

// handleHistory returns a window of the session's pages, oldest-first, with
// cursor pagination via the before parameter. The window is capped by step
// count, so the returned step count may slightly exceed the limit.
func (s *server) handleHistory(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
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

	pages, hasMore, err := s.historyWindow(ga, sessionID, start, -1, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pages, "has_more": hasMore})
}

// historyWindow renders pages oldest-first, walking back from page start
// until limit steps are collected. A non-negative keep cuts the first page
// (start) down to its first keep raw messages.
func (s *server) historyWindow(ga *gateway.Agent, sessionID, start string, keep, limit int) ([]historyPage, bool, error) {
	out := make([]historyPage, 0)
	steps := 0
	id := start
	for id != "" && steps < limit {
		p, err := ga.Store.LoadPage(sessionID, id)
		if err != nil {
			return nil, false, fmt.Errorf("failed to load page: %w", err)
		}
		if keep >= 0 && id == start && keep < len(p.Messages) {
			p.Messages = p.Messages[:keep]
		}
		msgs := renderMessages(p.Messages)
		for i := range msgs {
			stripDetails(&msgs[i], p.ID, i)
		}
		steps += len(msgs)
		out = append(out, historyPage{
			ID:        p.ID,
			CreatedAt: p.CreatedAt,
			Messages:  msgs,
		})
		id = p.PrevPageID
	}
	slices.Reverse(out)
	return out, id != "", nil
}

// stripDetails leaves out a message's thinking and its tools' input and
// output, keeping what the conversation shows without opening them.
func stripDetails(m *viewMessage, page string, index int) {
	if m.Thinking == "" && len(m.ToolCalls) == 0 {
		return
	}
	m.HasThinking = m.Thinking != ""
	m.Thinking = ""
	for i := range m.ToolCalls {
		m.ToolCalls[i].Input = ""
		m.ToolCalls[i].Output = ""
	}
	m.Detail = &detailRef{Page: page, Index: index}
}

// handleMessage returns one rendered message of a page in full, for a
// message whose details the history left out.
func (s *server) handleMessage(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 {
		writeError(w, http.StatusBadRequest, "invalid index: "+r.PathValue("index"))
		return
	}
	sessionID, pageID := r.PathValue("id"), r.PathValue("page")
	if !plainName(sessionID) || !plainName(pageID) {
		writeError(w, http.StatusBadRequest, "invalid session or page")
		return
	}
	p, err := ga.Store.LoadPage(sessionID, pageID)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "unknown page: "+r.PathValue("page"))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load page: "+err.Error())
		return
	}
	msgs := renderMessages(p.Messages)
	if index >= len(msgs) {
		writeError(w, http.StatusNotFound, "unknown message")
		return
	}
	writeJSON(w, http.StatusOK, msgs[index])
}

// plainName reports whether an ID names one file in its directory, so it
// cannot reach outside the session store.
func plainName(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\`)
}

// historyEvent is the recent history of the session with the given key.
// While a turn is running it is the history as the turn found it, since the
// turn reaches browsers on its own and must not appear twice.
func (s *server) historyEvent(key string, ts *turnState) sseEvent {
	pages := []historyPage{}
	hasMore := false
	agentName, sessionID, _ := strings.Cut(key, "/")
	if ga, ok := s.agentByID(agentName); ok {
		start, keep := "", -1
		if ts != nil {
			start, keep = ts.base.Page, ts.base.Count
		} else if sess, err := ga.Store.Load(sessionID); err == nil {
			start = sess.LastPage
		} else {
			slog.Warn("webui: failed to load session", "session", sessionID, "error", err)
		}
		var err error
		pages, hasMore, err = s.historyWindow(ga, sessionID, start, keep, defaultHistoryLimit)
		if err != nil {
			slog.Warn("webui: failed to load history", "session", sessionID, "error", err)
			pages = []historyPage{}
		}
	}
	return sessionEvent("history", map[string]any{"pages": pages, "has_more": hasMore})
}

// maxHistoryAttempts bounds how often sendHistory starts over because a turn
// started or ended while it was reading.
const maxHistoryAttempts = 5

// sendHistory brings a connection that just subscribed to a session up to
// date: the in-progress turn (or none), then the history before it.
func (s *server) sendHistory(c *hubConn, key string) {
	for range maxHistoryAttempts {
		ts, gen := s.hub.sendTurn(c, key)
		if s.hub.sendIfGen(c, key, gen, s.historyEvent(key, ts)) {
			return
		}
	}
}

// renderMessages converts the message history into the view shape. User
// messages become text blocks; assistant messages split into text plus tool
// calls; tool-result messages are folded into their matching tool call.
func renderMessages(messages agent.Messages) []viewMessage {
	out := make([]viewMessage, 0, len(messages))
	// toolIndex maps a tool call ID to the (message, tool) position in out
	// so a later tool-result message can fill in the output.
	toolIndex := map[string][2]int{}
	for _, m := range messages {
		switch m.Role {
		case agent.RoleUser:
			out = append(out, userView(m))
		case agent.RoleAssistant:
			var texts, thinking []string
			var tools []viewTool
			for _, part := range m.Content {
				switch part.Type {
				case agent.PartText:
					if part.Text != "" {
						texts = append(texts, part.Text)
					}
				case agent.PartReasoning:
					if part.Text != "" {
						thinking = append(thinking, part.Text)
					}
				case agent.PartToolCall:
					tools = append(tools, viewTool{
						ID:    part.ToolCallID,
						Name:  part.ToolName,
						Emoji: part.ToolEmoji,
						Input: toolInputString(part.ToolInput),
					})
					toolIndex[part.ToolCallID] = [2]int{len(out), len(tools) - 1}
				}
			}
			if len(texts) == 0 && len(thinking) == 0 && len(tools) == 0 {
				continue
			}
			out = append(out, viewMessage{
				Role:      "assistant",
				Text:      strings.Join(texts, "\n"),
				Thinking:  strings.Join(thinking, "\n"),
				ToolCalls: tools,
				Time:      m.Time,
			})
		case agent.RoleTool:
			for _, part := range m.Content {
				if part.Type != agent.PartToolResult {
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
				tool.Shown = shownFile(tool.Name, tool.Output, tool.IsError)
			}
		}
	}
	return out
}

// userView renders a user message: its text and attachments.
func userView(m agent.Message) viewMessage {
	v := viewMessage{Role: "user", Text: partText(m.Content), Time: m.Time}
	for _, p := range m.Content {
		switch p.Type {
		case agent.PartImage:
			if p.Path != "" {
				v.Images = append(v.Images, viewImage{Path: p.Path})
			} else {
				v.Images = append(v.Images, viewImage{URL: p.URL})
			}
		case agent.PartFile:
			v.Files = append(v.Files, viewFile{MediaType: p.MediaType, Filename: p.Filename})
		}
	}
	return v
}

// partText joins the text parts of a message.
func partText(parts []agent.Part) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == agent.PartText {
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
	agentID := r.PathValue("agent")
	if _, ok := s.agentByID(agentID); !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": session.NewSessionID()})
}

// handleSetSummary replaces the session's summary; an empty summary lets the
// next user message become the summary.
func (s *server) handleSetSummary(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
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
	agentID := r.PathValue("agent")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	if sessionID == "." || sessionID == ".." {
		writeError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if s.hub.hasTurn(sessionKey(ga.ID, sessionID)) {
		writeError(w, http.StatusConflict, "session is working")
		return
	}
	if err := ga.Store.Delete(sessionID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete session: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleCancelTurn interrupts the session's running turn; 409 when none is
// running.
func (s *server) handleCancelTurn(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	if !ga.CancelTurn(r.PathValue("id")) {
		writeError(w, http.StatusConflict, "no turn is running")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// readUserInput reads a message body {content, images}, where images are
// paths of uploaded images to attach. It writes the error response itself
// when the body is invalid.
func readUserInput(w http.ResponseWriter, r *http.Request, ga *gateway.Agent) (agent.UserInput, bool) {
	var body struct {
		Content string   `json:"content"`
		Images  []string `json:"images"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return agent.UserInput{}, false
	}
	if strings.TrimSpace(body.Content) == "" && len(body.Images) == 0 {
		writeError(w, http.StatusBadRequest, "content is required")
		return agent.UserInput{}, false
	}
	atts, err := imageAttachments(ga, body.Images)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return agent.UserInput{}, false
	}
	return agent.UserInput{Text: body.Content, Attachments: atts}, true
}

// handleInsertInput sends a message into the session's running turn; 409
// when none is running.
func (s *server) handleInsertInput(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	in, ok := readUserInput(w, r, ga)
	if !ok {
		return
	}
	if !ga.InsertInput(r.PathValue("id"), in) {
		writeError(w, http.StatusConflict, "no turn is running")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// handleSendMessage dispatches a message to the session on the internal
// (empty-channel) path and returns immediately; the result streams back via
// SSE.
func (s *server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("agent")
	sessionID := r.PathValue("id")
	ga, ok := s.agentByID(agentID)
	if !ok {
		writeError(w, http.StatusNotFound, "agent not found: "+agentID)
		return
	}
	in, ok := readUserInput(w, r, ga)
	if !ok {
		return
	}
	media := make([]string, len(in.Attachments))
	for i, a := range in.Attachments {
		media[i] = a.Path
	}
	go ga.Dispatch(context.Background(), gateway.InboundMessage{
		ChannelName: "",
		Target:      sessionID,
		Content:     in.Text,
		Media:       media,
	})
	// the user message reaches the browsers via the stream plugin's
	// HookBeforeChat, which covers messages from every channel
	w.WriteHeader(http.StatusAccepted)
}

// handleStream is the single multiplexed SSE endpoint. The connection
// receives global events plus events for the session keys it has requested
// via handleStreamListen.
func (s *server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	id := newConnID()
	conn := s.hub.subscribeConn(id)
	defer s.hub.unsubscribeConn(id)

	// retry tells the browser how long to wait before reconnecting after a
	// dropped connection. The session list is sent right away so a new or
	// reconnected browser starts from the current state.
	writeSSE(w, "id", id)
	fmt.Fprint(w, "retry: 3000\n\n")
	writeSSE(w, "sessions", s.agentsView())
	flusher.Flush()

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-conn.dead:
			// the browser reconnects and gets everything afresh
			return
		case <-keepAlive.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		case ev := <-conn.events:
			// session events are namespaced by session ID so the client
			// subscribes per session; global events keep their plain names
			writeSSE(w, eventName(ev.Key, ev.Type), ev.Data)
			flusher.Flush()
		}
	}
}

// writeSSE writes one event. Every event is a default "message" event whose
// data is {"event": name, "data": payload}, so the browser needs a single
// handler instead of one per event name.
func writeSSE(w http.ResponseWriter, name string, data any) {
	b, err := json.Marshal(struct {
		Event string `json:"event"`
		Data  any    `json:"data"`
	}{name, data})
	if err != nil {
		slog.Warn("webui: failed to encode event", "event", name, "error", err)
		return
	}
	fmt.Fprintf(w, "data: %s\n\n", b)
}

// limits on a listen request, so one client cannot grow the hub unboundedly
const (
	maxListenNames   = 256
	maxListenNameLen = 256
)

// handleStreamListen updates which event names a stream connection
// receives.
func (s *server) handleStreamListen(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string   `json:"id"`
		Seq   int64    `json:"seq"`
		Names []string `json:"names"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" || body.Seq <= 0 {
		writeError(w, http.StatusBadRequest, "id and a positive seq are required")
		return
	}
	if len(body.Names) > maxListenNames {
		writeError(w, http.StatusBadRequest, "too many names")
		return
	}
	for _, n := range body.Names {
		if len(n) > maxListenNameLen {
			writeError(w, http.StatusBadRequest, "name too long")
			return
		}
	}
	c, added := s.hub.setConnEvents(body.ID, body.Seq, body.Names)
	if c == nil {
		// the connection is gone (or the id is stale); let the client know
		writeError(w, http.StatusNotFound, "unknown connection")
		return
	}
	for _, name := range added {
		if key, ok := strings.CutPrefix(name, sessionEventPrefix); ok {
			go s.sendHistory(c, key)
		} else if isWatchEvent(name) {
			go s.watcher.sendCurrent(c, name)
		}
	}
	w.WriteHeader(http.StatusOK)
}

// newConnID returns a random hex string identifying a stream connection.
func newConnID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
