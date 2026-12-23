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
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/kinabcd/loam/agent"
)

// NewPlugin returns a Plugin exposing the "exec" tool: run an arbitrary
// shell command in workingDir, auto-executed with no confirmation. It also
// registers the "/exec" command.
//   - jobs: where background jobs live; nil disables background mode, along
//     with the "exec_status" and "exec_kill" tools and the "/jobs" and "/kill"
//     commands
func NewPlugin(workingDir string, jobs *Jobs) *agent.Plugin {
	return &agent.Plugin{
		Tools: func() []agent.Tool {
			if jobs == nil {
				return []agent.Tool{newExecTool(workingDir)}
			}
			return []agent.Tool{
				newBackgroundExecTool(workingDir, jobs),
				newStatusTool(jobs),
				newKillTool(jobs),
			}
		},
		Commands: func() []agent.Command {
			cmds := []agent.Command{{
				Name:        "exec",
				Description: "run a shell command: " + execUsage(jobs != nil),
				Run: func(ctx agent.Context, req *agent.TurnRequest) string {
					args, ok := parseExecCommand(req.Text(), jobs != nil)
					if !ok || args.command == "" {
						return "usage: " + execUsage(jobs != nil)
					}
					if args.detach {
						return startDetached(args.command, args.workingDir, args.timeout, workingDir)
					}
					if args.background {
						return startBackground(ctx, jobs, args.command, args.workingDir, args.timeout, workingDir)
					}
					return formatRaw(runCommand(ctx, args.command, args.workingDir, args.timeout, workingDir))
				},
			}}
			if jobs == nil {
				return cmds
			}
			return append(cmds, agent.Command{
				Name:        "jobs",
				Description: "list background jobs, or show one: /jobs [id]",
				Run: func(ctx agent.Context, req *agent.TurnRequest) string {
					arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Text()), "/jobs"))
					if arg == "" {
						return jobs.formatJobList()
					}
					out, err := jobStatus(ctx, jobs, arg, 0)
					if err != nil {
						return err.Error()
					}
					return out
				},
			}, agent.Command{
				Name:        "kill",
				Description: "kill a background job: /kill <id>",
				Run: func(ctx agent.Context, req *agent.TurnRequest) string {
					arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Text()), "/kill"))
					if arg == "" {
						return "usage: /kill <id>"
					}
					out, err := killJob(ctx, jobs, arg)
					if err != nil {
						return err.Error()
					}
					return out
				},
			})
		},
	}
}

func execUsage(background bool) string {
	if background {
		return "/exec [-wd <path>] [-t <sec>] [-bg | -detach] cmd"
	}
	return "/exec [-wd <path>] [-t <sec>] cmd"
}

type execArgs struct {
	command    string
	workingDir string
	timeout    int
	background bool
	detach     bool
}

// parseExecCommand parses "/exec [-wd <path>] [-t <sec>] [-bg | -detach] cmd"
// and reports whether the input is an /exec command. -bg and -detach are
// accepted only when background is true.
func parseExecCommand(input string, background bool) (execArgs, bool) {
	var args execArgs
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "/exec") {
		return execArgs{}, false
	}
	rest := s[len("/exec"):]
	if rest != "" && !strings.HasPrefix(rest, " ") {
		return execArgs{}, false
	}
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&args.workingDir, "wd", "", "working directory")
	fs.IntVar(&args.timeout, "t", 0, "timeout in seconds")
	if background {
		fs.BoolVar(&args.background, "bg", false, "run in the background")
		fs.BoolVar(&args.detach, "detach", false, "run detached from Loam")
	}
	if err := fs.Parse(strings.Fields(rest)); err != nil {
		return execArgs{}, false
	}
	args.command = strings.Join(fs.Args(), " ")
	return args, true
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

type backgroundExecInput struct {
	Command    string `json:"command" jsonschema:"description=The shell command to execute"`
	WorkingDir string `json:"working_dir,omitempty" jsonschema:"description=Optional working directory for the command"`
	Timeout    int    `json:"timeout,omitempty" jsonschema:"description=Optional timeout in seconds (default 300; no limit in the background unless set)"`
	Background bool   `json:"background,omitempty" jsonschema:"description=Run in the background and return a job id at once; check it with exec_status. Use for servers, watchers and other long-running commands"`
	Detach     bool   `json:"detach,omitempty" jsonschema:"description=Run fully detached from Loam and return its pid at once: no output, no job, no notification, never killed by Loam. Use for processes that must outlive Loam; redirect output in the command to keep it. Cannot be combined with timeout"`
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

const execToolDescription = "Execute a shell command and return its output. Use with caution."

func newExecTool(workingDir string) agent.Tool {
	tool := agent.NewTool("exec", execToolDescription, "⚡️",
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

func newBackgroundExecTool(workingDir string, jobs *Jobs) agent.Tool {
	tool := agent.NewTool("exec", execToolDescription, "⚡️",
		func(ctx context.Context, in backgroundExecInput) (string, error) {
			if in.Command == "" {
				return "", fmt.Errorf("command is required")
			}
			if in.Detach {
				return startDetached(in.Command, in.WorkingDir, in.Timeout, workingDir), nil
			}
			if in.Background {
				return startBackground(ctx, jobs, in.Command, in.WorkingDir, in.Timeout, workingDir), nil
			}
			return formatRaw(runCommand(ctx, in.Command, in.WorkingDir, in.Timeout, workingDir)), nil
		})
	tool.ResolveInput = agent.ResolveInputThen("exec", func(ctx context.Context, in backgroundExecInput) (string, error) {
		return in.Command, nil
	})
	return tool
}

type statusInput struct {
	ID   int `json:"id,omitempty" jsonschema:"description=Job id; omit to list all background jobs"`
	Wait int `json:"wait,omitempty" jsonschema:"description=Optional seconds to wait for the job to finish before reporting"`
}

func newStatusTool(jobs *Jobs) agent.Tool {
	return agent.NewTool("exec_status", "Show background jobs started by exec, or one job's status and latest output.", "📋",
		func(ctx context.Context, in statusInput) (string, error) {
			if in.ID == 0 {
				return jobs.formatJobList(), nil
			}
			return jobStatus(ctx, jobs, strconv.Itoa(in.ID), time.Duration(in.Wait)*time.Second)
		})
}

type killInput struct {
	ID int `json:"id" jsonschema:"description=Job id"`
}

func newKillTool(jobs *Jobs) agent.Tool {
	return agent.NewTool("exec_kill", "Kill a background job started by exec, with all its child processes.", "🛑",
		func(ctx context.Context, in killInput) (string, error) {
			return killJob(ctx, jobs, strconv.Itoa(in.ID))
		})
}

// startDetached starts command detached from loam and reports its pid.
func startDetached(command, dir string, timeoutSeconds int, defaultDir string) string {
	if timeoutSeconds > 0 {
		return "failed to start: timeout cannot be used with detach"
	}
	if dir == "" {
		dir = defaultDir
	}
	cmd, err := startDetachedCmd(func() *exec.Cmd { return shellCommand(context.Background(), command, dir) })
	if err != nil {
		return fmt.Sprintf("failed to start: %v", err)
	}
	pid := cmd.Process.Pid
	go cmd.Wait()
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("detached (pid %d); Loam no longer tracks it", pid)
	}
	return fmt.Sprintf("detached (pid %d); Loam no longer tracks it, stop it with: kill -- -%d", pid, pid)
}

// startBackground starts a background job and reports its id.
func startBackground(ctx context.Context, jobs *Jobs, command, dir string, timeoutSeconds int, defaultDir string) string {
	if dir == "" {
		dir = defaultDir
	}
	j, err := jobs.start(ctx, command, dir, timeoutSeconds)
	if err != nil {
		return fmt.Sprintf("failed to start: %v", err)
	}
	if jobs.notify == nil {
		return fmt.Sprintf("started job %d (pid %d); check it with exec_status", j.id, j.pid)
	}
	return fmt.Sprintf("started job %d (pid %d); you will be told when it finishes", j.id, j.pid)
}

func jobStatus(ctx context.Context, jobs *Jobs, id string, wait time.Duration) (string, error) {
	n, err := parseJobID(id)
	if err != nil {
		return "", err
	}
	j := jobs.get(n)
	if j == nil {
		return "", fmt.Errorf("no job %d", n)
	}
	jobs.wait(ctx, j, wait)
	return jobs.formatJob(j), nil
}

func killJob(ctx context.Context, jobs *Jobs, id string) (string, error) {
	n, err := parseJobID(id)
	if err != nil {
		return "", err
	}
	j := jobs.get(n)
	if j == nil {
		return "", fmt.Errorf("no job %d", n)
	}
	if j.finished() {
		return fmt.Sprintf("job %d already finished: %s", n, jobs.status(j)), nil
	}
	jobs.kill(ctx, j)
	return jobs.formatJob(j), nil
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

	cmd := newShellCmd(cmdCtx, command, dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	tree, err := cmd.start()
	if err == nil {
		err = cmd.Wait()
		tree.release()
	}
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

// shellCommand builds the command that runs command in the platform's shell.
func shellCommand(ctx context.Context, command, dir string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	cmd.Dir = dir
	return cmd
}

// shellCmd is a shell command whose whole process tree is killed when its
// context is done.
type shellCmd struct {
	*exec.Cmd
	tree atomic.Pointer[procTree]
}

func newShellCmd(ctx context.Context, command, dir string) *shellCmd {
	c := &shellCmd{Cmd: shellCommand(ctx, command, dir)}
	prepareTree(c.Cmd)
	c.Cancel = func() error {
		if t := c.tree.Load(); t != nil {
			return t.kill()
		}
		return c.Process.Kill()
	}
	// Stops waiting on pipes still held by processes that escaped the kill.
	c.WaitDelay = waitDelay
	return c
}

// start starts the command and returns its process tree, which the caller
// releases when done with it.
func (c *shellCmd) start() (*procTree, error) {
	if err := c.Cmd.Start(); err != nil {
		return nil, err
	}
	t := attachTree(c.Cmd)
	c.tree.Store(t)
	return t, nil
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
