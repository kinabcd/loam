package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zendev-sh/goai"

	"github.com/kinabcd/loam/agent"
)

// channelContext carries the (channel, target) a message arrived on, so
// tools invoked while handling it (namely cron_add) can bind to "here"
// without the model having to say which chat that is.
type channelContext struct {
	Channel string
	Target  string
}

type channelContextKey struct{}

// WithChannelContext attaches the current (channel, target) to ctx (see
// specs/gateway.md 6 step 3).
func WithChannelContext(ctx context.Context, channel, target string) context.Context {
	return context.WithValue(ctx, channelContextKey{}, channelContext{Channel: channel, Target: target})
}

func channelContextFrom(ctx context.Context) (channelContext, bool) {
	cc, ok := ctx.Value(channelContextKey{}).(channelContext)
	return cc, ok
}

// NewCronPlugin exposes cron_add/cron_delete/cron_list tools backed by
// store, scoped to the whole agent (not per channel/chat) except for
// cron_add's default binding behavior (see specs/gateway.md 7.3).
func NewCronPlugin(store *CronStore) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []goai.Tool {
			return []goai.Tool{newCronAddTool(store), newCronDeleteTool(store), newCronListTool(store)}
		},
	}
}

type cronAddInput struct {
	Schedule  string `json:"schedule" jsonschema:"description=Standard 5-field cron expression (minute hour day month weekday)"`
	Prompt    string `json:"prompt" jsonschema:"description=What to tell the agent to do when this job fires"`
	Broadcast bool   `json:"broadcast,omitempty" jsonschema:"description=If true, do not bind to the current chat - notify every chat this agent can reach instead"`
}

func newCronAddTool(store *CronStore) goai.Tool {
	return goai.NewTool("cron_add", "Schedule a recurring reminder or task. By default it is bound to the current chat and only replies there; set broadcast=true to notify every chat this agent can reach instead.",
		func(ctx context.Context, in cronAddInput) (string, error) {
			var channel, target string
			if !in.Broadcast {
				if cc, ok := channelContextFrom(ctx); ok {
					channel, target = cc.Channel, cc.Target
				}
			}
			job, err := store.Add(in.Schedule, in.Prompt, channel, target)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Created cron job %s, next run at %s", job.ID, job.NextRunAt.Format(time.RFC3339)), nil
		})
}

type cronDeleteInput struct {
	ID string `json:"id" jsonschema:"description=ID of the cron job to delete"`
}

func newCronDeleteTool(store *CronStore) goai.Tool {
	return goai.NewTool("cron_delete", "Delete a scheduled job by ID. Any job belonging to this agent can be deleted, regardless of which chat created it.",
		func(ctx context.Context, in cronDeleteInput) (string, error) {
			if err := store.Delete(in.ID); err != nil {
				return "", err
			}
			return "Deleted cron job " + in.ID, nil
		})
}

func newCronListTool(store *CronStore) goai.Tool {
	return goai.NewTool("cron_list", "List every scheduled job for this agent, including ones created from other chats.",
		func(ctx context.Context, _ struct{}) (string, error) {
			jobs := store.List()
			if len(jobs) == 0 {
				return "No cron jobs scheduled.", nil
			}
			var b strings.Builder
			for _, j := range jobs {
				target := "broadcast"
				if j.Bound() {
					target = j.Channel + ":" + j.Target
				}
				fmt.Fprintf(&b, "%s | schedule=%q | next_run_at=%s | last_run_at=%s | target=%s | prompt=%q\n",
					j.ID, j.Schedule, j.NextRunAt.Format(time.RFC3339), formatOptionalTime(j.LastRunAt), target, j.Prompt)
			}
			return b.String(), nil
		})
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339)
}
