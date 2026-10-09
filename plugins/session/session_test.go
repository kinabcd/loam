package session

import (
	"testing"
)

func TestNewSessionIDIsNonEmpty(t *testing.T) {
	if NewSessionID() == "" {
		t.Fatal("expected a non-empty UUIDv7 ID")
	}
}

func TestOneLineCollapsesNewlinesAndWhitespace(t *testing.T) {
	got := oneLine("line one\nline two\t\tline three", 100)
	if got != "line one line two line three" {
		t.Fatalf("got %q", got)
	}
}

func TestOneLineTruncatesLongInput(t *testing.T) {
	got := oneLine("abcdefghij", 5)
	if got != "abcde…" {
		t.Fatalf("got %q", got)
	}
}

func TestOneLineShortInputUnchanged(t *testing.T) {
	if got := oneLine("short", 100); got != "short" {
		t.Fatalf("got %q", got)
	}
}
