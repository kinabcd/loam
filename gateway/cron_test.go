package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kinabcd/loam/channels"
)

func newTestCronStore(t *testing.T) *CronStore {
	t.Helper()
	_, dir := newTestStore(t)
	cs, err := NewCronStore(dir)
	if err != nil {
		t.Fatalf("NewCronStore: %v", err)
	}
	return cs
}

func TestCronStoreAddRejectsInvalidSchedule(t *testing.T) {
	cs := newTestCronStore(t)
	if _, err := cs.Add("not a schedule", "p", "c", "t"); err == nil {
		t.Fatal("expected error for invalid schedule")
	}
}

func TestCronStoreAddRequiresChannelAndTarget(t *testing.T) {
	cs := newTestCronStore(t)
	if _, err := cs.Add("* * * * *", "p", "", ""); err == nil {
		t.Fatal("expected error when channel/target are empty")
	}
	if _, err := cs.Add("* * * * *", "p", "c", ""); err == nil {
		t.Fatal("expected error when target is empty")
	}
}

func TestCronStoreAddSetsNextRunAt(t *testing.T) {
	cs := newTestCronStore(t)
	job, err := cs.Add("* * * * *", "p", "telegram-main", "123")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if job.NextRunAt.IsZero() {
		t.Fatal("expected NextRunAt to be set")
	}
	if job.Channel != "telegram-main" || job.Target != "123" {
		t.Fatalf("expected job bound to telegram-main/123, got %+v", job)
	}
}

func TestCronStoreDeleteAndList(t *testing.T) {
	cs := newTestCronStore(t)
	job, err := cs.Add("* * * * *", "p", "c", "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.List()) != 1 {
		t.Fatalf("expected 1 job, got %d", len(cs.List()))
	}
	if err := cs.Delete(job.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(cs.List()) != 0 {
		t.Fatalf("expected 0 jobs after delete, got %d", len(cs.List()))
	}
	if err := cs.Delete(job.ID); err == nil {
		t.Fatal("expected error deleting an already-deleted job")
	}
}

func TestCronStoreUpdate(t *testing.T) {
	cs := newTestCronStore(t)
	job, err := cs.Add("* * * * *", "p", "c", "t")
	if err != nil {
		t.Fatal(err)
	}
	job.LastRunAt = time.Now()
	if err := cs.Update(job); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got := cs.List()[0]
	if got.LastRunAt.IsZero() {
		t.Fatal("expected LastRunAt to be persisted")
	}
}

func TestCronStoreRecomputeAll(t *testing.T) {
	cs := newTestCronStore(t)
	if _, err := cs.Add("* * * * *", "p", "c", "t"); err != nil {
		t.Fatal(err)
	}

	time.Sleep(2 * time.Millisecond)
	if err := cs.RecomputeAll(); err != nil {
		t.Fatalf("RecomputeAll: %v", err)
	}
	got := cs.List()[0]
	// "* * * * *" fires every minute, so recomputing moments later should
	// still point at essentially the same upcoming minute boundary - just
	// confirm it's still set and didn't error, not an exact value.
	if got.NextRunAt.IsZero() {
		t.Fatal("expected NextRunAt to remain set after recompute")
	}
}

func TestSchedulerResolveTargetBoundAndValid(t *testing.T) {
	_, dir := newTestStore(t)
	sessions, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.EnsureSession("c", "a"); err != nil {
		t.Fatal(err)
	}
	ga := &Agent{Sessions: sessions}
	s := NewScheduler(ga, map[string]channels.Channel{}, time.Second)

	channel, target, ok := s.resolveTarget(Job{ID: "j", Channel: "c", Target: "a"})
	if !ok {
		t.Fatal("expected job with a live session mapping to resolve")
	}
	if channel != "c" || target != "a" {
		t.Fatalf("unexpected target: %s/%s", channel, target)
	}
}

func TestSchedulerResolveTargetStaleIsSkipped(t *testing.T) {
	_, dir := newTestStore(t)
	sessions, err := NewSessionRouter(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Note: no EnsureSession call for ("c", "a") - the mapping table has no
	// entry, simulating a binding that's no longer in the record.
	ga := &Agent{Sessions: sessions}
	s := NewScheduler(ga, map[string]channels.Channel{}, time.Second)

	if _, _, ok := s.resolveTarget(Job{ID: "j", Channel: "c", Target: "a"}); ok {
		t.Fatal("expected a stale binding to be skipped")
	}
}

func TestNewCronAddTool(t *testing.T) {
	// Exercises the actual goai.Tool wiring (schema + Execute), not just
	// CronStore directly, so a regression in the tool's JSON shape would
	// show up here too.
	cs := newTestCronStore(t)
	tool := newCronAddTool(cs)

	out, err := tool.Execute(WithChannelContext(context.Background(), "telegram-main", "42"), []byte(`{"schedule":"* * * * *","prompt":"hi"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "Created cron job") {
		t.Fatalf("unexpected output: %q", out)
	}
	jobs := cs.List()
	if len(jobs) != 1 || jobs[0].Channel != "telegram-main" || jobs[0].Target != "42" {
		t.Fatalf("expected job bound to telegram-main/42, got %+v", jobs)
	}

	// Without a channel context there is no "current chat" to bind to.
	if _, err := tool.Execute(context.Background(), []byte(`{"schedule":"* * * * *","prompt":"hi"}`)); err == nil {
		t.Fatal("expected error when no channel context is available")
	}
}
