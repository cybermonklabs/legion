package indexer

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Node is a row the generic reads answer.
type Node struct{ Title string }

// ReadNodeOf answers key's node and whether the store holds it, through a generic instantiation:
// the read's not-found is no error.
func ReadNodeOf[T any](ctx context.Context, pool *pgxpool.Pool, key string) (Node, bool, error) {
	return readNode(ctx, pool, key)
}

func readNode(ctx context.Context, pool *pgxpool.Pool, key string) (Node, bool, error) {
	node, err := scanNodeRow(pool.QueryRow(ctx, "select title from nodes where key = $1", key))
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, err
	}
	return node, true, nil
}

// ScanNodeOf reads one node row, through a generic instantiation.
func ScanNodeOf[T any](row pgx.Row) (Node, error) { return scanNodeRow(row) }

func scanNodeRow(row pgx.Row) (Node, error) {
	var node Node
	err := row.Scan(&node.Title)
	return node, err
}

// NodesOf reads key's child rows, each scanned by ScanNodeOf in a collector's callback, which no
// row it collects answers pgx.ErrNoRows.
func NodesOf(ctx context.Context, pool *pgxpool.Pool, key string) ([]Node, error) {
	rows, err := pool.Query(ctx, "select title from nodes where parent = $1", key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) { return ScanNodeOf[int](row) })
}

// ReadSwitchedTitle answers key's node's title, and answers the read's not-found itself in a case
// of a switch with no tag: the case that returns the error excludes it.
func ReadSwitchedTitle(ctx context.Context, pool *pgxpool.Pool, key string) (string, error) {
	var title string
	err := pool.QueryRow(ctx, "select title from nodes where key = $1", key).Scan(&title)
	switch {
	case err == nil:
		return title, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", err
	}
	return "", nil
}
