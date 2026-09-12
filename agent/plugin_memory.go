package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
)

// MemoryPlugin gives the agent persistent memory (see spec 5):
//   - Long-term memory: <loamPath>/MEMORY.md
//   - Daily notes:      <loamPath>/memory/YYYY-MM/YYYY-MM-DD.md
type MemoryPlugin struct {
	workspace string
	loamPath  string
	memoryDir string
	agent     *Agent
}

// NewMemoryPlugin returns the memory Plugin. AfterChat spawns a one-off
// sub-agent (MaxSteps fixed at 20, independent of the parent's MaxSteps)
// that writes any lasting notes to the memory files - unless skipPersist is
// true, which means this call is itself running inside that flush sub-agent
// (see AfterChat below), so it returns immediately instead of recursing.
func NewMemoryPlugin(agent *Agent, workspace, loamPath string) *Plugin {
	memoryDir := filepath.Join(loamPath, "memory")
	os.MkdirAll(memoryDir, 0o755)

	mp := &MemoryPlugin{
		workspace: workspace,
		loamPath:  loamPath,
		memoryDir: memoryDir,
		agent:     agent,
	}
	return &Plugin{
		Prompt:        mp.Prompt,
		HookAfterChat: mp.AfterChat,
	}
}

func readFileOrEmpty(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func (mp *MemoryPlugin) longTermFile() string {
	return filepath.Join(mp.loamPath, "MEMORY.md")
}

func (mp *MemoryPlugin) dailyFile(t time.Time) string {
	name := t.Format("2006-01-02")
	return filepath.Join(mp.memoryDir, name[0:7], name+".md")
}

func (mp *MemoryPlugin) todayFile() string {
	return mp.dailyFile(time.Now())
}

func (mp *MemoryPlugin) yesterdayFile() string {
	return mp.dailyFile(time.Now().AddDate(0, 0, -1))
}

func (mp *MemoryPlugin) Prompt() string {
	b := &strings.Builder{}
	fmt.Fprintf(b, "# Long-term memory: %s\n\n%s\n\n", mp.longTermFile(), readFileOrEmpty(mp.longTermFile()))
	fmt.Fprintf(b, "# Today's note: %s\n\n%s\n\n", mp.todayFile(), readFileOrEmpty(mp.todayFile()))
	fmt.Fprintf(b, "# Yesterday's note: %s\n\n%s\n\n", mp.yesterdayFile(), readFileOrEmpty(mp.yesterdayFile()))
	return b.String()
}

func (mp *MemoryPlugin) AfterChat(ctx context.Context, messages []provider.Message, result *goai.TextResult, skipPersist bool) {
	if skipPersist {
		return
	}
	if len(messages) == 0 {
		return
	}
	last := result.Steps[len(result.Steps)-1]
	contextTokens := last.Usage.InputTokens + last.Usage.CacheReadTokens + last.Usage.CacheWriteTokens + last.Usage.OutputTokens
	if contextTokens <= mp.agent.ContextWindow/2 {
		return
	}

	subName := mp.agent.Name + "-flush"
	sub, err := New(AgentConfig{
		Name:          subName,
		Workspace:     mp.workspace,
		LoamPath:      mp.loamPath,
		Model:         mp.agent.Model,
		ExtraOptions:  mp.agent.ExtraOptions,
		ContextWindow: mp.agent.ContextWindow,
		MaxSteps:      20,
	})
	if err != nil {
		slog.Warn("memory flush: failed to create sub-agent", "agent", subName, "error", err)
		return
	}
	// skipPersist keeps this sub-agent's own turn from being persisted (see
	// Agent.skipPersist); it has no SessionPlugin of its own either, so
	// there's nothing to persist even without this flag. snapshot seeds its
	// context with this turn's messages via HookBuildMessages - a fresh
	// slice so the sub-agent can never alias/mutate the real turn's data.
	sub.skipPersist = true
	snapshot := append([]provider.Message(nil), messages...)
	sub.Plugins = Plugins{
		{HookBuildMessages: func(ctx context.Context, _ []provider.Message) []provider.Message { return snapshot }},
		NewAgentsMdPlugin(mp.workspace),
		NewSkillsPlugin(mp.workspace, mp.loamPath),
		NewExecPlugin(mp.workspace),
		NewFsPlugin(mp.workspace),
		NewMemoryPlugin(sub, mp.workspace, mp.loamPath),
	}

	prompt := strings.Join([]string{
		"Write any lasting notes to your memory files now.",
		"Do not respond to the user. Just save the memory.",
		"long-term memory file: " + mp.longTermFile(),
		"today's daily note: " + mp.todayFile(),
	}, "\n")

	slog.Info("memory flush started", "agent", subName)
	if _, err := sub.Process(ctx, prompt); err != nil {
		slog.Warn("memory flush failed", "agent", subName, "error", err)
	}
	slog.Info("memory flush finished", "agent", subName)
}
