package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"

	agentpkg "github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/plugins/agentsmd"
	"github.com/kinabcd/loam/plugins/exec"
	"github.com/kinabcd/loam/plugins/fs"
	"github.com/kinabcd/loam/plugins/memory"
	"github.com/kinabcd/loam/plugins/session"
	"github.com/kinabcd/loam/plugins/skills"
	"github.com/kinabcd/loam/plugins/soul"
)

// Agent is the runtime wrapper around one gateway.json agent entry: its
// resolved model, the channels it's bound to, and its own Store and
// SessionRouter.
type Agent struct {
	Name          string
	Config        GatewayAgentConfig
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	ExtraOptions  []goai.Option
	ContextWindow int

	Store    *session.Store
	Sessions *SessionRouter

	// channelsByName is the gateway's full channel registry (read-only),
	// shared with every agent so Dispatch can resolve a channel by name.
	channelsByName map[string]Channel

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex // "<channel>|<target>" -> serializes that conversation

	// Plugins is the gateway's plugin set, consulted by newAgent to fire
	// HookNewAgent.
	Plugins Plugins
}

func (a *Agent) Start(ctx context.Context) {
	a.Plugins.HookAgentStart(ctx, a)
}

// newAgent builds a fresh *agent.Agent bound to sessionID, wiring up the
// same plugin set oneshot.Run uses for the CLI.
func (a *Agent) newAgent(sessionID string) (*agentpkg.Agent, error) {
	ag, err := agentpkg.New(agentpkg.AgentConfig{
		Name:          a.Name,
		Workspace:     a.Workspace,
		LoamPath:      a.LoamPath,
		Model:         a.Model,
		ExtraOptions:  a.ExtraOptions,
		ContextWindow: a.ContextWindow,
		MaxSteps:      a.Config.MaxSteps,
		Plugins: []*agentpkg.Plugin{
			agentsmd.NewPlugin(a.Workspace),
			soul.NewPlugin(a.LoamPath),
			skills.NewPlugin(a.Workspace, a.LoamPath),
			exec.NewPlugin(a.Workspace),
			fs.NewPlugin(a.Workspace),
			a.Store.NewPlugin(sessionID, a.ContextWindow/2, a.Model),
		},
	})
	if err != nil {
		return nil, err
	}
	ag.Plugins = append(ag.Plugins,
		memory.NewPlugin(ag, a.Workspace, a.LoamPath),
	)
	a.Plugins.HookNewAgent(a, ag)
	return ag, nil
}

func (a *Agent) conversationLock(channel, target string) *sync.Mutex {
	key := channel + "|" + target
	a.locksMu.Lock()
	defer a.locksMu.Unlock()
	m, ok := a.locks[key]
	if !ok {
		m = &sync.Mutex{}
		a.locks[key] = m
	}
	return m
}

// Dispatch handles one inbound message for this agent. Router.Handle calls
// it for every message arriving on a bound channel; plugins (e.g. the cron
// Scheduler) call it directly with a synthetic InboundMessage.
func (a *Agent) Dispatch(ctx context.Context, msg InboundMessage) {
	ch := a.channelsByName[msg.ChannelName]

	lock := a.conversationLock(msg.ChannelName, msg.Target)
	lock.Lock()
	defer lock.Unlock()

	ctx = WithChannelContext(ctx, msg.ChannelName, msg.Target)

	if out, skip := a.Plugins.HookInboundMessage(ctx, a, &msg); skip {
		if err := ch.Send(ctx, msg.Target, OutboundMessage{Content: out}); err != nil {
			slog.Warn("gateway: failed to send plugin reply", "agent", a.Name, "error", err)
		}
		return
	}

	if a.handleSessionCommand(ctx, ch, msg.ChannelName, msg.Target, msg.Content) {
		return
	}

	sessionID, err := a.Sessions.EnsureSession(msg.ChannelName, msg.Target)
	if err != nil {
		slog.Warn("gateway: failed to load session", "agent", a.Name, "error", err)
		return
	}

	ag, err := a.newAgent(sessionID)
	if err != nil {
		slog.Warn("gateway: failed to build agent", "agent", a.Name, "error", err)
		return
	}
	a.replyTo(ctx, ag, ch, msg.Target, msg.Content, mediaToAttachments(msg.Media))
}

func (a *Agent) replyTo(ctx context.Context, ag *agentpkg.Agent, ch Channel, target, userInput string, attachments []agentpkg.Attachment) {
	stopTyping := func() {}
	if ti, ok := ch.(TypingIndicator); ok {
		stopTyping, _ = ti.SendTyping(ctx, target)
	}
	defer stopTyping()

	var ds DraftSender
	var draftID string
	if d, ok := ch.(DraftSender); ok {
		ds = d
		draftID = uuid.NewV7().String()
	}

	replyPlugin := &agentpkg.Plugin{}
	steps := []*goai.StepResult{}
	var unfinishedStepText strings.Builder
	renderSteps := func() string {
		var b strings.Builder
		for _, s := range steps {
			if s.Text != "" {
				fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(s.Text))
			}
			for _, t := range s.ToolCalls {
				fmt.Fprintf(&b, "- *🛠️ %s*\n", t.Name)
			}
		}
		return strings.TrimSpace(b.String())
	}

	if ds != nil && draftID != "" {
		// No throttling here: how often it's safe/useful to actually hit the
		// draft API is a channel-specific concern (e.g. Telegram rate-limits
		// its own draft sends internally), not the agent's.
		replyPlugin.HookStreamEvent = func(ctx context.Context, ev agentpkg.StreamEvent) {
			delta, ok := ev.(agentpkg.StreamTextDeltaEvent)
			if !ok {
				return // only stream the final answer text; thinking_delta is not shown
			}
			unfinishedStepText.WriteString(delta.Delta)
			if err := ds.SendDraft(ctx, target, draftID, renderSteps()); err != nil {
				slog.Debug("gateway: draft update failed", "error", err)
			}
		}
		replyPlugin.HookStepFinish = func(ctx context.Context, step goai.StepResult) {
			if len(step.ToolCalls) > 0 {
				cloneStep := step
				steps = append(steps, &cloneStep)
				unfinishedStepText.Reset()
				if err := ds.SendDraft(ctx, target, draftID, renderSteps()); err != nil {
					slog.Debug("gateway: draft update failed", "error", err)
				}
			}
		}
	}

	// Send the real answer the moment agent.Process has it, via HookAnswer -
	// Process still has compaction/summary/persistence/AfterChat left to run
	// (AfterChat can spawn a memory-flush sub-agent that takes several
	// seconds, see plugins/memory), but none of that should delay delivery
	// to the user.
	sent := false
	replyPlugin.HookAnswer = func(ctx context.Context, result *goai.TextResult) {
		sent = true
		stopTyping()
		stopTyping = func() {}
		if ds != nil && draftID != "" {
			if err := ds.ClearDraft(context.WithoutCancel(ctx), target, draftID); err != nil {
				slog.Debug("gateway: clear draft failed", "error", err)
			}
		}
		if len(steps) > 0 {
			ch.Send(ctx, target, OutboundMessage{Content: renderSteps()})
		}
		step := result.Steps[len(result.Steps)-1]
		if err := ch.Send(ctx, target, OutboundMessage{Content: step.Text}); err != nil {
			slog.Warn("gateway: failed to send reply", "error", err)
		}
	}

	ag.Plugins = append(ag.Plugins, replyPlugin)

	_, err := ag.Process(ctx, userInput, attachments...)
	if err == nil {
		return // already sent via the answer hook above
	}

	if sent {
		// The answer was already delivered by the hook; Process failed on
		// housekeeping afterward (e.g. Store.Save) - log only, don't follow
		// a good answer with a confusing error message.
		slog.Warn("gateway: post-answer processing failed", "error", err)
		return
	}

	if ds != nil && draftID != "" {
		ds.ClearDraft(context.WithoutCancel(ctx), target, draftID)
	}
	if sendErr := ch.Send(ctx, target, OutboundMessage{Content: "發生錯誤：" + err.Error()}); sendErr != nil {
		slog.Warn("gateway: failed to send error reply", "error", sendErr)
	}
}

// mediaToAttachments skips entries that aren't well-formed data URIs
// rather than failing the whole message over them.
func mediaToAttachments(media []string) []agentpkg.Attachment {
	var out []agentpkg.Attachment
	for _, m := range media {
		mediaType, b64, ok := strings.Cut(strings.TrimPrefix(m, "data:"), ";base64,")
		if !ok || b64 == "" {
			slog.Warn("gateway: skipping malformed media entry")
			continue
		}
		out = append(out, agentpkg.AttachmentFromDataURI(m, mediaType))
	}
	return out
}

// handleSessionCommand implements /session, /session new and /session <id>.
// It reports whether content was a /session command at all - if not, the
// caller proceeds to normal message handling.
func (a *Agent) handleSessionCommand(ctx context.Context, ch Channel, channelName, target, content string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed != "/session" && !strings.HasPrefix(trimmed, "/session ") {
		return false
	}
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/session"))

	var reply string
	switch {
	case arg == "":
		reply = a.sessionStatusAndList(channelName, target)
	case arg == "new":
		sessionID := session.NewSessionID()
		if err := a.Sessions.SetSession(channelName, target, sessionID); err != nil {
			reply = "error: " + err.Error()
			break
		}
		reply = "Switched to new session " + sessionID
	default:
		sess, err := a.Store.Load(arg)
		if err != nil {
			reply = "error: " + err.Error()
			break
		}
		if err := a.Sessions.SetSession(channelName, target, sess.ID); err != nil {
			reply = "error: " + err.Error()
			break
		}
		reply = "Switched to session " + sess.ID
	}

	if err := ch.Send(ctx, target, OutboundMessage{Content: reply}); err != nil {
		slog.Warn("gateway: failed to send /session reply", "error", err)
	}
	return true
}

func (a *Agent) sessionStatusAndList(channelName, target string) string {
	var b strings.Builder

	if id, ok := a.Sessions.Lookup(channelName, target); ok {
		if sess, err := a.Store.Load(id); err == nil {
			fmt.Fprintf(&b, "Current session: %s — %s\n", sess.ID, firstNonEmpty(sess.Summary, "(no summary yet)"))
		} else {
			fmt.Fprintf(&b, "Current session: %s\n", id)
		}
	} else {
		b.WriteString("No session yet for this chat.\n")
	}

	metas, err := a.Store.List()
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
	if s == "" {
		return fallback
	}
	return s
}
