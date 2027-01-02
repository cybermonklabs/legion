package refs

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func itemBlockNodeID(kind ItemKind, itemID, blockID string) string {
	return string(kind) + "/" + itemID + "#" + blockID
}

func indexItemAsAWriteDoes(t *testing.T, tx pgx.Tx, kind ItemKind, itemID, body string, origins text.Origins, at time.Time) {
	t.Helper()
	ctx := context.Background()
	located := NewReader(ctx, tx, prefixAuthor, string(kind), itemID, origins).Mentions(body)
	if err := indexWritten(ctx, tx, kind, itemID, body, origins, at, located); err != nil {
		t.Fatalf("index the blocks of %s %s: %v", kind, itemID, err)
	}
	if _, err := replaceRefs(ctx, tx, string(kind), itemID, text.Refs(located), nil, true); err != nil {
		t.Fatalf("index the references of %s %s: %v", kind, itemID, err)
	}
	refstest.SeedEditions(t, tx)
}

// indexWritten stores body as the words of the item, and indexes them against the index that it reads before, as a
// save does.
func indexWritten(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID, body string, origins text.Origins, at time.Time, located []text.Located) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	index, err := ReadItemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return err
	}
	indexing, err := PlanItemIndex(index, kind, itemID, body, origins, at, located, nil)
	if err != nil {
		return err
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("write the words", `update `+tables.items+` set body = $2 where id = $1::uuid and body <> $2`, itemID, body)
		indexing.Queue(b)
		return nil
	})
}

var baseMessageTables = itemTables{items: "messages", blocks: "message_blocks", item: "message_id", state: "message_block_state"}

func oldLinkTable(kind ItemKind) string { return string(kind) + "_block_refs" }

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

func fixtureTables(kind ItemKind) itemTables {
	if kind == ItemMessage {
		return baseMessageTables
	}
	tables, _ := kind.tables()
	return tables
}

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
		mentions = append(mentions, storetest.BaseMessageMention{BlockID: pair.blockID, Kind: pair.kind.String(), ToKind: pair.target.Kind, ToID: pair.target.ID})
	}
	if err := storetest.IndexBaseMessage(ctx, tx, itemID, at, origins, mentions...); err != nil {
		t.Fatal(err)
	}
	toKinds, toIDs := refTargets(text.Refs(located))
	for index, toKind := range toKinds {
		insertReference(t, tx, string(ItemMessage), itemID, toKind, toIDs[index])
	}
}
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
