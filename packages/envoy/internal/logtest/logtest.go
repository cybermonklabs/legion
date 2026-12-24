// Package logtest makes a test's handler the default logger's for the test's lifetime, holds
// Recorder, the handler a test captures records with, and reads back a log of JSON lines.
// slog.SetDefault also points the log package's output at that handler and clears its flags, and
// setting the previous default logger back undoes neither, so the restore puts the log package's
// output and flags back as well: without that, every log.Print after the test writes into its
// finished buffer instead of stderr. Tests across this module capture the default logger this way,
// so it lives here once; it is an ordinary package rather than a _test.go file because Go cannot
// share test-only code across packages (see internal/cputest's identical reasoning). The locked
// buffer those handlers write into lives here too, because a test that swaps the default logger
// needs a sink the code under test and the test itself may hold at the same time.
package logtest

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// SetDefault makes handler the default logger's until t ends, then puts back the previous default
// logger and the log package's output and flags.
func SetDefault(t testing.TB, handler slog.Handler) {
	t.Helper()
	Swap(t, handler)
}

// Swap is SetDefault for a test that puts the defaults back before it ends: it returns the
// function that does, which t's cleanup also calls. Calling it again sets back the same defaults.
func Swap(t testing.TB, handler slog.Handler) (restore func()) {
	t.Helper()
	restore = Keep(t)
	slog.SetDefault(slog.New(handler))
	return restore
}

// Keep is Swap for a test that sets the default logger itself, as the code it tests does: when t
// ends it puts back the default logger and the log package's output and flags as they are now,
// and it returns the function that does.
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

// JSONLines is each line of written, a log of one JSON object a line, decoded, failing t on a line
// that is no JSON object.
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

// LineWhere is the first of lines for which holds says true, and false when none does.
func LineWhere(lines []map[string]any, holds func(map[string]any) bool) (map[string]any, bool) {
	for _, line := range lines {
		if holds(line) {
			return line, true
		}
	}
	return nil, false
}

// Recorder is the slog.Handler a test reads its code's own log records through, rather than a
// rendering of them: every record written while it is the default logger's handler is kept, with
// its attributes as the code logged them. It is a handler for SetDefault and Swap, and each
// package reads Records back in its own vocabulary.
//
// A record logged through a logger's With or WithGroup keeps what those calls added, as slog's own
// handlers do: a With's attributes come before the ones that follow it, a WithGroup's group holds
// the attributes that follow it, those of later With calls and the record's own, and a group that
// holds none is left out. Records holds those records too, beside the recorder's own.
//
// Its zero value is ready, and the goroutines a package logs from may share it and every handler
// derived from it: Handle takes a lock and clones the record, which slog requires of a handler that
// keeps one past the call.
type Recorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (r *Recorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *Recorder) Handle(_ context.Context, record slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record.Clone())
	if strings.HasPrefix(record.Message, "a witnessed state chunk") || strings.HasPrefix(record.Message, "a takeover's read of the partition's state") {
		var cause string
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				cause = attr.Value.String()
			}
			return true
		})
		fmt.Fprintf(os.Stderr, "DIAGCHUNK %s %q error=%q\n", record.Level, record.Message, cause)
	}
	return nil
}

// WithAttrs is the handler that keeps each record it is handed in r, after attrs; with no attrs it
// is r.
func (r *Recorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return r
	}
	return derived{recorder: r}.then(step{attrs: attrs})
}

// WithGroup is the handler that keeps each record it is handed in r, with the record's attributes,
// and those of later WithAttrs calls, in the group name; with no name it is r.
func (r *Recorder) WithGroup(name string) slog.Handler {
	if name == "" {
		return r
	}
	return derived{recorder: r}.then(step{group: name})
}

// derived is the handler a logger's With or WithGroup makes of a Recorder: it keeps each record in
// its recorder, with the attributes and groups those calls added.
type derived struct {
	recorder *Recorder
	// steps are the With and WithGroup calls that made the handler, first to last. A handler
	// derived from this one shares none of the slice's room (then), so goroutines may use both.
	steps []step
}

// step is one With or WithGroup call: group is WithGroup's name, and attrs, where group is "",
// With's attributes.
type step struct {
	group string
	attrs []slog.Attr
}

func (h derived) Enabled(context.Context, slog.Level) bool { return true }

// Handle hands h's recorder a record with record's time, level, message and PC, and its attributes
// folded into h's steps from the last to the first: a With's attributes go before those that
// follow it, and a group holds those that follow it, or is left out where none do.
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

// then is h with next after its steps, in a slice of its own.
func (h derived) then(next step) derived {
	return derived{recorder: h.recorder, steps: append(slices.Clip(h.steps), next)}
}

// Records are the records kept so far, in the order they were written, as a slice of the
// caller's own, so one written while the caller reads it changes nothing it holds.
func (r *Recorder) Records() []slog.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}
