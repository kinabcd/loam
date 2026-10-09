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
	"uuid"

	"github.com/adhocore/gronx"

	"github.com/kinabcd/loam/channels"
)

// Job is a single scheduled cron task (see specs/gateway.md 7.1). Every job
// is bound to exactly one (Channel, Target).
type Job struct {
	ID        string    `json:"id"`
	Schedule  string    `json:"schedule"`
	Prompt    string    `json:"prompt"`
	Channel   string    `json:"channel"`
	Target    string    `json:"target"`
	CreatedAt time.Time `json:"created_at"`
	NextRunAt time.Time `json:"next_run_at"`
	LastRunAt time.Time `json:"last_run_at,omitempty"`
}

type cronFile struct {
	Jobs []Job `json:"jobs"`
}

// CronStore manages <loamPath>/cron.json: the job list (see
// specs/gateway.md 7.1).
type CronStore struct {
	path string

	mu   sync.Mutex
	data cronFile
}

// NewCronStore loads (or lazily initializes) the cron file rooted at
// loamPath.
func NewCronStore(loamPath string) (*CronStore, error) {
	cs := &CronStore{
		path: filepath.Join(loamPath, "cron.json"),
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

// Add validates schedule and channel/target, computes the initial
// NextRunAt, and appends a new job. Every job must be bound to exactly one
// (channel, target).
func (cs *CronStore) Add(schedule, prompt, channel, target string) (Job, error) {
	if channel == "" || target == "" {
		return Job{}, fmt.Errorf("gateway: cron job must be bound to a channel and target")
	}
	if !gronx.IsValid(schedule) {
		return Job{}, fmt.Errorf("gateway: invalid cron schedule %q", schedule)
	}
	now := time.Now()
	next, err := gronx.NextTickAfter(schedule, now, false)
	if err != nil {
		return Job{}, fmt.Errorf("gateway: computing next run for %q: %w", schedule, err)
	}

	job := Job{
		ID:        uuid.NewV7().String(),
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

// Scheduler periodically fires an Agent's due cron jobs (see specs/gateway.md
// 7.2). Each Agent owns exactly one Scheduler.
type Scheduler struct {
	agent          *Agent
	channelsByName map[string]channels.Channel
	interval       time.Duration
}

// NewScheduler builds a Scheduler for ga. channelsByName is the gateway's
// full channel registry.
func NewScheduler(ga *Agent, channelsByName map[string]channels.Channel, interval time.Duration) *Scheduler {
	return &Scheduler{
		agent:          ga,
		channelsByName: channelsByName,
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

// resolveTarget reports the job's bound (channel, target) if it still has a
// live session mapping (checked against the session map, not
// allowed_chat_ids - see specs/gateway.md 7.2).
func (s *Scheduler) resolveTarget(job Job) (channel, target string, ok bool) {
	if _, mapped := s.agent.Sessions.Lookup(job.Channel, job.Target); mapped {
		return job.Channel, job.Target, true
	}
	return "", "", false
}

func (s *Scheduler) fire(ctx context.Context, job Job) {
	channel, target, ok := s.resolveTarget(job)
	if !ok {
		slog.Warn("gateway: cron job's binding is no longer in the session map, skipping", "agent", s.agent.Name, "job", job.ID, "channel", job.Channel, "target", job.Target)
	} else {
		s.fireBound(ctx, job, channel, target)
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
func (s *Scheduler) fireBound(ctx context.Context, job Job, channel, target string) {
	ch, ok := s.channelsByName[channel]
	if !ok {
		slog.Warn("gateway: cron target channel not found", "channel", channel)
		return
	}
	sessionID, err := s.agent.Sessions.EnsureSession(channel, target)
	if err != nil {
		slog.Warn("gateway: cron failed to load session", "job", job.ID, "error", err)
		return
	}
	a, err := s.agent.newAgent(sessionID)
	if err != nil {
		slog.Warn("gateway: cron failed to build agent", "job", job.ID, "error", err)
		return
	}
	replyTo(ctx, a, ch, target, job.Prompt, nil)
}
