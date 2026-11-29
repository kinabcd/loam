package show

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShowCopiesIntoMedia(t *testing.T) {
	work, loam := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "a.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newShowTool(work, loam)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"a.png"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	p, ok := ParseOutput(out)
	if !ok {
		t.Fatalf("output %q has no path", out)
	}
	if filepath.Dir(p) != filepath.Join(loam, "media") || !strings.HasSuffix(p, "-a.png") {
		t.Fatalf("shown at %s", p)
	}
	if b, _ := os.ReadFile(p); string(b) != "img" {
		t.Fatalf("copy has %q", b)
	}

	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"."}`)); err == nil {
		t.Fatal("showing a directory succeeded")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"missing"}`)); err == nil {
		t.Fatal("showing a missing file succeeded")
	}
}
