package exec

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"time"

	"github.com/zendev-sh/goai"

	"github.com/kinabcd/loam/agent"
)

// NewPlugin returns a Plugin exposing the "exec" tool: run an arbitrary
// shell command in workingDir, auto-executed with no confirmation.
func NewPlugin(workingDir string) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []goai.Tool {
			return []goai.Tool{newExecTool(workingDir)}
		},
	}
}

type execInput struct {
	Command    string `json:"command" jsonschema:"description=The shell command to execute"`
	WorkingDir string `json:"working_dir,omitempty" jsonschema:"description=Optional working directory for the command"`
	Timeout    int    `json:"timeout,omitempty" jsonschema:"description=Optional timeout in seconds for the command execution (default 300)"`
}

type execResult struct {
	XMLName  xml.Name `xml:"result"`
	ExitCode int      `xml:"exit_code,attr"`
	Error    string   `xml:"error,omitempty"`
	Stdout   string   `xml:"stdout,omitempty"`
	Stderr   string   `xml:"stderr,omitempty"`
}

func newExecTool(workingDir string) goai.Tool {
	return goai.NewTool("exec", "Execute a shell command and return its output. Use with caution.",
		func(ctx context.Context, in execInput) (string, error) {
			dir := workingDir
			if in.WorkingDir != "" {
				dir = in.WorkingDir
			}
			timeoutSeconds := in.Timeout
			if timeoutSeconds <= 0 {
				timeoutSeconds = 300
			}
			timeout := time.Duration(timeoutSeconds) * time.Second

			if in.Command == "" {
				return "", fmt.Errorf("command is required")
			}

			cmdCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			var cmd *exec.Cmd
			if runtime.GOOS == "windows" {
				cmd = exec.CommandContext(cmdCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", in.Command)
			} else {
				cmd = exec.CommandContext(cmdCtx, "sh", "-c", in.Command)
			}
			cmd.Dir = dir

			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			err := cmd.Run()
			ret := execResult{
				Stdout: truncate(stdout.String(), 10000),
				Stderr: truncate(stderr.String(), 10000),
			}

			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				ret.ExitCode = exitErr.ExitCode()
			} else if err != nil {
				ret.Error = err.Error()
				ret.ExitCode = -1
			}
			if cmdCtx.Err() == context.DeadlineExceeded {
				ret.Error = fmt.Sprintf("Command timed out after %v", timeout)
			}
			out, _ := xml.Marshal(ret)
			return string(out), nil
		})
}

// truncate shortens s to at most n runes, appending a marker when cut.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "...[truncated]"
}
