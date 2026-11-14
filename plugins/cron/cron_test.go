package cron

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zendev-sh/goai/provider"

	"github.com/kinabcd/loam/agent"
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

// runCronCommand runs the plugin's /cron command on the given input text.
func runCronCommand(t *testing.T, p *Plugin, cs *CronStore, ctx context.Context, input string) string {
	t.Helper()
	cmds := p.newAgentPlugin(cs).Commands()
	if len(cmds) != 1 || cmds[0].Name != "cron" {
		t.Fatalf("Commands() = %+v, want a single 'cron' command", cmds)
	}
	msgs := agent.Messages{{
		Role:    provider.RoleUser,
		Content: []provider.Part{{Type: provider.PartText, Text: input}},
	}}
	req := &agent.TurnRequest{RequestMessage: msgs[0], InitMessages: msgs}
	return cmds[0].Run(agent.NewContext(ctx), req)
}

func TestCronCommandList(t *testing.T) {
	p, cs := newTestCronPlugin(t)

	out := runCronCommand(t, p, cs, context.Background(), "/cron list")
	if out != "No cron jobs scheduled." {
		t.Fatalf("unexpected list output: %q", out)
	}

	if _, err := cs.Add("* * * * *", "p", "c", "t"); err != nil {
		t.Fatal(err)
	}
	out = runCronCommand(t, p, cs, context.Background(), "/cron list")
	if !strings.Contains(out, "schedule=") || !strings.Contains(out, "prompt=") {
		t.Fatalf("unexpected list output: %q", out)
	}
}

func TestCronCommandAddAndDel(t *testing.T) {
	p, cs := newTestCronPlugin(t)
	ctx := gateway.WithChannelContext(context.Background(), "telegram-main", "42")

	out := runCronCommand(t, p, cs, ctx, "/cron add 0 9 * * * remind me to stretch")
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

	out = runCronCommand(t, p, cs, ctx, "/cron del "+jobs[0].ID)
	if !strings.Contains(out, "Deleted cron job") {
		t.Fatalf("unexpected del output: %q", out)
	}
	if len(cs.List()) != 0 {
		t.Fatalf("expected 0 jobs after del, got %d", len(cs.List()))
	}
}

func TestCronCommandAddErrors(t *testing.T) {
	p, cs := newTestCronPlugin(t)
	ctx := gateway.WithChannelContext(context.Background(), "c", "t")

	// Missing schedule/prompt (fewer than 5 schedule fields).
	out := runCronCommand(t, p, cs, ctx, "/cron add")
	if !strings.Contains(out, "Usage") {
		t.Fatalf("expected usage hint, got %q", out)
	}
	// Invalid schedule.
	out = runCronCommand(t, p, cs, ctx, "/cron add not a schedule here do it")
	if !strings.Contains(out, "invalid cron schedule") {
		t.Fatalf("expected invalid schedule error, got %q", out)
	}
	// Unknown subcommand.
	out = runCronCommand(t, p, cs, ctx, "/cron frobnicate")
	if !strings.Contains(out, "Unknown /cron subcommand") {
		t.Fatalf("expected unknown subcommand error, got %q", out)
	}
	// Deleting a nonexistent id.
	out = runCronCommand(t, p, cs, ctx, "/cron del nope")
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

func TestHookAgentStopWaitsForScheduler(t *testing.T) {
	p := &Plugin{stores: make(map[string]*CronStore), schedulers: make(map[*gateway.Agent]chan struct{})}
	ga := &gateway.Agent{Name: "a", LoamPath: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	p.hookAgentStart(ctx, ga)
	done := p.schedulers[ga]

	cancel()
	p.hookAgentStop(ga)
	select {
	case <-done:
	default:
		t.Fatal("hookAgentStop returned before the Scheduler stopped")
	}
	if _, ok := p.schedulers[ga]; ok {
		t.Fatal("scheduler entry not removed")
	}
}
