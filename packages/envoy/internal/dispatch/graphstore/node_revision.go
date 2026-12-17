package graphstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NodeRevision is the revision of the node kind/id: the id of the last graph transaction that
// wrote it, which that transaction's seal records on the node's head. A node no graph transaction
// has written answers "".
func NodeRevision(ctx context.Context, q store.Queryer, kind, id string) (string, error) {
	var revision *string
	err := q.QueryRow(ctx, `select last_transaction_id::text from graph_node_heads where kind = $1 and id = $2`, kind, id).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && revision == nil) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the revision of node %s/%s: %w", kind, id, err)
	}
	return *revision, nil
}
