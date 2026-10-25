package cron

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
	"uuid"

	"github.com/adhocore/gronx"
)

// Job is a single scheduled cron task.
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

// CronStore manages <loamPath>/cron.json.
type CronStore struct {
	path string

	mu   sync.Mutex
	data cronFile
}

// NewCronStore loads the cron file rooted at loamPath, creating it if
// missing.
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
		return nil, fmt.Errorf("cron: parsing %s: %w", cs.path, err)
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
// NextRunAt, and appends a new job. An empty channel marks an internal job
// whose target is already the session ID.
func (cs *CronStore) Add(schedule, prompt, channel, target string) (Job, error) {
	if target == "" {
		return Job{}, fmt.Errorf("cron: job must be bound to a target")
	}
	if !gronx.IsValid(schedule) {
		return Job{}, fmt.Errorf("cron: invalid cron schedule %q", schedule)
	}
	now := time.Now()
	next, err := gronx.NextTickAfter(schedule, now, false)
	if err != nil {
		return Job{}, fmt.Errorf("cron: computing next run for %q: %w", schedule, err)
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

// Delete removes the job with the given ID, if any.
func (cs *CronStore) Delete(id string) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for i, j := range cs.data.Jobs {
		if j.ID == id {
			cs.data.Jobs = append(cs.data.Jobs[:i], cs.data.Jobs[i+1:]...)
			return cs.persist()
		}
	}
	return fmt.Errorf("cron: no cron job with id %q", id)
}

func (cs *CronStore) List() []Job {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	out := make([]Job, len(cs.data.Jobs))
	copy(out, cs.data.Jobs)
	return out
}

// Update persists changes to an existing job (matched by ID).
func (cs *CronStore) Update(job Job) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for i, j := range cs.data.Jobs {
		if j.ID == job.ID {
			cs.data.Jobs[i] = job
			return cs.persist()
		}
	}
	return fmt.Errorf("cron: no cron job with id %q", job)
}

// RecomputeAll recalculates NextRunAt for every job from the current time,
// so a restart always resumes from "the next occurrence after now".
func (cs *CronStore) RecomputeAll() error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	now := time.Now()
	changed := false
	for i, j := range cs.data.Jobs {
		next, err := gronx.NextTickAfter(j.Schedule, now, false)
		if err != nil {
			slog.Warn("cron: job has invalid schedule, skipping", "job", j.ID, "schedule", j.Schedule, "error", err)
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
