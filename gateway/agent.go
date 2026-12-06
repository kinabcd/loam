package gateway

import (
	"cmp"
	"context"
	"errors"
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
	"github.com/kinabcd/loam/plugins/show"
	"github.com/kinabcd/loam/plugins/skills"
	"github.com/kinabcd/loam/plugins/soul"
)

// Agent is the runtime wrapper around one gateway.json agent entry: its
// resolved model, the channels it's bound to, and its own Store and
// SessionRouter.
type Agent struct {
	ID            string // the agent's key in gateway.json
	Name          string // shown to users
	Channels      []string
	Workspace     string
	LoamPath      string
	Model         provider.LanguageModel
	Params        provider.GenerateParams
	ContextWindow int
	MaxImages     int
	MaxSteps      int

	Store    *session.Store
	Sessions *SessionRouter

	// channelsByName is the gateway's full channel registry (read-only),
	// shared with every agent so Dispatch can resolve a channel by name.
	channelsByName map[string]Channel

	// shared with the agent that replaces this one, so a turn still running
	// here and a new message to the replacement do not overlap, and the turn
	// can still be cancelled
	shared *agentShared

	// Plugins is the gateway's plugin set, consulted by newAgent to fire
	// HookSessionAgentBuilt.
	Plugins Plugins
}

// agentShared is the state an agent shares with the agents that replace it.
type agentShared struct {
	mu      sync.Mutex
	locks   map[string]*sync.Mutex  // "<channel>|<target>" -> serializes that conversation
	turns   map[string]*runningTurn // session ID -> its running turn
	current *Agent                  // the latest started agent

	// background exec jobs, kept across replacements
	jobs *exec.Jobs
}

type runningTurn struct {
	cancel   context.CancelFunc
	inserted []agent.UserInput // user messages waiting to go into the turn
}

func newAgentShared() *agentShared {
	s := &agentShared{
		locks: make(map[string]*sync.Mutex),
		turns: make(map[string]*runningTurn),
	}
	s.jobs = exec.NewJobs(s.notifyJob)
	return s
}

// notifyJob tells the conversation that started a background job that it
// finished: inserted into the session's running turn, or as a new turn.
func (s *agentShared) notifyJob(ctx context.Context, text string) {
	s.mu.Lock()
	a := s.current
	s.mu.Unlock()
	channel, target, ok := ChannelContextFrom(ctx)
	if a == nil || !ok {
		return
	}
	sessionID, mapped := target, true
	if channel != "" {
		sessionID, mapped = a.Sessions.Lookup(channel, target)
	}
	if mapped && a.InsertInput(sessionID, agent.UserInput{Text: text}) {
		return
	}
	go a.Dispatch(context.Background(), InboundMessage{ChannelName: channel, Target: target, Content: text})
}

// KillJobs kills the agent's background exec jobs.
func (a *Agent) KillJobs() {
	a.shared.jobs.KillAll()
}

func NewGatewayAgent(id string, ac GatewayAgentConfig, providers map[string]oneshot.ProviderConfig, plugins Plugins, channelsByName map[string]Channel) (*Agent, error) {
	return newGatewayAgent(id, ac, providers, plugins, channelsByName, nil)
}

// newGatewayAgent builds an agent that replaces prev (nil for none). It
// shares prev's agentShared, and its Store and SessionRouter when the
// loam path is unchanged, so that both can run during the switch.
func newGatewayAgent(id string, ac GatewayAgentConfig, providers map[string]oneshot.ProviderConfig, plugins Plugins, channelsByName map[string]Channel, prev *Agent) (*Agent, error) {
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

	shared := newAgentShared()
	var store *session.Store
	var sessions *SessionRouter
	if prev != nil {
		shared = prev.shared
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
		ID:             id,
		Name:           cmp.Or(ac.Name, id),
		Channels:       ac.Channels,
		Workspace:      ac.Workspace,
		LoamPath:       loamPath,
		Model:          model,
		Params:         oneshot.BuildParams(p, m),
		ContextWindow:  m.ContextWindow,
		MaxImages:      m.MaxImages,
		MaxSteps:       ac.MaxSteps,
		Store:          store,
		Sessions:       sessions,
		Plugins:        plugins,
		channelsByName: channelsByName,
		shared:         shared,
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
	a.shared.mu.Lock()
	a.shared.current = a
	a.shared.mu.Unlock()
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
		MaxImages:     a.MaxImages,
		MaxSteps:      a.MaxSteps,
		Plugins: []*agent.Plugin{
			agentsmd.NewPlugin(a.Workspace),
			soul.NewPlugin(a.LoamPath),
			skills.NewPlugin(a.Workspace, a.LoamPath),
			exec.NewPlugin(a.Workspace, a.shared.jobs),
			fs.NewPlugin(a.Workspace),
			a.Store.NewPlugin(sessionID),
			memory.NewPlugin(a.Workspace, a.LoamPath, sessionID),
			show.NewPlugin(a.Workspace, a.LoamPath),
		},
	})
	if err != nil {
		return nil, err
	}
	a.Plugins.HookSessionAgentBuilt(a, ag)
	return ag, nil
}

// startTurn registers the session's turn so CancelTurn and InsertInput can
// reach it.
func (a *Agent) startTurn(ctx context.Context, sessionID string) (context.Context, *runningTurn) {
	ctx, cancel := context.WithCancel(ctx)
	t := &runningTurn{cancel: cancel}
	a.shared.mu.Lock()
	a.shared.turns[sessionID] = t
	a.shared.mu.Unlock()
	return ctx, t
}

// takeInserted returns the user messages inserted since the last call.
func (a *Agent) takeInserted(t *runningTurn) []agent.UserInput {
	a.shared.mu.Lock()
	defer a.shared.mu.Unlock()
	out := t.inserted
	t.inserted = nil
	return out
}

// endTurn unregisters the turn unless messages are still waiting to go in,
// which it returns instead; with force they are dropped.
func (a *Agent) endTurn(sessionID string, t *runningTurn, force bool) []agent.UserInput {
	a.shared.mu.Lock()
	defer a.shared.mu.Unlock()
	if out := t.inserted; len(out) > 0 && !force {
		t.inserted = nil
		return out
	}
	if a.shared.turns[sessionID] == t {
		delete(a.shared.turns, sessionID)
	}
	t.cancel()
	return nil
}

// CancelTurn interrupts the session's running turn, which then ends with
// what it has done so far. It reports whether a turn was running.
func (a *Agent) CancelTurn(sessionID string) bool {
	a.shared.mu.Lock()
	t, ok := a.shared.turns[sessionID]
	a.shared.mu.Unlock()
	if ok {
		t.cancel()
	}
	return ok
}

// InsertInput sends a user message into the session's running turn: it goes
// out with the model call that follows the current step's tool results, or
// as the next message when no such call comes. It reports whether a turn was
// running.
func (a *Agent) InsertInput(sessionID string, in agent.UserInput) bool {
	a.shared.mu.Lock()
	defer a.shared.mu.Unlock()
	t, ok := a.shared.turns[sessionID]
	if ok {
		t.inserted = append(t.inserted, in)
	}
	return ok
}

// joinInputs merges user messages into one.
func joinInputs(ins []agent.UserInput) (string, []agent.Attachment) {
	texts := make([]string, 0, len(ins))
	var attachments []agent.Attachment
	for _, in := range ins {
		if in.Text != "" {
			texts = append(texts, in.Text)
		}
		attachments = append(attachments, in.Attachments...)
	}
	return strings.Join(texts, "\n\n"), attachments
}

func (a *Agent) conversationLock(channel, target string) *sync.Mutex {
	key := channel + "|" + target
	a.shared.mu.Lock()
	defer a.shared.mu.Unlock()
	m, ok := a.shared.locks[key]
	if !ok {
		m = &sync.Mutex{}
		a.shared.locks[key] = m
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
			slog.Warn("gateway: failed to load session", "agent", a.ID, "error", err)
			return
		}
	}

	ctx, turn := a.startTurn(ctx, sessionID)
	content, attachments := msg.Content, agent.MediaToAttachments(msg.Media)
	for {
		ag, err := a.newAgent(sessionID)
		if err != nil {
			slog.Warn("gateway: failed to build agent", "agent", a.ID, "error", err)
			a.endTurn(sessionID, turn, true)
			return
		}
		ag.InsertedInput = func() []agent.UserInput { return a.takeInserted(turn) }
		a.replyTo(ctx, ag, ch, msg.Target, content, attachments)
		// messages inserted too late for the turn go out as the next one,
		// unless the user interrupted it
		left := a.endTurn(sessionID, turn, ctx.Err() != nil)
		if len(left) == 0 {
			return
		}
		content, attachments = joinInputs(left)
	}
}

func (a *Agent) replyTo(ctx context.Context, ag *agent.Agent, ch Channel, target, userInput string, attachments []agent.Attachment) {
	replyPlugin := &agent.Plugin{}
	steps := []agent.StepResult{}
	var unfinishedStepText strings.Builder
	renderSteps := func(steps []agent.StepResult) OutboundMessage {
		var content []StepMessage
		for _, s := range steps {
			toolCallsMap := map[string]*ToolCall{}
			toolCalls := make([]ToolCall, len(s.ToolCalls))
			for i, t := range s.ToolCalls {
				toolCalls[i] = ToolCall{Name: t.Name, Emoji: t.Emoji, Input: t.InputString, ID: t.ID}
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
	// Process still has persistence and AfterChat left to run, but none of
	// that should delay delivery to the user.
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
	if err == nil || errors.Is(err, context.Canceled) {
		return // already sent via the answer hook above (an interrupted turn too)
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
