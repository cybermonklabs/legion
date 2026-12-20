package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

// claimRow assigns err twice and tests and leaves pgx.ErrNoRows after the read, with no
// assignment after the test: its not-found never reaches its return.
func claimRow(ctx context.Context, key string) (bool, error) {
	_, err := rowPool.Exec(ctx, "select 1")
	if err != nil {
		return false, err
	}
	var title string
	err = rowPool.QueryRow(ctx, "update rows set claimed = true where key = $1 returning title", key).Scan(&title)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *server) handleClaim(w http.ResponseWriter, r *http.Request) {
	if _, err := claimRow(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeClaim(input string) (*ruleAtCall, error) { return nil, nil }

// reclaimRow tests pgx.ErrNoRows before it assigns err the read's error, so the test holds
// nothing for the value it returns.
func reclaimRow(ctx context.Context, key string) error {
	_, err := rowPool.Exec(ctx, "select 1")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	var title string
	err = rowPool.QueryRow(ctx, "update rows set claimed = true where key = $1 returning title", key).Scan(&title)
	return err
}

func (s *server) handleReclaim(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, reclaimRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeReclaim(input string) (*ruleAtCall, error) { return nil, nil }

// pinnedRow's statement answers one row though no shape of the summary admits it; a one-row stop
// pins it, so its not-found is the database's own.
func pinnedRow(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "with a as (select $1::text as title) select (select title from a)", key).Scan(&title)
}

func (s *server) handlePinned(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, pinnedRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgePinned(input string) (*ruleAtCall, error) { return nil, nil }

// stalePinned's one-row stop pins a hash its statement does not have, as after an edit of the
// statement: the stop is a fault, and the read's not-found a 404.
func stalePinned(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "with a as (select $1::text as title) select (select title from a) limit 0", key).Scan(&title)
}

func (s *server) handleStale(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, stalePinned(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeStale(input string) (*ruleAtCall, error) { return nil, nil }

// The entry indexer.Index logs the read's error, so its not-found reaches no writer on this route.
func (s *server) handleIndexed(w http.ResponseWriter, r *http.Request) {
	indexer.Index(r.Context(), rowPool, r.Header.Get("Key"))
}

func (s *server) judgeIndexed(input string) (*ruleAtCall, error) { return nil, nil }

// The same read's not-found reaches the writer through the entry indexer.ReadTitle on this route.
func (s *server) handleTitled(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.ReadTitle(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeTitled(input string) (*ruleAtCall, error) { return nil, nil }

// scanTitle scans the row its caller hands it.
func scanTitle(row pgx.Row) error {
	var title string
	return row.Scan(&title)
}

// handedRow hands scanTitle the row of pinnedRow's statement, which a one-row stop of handedRow,
// where the QueryRow runs, holds.
func handedRow(ctx context.Context, key string) error {
	return scanTitle(rowPool.QueryRow(ctx, "with a as (select $1::text as title) select (select title from a)", key))
}

func (s *server) handleHanded(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, handedRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeHanded(input string) (*ruleAtCall, error) { return nil, nil }

// missing reports whether err means the row is missing: a not-found, or a canceled read.
func missing(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || errors.Is(err, context.Canceled)
}

// missingTwice holds pgx.ErrNoRows only beside a second condition, so it does not hold wherever
// the error is a not-found.
func missingTwice(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) && errors.Is(err, context.Canceled)
}

// scanKey answers no key, and no error, where the row it is handed is missing (missing).
func scanKey(row pgx.Row) (string, error) {
	var key string
	if err := row.Scan(&key); err != nil {
		if missing(err) {
			return "", nil
		}
		return "", err
	}
	return key, nil
}

// scanKeyTwice returns the not-found its test does not hold (missingTwice).
func scanKeyTwice(row pgx.Row) (string, error) {
	var key string
	if err := row.Scan(&key); err != nil {
		if missingTwice(err) {
			return "", nil
		}
		return "", err
	}
	return key, nil
}

func (s *server) handleKeyed(w http.ResponseWriter, r *http.Request) {
	if _, err := scanKey(rowPool.QueryRow(r.Context(), "select key from rows where key = $1", r.Header.Get("Key"))); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeKeyed(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleKeyedTwice(w http.ResponseWriter, r *http.Request) {
	if _, err := scanKeyTwice(rowPool.QueryRow(r.Context(), "select key from rows where key = $1", r.Header.Get("Key"))); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeKeyedTwice(input string) (*ruleAtCall, error) { return nil, nil }

// updatedPinned's one-row stop pins its UPDATE's hash, which a one-row stop cannot hold, since an
// UPDATE can match no row: the stop is a fault, and the read's not-found a 404.
func updatedPinned(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "update rows set claimed = true where key = $1 returning title", key).Scan(&title)
}

func (s *server) handleUpdated(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, updatedPinned(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeUpdated(input string) (*ruleAtCall, error) { return nil, nil }
