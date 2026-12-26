package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestReferencedByPagesAndCountHoldAMentionBehindTheBlocksTheReaderMayRead holds a document's own
// mention of the issue, on the pages and in the count, behind the blocks of it that link to the
// issue only where the reader may read one of them: then that block's row shows in its place.
// Where every such block is one the reader may not read, the mention shows only where its stored
// excerpt is cut from a block the reader may read, and stays out where that block is one of the
// reserved ones, is reserved itself or where the excerpt names no block, so no row tells the
// reader what a block reserved for another links to. Each block is read by the row of its own
// document that holds it, so a document that moved after its blocks were indexed, whose block the
// block index then moved to the document's new address, where it is reserved and wrote its link,
// is held alike. Alice reads every block of the seed; bob reads none of the blocks reserved for her.
func TestReferencedByPagesAndCountHoldAMentionBehindTheBlocksTheReaderMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", nil, seed.at(0))
	document := func(slug string, minute int, excerptBlock string, reserved ...string) (string, string) {
		id, _ := seed.document("", slug, seed.at(minute))
		seed.indexedBlockLinks(id, 1, seed.at(minute), "A note on dispatch://ACME-1.\n", "An open note.\n")
		for _, block := range reserved {
			node := seed.blockNode(id, block)
			reserveForAuthor(t, seed.tx, BlockNodeKind, node)
			execFixture(t, seed.tx, "make alice the author of "+node, `
				update graph_nodes set made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = $1`, node)
		}
		holder := seed.blockNode(id, "b1")
		execFixture(t, seed.tx, "cite ACME-1 in "+slug+"'s text, its excerpt cut from block '"+excerptBlock+"'", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
			values ('artifact', $1, 'issue', 'ACME-1', 'mentions', $2, nullif($3, ''), case when $3 <> '' then 'An open note.' end,
			        case when $3 <> '' then 1 end)`, id, seed.at(minute), excerptBlock)
		return id, holder
	}
	shown, shownHolder := document("shown-md", 10, "b2", "b1")
	_, reservedExcerptHolder := document("reserved-excerpt-md", 11, "b1", "b1")
	_, noExcerptHolder := document("no-excerpt-md", 12, "", "b1")
	_, reservedOtherHolder := document("reserved-other-excerpt-md", 13, "b2", "b1", "b2")
	_, openHolder := document("open-md", 14, "b2")
	movedShown, _ := document("moved-shown-md", 15, "b2")
	seed.moveDocument(movedShown, "ACME-2")
	seed.indexedBlockLinks(movedShown, 2, seed.at(15), "A note.\n", "An open note, indexed again.\n")
	seed.indexedBlockLinks(movedShown, 3, seed.at(15), "A note on dispatch://ACME-1.\n", "An open note, indexed again.\n")
	seed.reserveBlock(movedShown, "b1")
	seed.commit()

	ctx := context.Background()
	for _, read := range []struct {
		reader referencedByReader
		want   []string
	}{
		{referencedByAlice, []string{"block/" + openHolder, "block/" + reservedOtherHolder, "block/" + noExcerptHolder, "block/" + reservedExcerptHolder, "block/" + shownHolder}},
		{referencedByBob, []string{"artifact/" + movedShown, "block/" + openHolder, "artifact/" + shown}},
	} {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			query := referencedByQueryFor("ACME-1", surface, read.reader)
			joined, _ := joinPages(t, ctx, database.Pool, read.reader.actor(), query, 3)
			var got []string
			for _, edge := range joined {
				got = append(got, edge.Node.Kind+"/"+edge.Node.ID)
			}
			if !slices.Equal(got, read.want) {
				t.Errorf("%s's %s pages hold %v; want %v (%s)", read.reader.name, surface, got, read.want, edgeNames(joined))
			}
			count, err := ReferencedByCount(ctx, database.Pool, read.reader.actor(), query)
			if err != nil {
				t.Fatalf("count %s's %s list: %v", read.reader.name, surface, err)
			}
			if count != len(read.want) {
				t.Errorf("%s's %s count is %d; want %d", read.reader.name, surface, count, len(read.want))
			}
		}
	}
}
