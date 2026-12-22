package refs

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// itemBlockNodeID is the node id of block blockID of the item of kind whose uuid is itemID, the
// one shape every block table's node_id column holds: `comment/<uuid>#b2`,
// `message/<uuid>#b1`, `ask/<uuid>#b3` for a part of an ask. Production writes that shape in
// text.TargetID and in the SQL that inserts a block row; a test writes it here rather than
// spelling it out at each assertion.
func itemBlockNodeID(kind ItemKind, itemID, blockID string) string {
	return string(kind) + "/" + itemID + "#" + blockID
}

// indexItemAsAWriteDoes indexes the body of comment itemID, written at `at`, as the
// route that writes one indexes it, reading links at origins: its blocks and the mentions each
// holds (IndexItem), then the item's own references (replaceRefs), from one reading of body
// (Mentions), so the blocks and the item read every bare key, `#id` and short id alike, for the
// author every item of these fixtures records (prefixAuthor). A route plans those two writes above
// its row locks and runs them as one batch of its own (api.planItemWrite), and counts what both
// moved for its event (CountedChanges); no test here reads those counts, so this runs the two
// writes alone.
func indexItemAsAWriteDoes(t *testing.T, tx pgx.Tx, kind ItemKind, itemID, body string, origins text.Origins, at time.Time) {
	t.Helper()
	ctx := context.Background()
	located := NewReader(ctx, tx, prefixAuthor, string(kind), itemID, origins).Mentions(body)
	if _, err := IndexItem(ctx, tx, kind, itemID, body, origins, at, located, nil); err != nil {
		t.Fatalf("index the blocks of %s %s: %v", kind, itemID, err)
	}
	if _, err := replaceRefs(ctx, tx, string(kind), itemID, text.Refs(located), nil, true); err != nil {
		t.Fatalf("index the references of %s %s: %v", kind, itemID, err)
	}
}

// baseMessageTables is the storage of a message and its blocks as a build before release 1 wrote
// them, which this build neither writes nor reads (ItemKind.tables holds no message): a test
// writes a base's message there by SQL, and reads it as the moved post the mirror makes of it.
var baseMessageTables = itemTables{items: "messages", blocks: "message_blocks", item: "message_id", state: "message_block_state", refs: "message_block_refs"}

// testTables is the storage these tests write an item of kind into: a comment's and an ask's as
// this build's index writes them (ItemKind.tables), a message's as the base wrote it.
func testTables(t testing.TB, kind ItemKind) itemTables {
	t.Helper()
	if kind == ItemMessage {
		return baseMessageTables
	}
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

// fixtureTables is testTables for a fixture writer, which holds no test: kind is the writer's own
// constant, one of the three kinds.
func fixtureTables(kind ItemKind) itemTables {
	if kind == ItemMessage {
		return baseMessageTables
	}
	tables, _ := kind.tables()
	return tables
}

// indexBaseMessageAsAWriteDid indexes the body of message itemID, written at `at`, as a base
// build's message route indexed it, reading links at origins for prefixAuthor: its first block
// index with the links its blocks hold (storetest.IndexBaseMessage), then its own references
// (replaceRefs), which the mirror carries to its comment.
func indexBaseMessageAsAWriteDid(t *testing.T, tx pgx.Tx, itemID, body string, origins text.Origins, at time.Time) {
	t.Helper()
	ctx := context.Background()
	located := NewReader(ctx, tx, prefixAuthor, string(ItemMessage), itemID, origins).Mentions(body)
	next := itemblocks.Split(body)
	ids := make([]string, len(next))
	for index := range next {
		ids[index] = "b" + strconv.Itoa(index+1)
	}
	var mentions []storetest.BaseMessageMention
	for _, pair := range itemBlockPairs(next, ids, located) {
		mentions = append(mentions, storetest.BaseMessageMention{BlockID: pair.blockID, Kind: pair.kind, ToKind: pair.target.Kind, ToID: pair.target.ID})
	}
	if err := storetest.IndexBaseMessage(ctx, tx, itemID, at, origins, mentions...); err != nil {
		t.Fatal(err)
	}
	if _, err := replaceRefs(ctx, tx, string(ItemMessage), itemID, text.Refs(located), nil, true); err != nil {
		t.Fatalf("index the references of message %s: %v", itemID, err)
	}
}

// A mention in a comment or message starts at the block holding it: one pair per (block, target),
// so a target cited twice in one block is one pair and cited from two blocks is two, and an
// external link writes none.
func TestItemBlockPairsStartAtTheBlockHoldingEachMention(t *testing.T) {
	t.Parallel()
	body := "Intro cites dispatch://CORE-1 and dispatch://CORE-1 again.\n\n" +
		"See https://example.com.\n\n" +
		"- dispatch://CORE-2\n- dispatch://CORE-1"
	next := itemblocks.Split(body)
	if len(next) != 3 {
		t.Fatalf("Split = %+v, want three blocks", next)
	}
	ids := []string{"b1", "b4", "b2"}
	pairs := itemBlockPairs(next, ids, text.ExtractAt(body, text.NewOrigins("https://dispatch.example")))
	got := make([]string, len(pairs))
	for i, pair := range pairs {
		got[i] = pair.blockID + "->" + pair.target.Kind + ":" + pair.target.ID
	}
	want := []string{"b1->issue:CORE-1", "b2->issue:CORE-2", "b2->issue:CORE-1"}
	if !slices.Equal(got, want) {
		t.Fatalf("itemBlockPairs = %v, want %v", got, want)
	}
	if pairs := itemBlockPairs(next, ids, nil); len(pairs) != 0 {
		t.Fatalf("itemBlockPairs with no mentions = %v, want none", pairs)
	}
}

func TestBlockNumberReadsAMintedID(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]int{"b1": 1, "b12": 12} {
		if got, ok := blockNumber(id); !ok || got != want {
			t.Errorf("blockNumber(%q) = %d, %v, want %d", id, got, ok, want)
		}
	}
	for _, id := range []string{"", "b", "x1", "b1a"} {
		if _, ok := blockNumber(id); ok {
			t.Errorf("blockNumber(%q) read a number", id)
		}
	}
}
