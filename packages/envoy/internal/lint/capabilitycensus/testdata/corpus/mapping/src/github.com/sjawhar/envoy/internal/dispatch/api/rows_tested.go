package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// A read whose not-found its caller tests with ==, which misses a wrapped one, and otherwise
// returns.
// corpus: mapping/errnorows-tested-with-equality
func readTitleEqual(ctx context.Context, key string) error {
	var title string
	err := rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	if err == pgx.ErrNoRows {
		return nil
	}
	return err
}

func (s *server) handleTitleEqual(w http.ResponseWriter, r *http.Request) {
	if err := readTitleEqual(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeTitleEqual(input string) (*ruleAtCall, error) { return nil, nil }

// A read whose not-found its caller drops only on a condition of its own, and otherwise returns.
// corpus: mapping/errnorows-tested-with-condition
func readTitleUnless(ctx context.Context, key string, optional bool) error {
	var title string
	err := rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	if errors.Is(err, pgx.ErrNoRows) && optional {
		return nil
	}
	return err
}

func (s *server) handleTitleUnless(w http.ResponseWriter, r *http.Request) {
	if err := readTitleUnless(r.Context(), r.Header.Get("Key"), r.Header.Get("Optional") != ""); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeTitleUnless(input string) (*ruleAtCall, error) { return nil, nil }
