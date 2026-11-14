// Package webui serves a web UI for the gateway: a static page (embedded,
// no CDN) plus a REST + SSE API for browsing agents/sessions, reading
// conversation history, and sending messages.
package webui

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/zendev-sh/goai/provider"
)

// defaultPort is the port the web UI listens on.
const defaultPort = 7381

// Plugin is a gateway.Plugin serving the web UI.
type Plugin struct {
	hub   *hub
	srv   *server
	srvMu sync.Mutex

	sessionsMu    sync.Mutex
	sessionsTimer *time.Timer
}

// sessionsDebounce is how long session-list changes are gathered into one
// sessions event.
const sessionsDebounce = 50 * time.Millisecond

func NewPlugin() *gateway.Plugin {
	p := &Plugin{hub: newHub()}
	return &gateway.Plugin{
		HookGatewayStart:      p.hookGatewayStart,
		HookSessionAgentBuilt: p.hookSessionAgentBuilt,
		HookSessionUpdate:     p.hookSessionUpdate,
	}
}

// hookSessionUpdate refreshes the session list shown in browsers after a
// session's persisted data changed.
func (p *Plugin) hookSessionUpdate(ga *gateway.Agent, sessionID string) {
	p.notifySessions()
}

func (p *Plugin) server() *server {
	p.srvMu.Lock()
	defer p.srvMu.Unlock()
	return p.srv
}

// notifySessions schedules a sessions event carrying the current session
// list; changes within sessionsDebounce share one event.
func (p *Plugin) notifySessions() {
	p.sessionsMu.Lock()
	defer p.sessionsMu.Unlock()
	if p.sessionsTimer != nil {
		return
	}
	p.sessionsTimer = time.AfterFunc(sessionsDebounce, p.flushSessions)
}

func (p *Plugin) flushSessions() {
	p.sessionsMu.Lock()
	p.sessionsTimer = nil
	p.sessionsMu.Unlock()
	if s := p.server(); s != nil {
		p.hub.publish(globalKey, sseEvent{Type: "sessions", Data: s.agentsView()})
	}
}

// hookGatewayStart starts the HTTP server; it shuts down when ctx is done.
func (p *Plugin) hookGatewayStart(ctx context.Context, g *gateway.Gateway) {
	s := p.newServer(g)
	p.srvMu.Lock()
	p.srv = s
	p.srvMu.Unlock()
	srv := &http.Server{
		Addr:    ":" + strconv.Itoa(defaultPort),
		Handler: s.handler(),
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		slog.Error("webui: failed to listen", "addr", srv.Addr, "error", err)
		return
	}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			slog.Error("webui: server error", "error", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Warn("webui: shutdown error", "error", err)
		}
	}()
	slog.Info("webui: listening", "addr", srv.Addr)
}

// hookSessionAgentBuilt injects the streaming plugin so this session's
// agent events are published to the hub, and records the agent's tool
// emojis for history rendering.
func (p *Plugin) hookSessionAgentBuilt(ga *gateway.Agent, ag *agent.Agent) {
	ag.Plugins = append(ag.Plugins, p.newStreamPlugin(ga))
	if s := p.server(); s != nil {
		s.recordEmojis(ga, ag)
	}
}

// newStreamPlugin builds the per-session agent.Plugin that forwards the
// agent's streaming events to the hub. The session ID comes from the channel
// context: for internal messages Target is already the session ID, for
// channel messages it is resolved via the SessionRouter.
func (p *Plugin) newStreamPlugin(ga *gateway.Agent) *agent.Plugin {
	sessionID := func(ctx agent.Context) string {
		channel, target, ok := gateway.ChannelContextFrom(ctx)
		if !ok {
			return ""
		}
		if channel == "" {
			return target
		}
		id, ok := ga.Sessions.Lookup(channel, target)
		if !ok {
			return ""
		}
		return id
	}
	key := func(ctx agent.Context) string { return sessionKey(ga.Name, sessionID(ctx)) }
	return &agent.Plugin{
		// Start recording the in-progress turn; browsers see it even when
		// the turn was triggered from another channel, not the web UI.
		HookBeforeChat: func(ctx agent.Context, req *agent.TurnRequest) {
			id := sessionID(ctx)
			p.hub.startTurn(sessionKey(ga.Name, id), req.ID, req.Text(), turnBaseOf(ga, id))
			p.notifySessions()
		},
		HookStepDelta: func(ctx agent.Context, step int, thinking string, text string) {
			if text == "" {
				return
			}
			p.hub.appendTurnText(key(ctx), step, text)
		},
		HookBeforeToolCall: func(ctx agent.Context, step int, tool agent.Tool, toolCall agent.ToolCall) {
			emoji := tool.Emoji
			if emoji == "" {
				emoji = "🔧"
			}
			p.hub.addTurnTool(key(ctx), step, viewTool{
				ID:    toolCall.ID,
				Name:  toolCall.Name,
				Emoji: emoji,
				Input: toolInputString(toolCall.Input),
			})
		},
		HookAfterToolCall: func(ctx agent.Context, step int, result agent.ToolResult) {
			p.hub.finishTurnTool(key(ctx), result.ToolCallID, result.Output, result.IsError)
		},
		HookInsertInput: func(ctx agent.Context, step int, text string) {
			p.hub.addTurnUser(key(ctx), text)
		},
		// answer signals the model has finished responding; the browser
		// stops the typing indicator here.
		HookAnswer: func(ctx agent.Context, result *agent.TurnResult) {
			p.hub.markAnswered(key(ctx))
		},
		HookAfterChat: func(ctx agent.Context, req *agent.TurnRequest, result *agent.TurnResult) {
			p.hub.finishTurn(key(ctx), p.renderTurn(ga.Name, req, result))
			p.notifySessions()
		},
	}
}

// turnBaseOf reports where the session's persisted history ends before a
// turn adds to it. Count is -1 (keep everything) when it cannot be read.
func turnBaseOf(ga *gateway.Agent, sessionID string) turnBase {
	sess, err := ga.Store.Load(sessionID)
	if err != nil || sess.LastPage == "" {
		return turnBase{Count: -1}
	}
	page, err := ga.Store.LoadPage(sessionID, sess.LastPage)
	if err != nil {
		return turnBase{Page: sess.LastPage, Count: -1}
	}
	return turnBase{Page: sess.LastPage, Count: len(page.Messages)}
}

// renderTurn renders the messages the session store persists for the turn
// (the user message plus the model's round trips), in the same view shape
// as the history API. It is empty when the web server is not running.
func (p *Plugin) renderTurn(agentName string, req *agent.TurnRequest, result *agent.TurnResult) []viewMessage {
	s := p.server()
	if s == nil {
		return []viewMessage{}
	}
	var turn agent.Messages
	if req.RequestMessage.Role == provider.RoleUser {
		turn = append(turn, req.RequestMessage)
	}
	if result != nil {
		turn = append(turn, result.ResponseMessages...)
	}
	return renderMessages(turn, s.emojisFor(agentName))
}
