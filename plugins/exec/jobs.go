package exec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// maxFinishedJobs is how many finished jobs are kept; older ones are dropped.
const maxFinishedJobs = 20

// NotifyFunc is called when a background job finishes and nobody is waiting
// on it.
//   - ctx: the context of the tool call that started the job, without its
//     cancellation
//   - text: the job's status and latest output, ready to show to the agent
type NotifyFunc func(ctx context.Context, text string)

// Jobs holds background jobs. Its lifetime is up to its owner, which should
// call KillAll when done with it.
type Jobs struct {
	notify NotifyFunc

	mu     sync.Mutex
	nextID int
	jobs   map[int]*job
	closed bool
}

// NewJobs returns an empty job set. notify may be nil.
func NewJobs(notify NotifyFunc) *Jobs {
	return &Jobs{notify: notify, nextID: 1, jobs: map[int]*job{}}
}

// job is a command running in the background. It runs until every process
// of its tree has exited, not just the shell.
type job struct {
	id      int
	command string
	pid     int
	tree    *procTree
	start   time.Time
	stdout  *tailBuffer
	stderr  *tailBuffer
	done    chan struct{}

	// guarded by Jobs.mu
	watchers   int    // callers waiting on the job, who will see its result
	killed     bool   // killed by exec_kill or /kill, whose caller sees the result
	stopReason string // why the job was killed, if it was
	shellDone  bool   // the shell has exited; its children may still run
	end        time.Time
	exitCode   int
	err        string
}

// KillAll kills every running job, waits a while for them to finish, and
// stops notifications.
func (js *Jobs) KillAll() {
	js.mu.Lock()
	js.closed = true
	var running []*job
	for _, j := range js.jobs {
		if !j.finished() {
			running = append(running, j)
		}
	}
	js.mu.Unlock()
	for _, j := range running {
		js.terminate(j, "Killed")
	}
	t := time.NewTimer(killWait)
	defer t.Stop()
	for _, j := range running {
		select {
		case <-j.done:
		case <-t.C:
			return
		}
	}
}

// treePollInterval is how often a job whose shell has exited checks whether
// the rest of its process tree is gone.
const treePollInterval = 200 * time.Millisecond

// start runs command in dir in the background. timeoutSeconds <= 0 means no
// limit.
func (js *Jobs) start(ctx context.Context, command, dir string, timeoutSeconds int) (*job, error) {
	js.mu.Lock()
	closed := js.closed
	js.mu.Unlock()
	if closed {
		return nil, errors.New("background jobs are shut down")
	}

	// Output goes through pipes of our own, so the shell's exit is seen even
	// while its children still hold them.
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return nil, err
	}
	cmd := newShellCmd(context.Background(), command, dir)
	cmd.Stdout, cmd.Stderr = outW, errW
	j := &job{
		command: command,
		stdout:  &tailBuffer{max: maxOutputBytes},
		stderr:  &tailBuffer{max: maxOutputBytes},
		done:    make(chan struct{}),
	}
	j.start = time.Now()
	tree, err := cmd.start()
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return nil, err
	}
	j.pid, j.tree = cmd.Process.Pid, tree

	var copies sync.WaitGroup
	copies.Add(2)
	go func() { defer copies.Done(); io.Copy(j.stdout, outR) }()
	go func() { defer copies.Done(); io.Copy(j.stderr, errR) }()

	js.mu.Lock()
	j.id = js.nextID
	js.nextID++
	js.jobs[j.id] = j
	js.pruneLocked()
	js.mu.Unlock()

	var timer *time.Timer
	if timeoutSeconds > 0 {
		timer = time.AfterFunc(time.Duration(timeoutSeconds)*time.Second, func() {
			js.terminate(j, fmt.Sprintf("Command timed out after %ds", timeoutSeconds))
		})
	}

	notifyCtx := context.WithoutCancel(ctx)
	go func() {
		err := cmd.Wait()
		exitCode, errMsg := 0, ""
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if err != nil {
			exitCode, errMsg = -1, err.Error()
		}
		js.mu.Lock()
		j.shellDone, j.exitCode = true, exitCode
		js.mu.Unlock()

		for j.tree.alive() {
			time.Sleep(treePollInterval)
		}
		if timer != nil {
			timer.Stop()
		}
		// processes that left the tree may still hold the pipes
		copied := make(chan struct{})
		go func() { copies.Wait(); close(copied) }()
		select {
		case <-copied:
		case <-time.After(waitDelay):
		}
		outR.Close()
		errR.Close()

		j.tree.release()

		js.mu.Lock()
		j.end = time.Now()
		j.err = cmp.Or(j.stopReason, errMsg)
		notify := js.notify != nil && !js.closed && j.watchers == 0 && !j.killed
		js.mu.Unlock()
		close(j.done)

		if notify {
			js.notify(notifyCtx, fmt.Sprintf("[background job %d finished]\n%s", j.id, js.formatJob(j)))
		}
	}()
	return j, nil
}

// terminate kills the job's process tree, recording reason as why it ended.
func (js *Jobs) terminate(j *job, reason string) {
	js.mu.Lock()
	if j.finished() {
		js.mu.Unlock()
		return
	}
	if j.stopReason == "" {
		j.stopReason = reason
	}
	js.mu.Unlock()
	j.tree.kill()
}

// pruneLocked drops the oldest finished jobs beyond maxFinishedJobs.
func (js *Jobs) pruneLocked() {
	var finished []int
	for id, j := range js.jobs {
		if j.finished() {
			finished = append(finished, id)
		}
	}
	if len(finished) <= maxFinishedJobs {
		return
	}
	sort.Ints(finished)
	for _, id := range finished[:len(finished)-maxFinishedJobs] {
		delete(js.jobs, id)
	}
}

func (js *Jobs) get(id int) *job {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.jobs[id]
}

func (js *Jobs) list() []*job {
	js.mu.Lock()
	defer js.mu.Unlock()
	jobs := make([]*job, 0, len(js.jobs))
	for _, j := range js.jobs {
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].id < jobs[b].id })
	return jobs
}

func (j *job) finished() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// wait blocks until the job finishes, d elapses or ctx is done. While
// waiting, the job's completion is not notified.
func (js *Jobs) wait(ctx context.Context, j *job, d time.Duration) {
	if d <= 0 {
		return
	}
	js.mu.Lock()
	j.watchers++
	js.mu.Unlock()
	defer func() {
		js.mu.Lock()
		j.watchers--
		js.mu.Unlock()
	}()

	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-j.done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// killWait bounds how long kill waits for the job to finish.
const killWait = 5 * time.Second

// kill kills the job and waits, for a while, for it to finish.
func (js *Jobs) kill(ctx context.Context, j *job) {
	js.mu.Lock()
	j.killed = true
	js.mu.Unlock()
	js.terminate(j, "Killed")
	t := time.NewTimer(killWait)
	defer t.Stop()
	select {
	case <-j.done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// status renders a one-line summary of the job.
func (js *Jobs) status(j *job) string {
	js.mu.Lock()
	defer js.mu.Unlock()
	if !j.finished() {
		s := fmt.Sprintf("running (%.0fs)", time.Since(j.start).Seconds())
		if j.shellDone {
			s += fmt.Sprintf(", shell exited %d but its child processes still run", j.exitCode)
		}
		return s
	}
	s := fmt.Sprintf("exited %d (%.2fs)", j.exitCode, j.end.Sub(j.start).Seconds())
	if j.err != "" {
		s += ", " + j.err
	}
	return s
}

// formatJobList renders every job as one line.
func (js *Jobs) formatJobList() string {
	jobs := js.list()
	if len(jobs) == 0 {
		return "no background jobs"
	}
	var b strings.Builder
	for _, j := range jobs {
		fmt.Fprintf(&b, "[%d] %s: %s\n", j.id, js.status(j), j.command)
	}
	return b.String()
}

// formatJob renders the job's status and the tail of its output.
func (js *Jobs) formatJob(j *job) string {
	var b strings.Builder
	fmt.Fprintf(&b, "job %d (pid %d): %s\n", j.id, j.pid, js.status(j))
	fmt.Fprintf(&b, "command: %s\n", j.command)
	writeTailSection(&b, "stdout", j.stdout)
	writeTailSection(&b, "stderr", j.stderr)
	return b.String()
}

func writeTailSection(b *strings.Builder, name string, t *tailBuffer) {
	content, total := t.snapshot()
	fmt.Fprintf(b, "─── %s (%d B) ───\n", name, total)
	if content == "" {
		b.WriteString("(no output)\n")
		return
	}
	if total > len(content) {
		fmt.Fprintf(b, "[... truncated: showing last %d of %d bytes]\n", len(content), total)
	}
	b.WriteString(content)
	if !strings.HasSuffix(content, "\n") {
		b.WriteString("\n")
	}
}

func parseJobID(s string) (int, error) {
	id, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid job id %q", s)
	}
	return id, nil
}

// tailBuffer is a concurrency-safe writer that keeps only the last max bytes.
type tailBuffer struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	total int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total += len(p)
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// snapshot returns the kept output, starting at a rune boundary, and the
// total number of bytes written.
func (t *tailBuffer) snapshot() (string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.buf
	if len(b) < t.total {
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return string(b), t.total
}
