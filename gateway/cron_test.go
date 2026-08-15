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
	store, dir := newTestStore(t)
	cs, err := NewCronStore(dir, store)
	if err != nil {
		t.Fatalf("NewCronStore: %v", err)
	}
	return cs
}

func TestCronStoreAddRejectsInvalidSchedule(t *testing.T) {
	cs := newTestCronStore(t)
	if _, err := cs.Add("not a schedule", "p", "", ""); err == nil {
		t.Fatal("expected error for invalid schedule")
	}
}

func TestCronStoreAddSetsNextRunAt(t *testing.T) {
	cs := newTestCronStore(t)
	job, err := cs.Add("* * * * *", "p", "", "")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if job.NextRunAt.IsZero() {
		t.Fatal("expected NextRunAt to be set")
	}
	if job.Bound() {
		t.Fatal("expected an unbound job when channel/target are empty")
	}
}

func TestCronStoreAddBoundJob(t *testing.T) {
	cs := newTestCronStore(t)
	job, err := cs.Add("* * * * *", "p", "telegram-main", "123")
	if err != nil {
		t.Fatal(err)
	}
	if !job.Bound() {
		t.Fatal("expected a bound job when channel/target are set")
	}
}

func TestCronStoreDeleteAndList(t *testing.T) {
	cs := newTestCronStore(t)
	job, err := cs.Add("* * * * *", "p", "", "")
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
	job, err := cs.Add("* * * * *", "p", "", "")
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
	job, err := cs.Add("* * * * *", "p", "", "")
	if err != nil {
		t.Fatal(err)
	}
	original := job.NextRunAt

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
	_ = original
}

func TestCronStoreEnsureSharedSessionIsStable(t *testing.T) {
	cs := newTestCronStore(t)
	first, err := cs.EnsureSharedSession()
	if err != nil {
		t.Fatal(err)
	}
	second, err := cs.EnsureSharedSession()
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("EnsureSharedSession returned different sessions: %s vs %s", first.ID, second.ID)
	}
}

func TestSchedulerResolveTargetsUnboundIsBroadcast(t *testing.T) {
	store, dir := newTestStore(t)
	sessions, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatal(err)
	}
	ga := &Agent{Sessions: sessions}
	s := NewScheduler(ga, map[string]channels.Channel{}, []string{"c"}, map[string][]string{"c": {"a", "b"}}, time.Second)

	targets, bound := s.resolveTargets(Job{ID: "j"})
	if bound {
		t.Fatal("expected unbound job to broadcast")
	}
	if len(targets) != 2 {
		t.Fatalf("expected 2 broadcast targets, got %d: %+v", len(targets), targets)
	}
}

func TestSchedulerResolveTargetsBoundAndValid(t *testing.T) {
	store, dir := newTestStore(t)
	sessions, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.EnsureSession("c", "a"); err != nil {
		t.Fatal(err)
	}
	ga := &Agent{Sessions: sessions}
	s := NewScheduler(ga, map[string]channels.Channel{}, []string{"c"}, map[string][]string{"c": {"a", "b"}}, time.Second)

	targets, bound := s.resolveTargets(Job{ID: "j", Channel: "c", Target: "a"})
	if !bound {
		t.Fatal("expected job with a live session mapping to stay bound")
	}
	if len(targets) != 1 || targets[0].Channel != "c" || targets[0].ID != "a" {
		t.Fatalf("unexpected targets: %+v", targets)
	}
}

func TestSchedulerResolveTargetsBoundButStaleFallsBackToBroadcast(t *testing.T) {
	store, dir := newTestStore(t)
	sessions, err := NewSessionRouter(dir, store)
	if err != nil {
		t.Fatal(err)
	}
	// Note: no EnsureSession call for ("c", "a") - the mapping table has no
	// entry, simulating a binding that's no longer in the record.
	ga := &Agent{Sessions: sessions}
	s := NewScheduler(ga, map[string]channels.Channel{}, []string{"c"}, map[string][]string{"c": {"a", "b"}}, time.Second)

	targets, bound := s.resolveTargets(Job{ID: "j", Channel: "c", Target: "a"})
	if bound {
		t.Fatal("expected a stale binding to fall back to broadcast")
	}
	if len(targets) != 2 {
		t.Fatalf("expected 2 broadcast targets, got %d", len(targets))
	}
}

func TestNewCronAddToolBroadcastFlag(t *testing.T) {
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

	out, err = tool.Execute(WithChannelContext(context.Background(), "telegram-main", "42"), []byte(`{"schedule":"* * * * *","prompt":"hi","broadcast":true}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "Created cron job") {
		t.Fatalf("unexpected output: %q", out)
	}
	jobs = cs.List()
	if len(jobs) != 2 || jobs[1].Bound() {
		t.Fatalf("expected second job to be unbound (broadcast), got %+v", jobs)
	}
}
