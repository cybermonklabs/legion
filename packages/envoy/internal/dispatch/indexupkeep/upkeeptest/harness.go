// Package upkeeptest drives real Dispatch processes and judges the index upkeep from its own reads
// of PostgreSQL's catalogs, the upkeep's record and the server's log, never from a server's claim
// alone. It is shared by the command-line proof (cmd/dispatch-upkeep-test) and cmd/dispatch's
// process tests.
package upkeeptest

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Process is one actual envoy-dispatch. Stop sends SIGTERM and waits for its exit; Kill sends
// SIGKILL and waits, the stop a crash or an eviction is, which leaves its maintenance statement
// running on its own backend. Logs is safe during writes and after the exit.
type Process struct {
	Logs func() string
	Stop func() error
	Kill func() error
	URL  string
}

// Harness owns a fresh migrated database. Start must start an actual server with the test hooks,
// env overriding its settings, the fixed gauge's file among them. A Go test supplies
// startDispatchProcessWith and testwait; the proof command supplies held-port.py and a context
// bounded by the builds Job's deadline. RestartPostgres restarts the scratch server and returns once
// it answers again; a harness that cannot restart it leaves it nil, and a case that needs it is
// refused as a prerequisite.
type Harness struct {
	DB              *store.Store
	Start           func(label string, env map[string]string) (Process, error)
	Wait            func(context.Context, string, func() (bool, error)) error
	Record          func(string, any) error
	RestartPostgres func(context.Context) error
	// GaveWays is every give-way the harness's own store's lock watch made, in order: DB is opened
	// with the give-way as a server opens its store, so a waiter the harness runs (case g's
	// migration and drop) cancels a maintenance backend as a release does. Nil where DB has none.
	GaveWays func() []pgmigrate.GaveWay
	// GaugeFile is the fixed gauge's file every server the harness starts reads at each pass.
	GaugeFile string
}

// Failure identifies the behavioral predicate, so a broken fixture cannot count as a successful
// negative control merely because its process returned a nonzero status.
type Failure struct{ Predicate, Detail string }

func (e *Failure) Error() string { return e.Predicate + ": " + e.Detail }

func failed(predicate, format string, args ...any) error {
	return &Failure{predicate, fmt.Sprintf(format, args...)}
}

// Await polls a fact, never using a fixed sleep to order two actors. Its only deadline is ctx's.
func Await(ctx context.Context, what string, ready func() (bool, error)) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		ok, err := ready()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, ctx.Err())
		case <-tick.C:
		}
	}
}

func (h Harness) wait(ctx context.Context, what string, ready func() (bool, error)) error {
	if h.Wait != nil {
		return h.Wait(ctx, what, ready)
	}
	return Await(ctx, what, ready)
}

func (h Harness) record(name string, value any) error {
	if h.Record == nil {
		return nil
	}
	return h.Record(name, value)
}

func (h Harness) exec(ctx context.Context, statements ...string) error {
	for _, sql := range statements {
		if _, err := h.DB.Pool.Exec(ctx, sql); err != nil {
			return fmt.Errorf("fixture SQL %s: %w", sql, err)
		}
	}
	return nil
}

// Line is one complete line of a server's log.
type Line string

// Field is the line's value of key, as slog's text handler wrote it, and "" where it has none.
func (l Line) Field(key string) string {
	value, _ := horizontest.Field(string(l), key)
	return value
}

// Has reports whether the line carries key at all, so an empty value is told from a missing one.
func (l Line) Has(key string) bool {
	_, ok := horizontest.Field(string(l), key)
	return ok
}

// Lines is every complete line of raw whose message is message and, where table is not empty,
// whose table field is table. A line still being written, with no newline yet, is left out.
func Lines(raw, message, table string) []Line {
	var result []Line
	for line := range strings.Lines(raw) {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		l := Line(strings.TrimSuffix(line, "\n"))
		if l.Field("msg") == message && (table == "" || l.Field("table") == table) {
			result = append(result, l)
		}
	}
	return result
}
