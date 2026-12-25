package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// Reads whose statement the census parses: a SELECT of scalar functions with no FROM, or of
// aggregates, always answers one row, so pgx.ErrNoRows cannot happen; any other shape can answer
// none, and its ErrNoRows reaching writeHandlerError is the 404 the judge must reach.

// corpus: mapping/admitted-statement-scalar-now
func readNow(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := rowPool.QueryRow(ctx, "select now()").Scan(&now)
	return now, err
}

func (s *server) handleNow(w http.ResponseWriter, r *http.Request) {
	now, err := readNow(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, now)
}

func (s *server) judgeNow(input string) (*ruleAtCall, error) { return nil, nil }

// A set-returning function in the select list can answer no rows.
// corpus: mapping/statement-set-returning-no-from
func readSeries(ctx context.Context, last int) (int, error) {
	var first int
	err := rowPool.QueryRow(ctx, "select generate_series(1, $1)", last).Scan(&first)
	return first, err
}

func (s *server) handleSeries(w http.ResponseWriter, r *http.Request) {
	first, err := readSeries(r.Context(), len(r.Header.Get("Key")))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, first)
}

func (s *server) judgeSeries(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: mapping/admitted-statement-aggregate
func readRowCount(ctx context.Context, key string) (int, error) {
	var count int
	err := rowPool.QueryRow(ctx, "select count(*) from rows where key = $1", key).Scan(&count)
	return count, err
}

func (s *server) handleRowCount(w http.ResponseWriter, r *http.Request) {
	count, err := readRowCount(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

func (s *server) judgeRowCount(input string) (*ruleAtCall, error) { return nil, nil }

// A WHERE on a SELECT with no FROM can answer no rows.
// corpus: mapping/statement-constant-where
func readNever(ctx context.Context) (int, error) {
	var one int
	err := rowPool.QueryRow(ctx, "select 1 where false").Scan(&one)
	return one, err
}

func (s *server) handleNever(w http.ResponseWriter, r *http.Request) {
	one, err := readNever(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, one)
}

func (s *server) judgeNever(input string) (*ruleAtCall, error) { return nil, nil }

// clockFunction is a variable: the statement built from it is no followed constant, though its
// value makes the admitted select now().
var clockFunction = "now"

// corpus: mapping/statement-not-constant
func readClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := rowPool.QueryRow(ctx, "select "+clockFunction+"()").Scan(&now)
	return now, err
}

func (s *server) handleClock(w http.ResponseWriter, r *http.Request) {
	now, err := readClock(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, now)
}

func (s *server) judgeClock(input string) (*ruleAtCall, error) { return nil, nil }

// The only return of the read's error is on the true branch of a conjunction that holds
// !errors.Is(err, pgx.ErrNoRows), so no ErrNoRows leaves it.
// corpus: mapping/admitted-errnorows-guarded-by-not-is
func readPendingState(ctx context.Context, key string) (string, error) {
	var state string
	err := rowPool.QueryRow(ctx, "select state from rows where key = $1 and state = 'pending'", key).Scan(&state)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	return state, nil
}

func (s *server) handlePendingState(w http.ResponseWriter, r *http.Request) {
	state, err := readPendingState(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, state)
}

func (s *server) judgePendingState(input string) (*ruleAtCall, error) { return nil, nil }

// A function of the select list inside an operator is held to the named list too.
// corpus: mapping/statement-set-returning-in-operator
func readSeriesSum(ctx context.Context) (int, error) {
	var sum int
	err := rowPool.QueryRow(ctx, "select 1 + generate_series(1, 0)").Scan(&sum)
	return sum, err
}

func (s *server) handleSeriesSum(w http.ResponseWriter, r *http.Request) {
	sum, err := readSeriesSum(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, sum)
}

func (s *server) judgeSeriesSum(input string) (*ruleAtCall, error) { return nil, nil }

// A locking clause takes a statement out of both shapes.
// corpus: mapping/statement-aggregate-for-update
func readLockedCount(ctx context.Context) (int, error) {
	var count int
	err := rowPool.QueryRow(ctx, "select count(*) from rows for update").Scan(&count)
	return count, err
}

func (s *server) handleLockedCount(w http.ResponseWriter, r *http.Request) {
	count, err := readLockedCount(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

func (s *server) judgeLockedCount(input string) (*ruleAtCall, error) { return nil, nil }

// readWrappedTitle wraps its read's not-found with %w; the 404 is its read's.
// corpus: mapping/errnorows-wrapped-past-equality-guard
func readWrappedTitle(ctx context.Context, key string) error {
	var title string
	if err := rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title); err != nil {
		return fmt.Errorf("read the title: %w", err)
	}
	return nil
}

// == does not unwrap, so the wrapped not-found passes the guard and is returned.
// corpus+: mapping/errnorows-wrapped-past-equality-guard
func readTitlePastEquality(ctx context.Context, key string) error {
	err := readWrappedTitle(ctx, key)
	if err != nil && err != pgx.ErrNoRows {
		return err
	}
	return nil
}

func (s *server) handleTitlePastEquality(w http.ResponseWriter, r *http.Request) {
	if err := readTitlePastEquality(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeTitlePastEquality(input string) (*ruleAtCall, error) { return nil, nil }

// readOwner is a read of its own.
// corpus+: mapping/errnorows-reassigned-under-not-is
func readOwner(ctx context.Context, key string) (string, error) {
	var owner string
	err := rowPool.QueryRow(ctx, "select owner from rows where key = $1", key).Scan(&owner)
	return owner, err
}

// err is assigned again on the branch the !errors.Is guards, so the returned err is readOwner's,
// whose not-found the guard never tested.
// corpus: mapping/errnorows-reassigned-under-not-is
func readTitleThenOwner(ctx context.Context, key string) error {
	var title string
	err := rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	if !errors.Is(err, pgx.ErrNoRows) {
		_, err = readOwner(ctx, key)
		return err
	}
	return nil
}

func (s *server) handleTitleThenOwner(w http.ResponseWriter, r *http.Request) {
	if err := readTitleThenOwner(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeTitleThenOwner(input string) (*ruleAtCall, error) { return nil, nil }

// An insert that does nothing on a conflict returns no row then: it is a read that can answer none.
// corpus: mapping/statement-insert-on-conflict-do-nothing
func insertRowKey(ctx context.Context, key string) (int, error) {
	var id int
	err := rowPool.QueryRow(ctx, "insert into rows (key) values ($1) on conflict do nothing returning id", key).Scan(&id)
	return id, err
}

func (s *server) handleInsertRowKey(w http.ResponseWriter, r *http.Request) {
	id, err := insertRowKey(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, id)
}

func (s *server) judgeInsertRowKey(input string) (*ruleAtCall, error) { return nil, nil }

// A set-returning function wrapping an aggregate answers no rows where the count is 0.
// corpus: mapping/statement-set-returning-over-aggregate
func readCountSeries(ctx context.Context) (int, error) {
	var first int
	err := rowPool.QueryRow(ctx, "select generate_series(1, count(*)) from rows").Scan(&first)
	return first, err
}

func (s *server) handleCountSeries(w http.ResponseWriter, r *http.Request) {
	first, err := readCountSeries(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, first)
}

func (s *server) judgeCountSeries(input string) (*ruleAtCall, error) { return nil, nil }
