// Package indexer stands in for a package of the server with a read that one entry returns and
// another only logs (onerow.go of package api).
package indexer

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ReadTitle answers pgx.ErrNoRows where no row is found.
func ReadTitle(ctx context.Context, pool *pgxpool.Pool, key string) error {
	var title string
	return pool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

// Index reads the title and logs a failure, so no error leaves it.
func Index(ctx context.Context, pool *pgxpool.Pool, key string) {
	if err := ReadTitle(ctx, pool, key); err != nil {
		slog.Error("index the title", "error", err)
	}
}
