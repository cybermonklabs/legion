//go:build testhooks

package sessionanswers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeasureStatements compares the answers query and its oracle on three seed sessions: one with
// old deliveries and the sessions with the most and fewest deliveries in the answers window.
// Each pair must return the same rows, be faster, and read fewer buffers under both plan modes.
func MeasureStatements(ctx context.Context, databaseURL string, out io.Writer) error {
	runner, err := benchtime.Connect(ctx, databaseURL, out)
	if err != nil {
		return err
	}
	defer runner.Close()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the measurement database: %w", err)
	}
	defer database.Pool.Close()
	subjects := runner.Subjects()
	var failures error
	for _, session := range subjects.AnswerSessions {
		name := "the answers read for " + session.Name
		args := []any{session.Session, subjects.AnswersSince, contracts.LegacyAgentSubject(session.Session)}
		mains := benchtime.Statement{SQL: mainQuery, Args: args}
		reads := benchtime.Statement{SQL: query, Args: args}
		failures = errors.Join(failures, checkAnswerRows(ctx, out, database, session, subjects.AnswersSince), runner.Pair(name, mains, reads))
		_, _, err := runner.PairBuffers(name, mains, reads)
		failures = errors.Join(failures, err)
	}
	return failures
}

func checkAnswerRows(ctx context.Context, out io.Writer, database *store.Store, session benchtime.AnswerSession, since time.Time) error {
	want, err := queryAnswerRows(ctx, database, mainQuery, session.Session, since)
	if err != nil {
		return err
	}
	got, err := queryAnswerRows(ctx, database, query, session.Session, since)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s, since %s: main's read answers %d rows, and the read %d\n",
		session, since.Format(time.RFC3339Nano), len(want.raw), len(got.raw))
	var failures error
	if len(want.raw) == 0 {
		failures = fmt.Errorf("main's read answers no row for %s, so the comparison holds nothing", session)
	}
	compareAnswerRows(func(format string, args ...any) {
		failures = errors.Join(failures, fmt.Errorf(format, args...))
	}, "the read for "+session.String(), got, want)
	return failures
}
