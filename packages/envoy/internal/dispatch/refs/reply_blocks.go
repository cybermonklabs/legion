package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// IndexItemIfOwed indexes comment, message or ask itemID in the caller's transaction when its
// blocks are owed: its state row is missing (an older build wrote it before the state existed),
// owed (owed_at set by an older build's write, or by rebuild-refs), or indexed from another text
// than the stored one. It indexes as ReindexOwed does: the blocks and the mentions each
// holds, and for a comment or an issue message its own refs, at the time its text was written,
// after the blocks, so their settle of the forms queue comes after both deletes
// (Replacement.SettlingForms); a direct message writes no mention, and an ask's repair reconciles
// its question's refs after its parts, settling the forms queue there (planAskIfOwed). The
// block-index reconciliation drains owed items through it (IndexOwedItemBlocks); a reply that
// names a block of an owed item plans the same index (PlanItemIfOwed) and writes it before its
// own writes, so the block it names is one the item holds now. The caller holds the item's
// owner, the reconciliation included, and a reply holds the message row it answers; the index
// takes the state row after them. It reports whether the item was owed and so indexed. It is
// PlanItemIfOwed and ItemRepair.Write back to back, the repair's statements run at once as a
// batch of their own; a transaction that decides before it writes plans the repair and queues it
// in its write phase, reading the blocks it leaves from the plan (ItemRepair.Block).
func IndexItemIfOwed(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID string, origins text.Origins) (bool, error) {
	repair, err := PlanItemIfOwed(ctx, tx, kind, itemID, origins)
	if err != nil {
		return false, err
	}
	if !repair.Owed() {
		return false, nil
	}
	if err := repair.Write(ctx, tx); err != nil {
		return false, err
	}
	return true, nil
}

// ItemRepair is the index an item is owed (IndexItemIfOwed), planned against what its block
// index holds (PlanItemIfOwed) and written by Queue, which puts its statements on a write
// phase's batch. A repair of an item that owes none writes nothing and holds no plan: its
// blocks stand as the index stored them (CurrentItemBlock).
type ItemRepair struct {
	kind     ItemKind
	itemID   string
	owed     bool
	mentions bool
	indexing ItemIndexing
	refs     Replacement
}

// PlanItemIfOwed plans the index comment, message or ask itemID is owed, read and planned from
// its stored text as IndexItemIfOwed indexes it, its short ids resolved for the author its row
// records (NewReader); an item that owes none plans nothing.
func PlanItemIfOwed(ctx context.Context, q store.Queryer, kind ItemKind, itemID string, origins text.Origins) (ItemRepair, error) {
	var query string
	switch kind {
	case ItemAsk:
		// An ask has no body of its own: its blocks are its parts, read from its row.
		return planAskIfOwed(ctx, q, itemID, origins)
	case ItemComment:
		query = `
			select c.body, coalesce(c.edited_at, c.created_at), true,
			       s.comment_id is not null, s.owed_at is not null, s.body_sha256, c.author
			from comments c left join comment_block_state s on s.comment_id = c.id
			where c.id = $1::uuid`
	case ItemMessage:
		query = `
			select m.body, coalesce(m.edited_at, m.created_at), m.issue_key is not null,
			       s.message_id is not null, s.owed_at is not null, s.body_sha256, m.author
			from messages m left join message_block_state s on s.message_id = m.id
			where m.id = $1::uuid`
	default:
		return ItemRepair{}, fmt.Errorf("index the blocks of %s %s: not an item kind", kind, itemID)
	}
	var body string
	var writtenAt time.Time
	var mentions, stated, owed bool
	var sum *string
	var author []byte
	if err := q.QueryRow(ctx, query, itemID).Scan(&body, &writtenAt, &mentions, &stated, &owed, &sum, &author); err != nil {
		return ItemRepair{}, fmt.Errorf("read the block state of %s %s: %w", kind, itemID, err)
	}
	if stated && !owed && sum != nil && *sum == itemblocks.BodySHA256(body) {
		return ItemRepair{kind: kind, itemID: itemID}, nil
	}
	repair := ItemRepair{kind: kind, itemID: itemID, owed: true, mentions: mentions}
	var located []text.Located
	if mentions {
		writer, err := writerOf(author)
		if err != nil {
			return ItemRepair{}, fmt.Errorf("read the author of %s %s: %w", kind, itemID, err)
		}
		located = NewReader(ctx, q, writer, string(kind), itemID, origins).Mentions(body)
	}
	index, err := ReadItemIndex(ctx, q, kind, itemID)
	if err != nil {
		return ItemRepair{}, fmt.Errorf("index the blocks of %s %s: %w", kind, itemID, err)
	}
	if repair.indexing, err = PlanItemIndex(index, kind, itemID, body, origins, writtenAt, located, nil); err != nil {
		return ItemRepair{}, fmt.Errorf("index the blocks of %s %s: %w", kind, itemID, err)
	}
	if !mentions {
		return repair, nil
	}
	if repair.refs, err = PlanReplace(ctx, q, string(kind), itemID, text.Refs(located), &writtenAt); err != nil {
		return ItemRepair{}, fmt.Errorf("index %s %s: %w", kind, itemID, err)
	}
	repair.refs = repair.refs.SettlingForms()
	return repair, nil
}

// Owed reports whether the item owed an index, so the repair has statements to queue.
func (r ItemRepair) Owed() bool {
	return r.owed
}

// Queue queues the repair's writes on a write phase's batch: the item's blocks and their
// mentions, then, for a comment, an issue message or an ask, its own references, whose settle of
// the queues follows both deletes.
func (r ItemRepair) Queue(b *store.WriteBatch) {
	if !r.owed {
		return
	}
	r.indexing.Queue(b)
	if r.mentions {
		r.refs.Queue(b)
	}
}

// Write runs the repair's writes at once, as a batch of their own (Queue, store.RunWrite), for a
// caller with no write phase to queue them on: it is where a repair runs when nothing holds it
// until later, and the one place that decides how one runs. A repair the item owes none writes
// nothing.
func (r ItemRepair) Write(ctx context.Context, tx pgx.Tx) error {
	if !r.owed {
		return nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		r.Queue(b)
		return nil
	}); err != nil {
		return fmt.Errorf("index the blocks of %s %s: %w", r.kind, r.itemID, err)
	}
	return nil
}

// Block is the node id and stored excerpt of block blockID of the item as the repair leaves it,
// which a reply naming that block reads in place of the stored one (CurrentItemBlock); found is
// false when the repaired body holds no such block.
func (r ItemRepair) Block(blockID string) (nodeID, excerpt string, found bool) {
	return r.indexing.Block(blockID)
}

// BlockText is the whole text of block blockID of the item as the repair leaves it, where Block
// gives its excerpt: the text a reply's quote of that block is checked against, in place of the
// one the index recorded (CurrentItemBlockText). found is false when the repaired body holds no
// such block.
func (r ItemRepair) BlockText(blockID string) (text string, found bool) {
	return r.indexing.BlockText(blockID)
}

// CurrentItemBlock is block blockID of comment, message or ask itemID while a current revision of
// the item holds it: its node id and stored excerpt. found is false when the item holds no such
// block now, a removed one included, and when who may not see the item the block is part of,
// which is then answered as a block the item does not hold.
//
// The visibility read is of the item's own node - the comment, the message or the ask - and not
// of a node of the block's own kind: a block's text is its item's text, and the store holds a
// node for the item (graphstore.KindComment), where no writer makes a `comment_block`,
// `message_block` or `ask_block` node, so a test over one of those always passed.
func CurrentItemBlock(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, itemID, blockID string) (nodeID, excerpt string, found bool, err error) {
	tables, err := kind.tables()
	if err != nil {
		return "", "", false, err
	}
	err = q.QueryRow(ctx, `
		select b.node_id, b.excerpt from `+tables.blocks+` b
		where b.`+tables.item+` = $1::uuid and b.block_id = $2 and b.position is not null
		  and `+VisibleKind(string(kind), "b."+tables.item+"::text", "$3")+`
	`, itemID, blockID, VisibilityArg(who)).Scan(&nodeID, &excerpt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read block %s of %s %s: %w", blockID, kind, itemID, err)
	}
	return nodeID, excerpt, true, nil
}

// ItemBlockRef is the reference of block blockID of comment, message or ask itemID, the one
// ReplyBlocks reads for a reply naming it: the item addressed under its issue (issueKey), or,
// for a comment on a document, under that document (project, slug). A direct message has no
// address, and so its blocks have no reference. A write that names a block before its reply row
// exists, which that read has nothing to join, builds the reference with it.
func ItemBlockRef(kind ItemKind, issueKey *string, project, slug, itemID, blockID string) string {
	return BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), blockID)
}

// ReplyBlocks reads the block each of the replies replyIDs names in replies_to_block, keyed by
// reply id, in one query; a reply that names no block has no entry. kind is the kind of item the
// block belongs to, which names the table its blocks are in and the column keying them
// (itemTables); the replies are read from the table of the kind that answers such a block
// (repliesFrom): a comment's and an ask's replies are comments, a message's are messages. A
// block belongs to an item in its reply's own thread, so its reference is addressed under the
// reply's owner (as itemBlockParent addresses the reply's parent); a message is owned by its
// issue alone, so a message reply needs neither project nor slug, and a direct message's block
// has no reference. Text is the block's stored excerpt, which a removal keeps, so a removed
// block reads the last text it held. A block of a comment or a message carries the post's
// EditedAt, read from the item row the block belongs to, so a read of the reply alone says its
// parent was edited. A block of a post its author deleted reads removed with no text, since the
// delete clears every excerpt (TombstoneItem), and carries the post's delete mark, read from the
// same row.
//
// Quote and Occurrence are the words of the block the reply quotes, as its row stores them
// (replies_to_quote, replies_to_occurrence), and are left out of the block of a post its author
// deleted: they are words of that post, which no read gives once it is deleted. The row keeps
// them, and the delete writes nothing to its replies, so the store still holds what the reply
// quoted, and the event log the payloads written before the delete.
//
// It answers for who: a block of an item who may not see is answered as no block, so the reply
// that names it reads as one that names none, and neither the block's id nor its text nor its
// post's marks are answered. That test is of the item's own node, as CurrentItemBlock's is.
func ReplyBlocks(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, replyIDs []string) (map[string]*model.ReplyBlock, error) {
	blocks := make(map[string]*model.ReplyBlock)
	if len(replyIDs) == 0 {
		return blocks, nil
	}
	query, err := ReplyBlocksStatement(kind)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, query, replyIDs, VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		replyID, block, err := ScanReplyBlock(rows, kind)
		if err != nil {
			return nil, err
		}
		blocks[replyID] = block
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
	}
	return blocks, nil
}

// ReplyBlocksStatement is ReplyBlocks's statement for blocks of kind: $1 the reply ids (uuid[]),
// $2 the acting credential (VisibilityArg). The Inbox's one read (package inbox) splices it in over
// the replies of its page; ScanReplyBlock reads each of its rows.
func ReplyBlocksStatement(kind ItemKind) (string, error) {
	tables, err := kind.tables()
	if err != nil {
		return "", fmt.Errorf("read reply blocks of %s: not an item kind", kind)
	}
	replies, _ := repliesFrom(kind).tables()
	owner, joins := `coalesce(a.project_key, ''), coalesce(a.slug, '')`, `
			left join lateral (
				select a.project_key, a.slug from artifacts a
				where r.issue_key is null and r.artifact_id is not null and a.id = r.artifact_id limit 1
			) a on true`
	if repliesFrom(kind) == ItemMessage {
		owner, joins = `'', ''`, ``
	}
	return `
		select r.id::text, b.node_id, b.block_id, b.excerpt, b.position is null, b.` + tables.item + `::text,
		       r.issue_key, ` + owner + `, r.replies_to_quote, r.replies_to_occurrence, ` + kind.postMarkColumns("post") + `
		from ` + replies.items + ` r
		join ` + tables.blocks + ` b on b.node_id = r.replies_to_block
		join ` + tables.items + ` post on post.id = b.` + tables.item + joins + `
		where r.id = any($1::uuid[]) and r.replies_to_block is not null
		  and ` + VisibleKind(string(kind), "b."+tables.item+"::text", "$2"), nil
}

// ScanReplyBlock reads one row of ReplyBlocksStatement(kind): the reply's id and the block it names.
func ScanReplyBlock(row pgx.Row, kind ItemKind) (string, *model.ReplyBlock, error) {
	var replyID, itemID, project, slug string
	var issueKey, quote *string
	var occurrence *int
	var marks postMarks
	block := model.ReplyBlock{}
	if err := row.Scan(append([]any{&replyID, &block.Node, &block.BlockID, &block.Text, &block.Removed, &itemID, &issueKey, &project, &slug, &quote, &occurrence}, marks.targets()...)...); err != nil {
		return "", nil, fmt.Errorf("scan the block a %s reply names: %w", kind, err)
	}
	var err error
	if block.DeletedAt, block.DeletedBy, err = marks.deleted(); err != nil {
		return "", nil, fmt.Errorf("the %s block %s: %w", kind, block.Node, err)
	}
	if block.DeletedAt == nil {
		block.Quote, block.Occurrence = quote, occurrence
	}
	block.EditedAt = marks.editedAt
	block.Ref = BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), block.BlockID)
	return replyID, &block, nil
}

// ReplyBlockBounds bounds the statements of ReplyBlocksWithin. Slice is the most replies one
// statement reads, and the most named blocks of whole items one statement reads by their node ids.
// An item with more named blocks than Slice is read alone: in one statement by the item's key
// while it holds at most ItemBlocks blocks, and otherwise in slices between reads of its version,
// Attempts times at most. Its slices are read by the item's key, ItemBlocks blocks a statement,
// where it holds at most KeyRange blocks for each named block and the attempt is not the last, and
// otherwise Slice named blocks a statement by their node ids.
type ReplyBlockBounds struct {
	Slice, ItemBlocks, Attempts int
	KeyRange                    float64
}

// ReplyBlocksWithin is ReplyBlocks in the statements bounds allows: ReplyBlocks' one statement
// where replyIDs number bounds.Slice or fewer, and otherwise the replies' own columns - the block
// each names, its owner and what it quotes - Slice replies a statement, the documents those owners
// are once each, and the blocks the replies name, each once, along items. An item's blocks change
// together - an ask's edit rewrites its parts, and a comment's edit or the block index's repair its
// blocks, each in one transaction that rewrites the item's state row too (queueRecordIndexed) - so
// each item is one read:
//   - an item with at most Slice named blocks is read in one statement by their node ids, beside
//     whole other items up to Slice named blocks (blocksByNode);
//   - an item with more that holds at most ItemBlocks blocks is read alone, in one statement by
//     its key that reads at most ItemBlocks+1 of them (itemBlocksByKey), and in slices as below
//     where it holds more by then;
//   - an item that holds more is read in slices between two reads of its version
//     (itemBlocksInSlices) - by its key, ItemBlocks blocks a statement, where it holds at most
//     KeyRange blocks for each named one and the attempt is not the last, and otherwise Slice of
//     its named blocks a statement - and read again while the version moves, Attempts times in
//     all: consistent unless the item is written during every read, when its replies show each
//     block as its own statement read it, a warning names the item and stable is false.
//
// The blocks of different items may be read as many statements apart as all their reads take,
// each as its own statement found it; the next read shows each one's current state. A reply's own
// columns are its own row's, whatever statement reads them.
func ReplyBlocksWithin(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, replyIDs []string, bounds ReplyBlockBounds) (_ map[string]*model.ReplyBlock, stable bool, _ error) {
	if len(replyIDs) <= bounds.Slice {
		blocks, err := ReplyBlocks(ctx, q, who, kind, replyIDs)
		return blocks, err == nil, err
	}
	if _, err := kind.tables(); err != nil {
		return nil, false, fmt.Errorf("read reply blocks of %s: not an item kind", kind)
	}
	repliesKind := repliesFrom(kind)
	replies, _ := repliesKind.tables()
	artifact := `r.artifact_id::text`
	if repliesKind == ItemMessage {
		artifact = `null::text`
	}
	type replyRead struct {
		id, node                    string
		issueKey, artifactID, quote *string
		occurrence                  *int
	}
	var read []replyRead
	var nodes, artifacts []string
	named, documents := map[string]bool{}, map[string]bool{}
	for chunk := range slices.Chunk(replyIDs, bounds.Slice) {
		rows, err := q.Query(ctx, `
			select r.id::text, r.replies_to_block, r.issue_key, `+artifact+`, r.replies_to_quote, r.replies_to_occurrence
			from `+replies.items+` r
			where r.id = any($1::uuid[]) and r.replies_to_block is not null`, chunk)
		if err != nil {
			return nil, false, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
		}
		chunkRead, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (replyRead, error) {
			var reply replyRead
			err := row.Scan(&reply.id, &reply.node, &reply.issueKey, &reply.artifactID, &reply.quote, &reply.occurrence)
			return reply, err
		})
		if err != nil {
			return nil, false, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
		}
		for _, reply := range chunkRead {
			if !named[reply.node] {
				named[reply.node] = true
				nodes = append(nodes, reply.node)
			}
			if reply.issueKey == nil && reply.artifactID != nil && !documents[*reply.artifactID] {
				documents[*reply.artifactID] = true
				artifacts = append(artifacts, *reply.artifactID)
			}
		}
		read = append(read, chunkRead...)
	}
	addresses := make(map[string][2]string, len(artifacts))
	if len(artifacts) > 0 {
		rows, err := q.Query(ctx, `select id::text, coalesce(project_key, ''), coalesce(slug, '') from artifacts where id = any($1::uuid[])`, artifacts)
		if err != nil {
			return nil, false, fmt.Errorf("read the documents %s replies are on: %w", kind, err)
		}
		for rows.Next() {
			var id string
			var address [2]string
			if err := rows.Scan(&id, &address[0], &address[1]); err != nil {
				rows.Close()
				return nil, false, fmt.Errorf("read the documents %s replies are on: %w", kind, err)
			}
			addresses[id] = address
		}
		if err := rows.Err(); err != nil {
			return nil, false, fmt.Errorf("read the documents %s replies are on: %w", kind, err)
		}
	}
	found := make(map[string]namedBlockRead, len(nodes))
	items, groups := itemGroups(nodes)
	var statement, large []string
	var largeNodes [][]string
	for index, group := range groups {
		if len(group) > bounds.Slice {
			large, largeNodes = append(large, items[index]), append(largeNodes, group)
			continue
		}
		if len(statement)+len(group) > bounds.Slice {
			if err := blocksByNode(ctx, q, who, kind, statement, found); err != nil {
				return nil, false, err
			}
			statement = statement[:0]
		}
		statement = append(statement, group...)
	}
	if len(statement) > 0 {
		if err := blocksByNode(ctx, q, who, kind, statement, found); err != nil {
			return nil, false, err
		}
	}
	stable = true
	if len(large) > 0 {
		versions, err := itemVersions(ctx, q, kind, large)
		if err != nil {
			return nil, false, err
		}
		for index, item := range large {
			version, byKey := versions[item], false
			if version.blocks <= int64(bounds.ItemBlocks) {
				if byKey, err = itemBlocksByKey(ctx, q, who, kind, item, largeNodes[index], bounds.ItemBlocks, found); err != nil {
					return nil, false, err
				}
				if !byKey {
					// The item outgrew the limit after its version was read: read it in slices from
					// its version now.
					now, err := itemVersions(ctx, q, kind, []string{item})
					if err != nil {
						return nil, false, err
					}
					version = now[item]
				}
			}
			if !byKey {
				settled, err := itemBlocksInSlices(ctx, q, who, kind, item, largeNodes[index], version, bounds, found)
				if err != nil {
					return nil, false, err
				}
				stable = stable && settled
			}
		}
	}
	blocks := make(map[string]*model.ReplyBlock, len(read))
	for _, reply := range read {
		answered, ok := found[reply.node]
		if !ok {
			continue
		}
		block := answered.block
		if block.DeletedAt == nil {
			block.Quote, block.Occurrence = reply.quote, reply.occurrence
		}
		var address [2]string
		if reply.issueKey == nil && reply.artifactID != nil {
			address = addresses[*reply.artifactID]
		}
		block.Ref = BlockRef(itemRef(string(kind), reply.issueKey, address[0], address[1], answered.itemID), block.BlockID)
		blocks[reply.id] = &block
	}
	return blocks, stable, nil
}

type namedBlockRead struct {
	block  model.ReplyBlock
	itemID string
}

func blocksByNode(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, nodes []string, found map[string]namedBlockRead) error {
	tables, _ := kind.tables()
	rows, err := q.Query(ctx, `
		select b.node_id, b.block_id, b.excerpt, b.position is null, b.`+tables.item+`::text, `+kind.postMarkColumns("post")+`
		from `+tables.blocks+` b
		join `+tables.items+` post on post.id = b.`+tables.item+`
		where b.node_id = any($1::text[])
		  and `+VisibleKind(string(kind), "b."+tables.item+"::text", "$2"), nodes, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("read the blocks %s replies name: %w", kind, err)
	}
	_, _, err = scanNamedBlocks(kind, rows, found, nil)
	return err
}

// itemBlocksByKey reads into found the blocks of item that nodes name, as who may see them, in one
// statement that finds the item by its key, tests its visibility once and reads the blocks it
// holds by the item's key, keeping the named ones. Its cost is the blocks the item holds, where
// blocksByNode's is a probe and a test of visibility for each block named; the answer is the
// same, since a block's visibility is its item's. The statement names no node: a filter on a long
// array of them probes the node index once for each, or, in a generic plan, scans the whole array
// for each block. The count that chose this read was read in an earlier statement, and the item
// may have grown since, so the statement reads at most limit+1 blocks itself: where it finds more
// than limit, read is false and found is left as it was, for the caller to read the item in slices.
func itemBlocksByKey(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, item string, nodes []string, limit int, found map[string]namedBlockRead) (read bool, err error) {
	tables, _ := kind.tables()
	rows, err := q.Query(ctx, `
		select b.node_id, b.block_id, b.excerpt, b.position is null, b.`+tables.item+`::text, `+kind.postMarkColumns("post")+`
		from `+tables.items+` post
		join `+tables.blocks+` b on b.`+tables.item+` = post.id
		where post.id = $2::uuid
		  and `+VisibleKind(string(kind), "post.id::text", "$1")+`
		limit $3`, VisibilityArg(who), item, limit+1)
	if err != nil {
		return false, fmt.Errorf("read the blocks of %s %s replies name: %w", kind, item, err)
	}
	named := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		named[node] = true
	}
	kept := make(map[string]namedBlockRead, len(nodes))
	held, _, err := scanNamedBlocks(kind, rows, kept, named)
	if err != nil || held > limit {
		return false, err
	}
	maps.Copy(found, kept)
	return true, nil
}

func scanNamedBlocks(kind ItemKind, rows pgx.Rows, found map[string]namedBlockRead, named map[string]bool) (scanned int, last string, err error) {
	defer rows.Close()
	for rows.Next() {
		scanned++
		var read namedBlockRead
		var marks postMarks
		if err := rows.Scan(append([]any{&read.block.Node, &read.block.BlockID, &read.block.Text, &read.block.Removed, &read.itemID}, marks.targets()...)...); err != nil {
			return scanned, last, fmt.Errorf("scan the block a %s reply names: %w", kind, err)
		}
		last = read.block.BlockID
		if named != nil && !named[read.block.Node] {
			continue
		}
		if read.block.DeletedAt, read.block.DeletedBy, err = marks.deleted(); err != nil {
			return scanned, last, fmt.Errorf("the %s block %s: %w", kind, read.block.Node, err)
		}
		read.block.EditedAt = marks.editedAt
		found[read.block.Node] = read
	}
	if err := rows.Err(); err != nil {
		return scanned, last, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
	}
	return scanned, last, nil
}

// itemBlockRange reads into found the blocks of item that named holds, as who may see them, among
// the at most limit blocks it holds after block id after, in block id order, and answers how many
// blocks it read and the id of the last. Its cost is the blocks it reads, as itemBlocksByKey's is:
// among 400,000 other comments and blocks, analyzed, with every buffer emptied before each
// statement and excerpts of 480 four-byte characters, every range of 640 blocks of items of 8,192
// and 32,768 took at most 2,099 pages on a custom plan and 2,073 on a generic one, 1.44 s at 0.687
// ms a page (Job linux2878-cl11-m-ranges-nbxwz). The range is a lateral read beside the item's
// row: joined plainly, the statement took 5,185 pages for 640 blocks on a generic plan (3.6 s; Job
// linux2878-cl10-m-head-plrks).
func itemBlockRange(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, item, after string, limit int, named map[string]bool, found map[string]namedBlockRead) (scanned int, last string, err error) {
	tables, _ := kind.tables()
	rows, err := q.Query(ctx, `
		select b.node_id, b.block_id, b.excerpt, b.position is null, b.`+tables.item+`::text, `+kind.postMarkColumns("post")+`
		from `+tables.items+` post
		cross join lateral (
			select b.node_id, b.block_id, b.excerpt, b.position, b.`+tables.item+`
			from `+tables.blocks+` b
			where b.`+tables.item+` = post.id and b.block_id > $3
			order by b.block_id
			limit $4
		) b
		where post.id = $2::uuid
		  and `+VisibleKind(string(kind), "post.id::text", "$1")+`
		order by b.block_id`, VisibilityArg(who), item, after, limit)
	if err != nil {
		return 0, "", fmt.Errorf("read the blocks of %s %s replies name: %w", kind, item, err)
	}
	return scanNamedBlocks(kind, rows, found, named)
}

// itemBlocksInKeyRanges reads into found the blocks of item that named holds, as who may see them,
// in ranges of limit blocks (itemBlockRange), each after the last block id the range before read,
// with a read of the item's version between two ranges. The walk is done once found holds every
// named block or a range reads fewer than limit. Its budget is the ranges version, read before it,
// says the item fills, and one more: where the version moves between two ranges, or the budget is
// spent first, the walk is not done, and now is the version it read last, which a caller chooses
// its next read from. The budget also ends a walk of an item with no state row, whose version
// stays the same while it grows.
func itemBlocksInKeyRanges(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, item string, named map[string]bool, version itemVersion, limit int, found map[string]namedBlockRead) (now itemVersion, done bool, err error) {
	budget := int((version.blocks+int64(limit)-1)/int64(limit)) + 1
	after := ""
	for ranges := 1; ; ranges++ {
		scanned, last, err := itemBlockRange(ctx, q, who, kind, item, after, limit, named, found)
		if err != nil {
			return version, false, err
		}
		if scanned < limit || len(found) == len(named) {
			return version, true, nil
		}
		versions, err := itemVersions(ctx, q, kind, []string{item})
		if err != nil {
			return version, false, err
		}
		if now = versions[item]; now.xmin != version.xmin || ranges == budget {
			return now, false, nil
		}
		after = last
	}
}

// itemVersion is an item's state row as itemVersions reads it: xmin, the row's xmin, which every
// write of the item's blocks rewrites, empty where the item has no state row yet; and blocks, how
// many blocks the item holds, removed ones among them, which a read by the item's key reads.
type itemVersion struct {
	xmin   string
	blocks int64
}

func itemVersions(ctx context.Context, q store.Queryer, kind ItemKind, items []string) (map[string]itemVersion, error) {
	tables, _ := kind.tables()
	held := `(select count(*) from ` + tables.blocks + ` b where b.` + tables.item + ` = i.id)`
	if tables.revisions() {
		held = `coalesce(s.next_block - 1, ` + held + `)`
	}
	rows, err := q.Query(ctx, `
		select i.id::text, coalesce(s.xmin::text, ''), `+held+`
		from unnest($1::uuid[]) as i(id)
		left join `+tables.state+` s on s.`+tables.item+` = i.id`, items)
	if err != nil {
		return nil, fmt.Errorf("read the versions of the %s items replies name: %w", kind, err)
	}
	defer rows.Close()
	versions := make(map[string]itemVersion, len(items))
	for rows.Next() {
		var item string
		var version itemVersion
		if err := rows.Scan(&item, &version.xmin, &version.blocks); err != nil {
			return nil, fmt.Errorf("read the versions of the %s items replies name: %w", kind, err)
		}
		versions[item] = version
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the versions of the %s items replies name: %w", kind, err)
	}
	return versions, nil
}

// itemBlocksInSlices reads into found the blocks of item that nodes name, an item that holds more
// blocks than bounds.ItemBlocks, in slices, then the item's version again. An attempt reads by its
// key in key ranges of bounds.ItemBlocks blocks (itemBlocksInKeyRanges) where the item holds at most
// bounds.KeyRange blocks for each named one and the attempt is not the last, and otherwise
// bounds.Slice named blocks a statement by their node ids (blocksByNode): the first reads every
// block the item holds, the second only the named ones, at a higher cost each but bounded by them
// whatever the item does. A walk of key ranges that is not done is dropped, and the next attempt
// chooses its read again from the version the walk read last. Where the version moved since
// version, read before, a write of the item may have landed between two of those statements, so it
// reads them all again, bounds.Attempts times in all. found takes the last read; where that one too
// saw the version move, settled is false and a warning names the item, the blocks it holds and the
// attempts: its blocks may show parts of different writes, which no stamp of a list covers, so no
// caller keeps such an answer.
func itemBlocksInSlices(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, item string, nodes []string, version itemVersion, bounds ReplyBlockBounds, found map[string]namedBlockRead) (settled bool, err error) {
	read := make(map[string]namedBlockRead, len(nodes))
	var named map[string]bool
	for attempt := 1; ; attempt++ {
		clear(read)
		if attempt < bounds.Attempts && float64(version.blocks) <= bounds.KeyRange*float64(len(nodes)) {
			if named == nil {
				named = make(map[string]bool, len(nodes))
				for _, node := range nodes {
					named[node] = true
				}
			}
			now, done, err := itemBlocksInKeyRanges(ctx, q, who, kind, item, named, version, bounds.ItemBlocks, read)
			if err != nil {
				return false, err
			}
			if !done {
				version = now
				continue
			}
		} else {
			for chunk := range slices.Chunk(nodes, bounds.Slice) {
				if err := blocksByNode(ctx, q, who, kind, chunk, read); err != nil {
					return false, err
				}
			}
		}
		after, err := itemVersions(ctx, q, kind, []string{item})
		if err != nil {
			return false, err
		}
		moved := after[item].xmin != version.xmin
		if !moved || attempt >= bounds.Attempts {
			if moved {
				slog.Warn("dispatch: an item's blocks were written during every read of them in slices; its replies show each block as its own slice read it",
					"kind", string(kind), "item", item, "blocks", after[item].blocks, "attempts", attempt)
			}
			maps.Copy(found, read)
			return !moved, nil
		}
		version = after[item]
	}
}

// itemGroups orders nodes, block node ids each named once, in place by the item each is a block
// of, in the order the items first appear, and answers the items and each one's nodes. A node that
// names no item (ParseItemBlockNode) is an item of its own.
func itemGroups(nodes []string) (items []string, groups [][]string) {
	first := make(map[string]int, len(nodes))
	rank := make(map[string]int, len(nodes))
	for _, node := range nodes {
		item := node
		if _, itemID, _, ok := ParseItemBlockNode(node); ok {
			item = itemID
		}
		at, seen := first[item]
		if !seen {
			at = len(items)
			first[item] = at
			items = append(items, item)
		}
		rank[node] = at
	}
	slices.SortStableFunc(nodes, func(a, b string) int { return cmp.Compare(rank[a], rank[b]) })
	groups = make([][]string, 0, len(items))
	for start := 0; start < len(nodes); {
		end := start + 1
		for end < len(nodes) && rank[nodes[end]] == rank[nodes[start]] {
			end++
		}
		groups = append(groups, nodes[start:end])
		start = end
	}
	return items, groups
}
