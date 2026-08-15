package agent

import "path/filepath"

// NewAgentsMdPlugin returns a Plugin that loads <workspace>/AGENTS.md as
// system prompt content (see spec 5). Missing file is not an error - it
// simply contributes nothing.
func NewAgentsMdPlugin(workspace string) *Plugin {
	path := filepath.Join(workspace, "AGENTS.md")
	return &Plugin{
		Prompt: func() string {
			content := readFileOrEmpty(path)
			if content == "" {
				return ""
			}
			return "# " + path + "\n" + content
		},
	}
}
