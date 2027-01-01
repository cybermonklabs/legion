package logtest

import (
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
)

func SetDefault(t testing.TB, handler slog.Handler) {
	t.Helper()
	Swap(t, handler)
}

func Swap(t testing.TB, handler slog.Handler) (restore func()) {
	t.Helper()
	restore = Keep(t)
	slog.SetDefault(slog.New(handler))
	return restore
}

func Keep(t testing.TB) (restore func()) {
	t.Helper()
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	restore = func() {
		slog.SetDefault(previous)
		log.SetOutput(output)
		log.SetFlags(flags)
	}
	t.Cleanup(restore)
	return restore
}

func JSONLines(t testing.TB, written string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(written) {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil || decoded == nil {
			t.Fatalf("a line of the log is no JSON object: %q: %v", line, err)
		}
		lines = append(lines, decoded)
	}
	return lines
}

func LineWhere(lines []map[string]any, holds func(map[string]any) bool) (map[string]any, bool) {
	for _, line := range lines {
		if holds(line) {
			return line, true
		}
	}
	return nil, false
}

type Recorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (r *Recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *Recorder) Handle(_ context.Context, record slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record.Clone())
	return nil
}

func (r *Recorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return r
	}
	return derived{recorder: r}.then(step{attrs: attrs})
}

func (r *Recorder) WithGroup(name string) slog.Handler {
	if name == "" {
		return r
	}
	return derived{recorder: r}.then(step{group: name})
}

type derived struct {
	recorder *Recorder
	steps    []step
}

type step struct {
	group string
	attrs []slog.Attr
}

func (h derived) Enabled(context.Context, slog.Level) bool { return true }

func (h derived) Handle(ctx context.Context, record slog.Record) error {
	attrs := make([]slog.Attr, 0, record.NumAttrs())
	record.Attrs(func(attr slog.Attr) bool {
		attrs = append(attrs, attr)
		return true
	})
	for _, s := range slices.Backward(h.steps) {
		switch {
		case s.group == "":
			attrs = slices.Concat(s.attrs, attrs)
		case len(attrs) > 0:
			attrs = []slog.Attr{{Key: s.group, Value: slog.GroupValue(attrs...)}}
		}
	}
	folded := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	folded.AddAttrs(attrs...)
	return h.recorder.Handle(ctx, folded)
}

func (h derived) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	return h.then(step{attrs: attrs})
}

func (h derived) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.then(step{group: name})
}

func (h derived) then(next step) derived {
	return derived{recorder: h.recorder, steps: append(slices.Clip(h.steps), next)}
}

func (r *Recorder) Records() []slog.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}
