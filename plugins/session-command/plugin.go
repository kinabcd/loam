// Package sessioncommand provides the /session gateway command: it reports
// the current session, starts a new one, or switches to an existing one.
package sessioncommand

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
	"github.com/kinabcd/loam/plugins/session"
)

// NewPlugin returns a gateway.Plugin that intercepts /session commands and
// answers them directly, skipping the model call.
func NewPlugin() *gateway.Plugin {
	return &gateway.Plugin{
		HookSessionAgentBuilt: func(ga *gateway.Agent, ag *agent.Agent) {
			ag.Plugins = append(ag.Plugins, newAgentPlugin(ga))
		},
	}
}

// newAgentPlugin exposes the /session command as a HookBeforeChat on the
// per-session agent.
func newAgentPlugin(ga *gateway.Agent) *agent.Plugin {
	return &agent.Plugin{
		HookBeforeChat: func(ctx agent.Context, req *agent.TurnRequest) (string, bool) {
			return handleSessionCommand(ctx, ga, req.Text())
		},
	}
}

// handleSessionCommand handles /session, /session new and /session <id>.
// The channel/target come from the channel context in ctx.
func handleSessionCommand(ctx context.Context, ga *gateway.Agent, input string) (string, bool) {
	channel, target, ok := gateway.ChannelContextFrom(ctx)
	if !ok {
		return "", false
	}
	fields := strings.Fields(input)
	if len(fields) == 0 || fields[0] != "/session" {
		return "", false
	}
	switch {
	case len(fields) == 1:
		return statusAndList(ga, channel, target), true
	case len(fields) == 2 && fields[1] == "new":
		sessionID := session.NewSessionID()
		if err := ga.Sessions.SetSession(channel, target, sessionID); err != nil {
			return "error: " + err.Error(), true
		}
		return "Switched to new session " + sessionID, true
	case len(fields) == 2:
		id := fields[1]
		if _, err := ga.Store.Load(id); err != nil {
			return "error: " + err.Error(), true
		}
		if err := ga.Sessions.SetSession(channel, target, id); err != nil {
			return "error: " + err.Error(), true
		}
		return "Switched to session " + id, true
	default:
		return "Usage: /session | /session new | /session <id>", true
	}
}

// statusAndList reports the current session for the given chat and lists
// every session in the store.
func statusAndList(ga *gateway.Agent, channelName, target string) string {
	var b strings.Builder
	if id, ok := ga.Sessions.Lookup(channelName, target); ok {
		if sess, err := ga.Store.Load(id); err == nil {
			fmt.Fprintf(&b, "Current session: %s — %s\n", sess.ID, firstNonEmpty(sess.Summary, "(no summary yet)"))
		} else {
			fmt.Fprintf(&b, "Current session: %s\n", id)
		}
	} else {
		b.WriteString("No session yet for this chat.\n")
	}
	metas, err := ga.Store.List()
	if err != nil {
		fmt.Fprintf(&b, "(failed to list sessions: %v)", err)
		return b.String()
	}
	if len(metas) == 0 {
		b.WriteString("No sessions yet.")
		return b.String()
	}
	b.WriteString("\nAll sessions:\n")
	for _, m := range metas {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", m.ID, m.UpdatedAt.Format(time.RFC3339), firstNonEmpty(m.Summary, "(no summary)"))
	}
	return b.String()
}

func firstNonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
