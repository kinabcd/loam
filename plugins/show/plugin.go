// Package show lets the agent show files to the user in the chat.
package show

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kinabcd/loam/agent"
	"github.com/kinabcd/loam/internal/media"
)

// ToolName is the name of the tool that shows a file to the user.
const ToolName = "show_to_user"

// outputPrefix starts the output of a successful show_to_user call; the
// rest is the path of the copy that was shown.
const outputPrefix = "shown to the user: "

// ParseOutput returns the path of the file shown by a successful
// show_to_user call with the given output.
func ParseOutput(output string) (string, bool) {
	p, ok := strings.CutPrefix(output, outputPrefix)
	if !ok || p == "" {
		return "", false
	}
	return p, true
}

type showInput struct {
	Path string `json:"path" jsonschema:"description=Path of the file to show (relative paths are resolved against the working directory)"`
}

// NewPlugin returns a Plugin providing the show_to_user tool. A shown file is
// copied into <loamPath>/media/, so the conversation keeps it as it was.
func NewPlugin(workingDir, loamPath string) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []agent.Tool {
			return []agent.Tool{newShowTool(workingDir, loamPath)}
		},
	}
}

func newShowTool(workingDir, loamPath string) agent.Tool {
	return agent.NewTool(ToolName,
		"Show a file to the user in the chat: images are displayed, other files are offered for download. Use it when the user should see or get a file; telling them its path is not enough.",
		"🖼️",
		func(ctx context.Context, in showInput) (string, error) {
			path := in.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(workingDir, path)
			}
			f, err := os.Open(path)
			if err != nil {
				return "", err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return "", err
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("not a regular file: %s", path)
			}
			dir, err := media.Dir(loamPath)
			if err != nil {
				return "", err
			}
			shown, err := media.Save(dir, filepath.Base(path), f)
			if err != nil {
				return "", fmt.Errorf("failed to copy %s: %w", path, err)
			}
			return outputPrefix + shown, nil
		})
}
