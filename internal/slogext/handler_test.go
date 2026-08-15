package slogext

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

var fixedTime = time.Date(2026, 7, 1, 17, 0, 0, 0, time.UTC)

func record(msg string, attrs ...slog.Attr) slog.Record {
	r := slog.NewRecord(fixedTime, slog.LevelInfo, msg, 0)
	r.AddAttrs(attrs...)
	return r
}

func output(h slog.Handler, r slog.Record) string {
	var buf bytes.Buffer
	h2 := h.(*TagHandler)
	h2.w = &buf
	if err := h.Handle(context.Background(), r); err != nil {
		panic(err)
	}
	return strings.TrimRight(buf.String(), "\n")
}

func newHandler() *TagHandler {
	return NewTagHandler(nil, slog.LevelDebug)
}

func TestBasicMessage(t *testing.T) {
	h := newHandler()
	got := output(h, record("hello world"))
	want := "[2026-07-01 17:00:00] hello world"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTagInRecord(t *testing.T) {
	h := newHandler()
	got := output(h, record("started", slog.String("tag", "Main")))
	want := "[2026-07-01 17:00:00][Main] started"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTagViaWithAttrs(t *testing.T) {
	h := newHandler().WithAttrs([]slog.Attr{slog.String("tag", "ConfigManager")})
	got := output(h, record("loading"))
	want := "[2026-07-01 17:00:00][ConfigManager] loading"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExtraAttrs(t *testing.T) {
	h := newHandler()
	got := output(h, record("info", slog.String("tag", "Srv"), slog.Int("port", 7380), slog.String("env", "prod")))
	want := "[2026-07-01 17:00:00][Srv] info port=7380 env=prod"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithAttrsPreservedInOutput(t *testing.T) {
	h := newHandler().WithAttrs([]slog.Attr{slog.String("tag", "DB"), slog.String("host", "localhost")})
	got := output(h, record("connected", slog.Int("conns", 5)))
	want := "[2026-07-01 17:00:00][DB] connected host=localhost conns=5"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRecordTagOverridesWithAttrsTag(t *testing.T) {
	h := newHandler().WithAttrs([]slog.Attr{slog.String("tag", "Original")})
	got := output(h, record("overridden", slog.String("tag", "Override")))
	want := "[2026-07-01 17:00:00][Override] overridden"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestGroupAttrs(t *testing.T) {
	h := newHandler()
	got := output(h, record("conn",
		slog.String("tag", "Transport"),
		slog.Group("peer", slog.String("addr", "10.0.0.1"), slog.Int("port", 443)),
	))
	want := "[2026-07-01 17:00:00][Transport] conn peer.addr=10.0.0.1 peer.port=443"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithGroup(t *testing.T) {
	h := newHandler().WithAttrs([]slog.Attr{slog.String("tag", "App")}).WithGroup("req")
	h = h.WithAttrs([]slog.Attr{slog.String("method", "GET"), slog.String("path", "/api")})
	got := output(h, record("handled"))
	want := "[2026-07-01 17:00:00][App] handled req.method=GET req.path=/api"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEnabled(t *testing.T) {
	h := NewTagHandler(nil, slog.LevelWarn)
	if h.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("expected Info to be disabled when level is Warn")
	}
	if !h.Enabled(context.Background(), slog.LevelWarn) {
		t.Error("expected Warn to be enabled")
	}
	if !h.Enabled(context.Background(), slog.LevelError) {
		t.Error("expected Error to be enabled")
	}
}

func TestNoTagBracket(t *testing.T) {
	h := newHandler()
	got := output(h, record("plain", slog.String("k", "v")))
	want := "[2026-07-01 17:00:00] plain k=v"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithoutTime(t *testing.T) {
	h := NewTagHandler(nil, slog.LevelDebug, WithoutTime())
	got := output(h, record("hello", slog.String("tag", "App"), slog.String("k", "v")))
	want := "[App] hello k=v"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithoutTimeNoTag(t *testing.T) {
	h := NewTagHandler(nil, slog.LevelDebug, WithoutTime())
	got := output(h, record("plain"))
	want := " plain"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithoutTimeInheritedByWithAttrs(t *testing.T) {
	h := NewTagHandler(nil, slog.LevelDebug, WithoutTime()).WithAttrs([]slog.Attr{slog.String("tag", "DB")})
	got := output(h, record("query", slog.String("sql", "SELECT 1")))
	want := "[DB] query sql=SELECT 1"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithoutTimeInheritedByWithGroup(t *testing.T) {
	h := NewTagHandler(nil, slog.LevelDebug, WithoutTime()).
		WithAttrs([]slog.Attr{slog.String("tag", "App")}).
		WithGroup("req").
		WithAttrs([]slog.Attr{slog.String("method", "GET")})
	got := output(h, record("handled"))
	want := "[App] handled req.method=GET"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
