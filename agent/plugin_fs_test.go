package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditToolRequiresUniqueMatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("foo bar foo"), 0o644)

	tool := newEditTool()
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"foo","new_string":"baz"}`))
	if err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Fatalf("expected not-unique error, got %v", err)
	}
}

func TestEditToolReplaceAll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("foo bar foo"), 0o644)

	tool := newEditTool()
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"foo","new_string":"baz","replace_all":true}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "baz bar baz" {
		t.Fatalf("got %q, want %q", got, "baz bar baz")
	}
}

func TestEditToolUniqueMatchSucceeds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("hello world"), 0o644)

	tool := newEditTool()
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"world","new_string":"there"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "hello there" {
		t.Fatalf("got %q, want %q", got, "hello there")
	}
}

func TestEditToolNotFound(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	os.WriteFile(path, []byte("hello world"), 0o644)

	tool := newEditTool()
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","old_string":"nope","new_string":"there"}`))
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error, got %v", err)
	}
}

func TestWriteToolCreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "sub", "f.txt")

	tool := newWriteTool()
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`","content":"hi"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected file to exist: %v", err)
	}
	if string(got) != "hi" {
		t.Fatalf("got %q, want %q", got, "hi")
	}
}

func TestReadToolRejectsBinary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bin.dat")
	os.WriteFile(path, []byte{0, 1, 2, 3, 0, 5}, 0o644)

	tool := newReadTool()
	_, err := tool.Execute(context.Background(), []byte(`{"path":"`+path+`"}`))
	if err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("expected binary file error, got %v", err)
	}
}
