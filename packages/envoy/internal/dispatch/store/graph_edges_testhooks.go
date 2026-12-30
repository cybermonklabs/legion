//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// GraphEdgesArmsForTest returns the arms of graph_edges as PostgreSQL prints a view of them alone, without the conditions
// on both ends that graph_edges puts around them.
func GraphEdgesArmsForTest(ctx context.Context, db interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}) (string, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var definition string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('public.graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		return "", fmt.Errorf("read the definition of graph_edges: %w", err)
	}
	_, from, _ := strings.Cut(definition, "\n   FROM ")
	arms, wrapped := strings.CutPrefix(from, "( ")
	if !wrapped {
		return definition, nil
	}
	arms, _, closed := strings.Cut(arms, ") g\n")
	if !closed {
		return "", errors.New("the arms of graph_edges have no end that this function knows")
	}
	if _, err := tx.Exec(ctx, `create temp view graph_edges_arms
		(from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) as `+arms); err != nil {
		return "", fmt.Errorf("state the arms of graph_edges alone: %w", err)
	}
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('pg_temp.graph_edges_arms'::regclass, true)`).Scan(&definition); err != nil {
		return "", fmt.Errorf("read the arms of graph_edges: %w", err)
	}
	return definition, nil
}
