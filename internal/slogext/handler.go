package slogext

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
)

// TagHandler formats log records as:
// [2006-01-02 15:04:05][tag] message key=value ...
// The tag is taken from the "tag" attribute (set via WithAttrs or per-record).
type TagHandler struct {
	mu     sync.Mutex
	w      io.Writer
	level  slog.Leveler
	attrs  []slog.Attr
	groups []string
	tag    string // resolved tag from pre-set attrs
	noTime bool
}

type Option func(*TagHandler)

// WithoutTime disables the timestamp prefix in log output.
func WithoutTime() Option {
	return func(h *TagHandler) { h.noTime = true }
}

func NewTagHandler(w io.Writer, level slog.Leveler, opts ...Option) *TagHandler {
	if level == nil {
		level = slog.LevelInfo
	}
	h := &TagHandler{w: w, level: level}
	for _, o := range opts {
		o(h)
	}
	return h
}

func (h *TagHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level.Level()
}

func (h *TagHandler) Handle(_ context.Context, r slog.Record) error {
	var buf bytes.Buffer

	// Timestamp
	if !h.noTime {
		fmt.Fprintf(&buf, "[%s]", r.Time.Format("2006-01-02 15:04:05"))
	}

	// Determine tag: record attrs take priority over pre-set attrs
	tag := h.tag
	var otherAttrs []slog.Attr

	// Collect pre-set attrs (excluding tag already resolved in h.tag)
	for _, a := range h.attrs {
		otherAttrs = append(otherAttrs, a)
	}

	// Collect record attrs; override tag if found
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "tag" {
			tag = a.Value.String()
		} else {
			otherAttrs = append(otherAttrs, a)
		}
		return true
	})

	if tag != "" {
		fmt.Fprintf(&buf, "[%s]", tag)
	}

	fmt.Fprintf(&buf, " %s", r.Message)

	for _, a := range otherAttrs {
		writeAttr(&buf, h.groups, a)
	}

	buf.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.w.Write(buf.Bytes())
	return err
}

func writeAttr(buf *bytes.Buffer, groups []string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	key := a.Key
	for _, group := range slices.Backward(groups) {
		key = group + "." + key
	}
	if a.Value.Kind() == slog.KindGroup {
		for _, ga := range a.Value.Group() {
			writeAttr(buf, append(groups, key), ga)
		}
		return
	}
	fmt.Fprintf(buf, " %s=%v", key, a.Value)
}

func (h *TagHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	newH := &TagHandler{
		w:      h.w,
		level:  h.level,
		groups: slices.Clone(h.groups),
		tag:    h.tag,
		noTime: h.noTime,
	}
	for _, a := range attrs {
		if len(h.groups) == 0 && a.Key == "tag" {
			newH.tag = a.Value.String()
		} else {
			newH.attrs = append(newH.attrs, a)
		}
	}
	newH.attrs = append(slices.Clone(h.attrs), newH.attrs...)
	return newH
}

func (h *TagHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	newH := &TagHandler{
		w:      h.w,
		level:  h.level,
		attrs:  slices.Clone(h.attrs),
		tag:    h.tag,
		noTime: h.noTime,
	}
	newH.groups = append(slices.Clone(h.groups), name)
	return newH
}
