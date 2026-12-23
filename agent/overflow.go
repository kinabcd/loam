package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zendev-sh/goai"

	"github.com/kinabcd/loam/internal/media"
)

// Tool outputs longer than savedOutputMinLen characters are moved to files
// when they overflow the context, leaving their first and last
// savedOutputEdgeLen characters in the history.
const (
	savedOutputMinLen  = 1000
	savedOutputEdgeLen = 250
)

// savedOutputMaxAge is how long a saved tool output is kept.
const savedOutputMaxAge = 7 * 24 * time.Hour

func isContextOverflow(err error) bool {
	var overflow *goai.ContextOverflowError
	return errors.As(err, &overflow)
}

// saveToolOutputs returns a copy of msgs with the long tool outputs of its
// last tool round moved to files. It reports false when there are none.
func (a *Agent) saveToolOutputs(msgs Messages) (Messages, bool) {
	dir, err := filepath.Abs(filepath.Join(a.LoamPath, "tool-output"))
	if err != nil {
		slog.Warn("agent: failed to locate the tool output directory", "error", err)
		return msgs, false
	}
	cleanSavedOutputs(dir)

	out := slices.Clone(msgs)
	changed := 0
	for i := len(out) - 1; i >= 0 && out[i].Role != RoleAssistant; i-- {
		if out[i].Role != RoleTool {
			continue
		}
		out[i].Content = slices.Clone(out[i].Content)
		for j, p := range out[i].Content {
			if p.Type != PartToolResult {
				continue
			}
			if short, ok := saveToolOutput(dir, p); ok {
				out[i].Content[j].ToolOutput = short
				changed++
			}
		}
	}
	if changed > 0 {
		slog.Info("moved tool outputs to files to fit the context", "outputs", changed, "dir", dir)
	}
	return out, changed > 0
}

// saveToolOutput saves a tool result's output to a file in dir and returns
// what stands for it in the history. It reports false for a short output.
func saveToolOutput(dir string, p Part) (string, bool) {
	runes := []rune(p.ToolOutput)
	if len(runes) <= savedOutputMinLen {
		return "", false
	}
	where := "it could not be saved"
	path, err := media.Save(dir, p.ToolName+".txt", strings.NewReader(p.ToolOutput))
	if err != nil {
		slog.Warn("agent: failed to save a tool output", "tool", p.ToolName, "error", err)
	} else {
		where = "the full output is in " + path + ", read it in parts and only if needed"
	}
	note := fmt.Sprintf("\n[... %d characters left out to fit the context; the tool has already run, %s ...]\n", len(runes)-2*savedOutputEdgeLen, where)
	return string(runes[:savedOutputEdgeLen]) + note + string(runes[len(runes)-savedOutputEdgeLen:]), true
}

// cleanSavedOutputs removes the files in dir older than savedOutputMaxAge.
func cleanSavedOutputs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() || time.Since(info.ModTime()) < savedOutputMaxAge {
			continue
		}
		os.Remove(filepath.Join(dir, e.Name()))
	}
}
