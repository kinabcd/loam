package channelconsole

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kinabcd/loam/gateway"
)

// ConsoleChannel is a simple stdin/stdout-backed Channel. It exists so a
// gateway.Gateway can be exercised end-to-end - manually, or from tests via
// Inject - without a real messaging provider.
//
// Every ConsoleChannel shares one process-wide stdin scanner (see
// sharedScanner), so multiple named instances never compete for the same
// terminal input. Each instance keeps its own name and output.
type ConsoleChannel struct {
	name string
	out  io.Writer
	sc   *scanner

	draftsMu sync.Mutex
	drafts   map[context.Context]string // draft ctx -> draft ID
}

func (c *ConsoleChannel) Name() string { return c.name }

// Listen registers callback to receive each non-empty line read from the
// shared stdin scanner, attributed to this channel's name. It may be called
// multiple times: the scanner is started once on the first call, a ctx being
// done only removes that call's callback, and the scanner stops only when no
// callbacks remain. It returns immediately.
func (c *ConsoleChannel) Listen(ctx context.Context, fn func(gateway.InboundMessage)) error {
	return c.sc.listen(ctx, c.name, fn)
}

func (c *ConsoleChannel) Send(ctx context.Context, target string, msg gateway.OutboundMessage) error {
	fmt.Fprintf(c.out, "[%s -> %s] %s\n", c.name, target, renderOutboundMessage(msg))
	return nil
}

// SendDraft overwrites a single line with the current draft text. The ctx
// controls the draft's lifetime: when it is done the line is cleared. The
// channel generates its own draft ID, stable for the lifetime of the ctx.
func (c *ConsoleChannel) SendDraft(ctx context.Context, target string, msg gateway.OutboundMessage) error {
	c.draftsMu.Lock()
	if c.drafts == nil {
		c.drafts = make(map[context.Context]string)
	}
	draftID, ok := c.drafts[ctx]
	if !ok {
		draftID = fmt.Sprintf("%d", time.Now().UnixNano())
		c.drafts[ctx] = draftID
		go c.clearDraftLine(ctx)
	}
	c.draftsMu.Unlock()

	fmt.Fprintf(c.out, "\r[%s -> %s draft %s] %s", c.name, target, draftID, renderOutboundMessage(msg))
	return nil
}

// clearDraftLine waits for ctx to be done, then clears the draft line. It
// sleeps briefly first so the final message (sent right after the ctx is
// cancelled) is written before the line is cleared.
func (c *ConsoleChannel) clearDraftLine(ctx context.Context) {
	<-ctx.Done()
	time.Sleep(50 * time.Millisecond)
	fmt.Fprintf(c.out, "\r%s\r", strings.Repeat(" ", 80))
	c.draftsMu.Lock()
	delete(c.drafts, ctx)
	c.draftsMu.Unlock()
}

// Inject feeds a synthetic InboundMessage directly to every callback
// registered via Listen, bypassing the scanner entirely. Used by tests, and
// usable interactively from other code driving the same Gateway.
func (c *ConsoleChannel) Inject(msg gateway.InboundMessage) {
	c.sc.inject(msg)
}

// scanner is the process-wide stdin reader. It reads lines from in and
// dispatches each non-empty one to every registered callback, stamping each
// InboundMessage with the name of the channel that registered the callback.
type scanner struct {
	in io.Reader

	mu        sync.Mutex
	callbacks map[int]callback
	nextID    int
	running   bool
	done      chan struct{}
}

// callback pairs a Listen callback with the channel name that registered it,
// so the scanner can stamp InboundMessage.ChannelName per callback.
type callback struct {
	name string
	fn   func(gateway.InboundMessage)
}

func newScanner(in io.Reader) *scanner {
	return &scanner{in: in}
}

// sharedScanner is the process-wide scanner that reads os.Stdin. All
// ConsoleChannels built via New share it, so only one goroutine ever reads
// the terminal.
var sharedScanner = newScanner(os.Stdin)

// listen registers callback (attributed to name) to receive each non-empty
// line. It starts the scanner on the first call and stops it when the last
// callback is removed.
func (s *scanner) listen(ctx context.Context, name string, fn func(gateway.InboundMessage)) error {
	s.mu.Lock()
	if s.callbacks == nil {
		s.callbacks = make(map[int]callback)
	}
	id := s.nextID
	s.nextID++
	s.callbacks[id] = callback{name: name, fn: fn}
	started := !s.running
	if started {
		s.running = true
		s.done = make(chan struct{})
	}
	done := s.done
	s.mu.Unlock()

	if started {
		go s.runScanner(done)
	}

	go func() {
		<-ctx.Done()
		s.mu.Lock()
		delete(s.callbacks, id)
		if len(s.callbacks) == 0 {
			s.stopLocked()
		}
		s.mu.Unlock()
	}()
	return nil
}

// runScanner reads lines from in and dispatches each non-empty one to every
// registered callback. It stops when done is closed or in is exhausted.
func (s *scanner) runScanner(done chan struct{}) {
	sc := bufio.NewScanner(s.in)
	for sc.Scan() {
		select {
		case <-done:
			return
		default:
		}
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		s.mu.Lock()
		cbs := make([]callback, 0, len(s.callbacks))
		for _, cb := range s.callbacks {
			cbs = append(cbs, cb)
		}
		s.mu.Unlock()
		for _, cb := range cbs {
			cb.fn(gateway.InboundMessage{
				ChannelName: cb.name,
				Sender:      cb.name,
				Target:      cb.name,
				Content:     line,
			})
		}
	}
	if err := sc.Err(); err != nil {
		slog.Error("console scanner read error", "error", err)
	}
	s.mu.Lock()
	s.stopLocked()
	s.mu.Unlock()
}

// stopLocked closes done to stop the scanner, if one is running. Callers must
// hold s.mu.
func (s *scanner) stopLocked() {
	if s.running {
		s.running = false
		close(s.done)
	}
}

// inject delivers msg to every registered callback, bypassing in.
func (s *scanner) inject(msg gateway.InboundMessage) {
	s.mu.Lock()
	cbs := make([]callback, 0, len(s.callbacks))
	for _, cb := range s.callbacks {
		cbs = append(cbs, cb)
	}
	s.mu.Unlock()
	for _, cb := range cbs {
		cb.fn(msg)
	}
}

func renderOutboundMessage(msg gateway.OutboundMessage) string {
	var b strings.Builder
	for _, s := range msg.Content {
		if s.Text != "" {
			fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(s.Text))
		}
		for _, t := range s.ToolCalls {
			emoji := t.Emoji
			if emoji == "" {
				emoji = "🛠️"
			}
			fmt.Fprintf(&b, "- *%s %s*\n", emoji, t.Name)
		}
	}
	return strings.TrimSpace(b.String())
}
