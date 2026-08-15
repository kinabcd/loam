package agent

import "path/filepath"

// NewSoulPlugin returns a Plugin that loads <loamPath>/SOUL.md as system
// prompt content (see spec 5). Missing file is not an error - it simply
// contributes nothing.
func NewSoulPlugin(loamPath string) *Plugin {
	path := filepath.Join(loamPath, "SOUL.md")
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
