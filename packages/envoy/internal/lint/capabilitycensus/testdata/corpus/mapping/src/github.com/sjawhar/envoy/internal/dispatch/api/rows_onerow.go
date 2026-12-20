package api

import (
	"context"
	"net/http"
)

// One-row stops: a read outside the parsed shapes whose statement answers one row is stopped by
// the hash of its whole parse tree, constants included, so an edit of the statement fails on the
// pin until it is read again.

// The stop pins this statement's hash: the subselect answers one row and limit 1 keeps it.
// corpus: mapping/admitted-one-row-stop-pinned
func readOneRowPinned(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, "select x from (select 1 as x) as one limit 1").Scan(&x)
	return x, err
}

func (s *server) handleOneRowPinned(w http.ResponseWriter, r *http.Request) {
	x, err := readOneRowPinned(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeOneRowPinned(input string) (*ruleAtCall, error) { return nil, nil }

// The stop pins the hash of the same statement with limit 1, and the code now says limit 0, which
// answers no row.
// corpus: mapping/one-row-stop-edited
func readOneRowEdited(ctx context.Context) (int, error) {
	var x int
	err := rowPool.QueryRow(ctx, "select x from (select 1 as x) as one limit 0").Scan(&x)
	return x, err
}

func (s *server) handleOneRowEdited(w http.ResponseWriter, r *http.Request) {
	x, err := readOneRowEdited(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, x)
}

func (s *server) judgeOneRowEdited(input string) (*ruleAtCall, error) { return nil, nil }
