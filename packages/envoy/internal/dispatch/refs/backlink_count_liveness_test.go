package refs

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

// A tuple the store holds is counted only while its source node is live and the acting person
// may see that node (liveVisibleNode). The fixture's tuple sources are the spec's blocks and the
// comment the store holds. The test marks each of them gone: every count then equals the view's,
// which reads no tuple of a gone node. It then reserves each for alice, its author, first while it
// is still gone and then live again. Only liveVisibleNode reads a node's state, and other arms
// read the same nodes' visibility (a spec block whose row names no node is the part_of arm's), so
// a reader who proves no author counts a reserved live source as the same reserved source gone,
// and alice counts what she counted while every reader saw them. A count that drops the state test
// or the visibility test of liveVisibleNode fails one of these comparisons.
func TestBacklinkCountsReadNoTupleOfAGoneOrUnseenSource(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := t.Context()
	pool := fixture.database.Pool
	alice := model.Actor{Kind: "user", ID: "alice"}

	targets := map[string][]string{}
	for _, kind := range nodeKinds {
		targets[kind] = viewBacklinkTargets(t, pool, kind)
	}
	counted := func(who model.Actor) map[string]map[string]int {
		t.Helper()
		all := map[string]map[string]int{}
		for kind, ids := range targets {
			counts, err := BacklinkCounts(ctx, pool, who, kind, ids, nil)
			if err != nil {
				t.Fatalf("count %s backlinks: %v", kind, err)
			}
			all[kind] = counts
		}
		return all
	}
	viewed := func() map[string]map[string]int {
		t.Helper()
		all := map[string]map[string]int{}
		for kind, ids := range targets {
			all[kind] = refstest.ViewBacklinkCounts(t, pool, "graph_edges", kind, ids, nodeKinds, nil)
		}
		return all
	}
	sources := `(kind, id) in (select from_kind, from_id from graph_tuples where asserted and from_kind in ('block', 'comment'))`
	update := func(what, statement string, args ...any) {
		t.Helper()
		tag, err := pool.Exec(ctx, statement, args...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if tag.RowsAffected() == 0 {
			t.Fatalf("%s touched no node: the fixture holds no tuple source", what)
		}
	}

	open := counted(model.Actor{})
	viewOpen := viewed()
	update("mark the tuple sources gone", `update graph_nodes set state = $1 where `+sources, graphstore.StateGone)
	viewGone := viewed()
	if maps.EqualFunc(viewOpen, viewGone, maps.Equal) {
		t.Fatal("the view answers the same counts with the tuple sources gone: no count reads those tuples, so this test cannot fail")
	}
	gone := counted(model.Actor{})
	for kind := range targets {
		if !maps.Equal(gone[kind], viewGone[kind]) {
			t.Errorf("with the tuple sources gone, %s backlink counts = %v; the view, which reads no tuple of a gone node, says %v",
				kind, gone[kind], viewGone[kind])
		}
	}

	update("reserve the gone tuple sources for alice", `update graph_nodes set visibility = $1 where `+sources, graphstore.VisibilityAuthor)
	goneUnseen := counted(model.Actor{})
	update("bring the reserved tuple sources back", `update graph_nodes set state = $1 where `+sources, graphstore.StateLive)
	unseen := counted(model.Actor{})
	own := counted(alice)
	for kind := range targets {
		if !maps.Equal(unseen[kind], goneUnseen[kind]) {
			t.Errorf("a reader who proves no author counts %s backlinks %v over live sources reserved for alice; want %v, as over the same sources gone",
				kind, unseen[kind], goneUnseen[kind])
		}
		if !maps.Equal(own[kind], open[kind]) {
			t.Errorf("alice counts %s backlinks %v over the sources reserved for her; want %v, as every reader counted them while they were open",
				kind, own[kind], open[kind])
		}
	}
}
