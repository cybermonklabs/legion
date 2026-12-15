package refs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// indexItemAsAWriteDoes indexes the body of comment or message itemID, written at `at`, as the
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

// blockStatements records the nodes each block statement of ReplyBlocksWithin names, its first
// argument, of the statements a read sends through it.
type blockStatements struct {
	inner store.Queryer
	nodes [][]string
}

func (b *blockStatements) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "b.node_id = any($1::text[])") {
		named, _ := args[0].([]string)
		b.nodes = append(b.nodes, slices.Clone(named))
	}
	return b.inner.Query(ctx, sql, args...)
}

func (b *blockStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return b.inner.QueryRow(ctx, sql, args...)
}

// An edit rewrites an item's blocks in one transaction, so two blocks of one item read by two
// statements could show half of it. Here 251 replies name 249 blocks of one comment and then both
// blocks of a second: a cut at a fixed 250 blocks would read the second comment's first block with
// the first comment's and its second in a statement of its own. ReplyBlocksWithin ends its first
// statement at the item boundary before the second comment, and reads both its blocks in the next.
func TestReplyBlocksWithinReadsTheBlocksOfOneItemInOneStatement(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	var replies, items []string
	for _, count := range []int{249, 2} {
		comment := createReferenceComment(t, tx, "CORE-1")
		if _, err := tx.Exec(ctx, `
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
			                            made_at, changed_revision, changed_at)
			select $1::uuid, 'b' || n, 'comment/' || $1::text || '#b' || n, n - 1, 'paragraph', 'sha', 'Block ' || n,
			       now(), 1, now()
			from generate_series(1, $2::int) n
		`, comment, count); err != nil {
			t.Fatalf("index %d blocks of comment %s: %v", count, comment, err)
		}
		rows, err := tx.Query(ctx, `
			insert into comments (issue_key, author, body, reply_to, replies_to_block)
			select 'CORE-1', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, 'comment/' || $1::text || '#b' || n
			from generate_series(1, $2::int) n
			returning id::text
		`, comment, count)
		if err != nil {
			t.Fatalf("write the replies to comment %s: %v", comment, err)
		}
		written, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the replies to comment %s: %v", comment, err)
		}
		replies, items = append(replies, written...), append(items, comment)
	}
	recorder := &blockStatements{inner: tx}
	blocks, err := ReplyBlocksWithin(ctx, recorder, privateAuthor, ItemComment, replies, 250)
	if err != nil {
		t.Fatalf("read the blocks the replies name: %v", err)
	}
	if len(blocks) != len(replies) {
		t.Fatalf("answered %d blocks, want one for each of the %d replies", len(blocks), len(replies))
	}
	sizes := make([]int, len(recorder.nodes))
	for index, nodes := range recorder.nodes {
		sizes[index] = len(nodes)
	}
	if len(sizes) != 2 {
		t.Fatalf("read the blocks in statements of %v blocks, want two", sizes)
	}
	for index, nodes := range recorder.nodes {
		if len(nodes) > 250 {
			t.Errorf("statement %d read %d blocks, want at most 250", index+1, len(nodes))
		}
		held := 0
		for _, node := range nodes {
			if strings.HasPrefix(node, "comment/"+items[1]+"#") {
				held++
			}
		}
		if held != 0 && held != 2 {
			t.Errorf("statement %d read %d of the second comment's 2 blocks, want both or neither (statements of %v blocks)", index+1, held, sizes)
		}
	}
}
