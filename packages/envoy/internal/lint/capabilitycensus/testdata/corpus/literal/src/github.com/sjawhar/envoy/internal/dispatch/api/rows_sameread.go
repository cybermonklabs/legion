package api

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Same-read stops of a function literal's read of one row: each leans on readTitleFirst's read of
// the same row, and pins the literal's code, or none.

var rowPool *pgxpool.Pool

func readTitleFirst(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

// corpus: literal/same-read-pinned
func readTitleAgain(ctx context.Context, key string) error {
	return attempt(func() error {
		var title string
		return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	})
}

// corpus: literal/same-read-unpinned
func readTitleUnpinned(ctx context.Context, key string) error {
	return attempt(func() error {
		var title string
		return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
	})
}
