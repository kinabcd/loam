package channels

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
)

// ConsoleChannel is a simple stdin/stdout-backed Channel. It exists so a
// gateway.Gateway can be exercised end-to-end - manually, or from tests via
// Inject - without a real messaging provider (see specs/gateway.md: "驗證方面
// 可以先用 mock channel 來驗證"). It implements TypingIndicator and
// DraftSender too, so the router's streaming path (see specs/gateway.md 6.1)
// can be observed as plain text on stdout.
type ConsoleChannel struct {
	name   string
	sender string // fixed identity attributed to lines typed at the terminal
	in     io.Reader
	out    io.Writer

	mu       sync.Mutex
	callback func(InboundMessage)
}

// NewConsoleChannel creates a ConsoleChannel reading from os.Stdin and
// writing to os.Stdout, with a fixed sender/target identity of "console".
func NewConsoleChannel(name string) *ConsoleChannel {
	return NewConsoleChannelIO(name, "console", os.Stdin, os.Stdout)
}

// NewConsoleChannelIO creates a ConsoleChannel over arbitrary reader/writer,
// primarily for tests that want to feed input and capture output without a
// real terminal.
func NewConsoleChannelIO(name, sender string, in io.Reader, out io.Writer) *ConsoleChannel {
	return &ConsoleChannel{name: name, sender: sender, in: in, out: out}
}

func (c *ConsoleChannel) Name() string { return c.name }

// Listen starts a goroutine that turns each non-empty line read from in into
// an InboundMessage attributed to the fixed sender/target identity. It
// returns immediately; stopping happens when ctx is done or in is exhausted.
func (c *ConsoleChannel) Listen(ctx context.Context, callback func(InboundMessage)) error {
	c.mu.Lock()
	c.callback = callback
	c.mu.Unlock()

	go func() {
		scanner := bufio.NewScanner(c.in)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return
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
			slog.Error("console channel read error", "channel", c.name, "error", err)
		}
	}()
	return nil
}

func (c *ConsoleChannel) Send(ctx context.Context, target string, msg OutboundMessage) error {
	fmt.Fprintf(c.out, "[%s -> %s] %s\n", c.name, target, msg.Content)
	return nil
}

func (c *ConsoleChannel) SendTyping(ctx context.Context, target string) error {
	slog.Debug("console typing", "channel", c.name, "target", target)
	return nil
}

func (c *ConsoleChannel) SendDraft(ctx context.Context, target, draftID, text string) error {
	fmt.Fprintf(c.out, "\r[%s -> %s draft %s] %s", c.name, target, draftID, text)
	return nil
}

func (c *ConsoleChannel) ClearDraft(ctx context.Context, target, draftID string) error {
	fmt.Fprintf(c.out, "\r%s\r", strings.Repeat(" ", 80))
	return nil
}

// Inject feeds a synthetic InboundMessage directly to whatever callback was
// registered via Listen, bypassing in entirely. Used by tests, and usable
// interactively from other code driving the same Gateway.
func (c *ConsoleChannel) Inject(msg InboundMessage) {
	c.mu.Lock()
	cb := c.callback
	c.mu.Unlock()
	if cb != nil {
		cb(msg)
	}
}
