// Package logging provides hostcog's slog handler: it writes to the console or a file and also streams
// each record to subscribers (the ESPHome API's log view).
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Line is one formatted log record, as subscribers receive it.
type Line struct {
	Level slog.Level
	Text  string // message and attributes, without the time
}

// Hub fans log records out to the output and to subscribers.
type Hub struct {
	mu      sync.Mutex
	out     io.Writer
	level   slog.Level
	subs    map[int]sub
	nextSub int
}

type sub struct {
	level slog.Level
	fn    func(Line)
}

// NewHub writes records at or above level to out.
func NewHub(out io.Writer, level slog.Level) *Hub {
	return &Hub{out: out, level: level, subs: map[int]sub{}}
}

// SetOutput changes where records are written.
func (h *Hub) SetOutput(out io.Writer, level slog.Level) {
	h.mu.Lock()
	h.out, h.level = out, level
	h.mu.Unlock()
}

// Subscribe calls fn for each record at or above level until cancel is called. fn must not block or log.
func (h *Hub) Subscribe(level slog.Level, fn func(Line)) (cancel func()) {
	h.mu.Lock()
	id := h.nextSub
	h.nextSub++
	h.subs[id] = sub{level, fn}
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subs, id)
		h.mu.Unlock()
	}
}

// Logger returns a logger writing through the hub.
func (h *Hub) Logger() *slog.Logger { return slog.New(&handler{hub: h}) }

func (h *Hub) minLevel() slog.Level {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.level
	for _, s := range h.subs {
		if s.level < m {
			m = s.level
		}
	}
	return m
}

func (h *Hub) emit(level slog.Level, t time.Time, text string) {
	h.mu.Lock()
	out, outLevel := h.out, h.level
	var fns []func(Line)
	for _, s := range h.subs {
		if level >= s.level {
			fns = append(fns, s.fn)
		}
	}
	if level >= outLevel && out != nil {
		fmt.Fprintf(out, "%s %-5s %s\n", t.Format("2006-01-02 15:04:05.000"), levelName(level), text)
	}
	h.mu.Unlock()
	for _, fn := range fns {
		fn(Line{Level: level, Text: text})
	}
}

func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARN"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// ParseLevel reads debug, info, warn or error.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug", "verbose":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level %q (use debug, info, warn or error)", s)
}

type handler struct {
	hub    *Hub
	prefix string // pre-formatted attributes from With
	group  string
}

func (h *handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.hub.minLevel() }

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	b.WriteString(h.prefix)
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(&b, h.group, a)
		return true
	})
	h.hub.emit(r.Level, r.Time, b.String())
	return nil
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	var b strings.Builder
	b.WriteString(h.prefix)
	for _, a := range as {
		writeAttr(&b, h.group, a)
	}
	return &handler{hub: h.hub, prefix: b.String(), group: h.group}
}

func (h *handler) WithGroup(name string) slog.Handler {
	g := name
	if h.group != "" {
		g = h.group + "." + name
	}
	return &handler{hub: h.hub, prefix: h.prefix, group: g}
}

func writeAttr(b *strings.Builder, group string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	key := a.Key
	if group != "" {
		key = group + "." + key
	}
	if a.Value.Kind() == slog.KindGroup {
		for _, ga := range a.Value.Group() {
			writeAttr(b, key, ga)
		}
		return
	}
	b.WriteByte(' ')
	b.WriteString(key)
	b.WriteByte('=')
	s := a.Value.String()
	if s == "" || strings.ContainsAny(s, " \t\n\"=") {
		s = strconv.Quote(s)
	}
	b.WriteString(s)
}
