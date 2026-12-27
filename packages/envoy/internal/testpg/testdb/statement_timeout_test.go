package testdb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
)

type runnersCancel struct{ err error }

func (e runnersCancel) Error() string     { return "gave up the wait for a lock: " + e.err.Error() }
func (e runnersCancel) Unwrap() error     { return e.err }
func (e runnersCancel) LockTimeout() bool { return true }

//nolint:paralleltest // each row reads the lines the calls log through slog's default logger, which the process shares.
func TestABuildRepeatsItsMigrateAfterAStatementTimeoutAlone(t *testing.T) {
	const file = "0002_slow.up.sql"
	failed := func(code, message string) error {
		return fmt.Errorf("migration %s: %w", file, &pgconn.PgError{Code: code, Message: message})
	}
	timedOut := failed(pgerrcode.QueryCanceled, "canceling statement due to statement timeout")
	late := failed(pgerrcode.QueryCanceled, "canceling statement due to user request")
	cut := fmt.Errorf("apply migration 2: %w", runnersCancel{late})
	divided := failed(pgerrcode.DivisionByZero, "division by zero")
	restore := errors.New("restore the session's settings: connection lost")
	for _, row := range []struct {
		name      string
		answers   []error
		cancelled bool
		calls     int
		want      error
	}{
		{name: "a file slow once applies on the second call", answers: []error{timedOut, nil}, calls: 2},
		{name: "a file slow on every call fails after three", answers: []error{timedOut, timedOut, timedOut, nil}, calls: 3, want: timedOut},
		{name: "another error after a timeout ends the calls", answers: []error{timedOut, divided, nil}, calls: 2, want: divided},
		{name: "a timeout that PostgreSQL reports as the user's request repeats", answers: []error{late, nil}, calls: 2},
		{name: "the runner's own cancel of a lock wait is no timeout", answers: []error{cut, nil}, calls: 1, want: cut},
		{name: "a timeout joined to a cleanup's failure ends the calls", answers: []error{fmt.Errorf("migrate: %w", errors.Join(timedOut, restore)), nil}, calls: 1, want: restore},
		{name: "a cleanup's timeout beside no other error ends the calls", answers: []error{fmt.Errorf("migrate: %w", errors.Join(nil, timedOut)), nil}, calls: 1, want: timedOut},
		{name: "a cancelled context ends the calls", answers: []error{timedOut, nil}, cancelled: true, calls: 1, want: timedOut},
		{name: "a cancelled context ends the calls after a user request too", answers: []error{late, nil}, cancelled: true, calls: 1, want: late},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			err := RepeatStatementTimeouts(ctx, func(context.Context) error {
				calls++
				if row.cancelled {
					cancel()
				}
				return row.answers[calls-1]
			})
			if calls != row.calls || !errors.Is(err, row.want) {
				t.Errorf("migrate was called %d times and the build answered %v, want %d calls and %v", calls, err, row.calls, row.want)
			}
			records := logged.Records()
			if len(records) != row.calls-1 {
				t.Fatalf("the build logged %d lines, want one for each of the %d repeats", len(records), row.calls-1)
			}
			for i, record := range records {
				line := record.Message
				for attr := range record.Attrs {
					line += " " + attr.String()
				}
				if ended := fmt.Sprintf("call=%d", i+1); !strings.Contains(line, file) || !strings.Contains(line, ended) {
					t.Errorf("repeat %d logged %q, want the file %s and %s", i+1, line, file, ended)
				}
			}
		})
	}
}
