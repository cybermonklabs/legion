//go:build testhooks

package graph_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type askPartRow struct {
	id, node, kind, madeBy, excerpt string
}

func askPartRows(t *testing.T, database *store.Store, askID string) []askPartRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, node_id, type, coalesce(made_by->>'id', ''), excerpt from ask_blocks
		where ask_id = $1::uuid order by position nulls last, length(block_id), block_id
	`, askID)
	if err != nil {
		t.Fatalf("read the part rows of ask %s: %v", askID, err)
	}
	defer rows.Close()
	var parts []askPartRow
	for rows.Next() {
		var part askPartRow
		if err := rows.Scan(&part.id, &part.node, &part.kind, &part.madeBy, &part.excerpt); err != nil {
			t.Fatalf("scan a part row of ask %s: %v", askID, err)
		}
		parts = append(parts, part)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the part rows of ask %s: %v", askID, err)
	}
	return parts
}
