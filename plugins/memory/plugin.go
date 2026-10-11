package memory

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/plugins/agentsmd"
	"github.com/kinabcd/loam/plugins/exec"
	"github.com/kinabcd/loam/plugins/fs"
	"github.com/kinabcd/loam/plugins/skills"
	"github.com/zendev-sh/goai/provider"
)

// MemoryPlugin gives the agent persistent memory:
//   - Long-term memory: <loamPath>/MEMORY.md
//   - Daily notes:      <loamPath>/memory/YYYY-MM/YYYY-MM-DD.md
type MemoryPlugin struct {
	workspace string
	loamPath  string
	memoryDir string
	agent     *agent.Agent
}

// NewPlugin returns the memory Plugin. afterStep spawns a one-off
// sub-agent that writes any lasting notes to the memory files when the
// agent reports high context usage.
func NewPlugin(ag *agent.Agent, workspace, loamPath string) *agent.Plugin {
	memoryDir := filepath.Join(loamPath, "memory")
	os.MkdirAll(memoryDir, 0o755)

	mp := &MemoryPlugin{
		workspace: workspace,
		loamPath:  loamPath,
		memoryDir: memoryDir,
		agent:     ag,
	}
	return &agent.Plugin{
		Prompt:        mp.prompt,
		HookAfterStep: mp.afterStep,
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

func (mp *MemoryPlugin) prompt() string {
	b := &strings.Builder{}
	fmt.Fprintf(b, "# Long-term memory: %s\n\n%s\n\n", mp.longTermFile(), readFileOrEmpty(mp.longTermFile()))
	fmt.Fprintf(b, "# Today's note: %s\n\n%s\n\n", mp.todayFile(), readFileOrEmpty(mp.todayFile()))
	fmt.Fprintf(b, "# Yesterday's note: %s\n\n%s\n\n", mp.yesterdayFile(), readFileOrEmpty(mp.yesterdayFile()))
	return b.String()
}

func (mp *MemoryPlugin) afterStep(ctx context.Context, info agent.AfterStepInfo) (ret []provider.Message) {
	ret = info.Messages
	if len(info.Messages) == 0 || !info.HighContextUsage {
		return
	}

	subName := mp.agent.Name + "-flush"
	sub, err := agent.New(agent.AgentConfig{
		Name:          subName,
		Workspace:     mp.workspace,
		LoamPath:      mp.loamPath,
		Model:         mp.agent.Model,
		Params:        mp.agent.Params,
		ContextWindow: mp.agent.ContextWindow,
		MaxSteps:      20,
	})
	if err != nil {
		slog.Warn("memory flush: failed to create sub-agent", "agent", subName, "error", err)
		return
	}
	// snapshot seeds the sub-agent's context with this turn's messages via
	// HookBuildMessages - a fresh slice so the sub-agent can never
	// alias/mutate the real turn's data.
	snapshot := append(agent.Messages(nil), info.Messages...)
	sub.Plugins = agent.Plugins{
		{HookBuildMessages: func(ctx context.Context, _ agent.Messages) agent.Messages { return snapshot }},
		{Prompt: mp.prompt},
		agentsmd.NewPlugin(mp.workspace),
		skills.NewPlugin(mp.workspace, mp.loamPath),
		exec.NewPlugin(mp.workspace),
		fs.NewPlugin(mp.workspace),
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
	return
}
