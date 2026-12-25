package refs

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEveryNodeKindLoadsAlikeInOneTrip(t *testing.T) {
	t.Parallel()
	database, edges := nodeLoadFixture(t)
	ctx := WithResultNodes(t.Context())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, edge := range edges {
		id := edge.otherID
		if edge.otherKind == "artifact" {
			id = scanFixture(t, tx, "look up the artifact's store address", `select ref_key from artifacts where id = $1::uuid`, id)
		}
		// The store keys a finding as a block (StoredKindOf), and its predicate reads that row.
		kind := StoredKindOf(edge.otherKind)
		reserveForAuthor(t, tx, kind, id)
		// The census creates some store nodes as the system. Give each reserved fixture row
		// the same author so the three credentials exercise every kind.
		execFixture(t, tx, "set the fixture author", `update graph_nodes
			set made_by = '{"kind":"user","id":"alice"}' where kind = $1 and id = $2`, kind, id)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	sent := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1), sentStoreWithoutPing).Pool
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn.Release()
	// Erase the sender's method, leaving the same Query and QueryRow used by the closure.
	sequential := struct{ store.Queryer }{database.Pool}
	for _, test := range []struct {
		name string
		who  model.Actor
		see  bool
	}{
		{"author", privateAuthor, true},
		{"other person", privateReader, false},
		{"no author", model.Actor{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			want, err := resolveNodes(ctx, sequential, test.who, false, edges)
			if err != nil {
				t.Fatal(err)
			}
			before := len(sent.RoundTrips())
			got, err := resolveNodes(ctx, pool, test.who, false, edges)
			if err != nil {
				t.Fatal(err)
			}
			trips := sent.RoundTrips()[before:]
			requireNodeLoadExchanges(t, trips, edges)
			for _, edge := range edges {
				t.Run(edge.otherKind, func(t *testing.T) {
					key := [2]string{edge.otherKind, edge.otherID}
					node, visible := got[key]
					if visible != test.see || !reflect.DeepEqual(node, want[key]) {
						t.Errorf("one trip resolved %#v (visible %t), sequentially %#v, want visible %t", node, visible, want[key], test.see)
					}
				})
			}
		})
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	t.Run("retired far ends and parents", func(t *testing.T) {
		requireRetiredNodeLoadsInOneTrip(t, database, pool, sent)
	})
}
