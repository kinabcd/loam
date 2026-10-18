package gateway

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
)

// fakeConsoleChannel is a minimal in-package stand-in for the real console
// channel (plugins/channel-console). It exists so gateway's own tests can
// build and drive a Channel without importing that plugin package, which
// would create an import cycle (channel-console imports gateway).
type fakeConsoleChannel struct {
	name   string
	sender string
	in     io.Reader
	out    io.Writer

	mu       sync.Mutex
	callback func(InboundMessage)
}

func newFakeConsoleChannel(name, sender string, in io.Reader, out io.Writer) *fakeConsoleChannel {
	return &fakeConsoleChannel{name: name, sender: sender, in: in, out: out}
}

func (c *fakeConsoleChannel) Name() string { return c.name }

func (c *fakeConsoleChannel) Listen(ctx context.Context, callback func(InboundMessage)) error {
	c.mu.Lock()
	c.callback = callback
	c.mu.Unlock()

	go func() {
		scanner := bufio.NewScanner(c.in)
	Loop:
		for scanner.Scan() {
			if ctx.Err() != nil {
				break Loop
			}
			line := scanner.Text()
			if strings.TrimSpace(line) == "" {
				continue
			}
			callback(InboundMessage{
				ChannelName: c.name,
				Sender:      c.sender,
				Target:      c.sender,
				Content:     line,
			})
		}
		if err := scanner.Err(); err != nil {
			slog.Error("fake console channel read error", "channel", c.name, "error", err)
		}
	}()
	return nil
}

func (c *fakeConsoleChannel) Send(ctx context.Context, target string, msg OutboundMessage) error {
	fmt.Fprintf(c.out, "[%s -> %s] %s\n", c.name, target, renderTestMessage(msg))
	return nil
}

func (c *fakeConsoleChannel) SendDraft(ctx context.Context, target string, msg OutboundMessage) error {
	fmt.Fprintf(c.out, "\r[%s -> %s draft] %s", c.name, target, renderDraft(msg))
	return nil
}

func renderTestMessage(msg OutboundMessage) string {
	var b strings.Builder
	for _, s := range msg.Content {
		if s.Text != "" {
			fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(s.Text))
		}
		for _, t := range s.ToolCalls {
			fmt.Fprintf(&b, "- *🛠️ %s*\n", t.Name)
		}
	}
	return strings.TrimSpace(b.String())
}

// renderDraft mirrors the channels' draft renderers: it includes each tool
// call's output so far, so tests can assert on draft tool output.
func renderDraft(msg OutboundMessage) string {
	var b strings.Builder
	for _, s := range msg.Content {
		if s.Text != "" {
			fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(s.Text))
		}
		for _, t := range s.ToolCalls {
			if t.Output == "" && !t.IsError {
				fmt.Fprintf(&b, "- *🛠️ %s* …\n", t.Name)
				continue
			}
			out := strings.TrimSpace(t.Output)
			if t.IsError {
				out = strings.TrimPrefix(out, "error: ")
			}
			if r := []rune(out); len(r) > 200 {
				out = string(r[:200]) + "…"
			}
			if t.IsError {
				fmt.Fprintf(&b, "- *🛠️ %s* ❌ %s\n", t.Name, out)
			} else {
				fmt.Fprintf(&b, "- *🛠️ %s* %s\n", t.Name, out)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// Inject feeds a synthetic InboundMessage directly to the registered callback.
func (c *fakeConsoleChannel) Inject(msg InboundMessage) {
	c.mu.Lock()
	cb := c.callback
	c.mu.Unlock()
	if cb != nil {
		cb(msg)
	}
}

// fakeConsoleProvider is a ChannelProvider that builds fakeConsoleChannels,
// for tests that exercise the provider-based channel construction path.
type fakeConsoleProvider struct{}

func (fakeConsoleProvider) Type() string { return "console" }

func (fakeConsoleProvider) New(name string, cc ChannelConfig) (Channel, error) {
	return newFakeConsoleChannel(name, "console", strings.NewReader(""), io.Discard), nil
}
