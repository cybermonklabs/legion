package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var guardedTx pgx.Tx

// guardedRow reads key's row behind its owner's lock (store.LockOwnerAndRead): a read of one row
// of the statement it gives, whose not-found is its own, as a QueryRow's Scan would be.
func guardedRow(ctx context.Context, key string) error {
	var title string
	return store.LockOwnerAndRead(ctx, guardedTx, store.Owner{Kind: "row", Key: key}, `select title from rows where key = $1`, []any{key}, &title)
}

// guardedAgain reads under the lock the row the judge read first (judgeGuarded), which a same-read
// stop pins by its statement.
func guardedAgain(ctx context.Context, key string) error {
	var title string
	return store.LockOwnerAndRead(ctx, guardedTx, store.Owner{Kind: "row", Key: key}, `select title from rows where key = $1 and title is not null`, []any{key}, &title)
}

func (s *server) handleGuarded(w http.ResponseWriter, r *http.Request) {
	if err := guardedRow(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := guardedAgain(r.Context(), r.Header.Get("Key")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeGuarded(input string) (*ruleAtCall, error) {
	var title string
	return nil, guardedTx.QueryRow(context.Background(), `select title from rows where key = $1 and title is not null`, input).Scan(&title)
}
