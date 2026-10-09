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

	agentpkg "github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/channels"
	"github.com/kinabcd/loam/plugins/session"
)

// Router dispatches InboundMessages to whichever agents are bound to the
// channel they arrived on, and sends replies back (see specs/gateway.md 6).
type Router struct {
	channelsByName  map[string]channels.Channel
	agentsByChannel map[string][]*Agent

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex // "<agent>|<channel>|<target>" -> serializes that conversation
}

// NewRouter builds a Router. channelsByName is the full set of configured
// channel instances; agentsByChannel maps a channel name to every agent
// bound to it (see specs/gateway.md 1: 1-to-many in both directions).
func NewRouter(channelsByName map[string]channels.Channel, agentsByChannel map[string][]*Agent) *Router {
	return &Router{
		channelsByName:  channelsByName,
		agentsByChannel: agentsByChannel,
		locks:           make(map[string]*sync.Mutex),
	}
}

// Handle is the callback given to Channel.Listen. It fans out to every agent
// bound to msg.ChannelName, each in its own goroutine so one slow reply never
// blocks the channel's read loop or another agent's handling of the same
// message. Different conversations run fully in parallel; messages within
// the same (agent, channel, target) are serialized (see conversationLock) so
// two overlapping messages from the same chat can never run agent.Process on
// the same session concurrently - that would race on Store.Save (last writer
// wins, silently dropping the other reply's history) and could deliver
// replies out of send order.
func (r *Router) Handle(ctx context.Context, msg channels.InboundMessage) {
	ch, ok := r.channelsByName[msg.ChannelName]
	if !ok {
		slog.Warn("gateway: message from unregistered channel", "channel", msg.ChannelName)
		return
	}
	for _, ga := range r.agentsByChannel[msg.ChannelName] {
		go r.dispatch(ctx, ga, ch, msg)
	}
}

// conversationLock returns the mutex serializing dispatches for a single
// (agent, channel, target) triple, creating it on first use. Entries are
// never removed - the map grows by one per distinct conversation ever seen,
// which is an accepted trade-off for a long-running daemon (bounded by the
// number of chats that have ever talked to it, not by message volume).
func (r *Router) conversationLock(agentName, channel, target string) *sync.Mutex {
	key := agentName + "|" + channel + "|" + target
	r.locksMu.Lock()
	defer r.locksMu.Unlock()
	m, ok := r.locks[key]
	if !ok {
		m = &sync.Mutex{}
		r.locks[key] = m
	}
	return m
}

func (r *Router) dispatch(ctx context.Context, ga *Agent, ch channels.Channel, msg channels.InboundMessage) {
	lock := r.conversationLock(ga.Name, msg.ChannelName, msg.Target)
	lock.Lock()
	defer lock.Unlock()

	if r.handleSessionCommand(ctx, ga, ch, msg.ChannelName, msg.Target, msg.Content) {
		return
	}

	sessionID, err := ga.Sessions.EnsureSession(msg.ChannelName, msg.Target)
	if err != nil {
		slog.Warn("gateway: failed to load session", "agent", ga.Name, "error", err)
		return
	}

	a, err := ga.newAgent(sessionID)
	if err != nil {
		slog.Warn("gateway: failed to build agent", "agent", ga.Name, "error", err)
		return
	}
	ctx = WithChannelContext(ctx, msg.ChannelName, msg.Target)
	replyTo(ctx, a, ch, msg.Target, msg.Content, mediaToAttachments(msg.Media))
}

// mediaToAttachments converts InboundMessage.Media's data: URIs into
// agent.Attachments for Process, skipping any entry that isn't a
// well-formed data URI rather than failing the whole message over it.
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

// handleSessionCommand implements /session, /session new and /session <id>
// (see specs/gateway.md 5.2). It reports whether msg.Content was a /session
// command at all - if not, the caller proceeds to normal message handling.
func (r *Router) handleSessionCommand(ctx context.Context, ga *Agent, ch channels.Channel, channelName, target, content string) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed != "/session" && !strings.HasPrefix(trimmed, "/session ") {
		return false
	}
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/session"))

	var reply string
	switch {
	case arg == "":
		reply = r.sessionStatusAndList(ga, channelName, target)
	case arg == "new":
		sessionID := session.NewSessionID()
		if err := ga.Sessions.SetSession(channelName, target, sessionID); err != nil {
			reply = "error: " + err.Error()
			break
		}
		reply = "Switched to new session " + sessionID
	default:
		sess, err := ga.Store.Load(arg)
		if err != nil {
			reply = "error: " + err.Error()
			break
		}
		if err := ga.Sessions.SetSession(channelName, target, sess.ID); err != nil {
			reply = "error: " + err.Error()
			break
		}
		reply = "Switched to session " + sess.ID
	}

	if err := ch.Send(ctx, target, channels.OutboundMessage{Content: reply}); err != nil {
		slog.Warn("gateway: failed to send /session reply", "error", err)
	}
	return true
}

func (r *Router) sessionStatusAndList(ga *Agent, channelName, target string) string {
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
	if s == "" {
		return fallback
	}
	return s
}

// replyTo runs one conversational turn and sends the result back through ch,
// showing a "typing" indicator and streaming the answer incrementally when
// ch supports those optional capabilities (see specs/gateway.md 6.1).
func replyTo(ctx context.Context, ag *agentpkg.Agent, ch channels.Channel, target, userInput string, attachments []agentpkg.Attachment) {
	var stopTyping func()
	if ti, ok := ch.(channels.TypingIndicator); ok {
		stopTyping = startTypingLoop(ctx, ti, target, 4*time.Second)
	}
	defer func() {
		if stopTyping != nil {
			stopTyping()
		}
	}()

	var ds channels.DraftSender
	var draftID string
	if d, ok := ch.(channels.DraftSender); ok {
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
		// its own draft sends internally), not the router's.
		replyPlugin.HookStreamEvent = func(ctx context.Context, ev agentpkg.StreamEvent) {
			if ev.Type != "text_delta" {
				return // only stream the final answer text; thinking_delta is not shown
			}
			unfinishedStepText.WriteString(ev.Delta)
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
	// seconds, see plugin_memory.go), but none of that should delay delivery
	// to the user (see specs/gateway.md 6.1: 實作修正).
	sent := false
	replyPlugin.HookAnswer = func(ctx context.Context, result *goai.TextResult) {
		sent = true
		if stopTyping != nil {
			stopTyping()
			stopTyping = nil
		}
		if ds != nil && draftID != "" {
			if err := ds.ClearDraft(context.WithoutCancel(ctx), target, draftID); err != nil {
				slog.Debug("gateway: clear draft failed", "error", err)
			}
		}
		if len(steps) > 0 {
			ch.Send(ctx, target, channels.OutboundMessage{Content: renderSteps()})
		}
		step := result.Steps[len(result.Steps)-1]
		if err := ch.Send(ctx, target, channels.OutboundMessage{Content: step.Text}); err != nil {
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
	if sendErr := ch.Send(ctx, target, channels.OutboundMessage{Content: "發生錯誤：" + err.Error()}); sendErr != nil {
		slog.Warn("gateway: failed to send error reply", "error", sendErr)
	}
}

// startTypingLoop sends a typing indicator immediately and then every
// interval until the returned stop function is called or ctx is done.
func startTypingLoop(ctx context.Context, ti channels.TypingIndicator, target string, interval time.Duration) (stop func()) {
	stopCh := make(chan struct{})
	go func() {
		ti.SendTyping(ctx, target)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-ticker.C:
				ti.SendTyping(ctx, target)
			}
		}
	}()
	return func() { close(stopCh) }
}
