package cron

import (
	"context"
	"log/slog"
	"time"

	"github.com/adhocore/gronx"

	"github.com/kinabcd/loam/gateway"
)

// Scheduler is the per-agent cron loop.
type Scheduler struct {
	agent    *gateway.Agent
	store    *CronStore
	interval time.Duration
}

func NewScheduler(ga *gateway.Agent, store *CronStore, interval time.Duration) *Scheduler {
	return &Scheduler{agent: ga, store: store, interval: interval}
}

// Run recomputes every job's NextRunAt from the current time (so downtime
// never causes a backlog of missed fires) and then ticks until ctx is done.
func (s *Scheduler) Run(ctx context.Context) {
	if err := s.store.RecomputeAll(); err != nil {
		slog.Warn("cron: recompute failed", "agent", s.agent.Name, "error", err)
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
	for _, job := range s.store.List() {
		if job.NextRunAt.After(now) {
			continue
		}
		s.fire(ctx, job)
	}
}

// resolveTarget reports the job's bound (channel, target) if it still has a
// live session mapping. A job with an empty channel is an internal binding:
// its target is already the session ID, so it always resolves.
func (s *Scheduler) resolveTarget(job Job) (channel, target string, ok bool) {
	if job.Channel == "" {
		return job.Channel, job.Target, true
	}
	if _, mapped := s.agent.Sessions.Lookup(job.Channel, job.Target); mapped {
		return job.Channel, job.Target, true
	}
	return "", "", false
}

func (s *Scheduler) fire(ctx context.Context, job Job) {
	channel, target, ok := s.resolveTarget(job)
	if !ok {
		slog.Warn("cron: job's binding is no longer valid, skipping", "agent", s.agent.Name, "job", job.ID, "channel", job.Channel, "target", job.Target)
	} else {
		// the turn runs on its own so that stopping the Scheduler neither
		// waits for it nor cancels it
		go s.agent.Dispatch(context.WithoutCancel(ctx), gateway.InboundMessage{
			ChannelName: channel,
			Target:      target,
			Content:     job.Prompt,
		})
	}

	job.LastRunAt = time.Now()
	if next, err := gronx.NextTickAfter(job.Schedule, job.LastRunAt, false); err != nil {
		slog.Warn("cron: job has invalid schedule", "job", job.ID, "error", err)
	} else {
		job.NextRunAt = next
	}
	if err := s.store.Update(job); err != nil {
		slog.Warn("cron: failed to update job", "job", job.ID, "error", err)
	}
}
