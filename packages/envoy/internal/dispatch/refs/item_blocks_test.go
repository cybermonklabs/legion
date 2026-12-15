package refs

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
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

// readStatements records, in order, the statements of ReplyBlocksWithin a read sends through it:
// which read each is - versionRead (itemVersions), nodeRead (blocksByNode), keyRead
// (itemBlocksByKey) or rangeRead (itemBlocksInKeyRanges) - and the nodes a statement by node names,
// its first argument. beforeBlocks, where set, runs before each block statement is sent, with the
// number of block statements sent before it.
type readStatements struct {
	inner        store.Queryer
	sent         []readStatement
	beforeBlocks func(sent int)
}

type readStatement struct {
	read  string
	nodes []string
	// limit is the most rows a statement by key or by key range reads, and after the block id a
	// range starts after.
	limit int
	after string
}

const (
	versionRead = "version"
	nodeRead    = "by node"
	keyRead     = "by key"
	rangeRead   = "by key range"
)

func (r *readStatements) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	var statement readStatement
	switch {
	case strings.Contains(sql, "from unnest($1::uuid[]) as i(id)"):
		statement.read = versionRead
	case strings.Contains(sql, "b.block_id > $3"):
		statement.read = rangeRead
		statement.after, _ = args[2].(string)
		statement.limit, _ = args[3].(int)
	case strings.Contains(sql, "where post.id = $2::uuid"):
		statement.read = keyRead
		statement.limit, _ = args[2].(int)
	case strings.Contains(sql, "b.node_id = any($1::text[])"):
		statement.read = nodeRead
		named, _ := args[0].([]string)
		statement.nodes = slices.Clone(named)
	}
	if statement.read != "" && statement.read != versionRead && r.beforeBlocks != nil {
		r.beforeBlocks(len(r.nodes()))
	}
	if statement.read != "" {
		r.sent = append(r.sent, statement)
	}
	return r.inner.Query(ctx, sql, args...)
}

func (r *readStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return r.inner.QueryRow(ctx, sql, args...)
}

// nodes is the nodes of each block statement r has recorded.
func (r *readStatements) nodes() [][]string {
	var nodes [][]string
	for _, statement := range r.sent {
		if statement.read != versionRead {
			nodes = append(nodes, statement.nodes)
		}
	}
	return nodes
}

// reads is the read of each statement r has recorded, in order.
func (r *readStatements) reads() []string {
	reads := make([]string, len(r.sent))
	for index, statement := range r.sent {
		reads[index] = statement.read
	}
	return reads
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
	recorder := &readStatements{inner: tx}
	blocks, _, err := ReplyBlocksWithin(ctx, recorder, privateAuthor, ItemComment, replies, ReplyBlockBounds{Slice: 250, ItemBlocks: 1 << 15, Attempts: 3})
	if err != nil {
		t.Fatalf("read the blocks the replies name: %v", err)
	}
	if len(blocks) != len(replies) {
		t.Fatalf("answered %d blocks, want one for each of the %d replies", len(blocks), len(replies))
	}
	sizes := make([]int, len(recorder.nodes()))
	for index, nodes := range recorder.nodes() {
		sizes[index] = len(nodes)
	}
	if len(sizes) != 2 {
		t.Fatalf("read the blocks in statements of %v blocks, want two", sizes)
	}
	for index, nodes := range recorder.nodes() {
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

// seedItemBlocks writes, in tx, an item of kind under CORE-1 with three blocks, the third of them
// removed, and answers the item and its blocks' node ids.
func seedItemBlocks(t *testing.T, tx pgx.Tx, kind ItemKind) (string, []string) {
	t.Helper()
	ctx := context.Background()
	var item string
	switch kind {
	case ItemComment:
		item = createReferenceComment(t, tx, "CORE-1")
	case ItemAsk:
		if err := tx.QueryRow(ctx, `
			insert into asks (issue_key, author, question, options)
			values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which day?', '[]') returning id::text
		`).Scan(&item); err != nil {
			t.Fatalf("insert the ask: %v", err)
		}
	}
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `
		insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt,
		                               made_at, changed_revision, changed_at, removed_at)
		select $1::uuid, 'b' || n, $2 || '/' || $1::text || '#b' || n, case when n < 3 then n - 1 end, 'paragraph', 'sha',
		       'Block ' || n, now(), 1, now(), case when n = 3 then now() end
		from generate_series(1, 3) n
		returning node_id
	`, item, string(kind))
	if err != nil {
		t.Fatalf("index the blocks of %s %s: %v", kind, item, err)
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the blocks of %s %s: %v", kind, item, err)
	}
	return item, nodes
}

// The statement that reads an item's blocks by its key tests the item's visibility once, where
// the statement that reads them by their node ids tests it on each row. A block has no visibility
// of its own: both test the item's node and nothing else (VisibleKind of the item's id), so no
// reader sees an item's blocks in part, and both statements give every reader the same rows. Here
// each reads two of the three blocks of one item by name - one current, one removed - and the read
// by key keeps those two of the three it reads, as each reader the old statement told apart: a
// comment the store holds no node of, one it holds at project visibility, one reserved for its
// author read by its author, by another person and with no credential, a deleted comment, a
// comment whose block node alone is reserved for its author - the case that would read in part if
// a block's node counted, which neither statement tests - and an ask, open and reserved for its
// author.
func TestAnItemsBlocksReadByItsKeyAreTheBlocksReadByTheirNodeIDs(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	reserve := func(t *testing.T, tx pgx.Tx, kind ItemKind, item string, _ []string) {
		reserveForAuthor(t, tx, string(kind), item)
	}
	for _, read := range []struct {
		name    string
		kind    ItemKind
		who     model.Actor
		seen    bool
		prepare func(t *testing.T, tx pgx.Tx, kind ItemKind, item string, nodes []string)
	}{
		{"a comment the store holds no node of", ItemComment, privateReader, true, nil},
		{"a comment the store holds at project visibility", ItemComment, privateReader, true, func(t *testing.T, tx pgx.Tx, _ ItemKind, item string, _ []string) {
			node, _ := graphstore.CommentFacts(nil, item, privateAuthor, at, graphstore.NoEvent, "CORE-1", "CORE-1", "CORE", nil)
			if err := graphstore.Write(context.Background(), tx, []graphstore.Node{node}, nil); err != nil {
				t.Fatalf("state the comment's node: %v", err)
			}
		}},
		{"a comment reserved for its author, read by its author", ItemComment, privateAuthor, true, reserve},
		{"a comment reserved for its author, read by another person", ItemComment, privateReader, false, reserve},
		{"a comment reserved for its author, read with no credential", ItemComment, model.Actor{}, false, reserve},
		{"a deleted comment", ItemComment, privateReader, true, func(t *testing.T, tx pgx.Tx, _ ItemKind, item string, _ []string) {
			execFixture(t, tx, "delete the comment", `
				update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid
			`, item)
			execFixture(t, tx, "clear the deleted comment's excerpts", `update comment_blocks set excerpt = '' where comment_id = $1::uuid`, item)
		}},
		{"a comment whose block node alone is reserved for its author", ItemComment, privateReader, true, func(t *testing.T, tx pgx.Tx, _ ItemKind, _ string, nodes []string) {
			reserveForAuthor(t, tx, BlockNodeKind, nodes[0])
		}},
		{"an ask", ItemAsk, privateReader, true, nil},
		{"an ask reserved for its author, read by another person", ItemAsk, privateReader, false, reserve},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			tx := prefixFixture(t)
			ctx := context.Background()
			item, nodes := seedItemBlocks(t, tx, read.kind)
			if read.prepare != nil {
				read.prepare(t, tx, read.kind, item, nodes)
			}
			named := []string{nodes[0], nodes[2]}
			byNode, byKey := map[string]namedBlockRead{}, map[string]namedBlockRead{}
			if err := blocksByNode(ctx, tx, read.who, read.kind, named, byNode); err != nil {
				t.Fatalf("read the blocks by their node ids: %v", err)
			}
			if whole, err := itemBlocksByKey(ctx, tx, read.who, read.kind, item, named, 1<<15, byKey); err != nil || !whole {
				t.Fatalf("read the blocks by the item's key: whole %t, %v", whole, err)
			}
			if want := map[bool]int{true: len(named), false: 0}[read.seen]; len(byNode) != want {
				t.Fatalf("the read by node ids answered %d blocks, want %d: the case does not hold what it names", len(byNode), want)
			}
			if !reflect.DeepEqual(byKey, byNode) {
				t.Fatalf("the read by the item's key answered\n%+v\nwhere the read by node ids answered\n%+v", byKey, byNode)
			}
		})
	}
}

// overTheLimit holds a test's item of five blocks over ReplyBlocksWithin's limit: two named
// blocks a statement, three blocks at most for an item read by its key, and slices by node ids,
// since the item holds one block for each named one, past KeyRange's half.
var overTheLimit = ReplyBlockBounds{Slice: 2, ItemBlocks: 3, Attempts: 3, KeyRange: 0.5}

// inKeyRanges reads the same item in slices by its key: one block for each named one is within
// KeyRange.
var inKeyRanges = ReplyBlockBounds{Slice: 2, ItemBlocks: 3, Attempts: 3, KeyRange: 1}

// seedItemOverTheLimit writes, committed on a database of its own, a comment of five blocks with
// its state row as the index leaves it, and a reply to each block, and answers the database, the
// comment and the replies.
func seedItemOverTheLimit(t *testing.T) (*store.Store, string, []string) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	item := createReferenceComment(t, tx, "CORE-1")
	execFixture(t, tx, "index the comment's blocks", `
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
		                            made_at, changed_revision, changed_at)
		select $1::uuid, 'b' || n, 'comment/' || $1::text || '#b' || n, n - 1, 'paragraph', 'sha', 'Block ' || n, now(), 1, now()
		from generate_series(1, 5) n
	`, item)
	execFixture(t, tx, "record the comment's blocks indexed", `
		insert into comment_block_state (comment_id, revision, next_block) values ($1::uuid, 1, 6)
		on conflict (comment_id) do update set revision = 1, next_block = 6
	`, item)
	rows, err := tx.Query(ctx, `
		insert into comments (issue_key, author, body, reply_to, replies_to_block)
		select 'CORE-1', '{"kind":"user","id":"bob"}', 'A reply.', $1::uuid, 'comment/' || $1::text || '#b' || n
		from generate_series(1, 5) n
		returning id::text
	`, item)
	if err != nil {
		t.Fatalf("write the replies: %v", err)
	}
	replies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the replies: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return database, item, replies
}

// editItemOverTheLimit writes the comment's first and fourth blocks again, which fall in different
// statements of a read in slices, and its state row with them, in one committed transaction, as
// the block index writes an edit; edit numbers the texts it writes.
func editItemOverTheLimit(t *testing.T, database *store.Store, item string, edit int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with written as (
			update comment_blocks set excerpt = 'Edit ' || $2::int || ' of ' || block_id
			where comment_id = $1::uuid and block_id in ('b1', 'b4')
		)
		update comment_block_state set revision = revision + 1 where comment_id = $1::uuid
	`, item, edit); err != nil {
		t.Errorf("edit the comment's blocks: %v", err)
	}
}

// textsOf is the text each reply's block shows, by its block id.
func textsOf(blocks map[string]*model.ReplyBlock) map[string]string {
	texts := make(map[string]string, len(blocks))
	for _, block := range blocks {
		texts[block.BlockID] = block.Text
	}
	return texts
}

// An item that holds more blocks than the limit, and more than KeyRange for each named one, is read
// in statements of the slice's named blocks by their node ids, never by its key: here five blocks
// in statements of two, two and one.
func TestAnItemOverTheLimitIsReadInSlices(t *testing.T) {
	t.Parallel()
	database, _, replies := seedItemOverTheLimit(t)
	recorder := &readStatements{inner: database.Pool}
	blocks, _, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, overTheLimit)
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if len(blocks) != len(replies) {
		t.Fatalf("answered %d blocks, want one for each of the %d replies", len(blocks), len(replies))
	}
	var sizes []int
	for _, statement := range recorder.sent {
		switch statement.read {
		case keyRead:
			t.Fatalf("read the item by its key (%v): it holds more blocks than the limit", recorder.reads())
		case nodeRead:
			sizes = append(sizes, len(statement.nodes))
		}
	}
	if !slices.Equal(sizes, []int{2, 2, 1}) {
		t.Fatalf("read the item's blocks in statements of %v, want [2 2 1]", sizes)
	}
}

// The count that sends an item to the read by its key is read a statement before that read, so the
// item can outgrow the limit between them; the read by key then reads at most one block past the
// limit, finds more than the limit and is dropped, and the item is read in slices. Here an item of
// five blocks, at the limit, grows to seven just before its key read.
func TestAnItemThatOutgrowsTheLimitBeforeItsKeyReadIsReadInSlices(t *testing.T) {
	t.Parallel()
	database, item, replies := seedItemOverTheLimit(t)
	bounds := ReplyBlockBounds{Slice: 2, ItemBlocks: 5, Attempts: 3}
	recorder := &readStatements{inner: database.Pool, beforeBlocks: func(sent int) {
		if sent != 0 {
			return
		}
		if _, err := database.Pool.Exec(context.Background(), `
			with written as (
				insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
				                            made_at, changed_revision, changed_at)
				select $1::uuid, 'b' || n, 'comment/' || $1::text || '#b' || n, n - 1, 'paragraph', 'sha', 'Block ' || n, now(), 2, now()
				from generate_series(6, 7) n
			)
			update comment_block_state set revision = 2, next_block = 8 where comment_id = $1::uuid
		`, item); err != nil {
			t.Errorf("grow the item: %v", err)
		}
	}}
	blocks, stable, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, bounds)
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if len(blocks) != len(replies) || !stable {
		t.Fatalf("answered %d blocks (stable %t), want a settled one for each of the %d replies", len(blocks), stable, len(replies))
	}
	var keyed, sizes []int
	for _, statement := range recorder.sent {
		switch statement.read {
		case keyRead:
			keyed = append(keyed, statement.limit)
		case nodeRead:
			sizes = append(sizes, len(statement.nodes))
		}
	}
	if !slices.Equal(keyed, []int{bounds.ItemBlocks + 1}) || !slices.Equal(sizes, []int{2, 2, 1}) {
		t.Fatalf("sent %v: read by key with limits %v and by node in statements of %v, want one read by key of at most %d rows, then [2 2 1]",
			recorder.reads(), keyed, sizes, bounds.ItemBlocks+1)
	}
}

// An item read in slices has its version read before the first of them and again after the last,
// so a write of the item between two slices is seen.
func TestAnItemReadInSlicesReadsItsVersionBeforeAndAfter(t *testing.T) {
	t.Parallel()
	database, _, replies := seedItemOverTheLimit(t)
	recorder := &readStatements{inner: database.Pool}
	if _, _, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, overTheLimit); err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	reads := recorder.reads()
	first, last := slices.Index(reads, nodeRead), -1
	for index, read := range reads {
		if read == nodeRead {
			last = index
		}
	}
	if first < 1 || reads[first-1] != versionRead || last+1 >= len(reads) || reads[last+1] != versionRead {
		t.Fatalf("sent %v, want the item's version read just before its first slice and just after its last", reads)
	}
}

// A write of an item that lands between two of its slices moves its version, and the read reads
// every slice again: here an edit of the first and fourth blocks lands after the first slice of
// the first read, which saw the first block before the edit, and the answer shows both blocks as
// the edit left them.
func TestAnItemWrittenBetweenItsSlicesIsReadAgain(t *testing.T) {
	t.Parallel()
	database, item, replies := seedItemOverTheLimit(t)
	recorder := &readStatements{inner: database.Pool, beforeBlocks: func(sent int) {
		if sent == 1 {
			editItemOverTheLimit(t, database, item, 1)
		}
	}}
	blocks, stable, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, overTheLimit)
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if !stable {
		t.Errorf("the read answered unsettled, though its second read of the item saw no write")
	}
	texts := textsOf(blocks)
	if texts["b1"] != "Edit 1 of b1" || texts["b4"] != "Edit 1 of b4" {
		t.Fatalf("the answer shows %q and %q, want both blocks as the edit left them (statements %v)", texts["b1"], texts["b4"], recorder.reads())
	}
	if slices.Contains(recorder.reads(), keyRead) {
		t.Fatalf("read the item by its key: %v", recorder.reads())
	}
}

// An item written during every one of the read's attempts is answered as the last attempt read
// it, and a warning names the item, the blocks it holds and the attempts.
func TestAnItemWrittenDuringEveryReadIsAnsweredAsReadAndWarned(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.Swap).
	database, item, replies := seedItemOverTheLimit(t)
	edits := 0
	recorder := &readStatements{inner: database.Pool, beforeBlocks: func(sent int) {
		if sent%3 == 1 {
			edits++
			editItemOverTheLimit(t, database, item, edits)
		}
	}}
	logged := &logtest.Recorder{}
	restore := logtest.Swap(t, logged)
	blocks, stable, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, overTheLimit)
	restore()
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if stable {
		t.Errorf("the read answered settled, though the item was written during every read of it")
	}
	if len(blocks) != len(replies) {
		t.Fatalf("answered %d blocks, want one for each of the %d replies", len(blocks), len(replies))
	}
	var warned []map[string]any
	for _, record := range logged.Records() {
		if record.Level != slog.LevelWarn {
			continue
		}
		attrs := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.Any()
			return true
		})
		warned = append(warned, attrs)
	}
	if len(warned) != 1 || warned[0]["item"] != item || warned[0]["blocks"] != int64(5) || warned[0]["attempts"] != int64(3) {
		t.Fatalf("warned %v, want one warning naming item %s, its 5 blocks and 3 attempts (edits %d)", warned, item, edits)
	}
}

func rangesOf(r *readStatements) []readStatement {
	var ranges []readStatement
	for _, statement := range r.sent {
		if statement.read == rangeRead {
			ranges = append(ranges, statement)
		}
	}
	return ranges
}

// An item over the limit that holds at most KeyRange blocks for each named one is read in slices
// by its key, in ranges of the limit's count, each after the last block id the range before it
// read, with its version read before, between and after them: here five blocks in ranges of three
// and two, b1 to b3 and b4 to b5. Just past KeyRange, it is read by node ids instead.
func TestAnItemNamedDenselyIsReadInKeyRanges(t *testing.T) {
	t.Parallel()
	database, _, replies := seedItemOverTheLimit(t)
	for _, read := range []struct {
		name     string
		keyRange float64
		reads    []string
		ranges   []readStatement
	}{
		{"at one block for each named one", 1, []string{versionRead, rangeRead, versionRead, rangeRead, versionRead},
			[]readStatement{{read: rangeRead, limit: 3}, {read: rangeRead, limit: 3, after: "b3"}}},
		{"just past it", 0.99, []string{versionRead, nodeRead, nodeRead, nodeRead, versionRead}, nil},
	} {
		t.Run(read.name, func(t *testing.T) {
			recorder := &readStatements{inner: database.Pool}
			bounds := inKeyRanges
			bounds.KeyRange = read.keyRange
			blocks, stable, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, bounds)
			if err != nil {
				t.Fatalf("read the blocks: %v", err)
			}
			texts := textsOf(blocks)
			if len(blocks) != len(replies) || !stable || texts["b1"] != "Block 1" || texts["b5"] != "Block 5" {
				t.Fatalf("answered %v (stable %t), want each of the five blocks as written", texts, stable)
			}
			if !slices.Equal(recorder.reads(), read.reads) || !reflect.DeepEqual(rangesOf(recorder), read.ranges) {
				t.Fatalf("sent %v with key ranges %+v, want %v with %+v", recorder.reads(), rangesOf(recorder), read.reads, read.ranges)
			}
		})
	}
}

// A write of an item that lands between two of its key ranges moves its version, and every range
// is read again: here an edit of the first and fourth blocks, which fall in different ranges,
// lands after the first range of the first read, and the answer shows both as the edit left them.
func TestAnItemWrittenBetweenItsKeyRangesIsReadAgain(t *testing.T) {
	t.Parallel()
	database, item, replies := seedItemOverTheLimit(t)
	recorder := &readStatements{inner: database.Pool, beforeBlocks: func(sent int) {
		if sent == 1 {
			editItemOverTheLimit(t, database, item, 1)
		}
	}}
	blocks, stable, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, inKeyRanges)
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if !stable {
		t.Errorf("the read answered unsettled, though its second read of the item saw no write")
	}
	texts := textsOf(blocks)
	if texts["b1"] != "Edit 1 of b1" || texts["b4"] != "Edit 1 of b4" {
		t.Fatalf("the answer shows %q and %q, want both blocks as the edit left them (statements %v)", texts["b1"], texts["b4"], recorder.reads())
	}
	if want := []string{versionRead, rangeRead, versionRead, rangeRead, versionRead, rangeRead, versionRead, rangeRead, versionRead}; !slices.Equal(recorder.reads(), want) {
		t.Fatalf("sent %v, want %v: two key ranges with the version between and after them, then all of it again", recorder.reads(), want)
	}
}

// An item read in key ranges and written during every one of the read's attempts is answered as
// the last attempt read it - by node ids, as every last attempt reads - and a warning names the
// item, the blocks it holds and the attempts.
func TestAnItemWrittenDuringEveryKeyRangeReadIsAnsweredAsReadAndWarned(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.Swap).
	database, item, replies := seedItemOverTheLimit(t)
	edits := 0
	recorder := &readStatements{inner: database.Pool, beforeBlocks: func(sent int) {
		if sent%2 == 1 {
			edits++
			editItemOverTheLimit(t, database, item, edits)
		}
	}}
	logged := &logtest.Recorder{}
	restore := logtest.Swap(t, logged)
	blocks, stable, err := ReplyBlocksWithin(context.Background(), recorder, privateAuthor, ItemComment, replies, inKeyRanges)
	restore()
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if stable {
		t.Errorf("the read answered settled, though the item was written during every read of it")
	}
	want := []string{versionRead, rangeRead, versionRead, rangeRead, versionRead, rangeRead, versionRead, rangeRead, versionRead, nodeRead, nodeRead, nodeRead, versionRead}
	if len(blocks) != len(replies) || !slices.Equal(recorder.reads(), want) {
		t.Fatalf("answered %d blocks in %v, want one for each of the %d replies, read in %v", len(blocks), recorder.reads(), len(replies), want)
	}
	var warned []map[string]any
	for _, record := range logged.Records() {
		if record.Level != slog.LevelWarn {
			continue
		}
		attrs := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.Any()
			return true
		})
		warned = append(warned, attrs)
	}
	if len(warned) != 1 || warned[0]["item"] != item || warned[0]["blocks"] != int64(5) || warned[0]["attempts"] != int64(3) {
		t.Fatalf("warned %v, want one warning naming item %s, its 5 blocks and 3 attempts (edits %d)", warned, item, edits)
	}
}

// A walk of key ranges has a budget of the ranges its item's version says the item fills, and one
// more, and is dropped where the version moves between two of its ranges or the budget is spent;
// the next attempt chooses its read again from the version the walk read last. Here the item of
// five blocks, all named, grows between its ranges by blocks that sort before its fourth, so the
// walk does not find every named block within its budget of three ranges:
//   - with its version, ten blocks written with its state row before its second range: the walk
//     stops at the version read after that range;
//   - with no state row, three blocks before each of its second and third ranges, which leave its
//     version as it was: the walk stops at the end of its third range.
//
// Either way the next attempt finds more than one block for each named one and reads by node ids.
func TestAKeyRangeWalkStopsWithinItsBudgetAndTheNextAttemptChoosesAgain(t *testing.T) {
	t.Parallel()
	for _, walk := range []struct {
		name       string
		stateRow   bool
		grownAfter map[int][]string
		reads      []string
	}{
		{"grown with its version", true,
			map[int][]string{1: {"b3a", "b3b", "b3c", "b3d", "b3e", "b3f", "b3g", "b3h", "b3i", "b3j"}},
			[]string{versionRead, rangeRead, versionRead, rangeRead, versionRead, nodeRead, nodeRead, nodeRead, versionRead}},
		{"grown with no state row", false,
			map[int][]string{1: {"b3a", "b3b", "b3c"}, 2: {"b3d", "b3e", "b3f"}},
			[]string{versionRead, rangeRead, versionRead, rangeRead, versionRead, rangeRead, versionRead, nodeRead, nodeRead, nodeRead, versionRead}},
	} {
		t.Run(walk.name, func(t *testing.T) {
			t.Parallel()
			database, item, replies := seedItemOverTheLimit(t)
			ctx := context.Background()
			if !walk.stateRow {
				if _, err := database.Pool.Exec(ctx, `delete from comment_block_state where comment_id = $1::uuid`, item); err != nil {
					t.Fatalf("remove the item's state row: %v", err)
				}
			}
			recorder := &readStatements{inner: database.Pool, beforeBlocks: func(sent int) {
				ids := walk.grownAfter[sent]
				if len(ids) == 0 {
					return
				}
				if _, err := database.Pool.Exec(ctx, `
					with written as (
						insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
						                            made_at, changed_revision, changed_at)
						select $1::uuid, id, 'comment/' || $1::text || '#' || id, 100 + n, 'paragraph', 'sha', 'Grown ' || id, now(), 2, now()
						from unnest($2::text[]) with ordinality as grown(id, n)
					)
					update comment_block_state set revision = revision + 1, next_block = next_block + cardinality($2::text[])
					where comment_id = $1::uuid
				`, item, ids); err != nil {
					t.Errorf("grow the item: %v", err)
				}
			}}
			blocks, stable, err := ReplyBlocksWithin(ctx, recorder, privateAuthor, ItemComment, replies, inKeyRanges)
			if err != nil {
				t.Fatalf("read the blocks: %v", err)
			}
			texts := textsOf(blocks)
			if len(blocks) != len(replies) || !stable || texts["b1"] != "Block 1" || texts["b5"] != "Block 5" {
				t.Fatalf("answered %v (stable %t), want each of the five named blocks as written", texts, stable)
			}
			if !slices.Equal(recorder.reads(), walk.reads) {
				t.Fatalf("sent %v, want %v", recorder.reads(), walk.reads)
			}
		})
	}
}
