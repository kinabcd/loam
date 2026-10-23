package channeltelegram

import (
	"strings"
	"testing"

	"github.com/kinabcd/loam/gateway"
)

func stepText(s string) gateway.StepMessage { return gateway.StepMessage{Text: s} }

func TestRenderOutboundMessageEmpty(t *testing.T) {
	// The initial "processing" draft is an empty message; it must render to
	// no chunks (the keep-alive loop treats an empty chunk list as "no draft").
	if chunks := renderOutboundMessage(gateway.OutboundMessage{}); len(chunks) != 0 {
		t.Fatalf("expected 0 chunks for empty message, got %d: %q", len(chunks), chunks)
	}
}

func TestRenderOutboundMessagePacksSteps(t *testing.T) {
	msg := gateway.OutboundMessage{Content: []gateway.StepMessage{
		stepText("a"),
		stepText("b"),
		stepText("c"),
	}}
	chunks := renderOutboundMessage(msg)
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk, got %d: %q", len(chunks), chunks)
	}
	if !strings.Contains(chunks[0], "a") || !strings.Contains(chunks[0], "b") || !strings.Contains(chunks[0], "c") {
		t.Fatalf("expected all steps in one chunk, got %q", chunks[0])
	}
}

func TestRenderOutboundMessageSplitsWhenFull(t *testing.T) {
	// Two steps that together exceed the limit must land in separate chunks.
	big := strings.Repeat("x", maxMessageLen-6)
	msg := gateway.OutboundMessage{Content: []gateway.StepMessage{
		stepText(big),
		stepText("tail"),
	}}
	chunks := renderOutboundMessage(msg)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if len(c) > maxMessageLen {
			t.Fatalf("chunk exceeds limit: %d", len(c))
		}
	}
}

func TestRenderOutboundMessageSplitsOversizedStep(t *testing.T) {
	// A single step over the limit is split by "# " paragraph and the pieces
	// are packed; it cannot merge with a preceding step.
	para := func(h string, body int) string { return h + "\n" + strings.Repeat("y", body) }
	msg := gateway.OutboundMessage{Content: []gateway.StepMessage{
		stepText("lead"),
		stepText(para("# one", maxMessageLen-100) + "\n" + para("# two", maxMessageLen-100)),
	}}
	chunks := renderOutboundMessage(msg)
	// "lead" alone, then the two paragraphs (too big to pack together).
	if len(chunks) != 3 {
		t.Fatalf("expected 3 chunks, got %d: %q", len(chunks), chunks)
	}
	if !strings.Contains(chunks[0], "lead") {
		t.Fatalf("chunk 0 should be the lead step, got %q", chunks[0])
	}
	if !strings.Contains(chunks[1], "# one") {
		t.Fatalf("chunk 1 should contain '# one', got %q", chunks[1])
	}
	if !strings.Contains(chunks[2], "# two") {
		t.Fatalf("chunk 2 should contain '# two', got %q", chunks[2])
	}
	for _, c := range chunks {
		if len(c) > maxMessageLen {
			t.Fatalf("chunk exceeds limit: %d", len(c))
		}
	}
}

func TestSplitStepPacksSmallPieces(t *testing.T) {
	// Pieces that individually fit the limit are packed to fill each chunk.
	para := func(h string, body int) string { return h + "\n" + strings.Repeat("y", body) }
	s := para("# one", 100) + "\n" + para("# two", 100) + "\n" + para("# three", 100)
	chunks := splitStep(s)
	// All three paragraphs fit in one chunk.
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk, got %d: %q", len(chunks), chunks)
	}
	for _, h := range []string{"# one", "# two", "# three"} {
		if !strings.Contains(chunks[0], h) {
			t.Fatalf("chunk should contain %q, got %q", h, chunks[0])
		}
	}
}

func TestSplitStepFallsBackToNewline(t *testing.T) {
	// No headings and no blank lines: falls back to splitting at every
	// newline, and the pieces are packed.
	lines := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		lines = append(lines, strings.Repeat("z", 100))
	}
	s := strings.Join(lines, "\n")
	chunks := splitStep(s)
	if len(chunks) == 0 {
		t.Fatal("expected chunks")
	}
	for _, c := range chunks {
		if len(c) > maxMessageLen {
			t.Fatalf("chunk exceeds limit: %d", len(c))
		}
	}
	// No content lost.
	if strings.Join(chunks, "\n") != s {
		t.Fatal("splitStep lost or reordered content")
	}
}

func TestSplitStepHardSplitsLongLine(t *testing.T) {
	// A single line longer than the limit cannot be split by any method, so
	// it is hard-split by byte offset.
	long := strings.Repeat("q", maxMessageLen+10)
	chunks := splitStep(long)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if len(c) > maxMessageLen {
			t.Fatalf("chunk exceeds limit: %d", len(c))
		}
	}
}

func TestSplitStepBlankLineBreak(t *testing.T) {
	// No headings, but blank lines separate the blocks: the blank-line method
	// is used (methods 1-3 fail), and content is preserved.
	block := strings.Repeat("b", 1500)
	s := block + "\n\n" + block + "\n\n" + block
	chunks := splitStep(s)
	if len(chunks) == 0 {
		t.Fatal("expected chunks")
	}
	for _, c := range chunks {
		if len(c) > maxMessageLen {
			t.Fatalf("chunk exceeds limit: %d", len(c))
		}
	}
	if strings.Join(chunks, "\n") != s {
		t.Fatal("splitStep lost or reordered content")
	}
}
