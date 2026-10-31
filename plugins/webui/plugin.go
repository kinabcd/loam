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
)

// defaultPort is the port the web UI listens on.
const defaultPort = 7381

// Plugin is a gateway.Plugin serving the web UI.
type Plugin struct {
	hub    *hub
	srv    *server
	srvMu  sync.Mutex
}

func NewPlugin() *gateway.Plugin {
	p := &Plugin{hub: newHub()}
	return &gateway.Plugin{
		HookGatewayStart:        p.hookGatewayStart,
		HookSessionAgentBuilt:   p.hookSessionAgentBuilt,
		HookSessionUpdate:       p.hookSessionUpdate,
	}
}

// hookSessionUpdate tells browsers watching the global stream that the
// session list data changed.
func (p *Plugin) hookSessionUpdate(ga *gateway.Agent, sessionID string) {
	p.hub.publish(globalKey, sseEvent{Type: "session", Data: map[string]any{"session": sessionID}})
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
	p.srvMu.Lock()
	s := p.srv
	p.srvMu.Unlock()
	if s != nil {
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
	return &agent.Plugin{
		// Forward the user message so the browser shows it even when the
		// turn was triggered from another channel, not the web UI, and
		// start recording the in-progress turn.
		HookBeforeChat: func(ctx agent.Context, req *agent.TurnRequest) {
			id := sessionID(ctx)
			p.hub.setTurn(id, req.Text())
			p.hub.publish(globalKey, sseEvent{Type: "working", Data: map[string]any{"session": id, "working": true}})
			p.hub.publish(id, sseEvent{Type: "message", Data: map[string]any{"content": req.Text()}})
		},
		HookStepDelta: func(ctx agent.Context, step int, thinking string, text string) {
			if text == "" {
				return
			}
			id := sessionID(ctx)
			p.hub.appendTurnText(id, step, text)
			p.hub.publish(id, sseEvent{Type: "delta", Data: map[string]any{"step": step, "text": text}})
		},
		HookStepFinish: func(ctx agent.Context, step agent.StepResult) {
			p.hub.publish(sessionID(ctx), sseEvent{Type: "step", Data: map[string]any{"number": step.Number, "text": step.Text}})
		},
		HookBeforeToolCall: func(ctx agent.Context, step int, tool agent.Tool, toolCall agent.ToolCall) {
			emoji := tool.Emoji
			if emoji == "" {
				emoji = "🔧"
			}
			id := sessionID(ctx)
			input := toolInputString(toolCall.Input)
			p.hub.addTurnTool(id, step, viewTool{
				ID:    toolCall.ID,
				Name:  toolCall.Name,
				Emoji: emoji,
				Input: input,
			})
			p.hub.publish(id, sseEvent{Type: "tool_call", Data: map[string]any{
				"step":  step,
				"id":    toolCall.ID,
				"name":  toolCall.Name,
				"emoji": emoji,
				"input": input,
			}})
		},
		HookAfterToolCall: func(ctx agent.Context, step int, result agent.ToolResult) {
			id := sessionID(ctx)
			p.hub.finishTurnTool(id, result.ToolCallID, result.Output, result.IsError)
			p.hub.publish(id, sseEvent{Type: "tool_result", Data: map[string]any{
				"step":     step,
				"id":       result.ToolCallID,
				"name":     result.ToolName,
				"output":   result.Output,
				"is_error": result.IsError,
			}})
		},
		// answer signals the model has finished responding; the browser
		// stops the typing indicator here. done (HookAfterChat) still
		// gates the history refresh so the session store is persisted
		// first.
		HookAnswer: func(ctx agent.Context, result *agent.TurnResult) {
			id := sessionID(ctx)
			p.hub.markAnswered(id)
			p.hub.publish(id, sseEvent{Type: "answer", Data: map[string]any{}})
		},
		HookAfterChat: func(ctx agent.Context, req *agent.TurnRequest, result *agent.TurnResult) {
			id := sessionID(ctx)
			p.hub.clearTurn(id)
			p.hub.publish(globalKey, sseEvent{Type: "working", Data: map[string]any{"session": id, "working": false}})
			p.hub.publish(id, sseEvent{Type: "done", Data: map[string]any{}})
		},
	}
}

