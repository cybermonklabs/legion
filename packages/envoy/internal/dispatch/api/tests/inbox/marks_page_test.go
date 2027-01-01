//go:build testhooks

package inbox_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedMarks(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range append([]string{`set local session_replication_role = replica`}, statements...) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the marks: %v", err)
	}
}

func rowsOfTableRead(plan apitest.AnalyzedNode, table string) (rows float64) {
	for _, node := range plan.EveryNode() {
		switch {
		case node.RelationName != table:
		case node.NodeType == "Index Only Scan":
			rows += node.HeapFetches
		default:
			rows += node.Loops * (node.Rows + node.RemovedByFilter + node.RemovedByRecheck)
		}
	}
	return rows
}
