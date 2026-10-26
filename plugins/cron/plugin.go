package cron

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/gateway"
)

// defaultInterval is how often each agent's Scheduler checks for due cron
// jobs.
const defaultInterval = 20 * time.Second

// Plugin is a gateway.Plugin providing per-agent cron scheduling. Each
// agent's CronStore is loaded lazily on first use.
type Plugin struct {
	mu     sync.Mutex
	stores map[string]*CronStore // agent name -> store
}

func NewPlugin() *gateway.Plugin {
	p := &Plugin{stores: make(map[string]*CronStore)}
	return &gateway.Plugin{
		HookAgentStart:        p.hookAgentStart,
		HookSessionAgentBuilt: p.hookSessionAgentBuilt,
	}
}

// storeFor returns the agent's CronStore, loading its cron file lazily on
// first use.
func (p *Plugin) storeFor(ga *gateway.Agent) *CronStore {
	p.mu.Lock()
	defer p.mu.Unlock()
	cs, ok := p.stores[ga.Name]
	if !ok {
		var err error
		cs, err = NewCronStore(ga.LoamPath)
		if err != nil {
			slog.Error("cron: failed to load cron store", "agent", ga.Name, "error", err)
			return nil
		}
		p.stores[ga.Name] = cs
	}
	return cs
}

func (p *Plugin) hookAgentStart(ctx context.Context, ga *gateway.Agent) {
	cs := p.storeFor(ga)
	if cs == nil {
		return
	}
	go NewScheduler(ga, cs, defaultInterval).Run(ctx)
}

func (p *Plugin) hookSessionAgentBuilt(ga *gateway.Agent, ag *agent.Agent) {
	cs := p.storeFor(ga)
	if cs == nil {
		return
	}
	ag.Plugins = append(ag.Plugins, p.newAgentPlugin(cs))
}

func (p *Plugin) dispatchCronCommand(ctx context.Context, cs *CronStore, fields []string) string {
	if len(fields) < 2 {
		return "Usage: /cron list | /cron add <schedule> <prompt> | /cron del <id>"
	}
	switch fields[1] {
	case "list":
		return listJobs(cs)
	case "add":
		return p.handleCronAdd(ctx, cs, fields[2:])
	case "del":
		return p.handleCronDel(cs, fields[2:])
	default:
		return "Unknown /cron subcommand: " + fields[1] + "\nUsage: /cron list | /cron add <schedule> <prompt> | /cron del <id>"
	}
}

// handleCronAdd parses "/cron add <schedule> <prompt...>" and creates a job
// bound to the current chat. A standard cron schedule is exactly 5 fields, so
// the first 5 fields are the schedule and everything after is the prompt.
func (p *Plugin) handleCronAdd(ctx context.Context, cs *CronStore, rest []string) string {
	if len(rest) < 5 {
		return "Usage: /cron add <schedule> <prompt>\n<schedule> is a standard 5-field cron expression, e.g. /cron add 0 9 * * * standup report"
	}
	schedule := strings.Join(rest[:5], " ")
	prompt := strings.Join(rest[5:], " ")
	out, err := addJob(ctx, cs, schedule, prompt)
	if err != nil {
		return "cron: " + err.Error()
	}
	return out
}

func (p *Plugin) handleCronDel(cs *CronStore, rest []string) string {
	if len(rest) < 1 {
		return "Usage: /cron del <id>"
	}
	if err := cs.Delete(rest[0]); err != nil {
		return "cron: " + err.Error()
	}
	return "Deleted cron job " + rest[0]
}

func listJobs(cs *CronStore) string {
	jobs := cs.List()
	if len(jobs) == 0 {
		return "No cron jobs scheduled."
	}
	var b strings.Builder
	for _, j := range jobs {
		fmt.Fprintf(&b, "%s | schedule=%q | next_run_at=%s | last_run_at=%s | target=%s:%s | prompt=%q\n",
			j.ID, j.Schedule, j.NextRunAt.Format(time.RFC3339), formatOptionalTime(j.LastRunAt), j.Channel, j.Target, j.Prompt)
	}
	return b.String()
}

// newAgentPlugin exposes the cron tools and the /cron command, scoped to the
// whole agent (not per channel/chat); cron_add always binds to the current
// chat.
func (p *Plugin) newAgentPlugin(store *CronStore) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []agent.Tool {
			return []agent.Tool{newCronAddTool(store), newCronDeleteTool(store), newCronListTool(store)}
		},
		HookBeforeChat: func(ctx agent.Context, req *agent.TurnRequest) (string, bool) {
			return p.handleCronCommand(ctx, store, req.Text())
		},
	}
}

// handleCronCommand intercepts /cron commands and answers them directly,
// skipping the model call. Non-/cron input is passed through unchanged.
func (p *Plugin) handleCronCommand(ctx context.Context, cs *CronStore, input string) (string, bool) {
	fields := strings.Fields(input)
	if len(fields) == 0 || fields[0] != "/cron" {
		return "", false
	}
	return p.dispatchCronCommand(ctx, cs, fields), true
}

type cronAddInput struct {
	Schedule string `json:"schedule" jsonschema:"description=Standard 5-field cron expression (minute hour day month weekday)"`
	Prompt   string `json:"prompt" jsonschema:"description=What to tell the agent to do when this job fires"`
}

func newCronAddTool(store *CronStore) agent.Tool {
	return agent.NewTool("cron_add", "Schedule a recurring reminder or task. It is bound to the current chat and only replies there.", "⏰",
		func(ctx context.Context, in cronAddInput) (string, error) {
			return addJob(ctx, store, in.Schedule, in.Prompt)
		})
}

// addJob creates a job bound to the current chat (from the channel context
// in ctx).
func addJob(ctx context.Context, cs *CronStore, schedule, prompt string) (string, error) {
	channel, target, ok := gateway.ChannelContextFrom(ctx)
	if !ok {
		return "", fmt.Errorf("cron_add: no channel context available")
	}
	job, err := cs.Add(schedule, prompt, channel, target)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Created cron job %s, next run at %s", job.ID, job.NextRunAt.Format(time.RFC3339)), nil
}

type cronDeleteInput struct {
	ID string `json:"id" jsonschema:"description=ID of the cron job to delete"`
}

func newCronDeleteTool(store *CronStore) agent.Tool {
	return agent.NewTool("cron_delete", "Delete a scheduled job by ID. Any job belonging to this agent can be deleted, regardless of which chat created it.", "🗑️",
		func(ctx context.Context, in cronDeleteInput) (string, error) {
			if err := store.Delete(in.ID); err != nil {
				return "", err
			}
			return "Deleted cron job " + in.ID, nil
		})
}

func newCronListTool(store *CronStore) agent.Tool {
	return agent.NewTool("cron_list", "List every scheduled job for this agent, including ones created from other chats.", "📋",
		func(ctx context.Context, _ struct{}) (string, error) {
			return listJobs(store), nil
		})
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339)
}
