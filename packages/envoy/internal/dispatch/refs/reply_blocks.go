package refs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
func ReplyBlocks(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, replyIDs []string, seesStatusProject func(string) bool) (map[string]*model.ReplyBlock, error) {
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
		replyID, block, err := ScanReplyBlock(rows, kind, seesStatusProject)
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
	replies, _ := repliesFrom(kind).tables()
	owner, joins := `coalesce(a.project_key, ''), coalesce(a.slug, '')`, `
			left join lateral (
				select a.project_key, a.slug from artifacts a
				where r.issue_key is null and r.artifact_id is not null and a.id = r.artifact_id limit 1
			) a on true`
	if repliesFrom(kind) == ItemMessage {
		owner, joins = `'', ''`, ``
	}
	statusBody := "null::text"
	if kind == ItemComment {
		statusBody = `case when post.author->>'kind' = 'system' and post.author->>'id' = ` +
			store.QuoteLiteral(contracts.DispatchStatusCommentActor) + ` then post.body end`
	}
	return `
		select r.id::text, b.node_id, b.block_id, b.excerpt, b.position is null, b.` + tables.item + `::text,
		       r.issue_key, ` + owner + `, r.replies_to_quote, r.replies_to_occurrence, ` + statusBody + `, ` + kind.postMarkColumns("post") + `
		from ` + replies.items + ` r
		join ` + tables.blocks + ` b on b.node_id = r.replies_to_block
		join ` + tables.items + ` post on post.id = b.` + tables.item + joins + `
		where r.id = any($1::uuid[]) and r.replies_to_block is not null
		  and ` + VisibleKind(string(kind), "b."+tables.item+"::text", "$2"), nil
}

// ScanReplyBlock reads one row of ReplyBlocksStatement(kind): the reply's id and the block it names.
func ScanReplyBlock(row pgx.Row, kind ItemKind, seesStatusProject func(string) bool) (string, *model.ReplyBlock, error) {
	return scanReplyBlock(row, kind, seesStatusProject, false)
}

func scanReplyBlock(row pgx.Row, kind ItemKind, seesStatusProject func(string) bool, storedProjects bool) (string, *model.ReplyBlock, error) {
	var replyID, itemID, project, slug string
	var issueKey, quote, generatedBody *string
	var projects []string
	var status any = &generatedBody
	if storedProjects {
		status = &projects
	}
	var occurrence *int
	var marks postMarks
	block := model.ReplyBlock{}
	targets := append([]any{&replyID, &block.Node, &block.BlockID, &block.Text, &block.Removed, &itemID, &issueKey, &project, &slug, &quote, &occurrence, status}, marks.targets()...)
	var document *string
	if storedProjects {
		targets = append(targets, &document)
	}
	if err := row.Scan(targets...); err != nil {
		return "", nil, fmt.Errorf("scan the block a %s reply names: %w", kind, err)
	}
	var err error
	if block.DeletedAt, block.DeletedBy, err = marks.deleted(); err != nil {
		return "", nil, fmt.Errorf("the %s block %s: %w", kind, block.Node, err)
	}
	if generatedBody != nil && seesStatusProject != nil {
		if _, changed := contracts.RedactDispatchStatusComment(*generatedBody, seesStatusProject); changed {
			block.Text, quote, occurrence = "", nil, nil
		}
	}
	if seesStatusProject != nil {
		for _, project := range projects {
			if !seesStatusProject(project) {
				block.Text, quote, occurrence = "", nil, nil
				break
			}
		}
	}
	if block.DeletedAt == nil {
		block.Quote, block.Occurrence = quote, occurrence
	}
	if storedProjects {
		block.Scope = model.ScopeNamed(document)
	}
	block.EditedAt = marks.editedAt
	block.Ref = BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), block.BlockID)
	return replyID, &block, nil
}

// PageReplyBlocks reuses selected reply fields except where legacy message pointers use a coincident message reply.
func PageReplyBlocks(ctx context.Context, q store.Queryer, who, scopeFor model.Actor, kind ItemKind, comments []model.Comment, quotes []*string, occurrences []*int, document *model.Artifact, seesStatusProject func(string) bool) (map[string]*model.ReplyBlock, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	var ids, nodes []string
	var issues, selectedQuotes []*string
	var selectedOccurrences []*int
	for index := range comments {
		comment := &comments[index]
		if comment.RepliesToBlock == nil || !strings.HasPrefix(*comment.RepliesToBlock, string(kind)+"/") ||
			kind != ItemComment && !strings.Contains(*comment.RepliesToBlock, "#") {
			continue
		}
		ids, nodes = append(ids, comment.ID), append(nodes, *comment.RepliesToBlock)
		issues = append(issues, comment.IssueKey)
		selectedQuotes, selectedOccurrences = append(selectedQuotes, quotes[index]), append(selectedOccurrences, occurrences[index])
	}
	blocks := make(map[string]*model.ReplyBlock, len(ids))
	if len(ids) == 0 {
		return blocks, nil
	}
	project, slug := "", ""
	if document != nil && kind != ItemMessage {
		project, slug = document.Project, document.Slug
	}
	postJoin, marks, projects := "", kind.postMarkColumns("post"), "'{}'::text[]"
	beforeBlock := ""
	var scope string
	blockNode, issueKey, quote, occurrence := "r.node_id", "r.issue_key", "r.quote", "r.occurrence"
	arguments := []any{ids, issues, nodes, selectedQuotes, selectedOccurrences, VisibilityArg(who), VisibilityArg(scopeFor), project, slug}
	if kind == ItemComment {
		postJoin = keyedCommentFactJoin("post", "b.comment_id")
		projects = `post.status_projects`
		scope = keyedCommentFactScope("post", "$7")
	} else {
		_, sourceID := replyBlockHolder("r.node_id")
		beforeBlock = `cross join lateral (select ` + sourceID + ` as source_id offset 0) original `
		scopePost := "post"
		if kind == ItemMessage {
			beforeBlock += `join lateral (
				select page_legacy_reply.* from messages page_legacy_reply
				where page_legacy_reply.id >= r.id order by page_legacy_reply.id limit 1
			) legacy on legacy.id = r.id `
			blockNode, issueKey = "legacy.replies_to_block", "legacy.issue_key"
			quote, occurrence = "legacy.replies_to_quote", "legacy.replies_to_occurrence"
			postJoin = `join lateral (
				select legacy.* where legacy.id = b.message_id
				union all
				select picked.* from (
					select page_legacy_post.* from messages page_legacy_post
					where page_legacy_post.id >= b.message_id and legacy.id <> b.message_id
					order by page_legacy_post.id limit 1
				) picked where picked.id = b.message_id
			) post on true
			left join lateral (
				select legacy.* where legacy.id = original.source_id
				union all
				select post.* where post.id = original.source_id and legacy.id <> original.source_id
				union all
				select picked.* from (
					select page_direct_scope.* from messages page_direct_scope
					where page_direct_scope.id >= original.source_id
					  and legacy.id <> original.source_id and post.id <> original.source_id
					order by page_direct_scope.id limit 1
				) picked where picked.id = original.source_id
			) scope_post on true`
			scopePost = "scope_post"
		} else {
			postJoin = `join lateral (
				select page_direct_scope.* from asks page_direct_scope
				where page_direct_scope.id >= original.source_id order by page_direct_scope.id limit 1
			) post on post.id = original.source_id`
		}
		var scopeDocument string
		postJoin, scopeDocument = pageQuoteDocumentJoin(postJoin, kind, scopePost)
		scope = `case when ` + visibleKindAt(string(kind), scopePost+".id::text", "$7", "page_quote_scope") +
			` and ` + visibleKindAt("artifact", "scope_document.ref_key", "$7", "page_artifact_visibility") +
			` then ` + scopeDocument + `::text end`
	}
	statement := `
		select r.id::text, b.node_id, b.block_id, b.excerpt, b.position is null, b.` + tables.item + `::text,
		       ` + issueKey + `, $8::text, $9::text, ` + quote + `, ` + occurrence + `, ` + projects + `, ` + marks + `, ` + scope + `
		from unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::integer[])
		     r(id, issue_key, node_id, quote, occurrence)
		` + beforeBlock + `
		join lateral (
			select selected_block.* from ` + tables.blocks + ` selected_block
			where selected_block.node_id = ` + blockNode + ` offset 0
		) b on true
		` + postJoin + `
		where ` + visibleKindAt(string(kind), "b."+tables.item+"::text", "$6", "page_quote_admission")
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, fmt.Errorf("read a page's quoted %s blocks: %w", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		id, block, err := scanReplyBlock(rows, kind, seesStatusProject, true)
		if err != nil {
			return nil, err
		}
		blocks[id] = block
	}
	return blocks, rows.Err()
}

func pageQuoteDocumentJoin(postJoin string, kind ItemKind, source string) (string, string) {
	primary := `select a.id, a.ref_key from (
		select a.id, a.ref_key, a.issue_key from artifacts a
		where a.is_primary and a.issue_key >= ` + source + `.issue_key order by a.issue_key limit 1
	) a where a.issue_key = ` + source + `.issue_key`
	if kind == ItemMessage {
		return postJoin + ` left join lateral (` + primary + `) scope_document on true`, "scope_document.id"
	}
	named := `coalesce(` + askDocuments(source) + `)`
	return postJoin + ` left join lateral (
		select a.id, a.ref_key from (
			select a.id, a.ref_key from artifacts a where a.id >= ` + named + ` order by a.id limit 1
		) a where ` + named + ` is not null and a.id = ` + named + `
		union all
		select primary_document.id, primary_document.ref_key from (` + primary + `) primary_document
		where ` + named + ` is null
	) scope_document on true`, `coalesce(` + named + `, scope_document.id)`
}
