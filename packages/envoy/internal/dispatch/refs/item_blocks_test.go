package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func itemBlockNodeID(kind ItemKind, itemID, blockID string) string {
	return string(kind) + "/" + itemID + "#" + blockID
}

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

func storedKind(kind ItemKind) ItemKind {
	if kind == ItemMessage {
		return ItemComment
	}
	return kind
}

func movedColumn(kind ItemKind) (column, value string) {
	if kind == ItemMessage {
		return ", moved", ", true"
	}
	return "", ""
}

func testTables(t testing.TB, kind ItemKind) itemTables {
	t.Helper()
	tables, err := storedKind(kind).tables()
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

func fixtureTables(kind ItemKind) itemTables {
	tables, _ := storedKind(kind).tables()
	return tables
}

func writeReferencesFromAMessage(t *testing.T, tx pgx.Tx, itemID, body string, origins text.Origins) {
	t.Helper()
	ctx := context.Background()
	located := NewReader(ctx, tx, prefixAuthor, string(ItemMessage), itemID, origins).Mentions(body)
	if _, err := replaceRefs(ctx, tx, string(ItemMessage), itemID, text.Refs(located), nil, true); err != nil {
		t.Fatalf("write the references from message %s: %v", itemID, err)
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
