package agent

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/zendev-sh/goai/provider"
)

// modelWaitWarnInterval is how long a model call may go without progress
// before it is warned about, and how often the warning repeats.
const modelWaitWarnInterval = time.Minute

// modelWait logs the progress of one step's model call, so a call that
// stalls shows where it stopped.
type modelWait struct {
	step      int
	start     time.Time
	chunks    int
	last      atomic.Int64 // UnixNano of the last progress
	streaming atomic.Bool  // the response has started
	stop      chan struct{}
}

// startModelWait starts watching a step's model call.
//   - omitted: how many images of msgs were left out of the request
func startModelWait(step int, msgs Messages, omitted int) *modelWait {
	w := &modelWait{step: step, start: time.Now(), stop: make(chan struct{})}
	w.last.Store(w.start.UnixNano())
	slog.Debug("requesting model", "step", step, "messages", len(msgs), "images", countImages(msgs), "omitted_images", omitted)
	go w.warn()
	return w
}

func (w *modelWait) responded() {
	slog.Debug("model responded", "step", w.step, "wait", sinceRounded(w.start))
	w.streaming.Store(true)
	w.last.Store(time.Now().UnixNano())
}

func (w *modelWait) chunk() {
	if w.chunks == 0 {
		slog.Debug("model first chunk", "step", w.step, "wait", sinceRounded(w.start))
	}
	w.chunks++
	w.last.Store(time.Now().UnixNano())
}

// finish ends the warnings and logs how the call ended and its token usage.
func (w *modelWait) finish(finish string, usage provider.Usage, err error) {
	close(w.stop)
	attrs := []any{
		"step", w.step, "duration", sinceRounded(w.start), "chunks", w.chunks, "finish", finish,
		"input_tokens", usage.InputTokens,
		"cache_read_tokens", usage.CacheReadTokens,
		"cache_write_tokens", usage.CacheWriteTokens,
		"output_tokens", usage.OutputTokens,
	}
	if err != nil {
		attrs = append(attrs, "error", err)
	}
	slog.Debug("model finished", attrs...)
}

func (w *modelWait) warn() {
	t := time.NewTicker(modelWaitWarnInterval)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-t.C:
			idle := time.Since(time.Unix(0, w.last.Load()))
			if idle < modelWaitWarnInterval {
				continue
			}
			phase := "response"
			if w.streaming.Load() {
				phase = "stream"
			}
			slog.Warn("still waiting for model", "step", w.step, "phase", phase,
				"idle", idle.Round(time.Second), "elapsed", time.Since(w.start).Round(time.Second))
		}
	}
}

func countImages(msgs Messages) int {
	n := 0
	for _, m := range msgs {
		for _, p := range m.Content {
			if p.Type == PartImage {
				n++
			}
		}
	}
	return n
}

func sinceRounded(t time.Time) time.Duration {
	return time.Since(t).Round(time.Millisecond)
}
