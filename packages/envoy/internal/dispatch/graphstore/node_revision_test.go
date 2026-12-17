package graphstore_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A graph transaction's seal records its identity and the time on the head of every node it
// wrote, in the same database transaction, so NodeRevision moves with each committed change of
// the node and with nothing else: a node the transaction did not write keeps its revision, a
// rolled-back write moves none, and a node no graph transaction wrote has none.
func TestASealKeepsTheHeadOfEveryNodeItChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	write := func(commit bool, logins ...string) string {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.EnableGraphTransaction(tx, store.ServiceGraphWriter("node-revision-test")); err != nil {
			t.Fatal(err)
		}
		nodes := make([]graphstore.Node, len(logins))
		for index, login := range logins {
			nodes[index] = planPerson(login)
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			t.Fatal(err)
		}
		var identity string
		if err := tx.QueryRow(ctx, `select id::text from graph_transactions where xid = pg_current_xact_id()`).Scan(&identity); err != nil {
			t.Fatal(err)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return identity
	}
	revision := func(login string) string {
		t.Helper()
		revision, err := graphstore.NodeRevision(ctx, db.Pool, graphstore.KindPerson, login)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	first := write(true, "revised", "kept")
	if got := revision("revised"); got != first {
		t.Fatalf("revised's revision after the first write = %q; want its transaction %s", got, first)
	}
	second := write(true, "revised")
	write(false, "kept")
	if got := revision("revised"); got != second {
		t.Errorf("revised's revision after the second write = %q; want its transaction %s", got, second)
	}
	if got := revision("kept"); got != first {
		t.Errorf("kept's revision after a write of another node and a rolled-back write = %q; want the first transaction %s", got, first)
	}
	if got := revision("never"); got != "" {
		t.Errorf("a node no graph transaction wrote has revision %q; want none", got)
	}
	var stamped, ordered bool
	if err := db.Pool.QueryRow(ctx, `select coalesce(bool_and(last_changed_at is not null), false),
		coalesce(max(last_changed_at) filter (where id = 'kept') < max(last_changed_at) filter (where id = 'revised'), false)
		from graph_node_heads where kind = 'person' and id in ('kept', 'revised')`).Scan(&stamped, &ordered); err != nil {
		t.Fatal(err)
	}
	if !stamped || !ordered {
		t.Errorf("last_changed_at: both heads stamped=%v, kept's before revised's=%v; want both true", stamped, ordered)
	}
}
