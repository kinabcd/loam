package cron

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kinabcd/loam/gateway"
)

func newTestCronStore(t *testing.T) *CronStore {
	t.Helper()
	cs, err := NewCronStore(t.TempDir())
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

func TestCronStoreAddRequiresTarget(t *testing.T) {
	cs := newTestCronStore(t)
	if _, err := cs.Add("* * * * *", "p", "c", ""); err == nil {
		t.Fatal("expected error when target is empty")
	}
	// An empty channel is allowed: it marks an internal job whose target is
	// already the session ID.
	job, err := cs.Add("* * * * *", "p", "", "session-123")
	if err != nil {
		t.Fatalf("expected empty channel to be allowed: %v", err)
	}
	if job.Channel != "" || job.Target != "session-123" {
		t.Fatalf("unexpected job binding: %+v", job)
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
	sessions, err := gateway.NewSessionRouter(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.EnsureSession("c", "a"); err != nil {
		t.Fatal(err)
	}
	ga := &gateway.Agent{Sessions: sessions}
	s := NewScheduler(ga, newTestCronStore(t), time.Second)

	channel, target, ok := s.resolveTarget(Job{ID: "j", Channel: "c", Target: "a"})
	if !ok {
		t.Fatal("expected job with a live session mapping to resolve")
	}
	if channel != "c" || target != "a" {
		t.Fatalf("unexpected target: %s/%s", channel, target)
	}
}

func TestSchedulerResolveTargetStaleIsSkipped(t *testing.T) {
	sessions, err := gateway.NewSessionRouter(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Note: no EnsureSession call for ("c", "a") - the mapping table has no
	// entry, simulating a binding that's no longer in the record.
	ga := &gateway.Agent{Sessions: sessions}
	s := NewScheduler(ga, newTestCronStore(t), time.Second)

	if _, _, ok := s.resolveTarget(Job{ID: "j", Channel: "c", Target: "a"}); ok {
		t.Fatal("expected a stale binding to be skipped")
	}
}

func TestSchedulerResolveTargetInternalAlwaysResolves(t *testing.T) {
	sessions, err := gateway.NewSessionRouter(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ga := &gateway.Agent{Sessions: sessions}
	s := NewScheduler(ga, newTestCronStore(t), time.Second)

	// An internal job (empty channel) resolves without any router entry.
	channel, target, ok := s.resolveTarget(Job{ID: "j", Channel: "", Target: "session-123"})
	if !ok {
		t.Fatal("expected an internal job to always resolve")
	}
	if channel != "" || target != "session-123" {
		t.Fatalf("unexpected target: %s/%s", channel, target)
	}
}

func newTestCronPlugin(t *testing.T) (*Plugin, *CronStore) {
	t.Helper()
	p := &Plugin{stores: make(map[string]*CronStore)}
	cs := newTestCronStore(t)
	p.stores["test"] = cs
	return p, cs
}

func TestHookInboundMessagePassesThroughNonCron(t *testing.T) {
	p, _ := newTestCronPlugin(t)
	ga := &gateway.Agent{Name: "test", LoamPath: t.TempDir()}

	out, skip := p.hookInboundMessage(context.Background(), ga, &gateway.InboundMessage{Content: "hello"})
	if skip {
		t.Fatalf("expected non-/cron message to pass through, got %q", out)
	}
	// /cronfoo is not a /cron command either.
	if _, skip := p.hookInboundMessage(context.Background(), ga, &gateway.InboundMessage{Content: "/cronfoo bar"}); skip {
		t.Fatal("expected /cronfoo to pass through")
	}
}

func TestHookInboundMessageList(t *testing.T) {
	p, cs := newTestCronPlugin(t)
	ga := &gateway.Agent{Name: "test", LoamPath: t.TempDir()}

	out, skip := p.hookInboundMessage(context.Background(), ga, &gateway.InboundMessage{Content: "/cron list"})
	if !skip {
		t.Fatal("expected /cron list to be intercepted")
	}
	if out != "No cron jobs scheduled." {
		t.Fatalf("unexpected list output: %q", out)
	}

	if _, err := cs.Add("* * * * *", "p", "c", "t"); err != nil {
		t.Fatal(err)
	}
	out, _ = p.hookInboundMessage(context.Background(), ga, &gateway.InboundMessage{Content: "/cron list"})
	if !strings.Contains(out, "schedule=") || !strings.Contains(out, "prompt=") {
		t.Fatalf("unexpected list output: %q", out)
	}
}

func TestHookInboundMessageAddAndDel(t *testing.T) {
	p, cs := newTestCronPlugin(t)
	ga := &gateway.Agent{Name: "test", LoamPath: t.TempDir()}
	ctx := gateway.WithChannelContext(context.Background(), "telegram-main", "42")

	out, skip := p.hookInboundMessage(ctx, ga, &gateway.InboundMessage{Content: "/cron add 0 9 * * * remind me to stretch"})
	if !skip {
		t.Fatal("expected /cron add to be intercepted")
	}
	if !strings.Contains(out, "Created cron job") {
		t.Fatalf("unexpected add output: %q", out)
	}
	jobs := cs.List()
	if len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(jobs))
	}
	if jobs[0].Channel != "telegram-main" || jobs[0].Target != "42" {
		t.Fatalf("expected job bound to telegram-main/42, got %+v", jobs[0])
	}
	if jobs[0].Prompt != "remind me to stretch" {
		t.Fatalf("unexpected prompt: %q", jobs[0].Prompt)
	}

	out, _ = p.hookInboundMessage(ctx, ga, &gateway.InboundMessage{Content: "/cron del " + jobs[0].ID})
	if !strings.Contains(out, "Deleted cron job") {
		t.Fatalf("unexpected del output: %q", out)
	}
	if len(cs.List()) != 0 {
		t.Fatalf("expected 0 jobs after del, got %d", len(cs.List()))
	}
}

func TestHookInboundMessageAddErrors(t *testing.T) {
	p, cs := newTestCronPlugin(t)
	ga := &gateway.Agent{Name: "test", LoamPath: t.TempDir()}
	ctx := gateway.WithChannelContext(context.Background(), "c", "t")

	// Missing schedule/prompt (fewer than 5 schedule fields).
	out, _ := p.hookInboundMessage(ctx, ga, &gateway.InboundMessage{Content: "/cron add"})
	if !strings.Contains(out, "Usage") {
		t.Fatalf("expected usage hint, got %q", out)
	}
	// Invalid schedule.
	out, _ = p.hookInboundMessage(ctx, ga, &gateway.InboundMessage{Content: "/cron add not a schedule here do it"})
	if !strings.Contains(out, "invalid cron schedule") {
		t.Fatalf("expected invalid schedule error, got %q", out)
	}
	// Unknown subcommand.
	out, _ = p.hookInboundMessage(ctx, ga, &gateway.InboundMessage{Content: "/cron frobnicate"})
	if !strings.Contains(out, "Unknown /cron subcommand") {
		t.Fatalf("expected unknown subcommand error, got %q", out)
	}
	// Deleting a nonexistent id.
	out, _ = p.hookInboundMessage(ctx, ga, &gateway.InboundMessage{Content: "/cron del nope"})
	if !strings.Contains(out, "no cron job with id") {
		t.Fatalf("expected delete error, got %q", out)
	}
	if len(cs.List()) != 0 {
		t.Fatalf("expected no jobs to be created, got %d", len(cs.List()))
	}
}

func TestNewCronAddTool(t *testing.T) {
	// Exercises the actual Tool wiring (schema + Execute), not just
	// CronStore directly, so a regression in the tool's JSON shape would
	// show up here too.
	cs := newTestCronStore(t)
	tool := newCronAddTool(cs)

	out, err := tool.Execute(gateway.WithChannelContext(context.Background(), "telegram-main", "42"), []byte(`{"schedule":"* * * * *","prompt":"hi"}`))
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
