package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zendev-sh/goai/provider"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/oneshot"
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
	Channels      []string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	Params        provider.GenerateParams
	ContextWindow int
	MaxSteps      int

	Store    *session.Store
	Sessions *SessionRouter

	// channelsByName is the gateway's full channel registry (read-only),
	// shared with every agent so Dispatch can resolve a channel by name.
	channelsByName map[string]Channel

	// locks is shared with the agent that replaces this one, so a turn still
	// running here and a new message to the replacement do not overlap.
	locks *conversationLocks

	// Plugins is the gateway's plugin set, consulted by newAgent to fire
	// HookSessionAgentBuilt.
	Plugins Plugins
}

// conversationLocks serializes the turns of each conversation.
type conversationLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex // "<channel>|<target>" -> lock
}

func newConversationLocks() *conversationLocks {
	return &conversationLocks{locks: make(map[string]*sync.Mutex)}
}

func NewGatewayAgent(name string, ac GatewayAgentConfig, providers map[string]oneshot.ProviderConfig, plugins Plugins, channelsByName map[string]Channel) (*Agent, error) {
	return newGatewayAgent(name, ac, providers, plugins, channelsByName, nil)
}

// newGatewayAgent builds an agent that replaces prev (nil for none). It
// shares prev's conversation locks, and its Store and SessionRouter when the
// loam path is unchanged, so that both can run during the switch.
func newGatewayAgent(name string, ac GatewayAgentConfig, providers map[string]oneshot.ProviderConfig, plugins Plugins, channelsByName map[string]Channel, prev *Agent) (*Agent, error) {
	providerCfg := oneshot.Config{Providers: providers}
	p, m, err := providerCfg.Resolve(ac.Model)
	if err != nil {
		return nil, err
	}
	model, err := oneshot.BuildModel(p, m.ID)
	if err != nil {
		return nil, err
	}

	loamPath := ac.ResolvedLoamPath()

	locks := newConversationLocks()
	var store *session.Store
	var sessions *SessionRouter
	if prev != nil {
		locks = prev.locks
		if prev.LoamPath == loamPath {
			store, sessions = prev.Store, prev.Sessions
		}
	}
	if store == nil {
		if store, err = session.NewStore(filepath.Join(loamPath, "sessions")); err != nil {
			return nil, err
		}
		if sessions, err = NewSessionRouter(loamPath); err != nil {
			return nil, err
		}
	}

	ga := &Agent{
		Name:           name,
		Channels:       ac.Channels,
		Workspace:      ac.Workspace,
		LoamPath:       loamPath,
		Model:          model,
		Params:         oneshot.BuildParams(m),
		ContextWindow:  m.ContextWindow,
		MaxSteps:       ac.MaxSteps,
		Store:          store,
		Sessions:       sessions,
		Plugins:        plugins,
		channelsByName: channelsByName,
		locks:          locks,
	}
	store.SetOnUpdate(func(sessionID string) { ga.Plugins.HookSessionUpdate(ga, sessionID) })
	return ga, nil
}

// Start registers this agent's Listen callback on every channel it's bound
// to, publishes its slash commands to channels that support it
// (CommandRegistrar), then fires the plugins' HookAgentStart (e.g. the cron
// Scheduler). Each Listen call registers one callback that is removed when
// ctx is done (see the Channel.Listen contract); a turn already running then
// still finishes. The Gateway fires HookAgentStop after ctx is done.
func (a *Agent) Start(ctx context.Context) error {
	var cmds []agent.Command = a.Commands()
	turnCtx := context.WithoutCancel(ctx)
	for _, chName := range a.Channels {
		ch := a.channelsByName[chName]
		if err := ch.Listen(ctx, func(msg InboundMessage) { a.Dispatch(turnCtx, msg) }); err != nil {
			return fmt.Errorf("channel %q: %w", chName, err)
		}
		if reg, ok := ch.(CommandRegistrar); ok {
			reg.SetCommands(ctx, cmds)
		}
	}
	a.Plugins.HookAgentStart(ctx, a)
	return nil
}

// Commands returns the slash commands this agent's per-session agent
// exposes, built from a throwaway session agent.
func (a *Agent) Commands() []agent.Command {
	ag, err := a.newAgent(session.NewSessionID())
	if err != nil {
		return nil
	}
	return ag.Plugins.Commands()
}

// newAgent builds a fresh *agent.Agent bound to sessionID, wiring up the
// same plugin set oneshot.Run uses for the CLI.
func (a *Agent) newAgent(sessionID string) (*agent.Agent, error) {
	ag, err := agent.New(agent.AgentConfig{
		Name:          a.Name,
		Workspace:     a.Workspace,
		LoamPath:      a.LoamPath,
		Model:         a.Model,
		Params:        a.Params,
		ContextWindow: a.ContextWindow,
		MaxSteps:      a.MaxSteps,
		Plugins: []*agent.Plugin{
			agentsmd.NewPlugin(a.Workspace),
			soul.NewPlugin(a.LoamPath),
			skills.NewPlugin(a.Workspace, a.LoamPath),
			exec.NewPlugin(a.Workspace),
			fs.NewPlugin(a.Workspace),
			a.Store.NewPlugin(sessionID, a.Model),
		},
	})
	if err != nil {
		return nil, err
	}
	ag.Plugins = append(ag.Plugins,
		memory.NewPlugin(ag, a.Workspace, a.LoamPath),
	)
	a.Plugins.HookSessionAgentBuilt(a, ag)
	return ag, nil
}

func (a *Agent) conversationLock(channel, target string) *sync.Mutex {
	key := channel + "|" + target
	a.locks.mu.Lock()
	defer a.locks.mu.Unlock()
	m, ok := a.locks.locks[key]
	if !ok {
		m = &sync.Mutex{}
		a.locks.locks[key] = m
	}
	return m
}

// channelFor resolves a channel by name. The reserved empty name maps to the
// shared no-op channel, so internal messages never see a nil Channel.
func (a *Agent) channelFor(name string) Channel {
	if name == "" {
		return emptyChannelInstance
	}
	return a.channelsByName[name]
}

// Dispatch handles one inbound message for this agent. It is the callback
// registered on each bound channel's Listen; plugins (e.g. the cron
// Scheduler) also call it directly with a synthetic InboundMessage.
//
// An empty ChannelName marks an internal message: its Target is already the
// session ID, so it bypasses the SessionRouter and uses the no-op channel.
func (a *Agent) Dispatch(ctx context.Context, msg InboundMessage) {
	ch := a.channelFor(msg.ChannelName)

	lock := a.conversationLock(msg.ChannelName, msg.Target)
	lock.Lock()
	defer lock.Unlock()

	ctx = WithChannelContext(ctx, msg.ChannelName, msg.Target)
	a.Plugins.HookInboundMessage(ctx, a, &msg)

	var sessionID string
	if msg.ChannelName == "" {
		sessionID = msg.Target
	} else {
		var err error
		sessionID, err = a.Sessions.EnsureSession(msg.ChannelName, msg.Target)
		if err != nil {
			slog.Warn("gateway: failed to load session", "agent", a.Name, "error", err)
			return
		}
	}

	ag, err := a.newAgent(sessionID)
	if err != nil {
		slog.Warn("gateway: failed to build agent", "agent", a.Name, "error", err)
		return
	}
	a.replyTo(ctx, ag, ch, msg.Target, msg.Content, agent.MediaToAttachments(msg.Media))
}

func (a *Agent) replyTo(ctx context.Context, ag *agent.Agent, ch Channel, target, userInput string, attachments []agent.Attachment) {
	replyPlugin := &agent.Plugin{}
	steps := []agent.StepResult{}
	var unfinishedStepText strings.Builder
	toolEmoji := map[string]string{}
	for _, t := range ag.Plugins.Tools() {
		toolEmoji[t.Name] = t.Emoji
	}
	renderSteps := func(steps []agent.StepResult) OutboundMessage {
		var content []StepMessage
		for _, s := range steps {
			toolCallsMap := map[string]*ToolCall{}
			toolCalls := make([]ToolCall, len(s.ToolCalls))
			for i, t := range s.ToolCalls {
				toolCalls[i] = ToolCall{Name: t.Name, Emoji: toolEmoji[t.Name], Input: t.InputString, ID: t.ID}
				toolCallsMap[t.ID] = &toolCalls[i]
			}
			for _, t := range s.ToolResults {
				if call := toolCallsMap[t.ToolCallID]; call != nil {
					call.Output = t.Output
					call.Error = t.Error
					call.IsError = t.IsError
				}
			}
			content = append(content, StepMessage{Text: s.Text, ToolCalls: toolCalls})
		}
		// Text streamed since the last step finished belongs to the step in
		// progress; show it as a trailing step so the draft tracks it.
		if unfinishedStepText.Len() > 0 {
			content = append(content, StepMessage{Text: unfinishedStepText.String()})
		}
		return OutboundMessage{Content: content}
	}

	var cancelDraft context.CancelFunc = func() {}
	var draftCtx context.Context
	if ds, ok := ch.(DraftSender); ok {
		draftCtx, cancelDraft = context.WithCancel(ctx)
		defer cancelDraft()
		// An empty draft doubles as the "processing" hint.
		if err := ds.SendDraft(draftCtx, target, OutboundMessage{}); err != nil {
			slog.Debug("gateway: initial draft failed", "error", err)
		}
		// pendingToolCalls maps each ToolCallID without a result yet to the index
		// of the step that requested it. Index rather than pointer: append may
		// reallocate steps.
		pendingToolCalls := map[string]int{}
		// No throttling here: how often it's safe/useful to actually hit the
		// draft API is a channel-specific concern (e.g. Telegram rate-limits
		// its own draft sends internally), not the agent's.
		replyPlugin.HookStepDelta = func(ctx agent.Context, step int, thinking string, text string) {
			if text == "" {
				return // only stream the final answer text; thinking is not shown
			}
			unfinishedStepText.WriteString(text)
			if err := ds.SendDraft(draftCtx, target, renderSteps(steps)); err != nil {
				slog.Debug("gateway: draft update failed", "error", err)
			}
		}
		replyPlugin.HookStepFinish = func(ctx agent.Context, step agent.StepResult) {
			steps = append(steps, step)
			for _, tc := range step.ToolCalls {
				pendingToolCalls[tc.ID] = len(steps) - 1
			}
			unfinishedStepText.Reset()
			if err := ds.SendDraft(draftCtx, target, renderSteps(steps)); err != nil {
				slog.Debug("gateway: draft update failed", "error", err)
			}
		}
		replyPlugin.HookAfterToolCall = func(ctx agent.Context, step int, result agent.ToolResult) {
			i, ok := pendingToolCalls[result.ToolCallID]
			if !ok {
				return
			}
			delete(pendingToolCalls, result.ToolCallID)
			steps[i].ToolResults = append(steps[i].ToolResults, result)
			if err := ds.SendDraft(draftCtx, target, renderSteps(steps)); err != nil {
				slog.Debug("gateway: draft update failed", "error", err)
			}
		}
	}

	// Send the real answer the moment agent.Process has it, via HookAnswer -
	// Process still has compaction/summary/persistence/AfterChat left to run
	// (AfterChat can spawn a memory-flush sub-agent that takes several
	// seconds, see plugins/memory), but none of that should delay delivery
	// to the user.
	sent := false
	replyPlugin.HookAnswer = func(ctx agent.Context, result *agent.TurnResult) {
		sent = true
		cancelDraft()
		if len(result.Steps) > 0 {
			if err := ch.Send(ctx, target, renderSteps(result.Steps)); err != nil {
				slog.Warn("gateway: failed to send reply", "error", err)
			}
		} else {
			if err := ch.Send(ctx, target, OutboundMessage{Content: []StepMessage{{Text: "（沒有回應）"}}}); err != nil {
				slog.Warn("gateway: failed to send empty-reply fallback", "error", err)
			}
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

	cancelDraft()
	if sendErr := ch.Send(ctx, target, OutboundMessage{Content: []StepMessage{{Text: "發生錯誤：" + err.Error()}}}); sendErr != nil {
		slog.Warn("gateway: failed to send error reply", "error", sendErr)
	}
}
