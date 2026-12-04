package exec

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinabcd/loam/agent"
)

// NewPlugin returns a Plugin exposing the "exec" tool: run an arbitrary
// shell command in workingDir, auto-executed with no confirmation. It also
// registers the "/exec" command.
func NewPlugin(workingDir string) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []agent.Tool {
			return []agent.Tool{newExecTool(workingDir)}
		},
		Commands: func() []agent.Command {
			return []agent.Command{{
				Name:        "exec",
				Description: "run a shell command: /exec [-wd <path>] [-t <sec>] cmd",
				Run: func(ctx agent.Context, req *agent.TurnRequest) string {
					cmd, wd, timeout, ok := parseExecCommand(req.Text())
					if !ok || cmd == "" {
						return "usage: /exec [-wd <path>] [-t <sec>] cmd"
					}
					return formatRaw(runCommand(ctx, cmd, wd, timeout, workingDir))
				},
			}}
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

// waitDelay bounds how long to wait for output pipes after cancellation.
const waitDelay = 2 * time.Second

// maxOutputBytes is the max number of bytes kept for stdout/stderr.
const maxOutputBytes = 10000

type execInput struct {
	Command    string `json:"command" jsonschema:"description=The shell command to execute"`
	WorkingDir string `json:"working_dir,omitempty" jsonschema:"description=Optional working directory for the command"`
	Timeout    int    `json:"timeout,omitempty" jsonschema:"description=Optional timeout in seconds for the command execution (default 300)"`
}

// execResult holds the result of an exec run. Stdout/Stderr are truncated;
// StdoutBytes/StderrBytes are the full byte counts before truncation.
type execResult struct {
	ExitCode    int
	Error       string
	Stdout      string
	Stderr      string
	StdoutBytes int
	StderrBytes int
	Duration    time.Duration
}

func newExecTool(workingDir string) agent.Tool {
	tool := agent.NewTool("exec", "Execute a shell command and return its output. Use with caution.", "⚡️",
		func(ctx context.Context, in execInput) (string, error) {
			if in.Command == "" {
				return "", fmt.Errorf("command is required")
			}
			return formatRaw(runCommand(ctx, in.Command, in.WorkingDir, in.Timeout, workingDir)), nil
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
	killTreeOnCancel(cmd)
	// Stops waiting on pipes still held by processes that escaped the kill.
	cmd.WaitDelay = waitDelay

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	ret := execResult{
		Stdout:      truncate(stdout.String(), maxOutputBytes),
		Stderr:      truncate(stderr.String(), maxOutputBytes),
		StdoutBytes: stdout.Len(),
		StderrBytes: stderr.Len(),
		Duration:    time.Since(start),
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		ret.ExitCode = exitErr.ExitCode()
	} else if err != nil {
		ret.Error = err.Error()
		ret.ExitCode = -1
	}
	if cmdCtx.Err() == context.DeadlineExceeded {
		ret.Error = fmt.Sprintf("Command timed out after %ds", timeoutSeconds)
	}
	return ret
}

// formatRaw renders an execResult as plain text, shared by the /exec
// command and the exec tool.
func formatRaw(ret execResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "exit: %d (%.2fs)\n", ret.ExitCode, ret.Duration.Seconds())
	if ret.Error != "" {
		fmt.Fprintf(&b, "error: %s\n", ret.Error)
	}
	writeSection(&b, "stdout", ret.Stdout, ret.StdoutBytes)
	writeSection(&b, "stderr", ret.Stderr, ret.StderrBytes)
	return b.String()
}

func writeSection(b *strings.Builder, name, content string, totalBytes int) {
	fmt.Fprintf(b, "─── %s (%d B) ───\n", name, totalBytes)
	if content == "" {
		b.WriteString("(no output)\n")
		return
	}
	b.WriteString(content)
	if !strings.HasSuffix(content, "\n") {
		b.WriteString("\n")
	}
	if totalBytes > len(content) {
		fmt.Fprintf(b, "[... truncated: showing 1~%d of %d bytes]\n", len(content), totalBytes)
	}
}

// truncate shortens s to at most n bytes without splitting a UTF-8 rune;
// the omitted byte count is reported by formatRaw's truncation marker.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
