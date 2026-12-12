package graphstore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A transaction that never enables the graph protocol keeps its savepoint writes. In particular,
// a conversion dry run writes the real graph under a savepoint, then rolls those writes back.
func TestANonEnabledTransactionKeepsItsSavepointWrites(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"commit", "rollback"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			// The migrated database holds the identities of its own graph-writing migrations
			// (20261212100000_stores_moved's among them), so the transaction is held to adding none.
			identities := planTableRecord(t, db, "graph_transactions")
			top, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer top.Rollback(ctx)
			nested, err := top.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer nested.Rollback(ctx)
			if err := store.EnableGraphTransaction(nested, store.ServiceGraphWriter("not-enabled")); !errors.Is(err, store.ErrGraphWriteInSavepoint) {
				t.Fatalf("savepoint open = %v; want ErrGraphWriteInSavepoint even before enabling", err)
			}
			if err := graphstore.Write(ctx, nested, []graphstore.Node{planPerson("legacy-savepoint")}, nil); err != nil {
				t.Fatalf("non-enabled savepoint write = %v", err)
			}
			var nodes int
			if err := nested.QueryRow(ctx, `select count(*) from graph_nodes where kind='person' and id='legacy-savepoint'`).Scan(&nodes); err != nil || nodes != 1 {
				t.Fatalf("the savepoint sees %d nodes, %v; want one real write", nodes, err)
			}
			if outcome == "commit" {
				err = nested.Commit(ctx)
			} else {
				err = nested.Rollback(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := top.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			want := 0
			if outcome == "commit" {
				want = 1
			}
			if err := db.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind='person' and id='legacy-savepoint'`).Scan(&nodes); err != nil || nodes != want {
				t.Fatalf("after %s: nodes=%d error=%v; want %d", outcome, nodes, err, want)
			}
			if after := planTableRecord(t, db, "graph_transactions"); after != identities {
				t.Fatalf("after %s: graph_transactions at %s, where the migrated database held %s; want no graph identity", outcome, after, identities)
			}
		})
	}
}

func TestAnEarlyCloseInsideASavepointKeepsItsNamedRefusal(t *testing.T) {
	t.Parallel()
	for _, constraint := range []string{"all", "graph_transactions_close"} {
		t.Run(constraint, func(t *testing.T) {
			ctx := context.Background()
			top := planTx(t, storetest.Open(t))
			sendPlan(t, top, func(b *store.WriteBatch) { b.RegisterGraphNode("person", "nested-close") })
			nested, err := top.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer nested.Rollback(ctx)
			_, err = nested.Exec(ctx, "set constraints "+constraint+" immediate")
			if !errors.Is(err, store.ErrGraphClosedEarly) {
				t.Fatalf("savepoint early close = %v; want ErrGraphClosedEarly", err)
			}
			requirePlanCode(t, err, "P0001")
		})
	}
}
