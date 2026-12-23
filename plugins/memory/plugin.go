package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kinabcd/loam/agent"
)

// MemoryPlugin gives the agent persistent memory:
//   - Long-term memory: <loamPath>/MEMORY.md
//   - Daily notes:      <loamPath>/memory/YYYY-MM/YYYY-MM-DD.md
//
// The long-term memory in the system prompt is a per-session snapshot, kept
// unchanged until the session is compacted so the prompt cache stays valid.
type MemoryPlugin struct {
	workspace string
	loamPath  string
	memoryDir string
	cacheDir  string
	sessionID string

	mu sync.Mutex
	// ownWrites holds this turn's pending write/edit calls on MEMORY.md, by
	// tool call ID.
	ownWrites map[string]bool
}

// snapshotMaxAge is how long an unused snapshot is kept before it is
// cleaned up.
const snapshotMaxAge = 7 * 24 * time.Hour

// NewPlugin returns the memory Plugin for the session identified by
// sessionID.
func NewPlugin(workspace, loamPath, sessionID string) *agent.Plugin {
	memoryDir := filepath.Join(loamPath, "memory")
	os.MkdirAll(memoryDir, 0o755)

	mp := &MemoryPlugin{
		workspace: workspace,
		loamPath:  loamPath,
		memoryDir: memoryDir,
		cacheDir:  filepath.Join(loamPath, "memory-cache"),
		sessionID: sessionID,
		ownWrites: map[string]bool{},
	}
	return &agent.Plugin{
		Prompt:               mp.prompt,
		HookBeforeChat:       mp.beforeChat,
		HookBeforeToolCall:   mp.beforeToolCall,
		HookAfterToolCall:    mp.afterToolCall,
		HookBeforeCompacting: mp.beforeCompacting,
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

func (mp *MemoryPlugin) snapshotFile() string {
	return filepath.Join(mp.cacheDir, mp.sessionID+".md")
}

// seenFile holds the MEMORY.md content this session last knew about, once it
// differs from the snapshot.
func (mp *MemoryPlugin) seenFile() string {
	return filepath.Join(mp.cacheDir, mp.sessionID+".seen.md")
}

// snapshot returns this session's long-term memory snapshot, taking one from
// MEMORY.md when the session has none yet.
func (mp *MemoryPlugin) snapshot() string {
	if data, err := os.ReadFile(mp.snapshotFile()); err == nil {
		return string(data)
	}
	mp.cleanSnapshots()
	memory := readFileOrEmpty(mp.longTermFile())
	if err := os.MkdirAll(mp.cacheDir, 0o755); err != nil {
		slog.Warn("memory snapshot: failed to create cache dir", "error", err)
		return memory
	}
	if err := os.WriteFile(mp.snapshotFile(), []byte(memory), 0o644); err != nil {
		slog.Warn("memory snapshot: failed to save", "session", mp.sessionID, "error", err)
	}
	return memory
}

// cleanSnapshots removes snapshots older than snapshotMaxAge.
func (mp *MemoryPlugin) cleanSnapshots() {
	entries, err := os.ReadDir(mp.cacheDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() || time.Since(info.ModTime()) < snapshotMaxAge {
			continue
		}
		os.Remove(filepath.Join(mp.cacheDir, e.Name()))
	}
}

func (mp *MemoryPlugin) prompt() string {
	b := &strings.Builder{}
	fmt.Fprintf(b, "# Long-term memory: %s\n\n", mp.longTermFile())
	fmt.Fprintf(b, "This is a snapshot taken when the session started; the file may have changed since.\n\n")
	fmt.Fprintf(b, "%s\n\n", mp.snapshot())
	fmt.Fprintf(b, "# Daily notes: %s\n\nRead them when you need recent context.\n\n", filepath.Join(mp.memoryDir, "YYYY-MM", "YYYY-MM-DD.md"))
	return b.String()
}

// beforeChat appends a reminder to the turn's user message when MEMORY.md has
// changed since this session last knew it. The reminder stays in the history
// sent to the model, but not in RequestMessage, so the user does not see it.
func (mp *MemoryPlugin) beforeChat(ctx agent.Context, req *agent.TurnRequest) {
	if len(req.InitMessages) == 0 || !mp.memoryChanged() {
		return
	}
	last := len(req.InitMessages) - 1
	msg := req.InitMessages[last]
	msg.Content = append(slices.Clone(msg.Content), agent.Part{Type: agent.PartText, Text: mp.changedReminder()})
	req.InitMessages = append(slices.Clone(req.InitMessages[:last]), msg)
	mp.markSeen()
}

func (mp *MemoryPlugin) changedReminder() string {
	changed := "has changed"
	if info, err := os.Stat(mp.longTermFile()); err == nil {
		changed += " (modified at " + info.ModTime().Format("2006-01-02 15:04 Mon -07:00") + ")"
	}
	return "<system-reminder>\n" +
		"The long-term memory file " + mp.longTermFile() + " " + changed + " since the version in your system prompt, probably by another session. " +
		"Read it if it may matter for this conversation.\n" +
		"</system-reminder>"
}

// memoryChanged reports whether MEMORY.md differs from what this session
// last knew.
func (mp *MemoryPlugin) memoryChanged() bool {
	known, err := os.ReadFile(mp.seenFile())
	if err != nil {
		if known, err = os.ReadFile(mp.snapshotFile()); err != nil {
			return false
		}
	}
	return readFileOrEmpty(mp.longTermFile()) != string(known)
}

// markSeen records the current MEMORY.md as known to this session.
func (mp *MemoryPlugin) markSeen() {
	if err := os.WriteFile(mp.seenFile(), []byte(readFileOrEmpty(mp.longTermFile())), 0o644); err != nil {
		slog.Warn("memory: failed to record the seen MEMORY.md", "session", mp.sessionID, "error", err)
	}
}

// beforeToolCall notes the session's own changes to MEMORY.md, so they do
// not trigger a reminder.
func (mp *MemoryPlugin) beforeToolCall(ctx agent.Context, step int, tool agent.Tool, call agent.ToolCall) {
	if call.Name != "write" && call.Name != "edit" {
		return
	}
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(call.Input, &in) != nil || mp.absPath(in.Path) != mp.longTermFile() {
		return
	}
	mp.mu.Lock()
	mp.ownWrites[call.ID] = true
	mp.mu.Unlock()
}

func (mp *MemoryPlugin) afterToolCall(ctx agent.Context, step int, result agent.ToolResult) {
	mp.mu.Lock()
	own := mp.ownWrites[result.ToolCallID]
	delete(mp.ownWrites, result.ToolCallID)
	mp.mu.Unlock()
	if own && !result.IsError {
		mp.markSeen()
	}
}

// flushMaxSteps keeps the flush within the room left by the compaction
// threshold.
const flushMaxSteps = 5

// beforeCompacting forks the turn to write lasting notes to the memory files
// before the history is compacted. The fork shares the turn's prompt cache.
func (mp *MemoryPlugin) beforeCompacting(ctx agent.Context, messages agent.Messages) {
	// compaction invalidates the prompt cache anyway, so the snapshot can be
	// refreshed for free
	defer mp.dropSnapshot()
	turn := ctx.Turn()
	if len(messages) == 0 || turn == nil {
		return
	}

	req := *turn
	req.Tools = mp.guardTools(req.Tools)
	prompt := strings.Join([]string{
		"The conversation history is about to be compacted. Write any lasting notes to your memory files now.",
		"Do not respond to the user and do not do anything else; only the memory files can be read or written.",
		"Keep it short: append new notes, and read a file first only when you need to change what it already says.",
		"long-term memory file: " + mp.longTermFile(),
		"today's daily note: " + mp.todayFile(),
	}, "\n")

	slog.Info("memory flush started", "session", mp.sessionID)
	if _, err := ctx.Fork(&req, messages, prompt, flushMaxSteps); err != nil {
		slog.Warn("memory flush failed", "session", mp.sessionID, "error", err)
	}
	slog.Info("memory flush finished", "session", mp.sessionID)
}

// guardTools keeps the tools' definitions, so the prompt cache still matches,
// but only lets read, write and edit run on the memory files.
func (mp *MemoryPlugin) guardTools(tools []agent.Tool) []agent.Tool {
	guarded := make([]agent.Tool, len(tools))
	for i, t := range tools {
		execute := t.Execute
		allowed := t.Name == "read" || t.Name == "write" || t.Name == "edit"
		t.Execute = func(ctx context.Context, input json.RawMessage) (string, error) {
			if !allowed {
				return "", errFlushOnly
			}
			var in struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return "", err
			}
			if !mp.isMemoryFile(in.Path) {
				return "", errFlushOnly
			}
			return execute(ctx, input)
		}
		guarded[i] = t
	}
	return guarded
}

var errFlushOnly = errors.New("only the memory files can be read or written while saving memory")

func (mp *MemoryPlugin) absPath(path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(mp.workspace, path)
	}
	return filepath.Clean(path)
}

func (mp *MemoryPlugin) isMemoryFile(path string) bool {
	path = mp.absPath(path)
	if path == mp.longTermFile() {
		return true
	}
	rel, err := filepath.Rel(mp.memoryDir, path)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

// dropSnapshot makes the next turn take a fresh snapshot.
func (mp *MemoryPlugin) dropSnapshot() {
	for _, f := range []string{mp.snapshotFile(), mp.seenFile()} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			slog.Warn("memory snapshot: failed to remove", "session", mp.sessionID, "error", err)
		}
	}
}
