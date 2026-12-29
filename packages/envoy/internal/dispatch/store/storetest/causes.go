package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequireNoMarkedCause(t testing.TB, database *store.Store, after string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		(select 'graph_nodes ' || kind || ':' || id || ' at ' || source_event
		 from graph_nodes where source_event < 0 order by kind, id limit 10)
		union all
		(select 'graph_tuples ' || from_kind || ':' || from_id || ' ' || kind || ' at ' || source_event
		 from graph_tuples where source_event < 0 order by seq limit 10)
	`)
	if err != nil {
		t.Fatalf("read the store's negative causes after %s: %v", after, err)
	}
	defer rows.Close()
	var marked []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a negative cause after %s: %v", after, err)
		}
		marked = append(marked, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the store's negative causes after %s: %v", after, err)
	}
	if len(marked) > 0 {
		t.Error(fmt.Sprintf("after %s the store holds committed rows whose source_event is negative, a node write's mark "+
			"that no statement moved onto its cause before the commit: %s", after, strings.Join(marked, "; ")))
	}
}
