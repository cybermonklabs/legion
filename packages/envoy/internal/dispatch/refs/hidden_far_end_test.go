//go:build testhooks

package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestALinkToANodeOfAHiddenProjectIsNotCounted counts the links of a comment as the role of requests. The comment stands
// in a project that every member reads, and it names a lens and a finding of a private one. A full member who is not on the
// list of the private project gets neither the links nor a count of them, and one who is on it gets both.
func TestALinkToANodeOfAHiddenProjectIsNotCounted(t *testing.T) {
	t.Parallel()
	const lens = "77777777-7777-4777-8777-7777777777a1"
	finding := graphstore.FindingID(lens, "b1")
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	createPrivateReferenceProject(t, seed.tx, "PRIV")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("PRIV-1", nil, seed.at(1))
	comment := seed.comment("ACME-1", nil, seed.at(2))
	seed.mention("comment", comment, "ACME-1", seed.at(2))
	seed.storeNode(graphstore.KindLens, lens, "PRIV", seed.at(3))
	seed.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, "issue", "PRIV-1", seed.at(3))
	seed.storeNode(BlockNodeKind, finding, "PRIV", seed.at(4))
	seed.storeTuple(BlockNodeKind, finding, graphstore.TuplePartOf, graphstore.KindLens, lens, seed.at(4))
	execFixture(t, seed.tx, "name the lens and its finding in the comment", `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ('comment', $1::uuid, '', 'mentions', 'lens', $2, $4), ('comment', $1::uuid, '', 'mentions', 'block', $3, $4)`,
		comment, lens, finding, seed.at(5))
	seed.commit()

	request := storetest.Request(t, database)
	for _, row := range []struct {
		reader referencedByReader
		want   int
	}{{referencedByAlice, 3}, {referencedByBob, 1}} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: row.reader.viewer.Person, Sees: row.reader.viewer.Sees, Open: row.reader.viewer.Open})
		var counted int
		if err := request.Pool.QueryRow(ctx, `select count(*) from text_links where from_kind = 'comment' and from_id = $1::uuid`, comment).Scan(&counted); err != nil {
			t.Fatalf("count the links of the comment as %s: %v", row.reader.name, err)
		}
		edges, err := Edges(ctx, request.Pool, row.reader.actor(), Query{Origins: referencedByOrigins, Direction: "out", Kind: "comment", ID: comment, Kinds: []string{"mentions"}})
		if err != nil {
			t.Fatalf("read the links of the comment as %s: %v", row.reader.name, err)
		}
		if counted != row.want || len(edges) != row.want {
			t.Errorf("%s: the comment has %d links and lists %d, want %d of each: %+v", row.reader.name, counted, len(edges), row.want, edges)
		}
	}
}
