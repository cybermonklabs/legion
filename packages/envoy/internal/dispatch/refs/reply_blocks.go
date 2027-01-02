package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ItemRepair is the index an item is owed, planned against what its block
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

// PlanItemIfOwed plans the index comment or ask itemID is owed, read and planned from
// its stored text as ReindexOwed indexes it, its short ids resolved for the author its row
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
			       e.comment_id is not null, exists (select from refs_forms_owed o where o.kind = 'comment' and o.id = c.id), e.text_sha256, c.author
			from comments c left join text_editions e on e.comment_id = c.id and e.words_in = 'item'
			where c.id = $1::uuid`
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
func CurrentItemBlock(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, itemID, blockID string, origins text.Origins) (nodeID, excerpt string, found bool, err error) {
	tables, err := kind.tables()
	if err != nil {
		return "", "", false, err
	}
	nodeID = kind.WindowOwnerKey(itemID) + "#" + blockID
	var said, whole *string
	var place int
	err = q.QueryRow(ctx, `
		select b.place, said.words, case when said.words is null then `+wholeBodySQL(kind, "t")+` end
		from `+standingPartSQL(tables, "$1::text")+` b
		join `+tables.items+` t on t.id = b.item
		cross join lateral (select `+partSaidSQL(kind, "t")+` as words offset 0) said
		where `+notDeletedSQL(kind, "t")+` and `+VisibleKind(string(kind), "b.item::text", "$2")+`
	`, nodeID, VisibilityArg(who)).Scan(&place, &said, &whole)
	words, _ := partWords(said, whole, place)
	excerpt = BlockExcerpt(words, origins)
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
// (itemTables); a reply is a comment, to a comment's block and to an ask's part alike, and a
// message's replies and blocks are those of the comment with the same id. A block belongs to an
// item in its reply's own thread, so its reference is addressed under the reply's owner (as
// itemBlockParent addresses the reply's parent). Text is the excerpt that BlockExcerpt cuts under
// origins, the server's. A removed block reads the last text it held. A block of a comment carries
// the post's EditedAt, read from the item row the block belongs to, so a read of the reply alone
// says its parent was edited. A block of a post its author deleted reads removed with no text
// (notDeletedSQL), and carries the post's delete mark, read from the same row.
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
func ReplyBlocks(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, replyIDs []string, seesStatusProject func(string) bool, origins text.Origins) (map[string]*model.ReplyBlock, error) {
	if len(replyIDs) == 0 {
		return map[string]*model.ReplyBlock{}, nil
	}
	if kind == ItemMessage {
		kind = ItemComment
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
	return scanReplyBlocks(rows, kind, seesStatusProject, origins)
}

// DirectReplyBlocks is ReplyBlocks for the posts of direct conversations, for the reader of visibility (access.VisibilityArgument): a
// reply to a post that this reader may not read gets no block.
func DirectReplyBlocks(ctx context.Context, q store.Queryer, who model.Actor, visibility []byte, replyIDs []string, origins text.Origins) (map[string]*model.ReplyBlock, error) {
	query, err := directReplyBlocksStatement()
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, query, replyIDs, VisibilityArg(who), visibility)
	if err != nil {
		return nil, fmt.Errorf("read the blocks direct replies name: %w", err)
	}
	defer rows.Close()
	return scanReplyBlocks(rows, ItemComment, nil, origins)
}

func directReplyBlocksStatement() (string, error) {
	blocks, err := ReplyBlocksStatement(ItemComment)
	return blocks + `
		  and ` + access.PostClause("post", "$3"), err
}

func scanReplyBlocks(rows pgx.Rows, kind ItemKind, seesStatusProject func(string) bool, origins text.Origins) (map[string]*model.ReplyBlock, error) {
	blocks := make(map[string]*model.ReplyBlock)
	for rows.Next() {
		replyID, block, err := ScanReplyBlock(rows, kind, seesStatusProject, origins)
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
	kind = tables.kind
	owner, joins := `coalesce(a.project_key, ''), coalesce(a.slug, '')`, `
			left join lateral (
				select a.project_key, a.slug from artifacts a
				where r.issue_key is null and r.artifact_id is not null and a.id = r.artifact_id limit 1
			) a on true`
	statusBody := "null::text"
	if kind == ItemComment {
		statusBody = `case when post.author->>'kind' = 'system' and post.author->>'id' = ` +
			store.QuoteLiteral(contracts.DispatchStatusCommentActor) + ` then post.body end`
	}
	return `
		select r.id::text, r.replies_to_block, b.part, b.place, said.words,
		       case when said.words is null and b.gone is null and ` + notDeletedSQL(kind, "post") + ` then ` + wholeBodySQL(kind, "post") + ` end, b.gone is not null, b.item::text,
		       r.issue_key, ` + owner + `, r.replies_to_quote, r.replies_to_occurrence, ` + statusBody + `, ` + kind.postMarkColumns("post") + `
		from comments r
		join lateral ` + lastPartSQL(tables, "r.replies_to_block") + ` b on true
		cross join lateral (select one.* from ` + tables.items + ` one where one.id = b.item offset 0) post
		cross join lateral (select case when ` + notDeletedSQL(kind, "post") + ` then ` + partSaidSQL(kind, "post") + ` end as words offset 0) said` + joins + `
		where r.id = any($1::uuid[]) and r.replies_to_block is not null
		  and ` + VisibleKind(string(kind), "b.item::text", "$2"), nil
}

// ScanReplyBlock reads one row of ReplyBlocksStatement(kind): the reply's id and the block it names.
func ScanReplyBlock(row pgx.Row, kind ItemKind, seesStatusProject func(string) bool, origins text.Origins) (string, *model.ReplyBlock, error) {
	var replyID, itemID, project, slug string
	var issueKey, quote, generatedBody, said, whole *string
	var place int
	var occurrence *int
	var marks postMarks
	block := model.ReplyBlock{}
	if err := row.Scan(append([]any{&replyID, &block.Node, &block.BlockID, &place, &said, &whole, &block.Removed, &itemID, &issueKey, &project, &slug, &quote, &occurrence, &generatedBody}, marks.targets()...)...); err != nil {
		return "", nil, fmt.Errorf("scan the block a %s reply names: %w", kind, err)
	}
	words, _ := partWords(said, whole, place)
	block.Text = BlockExcerpt(words, origins)
	stored := quote != nil
	var err error
	if block.DeletedAt, block.DeletedBy, err = marks.deleted(); err != nil {
		return "", nil, fmt.Errorf("the %s block %s: %w", kind, block.Node, err)
	}
	if generatedBody != nil && seesStatusProject != nil {
		if _, changed := contracts.RedactDispatchStatusComment(*generatedBody, seesStatusProject); changed {
			block.Text, quote, occurrence = "", nil, nil
		}
	}
	if block.DeletedAt == nil {
		block.Quote, block.Occurrence = quote, occurrence
	}
	block.QuoteWithheld = stored && block.Quote == nil
	block.EditedAt = marks.editedAt
	block.Ref = BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), block.BlockID)
	return replyID, &block, nil
}

// QueueReplyBlocks queues ReplyBlocksStatement(kind) in b, beside the other reply side tables, and
// reads its rows into blocks once b is sent, keyed by reply id as ReplyBlocks answers them.
func QueueReplyBlocks(b *pgx.Batch, who model.Actor, kind ItemKind, replyIDs []string, seesStatusProject func(string) bool, origins text.Origins, blocks *map[string]*model.ReplyBlock) error {
	query, err := ReplyBlocksStatement(kind)
	if err != nil {
		return err
	}
	if replyIDs == nil {
		replyIDs = []string{}
	}
	b.Queue(query, replyIDs, VisibilityArg(who)).Query(func(rows pgx.Rows) error {
		var err error
		*blocks, err = scanReplyBlocks(rows, kind, seesStatusProject, origins)
		return err
	})
	return nil
}

// QueueDirectReplyBlocks queues what DirectReplyBlocks reads in b, as QueueReplyBlocks queues what ReplyBlocks reads.
func QueueDirectReplyBlocks(b *pgx.Batch, who model.Actor, visibility []byte, replyIDs []string, origins text.Origins, blocks *map[string]*model.ReplyBlock) error {
	query, err := directReplyBlocksStatement()
	if err != nil {
		return err
	}
	b.Queue(query, replyIDs, VisibilityArg(who), json.RawMessage(visibility)).Query(func(rows pgx.Rows) error {
		var err error
		*blocks, err = scanReplyBlocks(rows, ItemComment, nil, origins)
		return err
	})
	return nil
}
