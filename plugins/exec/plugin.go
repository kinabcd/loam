package exec

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/kinabcd/loam/agent"
)

// NewPlugin returns a Plugin exposing the "exec" tool: run an arbitrary
// shell command in workingDir, auto-executed with no confirmation. It also
// intercepts the user's "/exec" command via HookBeforeChat.
func NewPlugin(workingDir string) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []agent.Tool {
			return []agent.Tool{newExecTool(workingDir)}
		},
		HookBeforeChat: func(ctx agent.Context, messages agent.Messages) (agent.Messages, string, bool) {
			cmd, wd, timeout, ok := parseExecCommand(messages.LastText())
			if !ok {
				return messages, "", false
			}
			if cmd == "" {
				return messages, "usage: /exec [-wd <path>] [-t <sec>] cmd", true
			}
			return messages, formatRaw(runCommand(ctx, cmd, wd, timeout, workingDir)), true
		},
	}
}

// parseExecCommand parses "/exec [-wd <path>] [-t <sec>] cmd" and reports
// whether the input is an /exec command.
func parseExecCommand(input string) (command, workingDir string, timeout int, ok bool) {
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "/exec") {
		return "", "", 0, false
	}
	rest := s[len("/exec"):]
	if rest != "" && !strings.HasPrefix(rest, " ") {
		return "", "", 0, false
	}
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&workingDir, "wd", "", "working directory")
	fs.IntVar(&timeout, "t", 0, "timeout in seconds")
	if err := fs.Parse(strings.Fields(rest)); err != nil {
		return "", "", 0, false
	}
	return strings.Join(fs.Args(), " "), workingDir, timeout, true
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

func newExecTool(workingDir string) agent.Tool {
	tool := agent.NewTool("exec", "Execute a shell command and return its output. Use with caution.", "⚡️",
		func(ctx context.Context, in execInput) (string, error) {
			if in.Command == "" {
				return "", fmt.Errorf("command is required")
			}
			ret := runCommand(ctx, in.Command, in.WorkingDir, in.Timeout, workingDir)
			out, _ := xml.Marshal(ret)
			return string(out), nil
		})
	tool.ResolveInput = agent.ResolveInputThen("exec", func(ctx context.Context, in execInput) (string, error) {
		return in.Command, nil
	})
	return tool
}

// runCommand executes command in dir (falling back to defaultDir) with a
// timeout (default 300s).
func runCommand(ctx context.Context, command, dir string, timeoutSeconds int, defaultDir string) execResult {
	if dir == "" {
		dir = defaultDir
	}
	if timeoutSeconds <= 0 {
		timeoutSeconds = 300
	}
	timeout := time.Duration(timeoutSeconds) * time.Second

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(cmdCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", command)
	} else {
		cmd = exec.CommandContext(cmdCtx, "sh", "-c", command)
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
	return ret
}

// formatRaw renders an execResult as plain text for direct user output.
func formatRaw(ret execResult) string {
	var b strings.Builder
	if ret.ExitCode != 0 {
		fmt.Fprintf(&b, "exit code: %d\n", ret.ExitCode)
	}
	if ret.Error != "" {
		fmt.Fprintf(&b, "error: %s\n", ret.Error)
	}
	if ret.Stdout != "" {
		b.WriteString(ret.Stdout)
	}
	if ret.Stderr != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(ret.Stderr)
	}
	if b.Len() == 0 {
		return "(no output)"
	}
	return b.String()
}

// truncate shortens s to at most n runes, appending a marker when cut.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "...[truncated]"
}
