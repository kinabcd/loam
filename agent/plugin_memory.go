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
)

// MemoryPlugin gives the agent persistent memory (see spec 5):
//   - Long-term memory: <loamPath>/MEMORY.md
//   - Daily notes:      <loamPath>/memory/YYYY-MM-DD.md
type MemoryPlugin struct {
	workspace string
	loamPath  string
	memoryDir string
	agent     *Agent

	flushAfterChat bool
}

// NewMemoryPlugin returns the memory Plugin. When flushAfterChat is true,
// AfterChat spawns a one-off sub-agent (MaxSteps fixed at 20, independent of
// the parent's MaxSteps) that writes any lasting notes to the memory files.
func NewMemoryPlugin(agent *Agent, workspace, loamPath string, flushAfterChat bool) *Plugin {
	memoryDir := filepath.Join(loamPath, "memory")
	os.MkdirAll(memoryDir, 0o755)

	mp := &MemoryPlugin{
		workspace:      workspace,
		loamPath:       loamPath,
		memoryDir:      memoryDir,
		agent:          agent,
		flushAfterChat: flushAfterChat,
	}
	return &Plugin{
		Prompt:    mp.Prompt,
		AfterChat: mp.AfterChat,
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
	return filepath.Join(mp.memoryDir, t.Format("2006-01-02")+".md")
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

func (mp *MemoryPlugin) AfterChat(ctx context.Context, result *goai.TextResult) {
	if !mp.flushAfterChat {
		return
	}
	if len(mp.agent.Session.Messages) == 0 {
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
		Session:       mp.agent.Session.Clone(),
		MaxSteps:      20,
	})
	if err != nil {
		slog.Warn("memory flush: failed to create sub-agent", "agent", subName, "error", err)
		return
	}
	// The clone shares the real session's ID purely so the sub-agent's
	// context matches; it must never be persisted back (see Agent.skipPersist).
	sub.skipPersist = true
	sub.Plugins = []*Plugin{
		NewAgentsMdPlugin(mp.workspace),
		NewSkillsPlugin(mp.workspace, mp.loamPath),
		NewExecPlugin(mp.workspace),
		NewFsPlugin(mp.workspace),
		NewMemoryPlugin(sub, mp.workspace, mp.loamPath, false),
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
