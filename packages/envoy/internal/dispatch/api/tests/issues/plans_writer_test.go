//go:build testhooks

package issues_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func workflowRows(t *testing.T, database *store.Store) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(),
		`select (select count(*) from graph_nodes where kind = any($1)) + (select count(*) from graph_tuples where from_kind = any($1))`, store.WorkRecordKinds[:]).Scan(&rows); err != nil {
		t.Fatalf("count the workflow rows: %v", err)
	}
	return rows
}
