package agentsmd

import (
	"os"
	"path/filepath"

	"github.com/kinabcd/loam/agent"
)

// NewPlugin returns a Plugin that loads <workspace>/AGENTS.md as system
// prompt content. Missing file is not an error - it simply contributes
// nothing.
func NewPlugin(workspace string) *agent.Plugin {
	path := filepath.Join(workspace, "AGENTS.md")
	return &agent.Plugin{
		Prompt: func() string {
			content := readFileOrEmpty(path)
			if content == "" {
				return ""
			}
			return "# " + path + "\n" + content
		},
	}
}

func readFileOrEmpty(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}
