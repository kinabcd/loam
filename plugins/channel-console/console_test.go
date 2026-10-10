package channelconsole

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kinabcd/loam/gateway"
)

// waitFor polls cond until it returns true or the timeout elapses.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

func writeLine(t *testing.T, pw io.Writer, s string) {
	t.Helper()
	if _, err := pw.Write([]byte(s + "\n")); err != nil {
		t.Fatalf("write %q: %v", s, err)
	}
}

func TestListenMultipleCallbacks(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer pw.Close()

	sc := newScanner(pr)
	c := &ConsoleChannel{name: "console", out: io.Discard, sc: sc}

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel1()
	defer cancel2()

	var n1, n2 atomic.Int32
	if err := c.Listen(ctx1, func(gateway.InboundMessage) { n1.Add(1) }); err != nil {
		t.Fatalf("Listen 1: %v", err)
	}
	if err := c.Listen(ctx2, func(gateway.InboundMessage) { n2.Add(1) }); err != nil {
		t.Fatalf("Listen 2: %v", err)
	}

	writeLine(t, pw, "hello")
	waitFor(t, time.Second, func() bool { return n1.Load() == 1 && n2.Load() == 1 })

	// Cancelling ctx1 removes only its callback; ctx2 keeps receiving.
	cancel1()
	waitFor(t, time.Second, func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return len(sc.callbacks) == 1
	})
	writeLine(t, pw, "world")
	waitFor(t, time.Second, func() bool { return n2.Load() == 2 })
	time.Sleep(50 * time.Millisecond) // let any in-flight delivery settle
	if n1.Load() != 1 {
		t.Fatalf("n1 = %d after ctx1 cancel, want 1", n1.Load())
	}

	// Cancelling the last callback stops the scanner.
	cancel2()
	pw.Close()
	waitFor(t, time.Second, func() bool {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		return !sc.running
	})
}

// TestSharedScannerStampsChannelName verifies that a single scanner dispatches
// a line to callbacks registered by differently-named channels, stamping each
// InboundMessage with the registering channel's name.
func TestSharedScannerStampsChannelName(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer pw.Close()

	sc := newScanner(pr)
	a := &ConsoleChannel{name: "alpha", out: io.Discard, sc: sc}
	b := &ConsoleChannel{name: "beta", out: io.Discard, sc: sc}

	ctxA, cancelA := context.WithCancel(context.Background())
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelA()
	defer cancelB()

	var gotA, gotB atomic.Value
	if err := a.Listen(ctxA, func(m gateway.InboundMessage) { gotA.Store(m.ChannelName) }); err != nil {
		t.Fatalf("Listen a: %v", err)
	}
	if err := b.Listen(ctxB, func(m gateway.InboundMessage) { gotB.Store(m.ChannelName) }); err != nil {
		t.Fatalf("Listen b: %v", err)
	}

	writeLine(t, pw, "hi")
	waitFor(t, time.Second, func() bool {
		return gotA.Load() != nil && gotB.Load() != nil
	})
	if gotA.Load() != "alpha" {
		t.Fatalf("a ChannelName = %v, want alpha", gotA.Load())
	}
	if gotB.Load() != "beta" {
		t.Fatalf("b ChannelName = %v, want beta", gotB.Load())
	}
}
