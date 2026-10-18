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
	// A single step over the limit is split by "# " paragraph, each piece
	// its own chunk, and it cannot merge with a preceding step.
	para := func(h string, body int) string { return h + "\n" + strings.Repeat("y", body) }
	msg := gateway.OutboundMessage{Content: []gateway.StepMessage{
		stepText("lead"),
		stepText(para("# one", maxMessageLen-100) + "\n" + para("# two", maxMessageLen-100)),
	}}
	chunks := renderOutboundMessage(msg)
	// "lead" alone, then one chunk per paragraph.
	if len(chunks) != 3 {
		t.Fatalf("expected 3 chunks, got %d: %q", len(chunks), chunks)
	}
	if !strings.Contains(chunks[0], "lead") {
		t.Fatalf("chunk 0 should be the lead step, got %q", chunks[0])
	}
	if !strings.HasPrefix(chunks[1], "# one") {
		t.Fatalf("chunk 1 should start with '# one', got %q", chunks[1])
	}
	if !strings.HasPrefix(chunks[2], "# two") {
		t.Fatalf("chunk 2 should start with '# two', got %q", chunks[2])
	}
	for _, c := range chunks {
		if len(c) > maxMessageLen {
			t.Fatalf("chunk exceeds limit: %d", len(c))
		}
	}
}

func TestSplitByNewline(t *testing.T) {
	// A paragraph over the limit with no "# " headings is split by newline.
	lines := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		lines = append(lines, strings.Repeat("z", 100))
	}
	pieces := splitByNewline(strings.Join(lines, "\n"))
	if len(pieces) == 0 {
		t.Fatal("expected pieces")
	}
	for _, p := range pieces {
		if len(p) > maxMessageLen {
			t.Fatalf("piece exceeds limit: %d", len(p))
		}
	}
	// No content lost.
	if strings.Join(pieces, "\n") != strings.Join(lines, "\n") {
		t.Fatal("splitByNewline lost or reordered content")
	}
}

func TestSplitByNewlineHardSplitsLongLine(t *testing.T) {
	long := strings.Repeat("q", maxMessageLen+10)
	pieces := splitByNewline(long)
	if len(pieces) != 2 {
		t.Fatalf("expected 2 pieces, got %d", len(pieces))
	}
	for _, p := range pieces {
		if len(p) > maxMessageLen {
			t.Fatalf("piece exceeds limit: %d", len(p))
		}
	}
}

func TestSplitByParagraph(t *testing.T) {
	s := "intro\n# a\nbody a\n# b\nbody b"
	paras := splitByParagraph(s)
	want := []string{"intro", "# a\nbody a", "# b\nbody b"}
	if len(paras) != len(want) {
		t.Fatalf("expected %d paragraphs, got %d: %q", len(want), len(paras), paras)
	}
	for i := range want {
		if paras[i] != want[i] {
			t.Fatalf("paragraph %d = %q, want %q", i, paras[i], want[i])
		}
	}
}
