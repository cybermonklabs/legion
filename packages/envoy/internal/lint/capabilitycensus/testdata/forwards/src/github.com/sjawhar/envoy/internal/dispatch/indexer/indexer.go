// Package indexer stands in for a package of the server with a read that one entry returns and
// another only logs (onerow.go of package api).
package indexer

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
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

// scanTitle scans the row its caller hands it.
func scanTitle(row pgx.Row) (string, error) {
	var title string
	err := row.Scan(&title)
	return title, err
}

// HandedTitle hands scanTitle the row of a QueryRow straight from the call: the read is that
// QueryRow's, and its not-found reaches the writer.
func HandedTitle(ctx context.Context, pool *pgxpool.Pool, key string) error {
	_, err := scanTitle(pool.QueryRow(ctx, "select title from rows where key = $1", key))
	return err
}

// Pinger is a value that answers a ping, which Ping asserts from any: package api's pass cannot
// list its types.
type Pinger interface{ Ping() error }

func Ping(value any) error {
	if p, ok := value.(Pinger); ok {
		return p.Ping()
	}
	return nil
}

// Pager pages; PageAll calls it, and no function of package api reaches PageAll.
type Pager interface{ Page() error }

func PageAll(p Pager) error { return p.Page() }

// OnPage is written here and in package served, and read only by RunOnPage, which no function of
// package api reaches.
var OnPage func() error

func init() { OnPage = func() error { return nil } }

func RunOnPage() error { return OnPage() }
