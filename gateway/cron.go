package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/adhocore/gronx"
	"github.com/google/uuid"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/channels"
)

// Job is a single scheduled cron task (see specs/gateway.md 7.1).
type Job struct {
	ID        string    `json:"id"`
	Schedule  string    `json:"schedule"`
	Prompt    string    `json:"prompt"`
	Channel   string    `json:"channel,omitempty"` // empty = broadcast (unbound)
	Target    string    `json:"target,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	NextRunAt time.Time `json:"next_run_at"`
	LastRunAt time.Time `json:"last_run_at,omitempty"`
}

// Bound reports whether this job is tied to a specific (Channel, Target).
func (j Job) Bound() bool {
	return j.Channel != "" && j.Target != ""
}

type cronFile struct {
	SessionID string `json:"session_id,omitempty"`
	Jobs      []Job  `json:"jobs"`
}

// CronStore manages <loamPath>/cron.json: the job list plus the single
// shared session used by broadcast-type jobs (see specs/gateway.md 7.1).
type CronStore struct {
	path  string
	store *agent.Store

	mu   sync.Mutex
	data cronFile
}

// NewCronStore loads (or lazily initializes) the cron file rooted at
// loamPath. store is used to create/load the shared broadcast session.
func NewCronStore(loamPath string, store *agent.Store) (*CronStore, error) {
	cs := &CronStore{
		path:  filepath.Join(loamPath, "cron.json"),
		store: store,
	}
	data, err := os.ReadFile(cs.path)
	if err != nil {
		if os.IsNotExist(err) {
			return cs, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, &cs.data); err != nil {
		return nil, fmt.Errorf("gateway: parsing %s: %w", cs.path, err)
	}
	return cs, nil
}

func (cs *CronStore) persist() error {
	data, err := json.MarshalIndent(cs.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(cs.path, data, 0o644)
}

// Add validates schedule, computes its initial NextRunAt, and appends a new
// job. channel/target empty means the job is unbound (broadcast).
func (cs *CronStore) Add(schedule, prompt, channel, target string) (Job, error) {
	if !gronx.IsValid(schedule) {
		return Job{}, fmt.Errorf("gateway: invalid cron schedule %q", schedule)
	}
	now := time.Now()
	next, err := gronx.NextTickAfter(schedule, now, false)
	if err != nil {
		return Job{}, fmt.Errorf("gateway: computing next run for %q: %w", schedule, err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Job{}, err
	}

	job := Job{
		ID:        id.String(),
		Schedule:  schedule,
		Prompt:    prompt,
		Channel:   channel,
		Target:    target,
		CreatedAt: now,
		NextRunAt: next,
	}

	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.data.Jobs = append(cs.data.Jobs, job)
	if err := cs.persist(); err != nil {
		return Job{}, err
	}
	return job, nil
}

// Delete removes the job with the given ID, if any (agent-wide: any job for
// this agent can be deleted regardless of who created it).
func (cs *CronStore) Delete(id string) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for i, j := range cs.data.Jobs {
		if j.ID == id {
			cs.data.Jobs = append(cs.data.Jobs[:i], cs.data.Jobs[i+1:]...)
			return cs.persist()
		}
	}
	return fmt.Errorf("gateway: no cron job with id %q", id)
}

// List returns a snapshot of every job.
func (cs *CronStore) List() []Job {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	out := make([]Job, len(cs.data.Jobs))
	copy(out, cs.data.Jobs)
	return out
}

// Update persists changes to an existing job (matched by ID) - used by the
// Scheduler after computing a new NextRunAt/LastRunAt.
func (cs *CronStore) Update(job Job) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for i, j := range cs.data.Jobs {
		if j.ID == job.ID {
			cs.data.Jobs[i] = job
			return cs.persist()
		}
	}
	return fmt.Errorf("gateway: no cron job with id %q", job.ID)
}

// RecomputeAll recalculates NextRunAt for every job from the current time.
// Called once at Scheduler startup so downtime never causes a backlog of
// missed fires - a restart always resumes from "the next occurrence after
// now" (see specs/gateway.md 7.2).
func (cs *CronStore) RecomputeAll() error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	now := time.Now()
	changed := false
	for i, j := range cs.data.Jobs {
		next, err := gronx.NextTickAfter(j.Schedule, now, false)
		if err != nil {
			slog.Warn("gateway: cron job has invalid schedule, skipping", "job", j.ID, "schedule", j.Schedule, "error", err)
			continue
		}
		cs.data.Jobs[i].NextRunAt = next
		changed = true
	}
	if !changed {
		return nil
	}
	return cs.persist()
}

// EnsureSharedSession returns the single session used by broadcast-type jobs,
// creating and persisting it on first use.
func (cs *CronStore) EnsureSharedSession() (*agent.Session, error) {
	cs.mu.Lock()
	id := cs.data.SessionID
	cs.mu.Unlock()

	if id != "" {
		return cs.store.Load(id)
	}

	sess, err := cs.store.New()
	if err != nil {
		return nil, err
	}

	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.data.SessionID = sess.ID
	if err := cs.persist(); err != nil {
		return nil, err
	}
	return sess, nil
}

// cronTarget is a single (channel, chat) a fired job's result should reach.
type cronTarget struct {
	Channel string
	ID      string
}

// Scheduler periodically fires an Agent's due cron jobs (see specs/gateway.md
// 7.2). Each Agent owns exactly one Scheduler.
type Scheduler struct {
	agent          *Agent
	channelsByName map[string]channels.Channel
	boundChannels  []string
	allowedChatIDs map[string][]string // channel name -> allowed_chat_ids
	interval       time.Duration
}

// NewScheduler builds a Scheduler for ga. channelsByName is the gateway's
// full channel registry; boundChannels/allowedChatIDs restrict broadcasts to
// just the channels this agent is actually bound to.
func NewScheduler(ga *Agent, channelsByName map[string]channels.Channel, boundChannels []string, allowedChatIDs map[string][]string, interval time.Duration) *Scheduler {
	return &Scheduler{
		agent:          ga,
		channelsByName: channelsByName,
		boundChannels:  boundChannels,
		allowedChatIDs: allowedChatIDs,
		interval:       interval,
	}
}

// Run recomputes every job's NextRunAt from the current time (so downtime
// never causes a backlog of missed fires) and then ticks forever until ctx
// is done.
func (s *Scheduler) Run(ctx context.Context) {
	if err := s.agent.Cron.RecomputeAll(); err != nil {
		slog.Warn("gateway: cron recompute failed", "agent", s.agent.Name, "error", err)
	}

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s *Scheduler) tick(ctx context.Context) {
	now := time.Now()
	for _, job := range s.agent.Cron.List() {
		if job.NextRunAt.After(now) {
			continue
		}
		s.fire(ctx, job)
	}
}

// resolveTargets decides where a job's result should go: its recorded
// binding, if it still has one (checked against the session map, not
// allowed_chat_ids - see specs/gateway.md 7.2), or the full broadcast set
// otherwise.
func (s *Scheduler) resolveTargets(job Job) (targets []cronTarget, bound bool) {
	if job.Bound() {
		if _, ok := s.agent.Sessions.Lookup(job.Channel, job.Target); ok {
			return []cronTarget{{Channel: job.Channel, ID: job.Target}}, true
		}
	}
	return s.allTargets(), false
}

func (s *Scheduler) allTargets() []cronTarget {
	var targets []cronTarget
	for _, chName := range s.boundChannels {
		for _, id := range s.allowedChatIDs[chName] {
			targets = append(targets, cronTarget{Channel: chName, ID: id})
		}
	}
	return targets
}

func (s *Scheduler) fire(ctx context.Context, job Job) {
	targets, bound := s.resolveTargets(job)
	switch {
	case len(targets) == 0:
		slog.Warn("gateway: cron job has no reachable targets", "agent", s.agent.Name, "job", job.ID)
	case bound:
		s.fireBound(ctx, job, targets[0])
	default:
		s.fireBroadcast(ctx, job, targets)
	}

	job.LastRunAt = time.Now()
	if next, err := gronx.NextTickAfter(job.Schedule, job.LastRunAt, false); err != nil {
		slog.Warn("gateway: cron job has invalid schedule", "job", job.ID, "error", err)
	} else {
		job.NextRunAt = next
	}
	if err := s.agent.Cron.Update(job); err != nil {
		slog.Warn("gateway: failed to update cron job", "job", job.ID, "error", err)
	}
}

// fireBound runs the job as if it were a message from its bound (channel,
// target), via the same replyTo path normal inbound messages use - a single
// target means Process only ever runs once, so the full typing/draft
// streaming treatment applies cleanly.
func (s *Scheduler) fireBound(ctx context.Context, job Job, target cronTarget) {
	ch, ok := s.channelsByName[target.Channel]
	if !ok {
		slog.Warn("gateway: cron target channel not found", "channel", target.Channel)
		return
	}
	session, err := s.agent.Sessions.EnsureSession(target.Channel, target.ID)
	if err != nil {
		slog.Warn("gateway: cron failed to load session", "job", job.ID, "error", err)
		return
	}
	a, err := s.agent.newAgent(session)
	if err != nil {
		slog.Warn("gateway: cron failed to build agent", "job", job.ID, "error", err)
		return
	}
	replyTo(ctx, a, ch, target.ID, job.Prompt)
}

// fireBroadcast runs Process exactly once against the shared cron session,
// then fans the same result out to every target: a plain Send per target
// (no typing/draft streaming - there is no single live viewer to stream to),
// plus a copy of the exchange into each target's own per-chat session so a
// follow-up from any of them has context (see specs/gateway.md 7.2).
func (s *Scheduler) fireBroadcast(ctx context.Context, job Job, targets []cronTarget) {
	session, err := s.agent.Cron.EnsureSharedSession()
	if err != nil {
		slog.Warn("gateway: cron failed to load shared session", "job", job.ID, "error", err)
		return
	}
	a, err := s.agent.newAgent(session)
	if err != nil {
		slog.Warn("gateway: cron failed to build agent", "job", job.ID, "error", err)
		return
	}
	result, err := a.Process(ctx, job.Prompt)
	if err != nil {
		slog.Warn("gateway: cron job failed", "job", job.ID, "error", err)
		return
	}

	for _, t := range targets {
		recipient, err := s.agent.Sessions.EnsureSession(t.Channel, t.ID)
		if err != nil {
			slog.Warn("gateway: cron failed to prep recipient session", "channel", t.Channel, "target", t.ID, "error", err)
			continue
		}
		if err := recipient.AppendUser(job.Prompt); err != nil {
			slog.Warn("gateway: cron failed to copy into recipient session", "channel", t.Channel, "target", t.ID, "error", err)
			continue
		}
		recipient.AppendResult(result)
		if err := s.agent.Store.Save(recipient); err != nil {
			slog.Warn("gateway: cron failed to save recipient session", "channel", t.Channel, "target", t.ID, "error", err)
		}

		ch, ok := s.channelsByName[t.Channel]
		if !ok {
			continue
		}
		if err := ch.Send(ctx, t.ID, channels.OutboundMessage{Content: result.Text}); err != nil {
			slog.Warn("gateway: cron failed to send broadcast", "channel", t.Channel, "target", t.ID, "error", err)
		}
	}
}
