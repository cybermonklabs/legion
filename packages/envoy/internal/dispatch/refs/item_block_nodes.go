package refs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func loadCommentBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(ctx, q, who, ItemComment, kind, ids, nodes)
}

// loadItemBlockNodes resolves the block nodes of items of kind item, stored under that kind's
// storage kind (ItemKind.BlockKind) and addressed '<item kind>/<item uuid>#<block id>', from the
// current blocks of their items. A block no current revision holds resolves to nothing, so every
// edge at it is omitted until a revision holds its id again. The node's kind is block, as a
// document block's is; its parent is its item. It carries no Text: only the node a reference read
// names does (CurrentItemBlockText), as a document block's. Beside its node, a part of an ask
// carries its type, and a block of an item a project document owns that document's name
// (itemBlockNode).
func loadItemBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, item ItemKind, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	blocks, err := itemBlockNodes(ctx, q, who, item, ids, false)
	if err != nil {
		return err
	}
	for _, block := range blocks {
		nodes[[2]string{kind, block.node.ID}] = resolvedNode{
			GraphNode: block.node, text: block.excerpt, askPart: block.askPart, documentName: block.documentName,
		}
	}
	return nil
}

type itemBlockNode struct {
	node         model.GraphNode
	excerpt      string
	removedAt    *time.Time
	askPart      string
	documentName string
}

// itemBlockNodes reads the blocks of the item kind whose node ids are ids: current ones, and
// removed ones too when includeRemoved. Only a comment's author edits it, so each of its blocks
// is made and last changed by that author; a block that records its own maker (ask_blocks.made_by,
// which an answer part carries, since whoever answered is not the ask's author) is made and last
// changed by that one, and every other part of an ask by the ask's author. A block is made at the
// time of the revision that first held it (null for one found at the first indexing of an item
// edited before blocks were recorded) and changed at its changed revision's time. It belongs to
// its item at that revision. A block of a comment carries its comment's EditedAt and delete mark
// (ItemKind.postMarkColumns), as the comment's own node does; a part of an ask carries neither.
// A part of an ask carries its type (ask_blocks.type), and a block of an item a project document
// owns that document's name, both read by the same statement (itemBlockNode).
//
// Its predicate and its stored state and visibility are read in one probe of its `graph_nodes`
// row rather than two (visibleStoredKind), as the block loader reads a document's blocks: the
// graph read hands it every block of the kind at the ends of the edges it answers at once.
//
// Only a kind that records its revisions is read here: a message's blocks are its comment's
// (loadMovedPostBlockNodes).
func itemBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, ids []string, includeRemoved bool) ([]itemBlockNode, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	if !tables.revisions() {
		return nil, fmt.Errorf("read the block nodes of a %q: its revisions are not recorded", string(kind))
	}
	maker := "t.author"
	if tables.makers {
		maker = "coalesce(b.made_by, t.author)"
	}
	storedJoin, storedColumns, seen := visibleStoredKind(kind.BlockKind(), "b.node_id", "$3")
	part := "''"
	if kind == ItemAsk {
		part = "b.type"
	}
	// No block of a comment of no issue and no document resolves for any reader: a direct
	// conversation's text reaches a reference read only through its post's own node.
	owned := ""
	if kind == ItemComment {
		owned = " and (t.issue_key is not null or t.artifact_id is not null)"
	}
	rows, err := q.Query(ctx, `
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_revision, b.changed_at, b.removed_at,
		       t.id::text, t.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), `+maker+`,
		       `+part+`, `+storedColumns+`, `+kind.postMarkColumns("t")+`
		from `+tables.blocks+` b
		join `+tables.items+` t on t.id = b.`+tables.item+`
		left join issues i on i.key = t.issue_key
		left join artifacts a on a.id = t.artifact_id
		`+storedJoin+`
		where b.node_id = any($1) and ($2 or b.position is not null)`+owned+`
		and `+seen, ids, includeRemoved, VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("load %s block nodes: %w", string(kind), err)
	}
	defer rows.Close()
	blocks := []itemBlockNode{}
	for rows.Next() {
		var block itemBlockNode
		var nodeID, blockID, itemID, project, slug, name string
		var issueKey *string
		var madeAt *time.Time
		var changedAt time.Time
		var changedRevision int
		var author []byte
		var stored StoredNode
		var marks postMarks
		if err := rows.Scan(append([]any{&nodeID, &blockID, &block.excerpt, &madeAt, &changedRevision, &changedAt, &block.removedAt,
			&itemID, &issueKey, &project, &slug, &name, &author, &block.askPart, &stored.State, &stored.Visibility}, marks.targets()...)...); err != nil {
			return nil, fmt.Errorf("scan %s block node: %w", string(kind), err)
		}
		block.documentName = projectDocumentName(issueKey, project, slug, name)
		authors, err := storedActor(author)
		if err != nil {
			return nil, fmt.Errorf("decode the author of block %s: %w", nodeID, err)
		}
		block.node = model.GraphNode{
			Kind:           "block",
			ID:             nodeID,
			BlockID:        blockID,
			IssueKey:       issueKey,
			Project:        project,
			Ref:            BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), blockID),
			ChangedVersion: changedRevision,
			MadeBy:         authors,
			MadeAt:         madeAt,
			ChangedBy:      authors,
			ChangedAt:      &changedAt,
			Parent:         itemParent(string(kind), issueKey, project, slug, itemID),
			ParentVersion:  &changedRevision,
			EditedAt:       marks.editedAt,
		}
		if block.node.DeletedAt, block.node.DeletedBy, err = marks.deleted(); err != nil {
			return nil, fmt.Errorf("block node %s: %w", nodeID, err)
		}
		setStored(&block.node, stored)
		blocks = append(blocks, block)
	}
	return blocks, rows.Err()
}

// loadMovedPostBlockNodes resolves the block nodes of messages, stored under kind message_block
// and addressed 'message/<message uuid>#<block id>', as the blocks of the comment with the same
// id: every stored message is a comment with the same id, which holds its blocks under the same
// block ids, so a link written at a message's block reads that comment's block, and each node is
// answered under the address it was asked by.
func loadMovedPostBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	asked := make(map[string]string, len(ids))
	comments := make([]string, 0, len(ids))
	for _, id := range ids {
		comment := movedPostBlockNode(id)
		asked[comment] = id
		comments = append(comments, comment)
	}
	blocks, err := itemBlockNodes(ctx, q, who, ItemComment, comments, false)
	if err != nil {
		return err
	}
	for _, block := range blocks {
		nodes[[2]string{kind, asked[block.node.ID]}] = resolvedNode{GraphNode: block.node, text: block.excerpt, documentName: block.documentName}
	}
	return nil
}

// movedPostBlockNode is the node id of the comment's block that a message's block nodeID is:
// every stored message is a comment with the same id, which holds its blocks under the same block
// ids. Any other node id is itself.
func movedPostBlockNode(nodeID string) string {
	if rest, found := strings.CutPrefix(nodeID, string(ItemMessage)+"/"); found {
		return string(ItemComment) + "/" + rest
	}
	return nodeID
}

// CurrentItemBlockText is the whole current text of block nodeID of an item of kind, the text a
// reference read's node carries, "" for a block the item does not hold now. An ask part's is the
// latest text ask_block_texts records for it, "" once removed. A comment block's is
// commentBlockText's, and a message's block is the block of the comment with the same id.
func CurrentItemBlockText(ctx context.Context, q store.Queryer, kind ItemKind, nodeID string) (string, error) {
	switch kind {
	case ItemComment, ItemMessage:
		texts, err := commentBlockTexts(ctx, q, []string{movedPostBlockNode(nodeID)})
		if err != nil {
			return "", fmt.Errorf("read the text of %s block %s: %w", string(kind), nodeID, err)
		}
		return texts[movedPostBlockNode(nodeID)], nil
	}
	tables, err := kind.tables()
	if err != nil {
		return "", err
	}
	var current string
	if err := q.QueryRow(ctx, `
		select coalesce((select t.text from `+tables.blocks+` b
		                 join `+tables.texts+` t on t.`+tables.item+` = b.`+tables.item+` and t.block_id = b.block_id
		                 where b.node_id = $1 order by t.revision desc limit 1), '')`, nodeID).Scan(&current); err != nil {
		return "", fmt.Errorf("read the text of %s block %s: %w", string(kind), nodeID, err)
	}
	return current, nil
}

// commentBlockTextsQuery reads, for each current block of a comment that stands whose node id is
// in $1, what commentBlockText reads it from: the block's position, identity hash and excerpt,
// its comment's id and body, and the text comment_block_texts records for the block at its own
// changed_revision, null where none is recorded there.
const commentBlockTextsQuery = `
	select b.node_id, b.position, b.text_sha256, b.excerpt, c.id::text, c.body, recorded.text
	from comment_blocks b
	join comments c on c.id = b.comment_id
	left join comment_block_texts recorded
	  on recorded.comment_id = b.comment_id and recorded.block_id = b.block_id and recorded.revision = b.changed_revision
	where b.node_id = any($1) and b.position is not null and c.deleted_at is null`

// commentBlockTexts is the current text of each block of nodes that a comment that stands holds
// now, by node id, each read as commentBlockText reads it, the body split once however many of
// its blocks are named. A block no current revision holds, and every block of a deleted comment,
// has no entry.
func commentBlockTexts(ctx context.Context, q store.Queryer, nodes []string) (map[string]string, error) {
	rows, err := q.Query(ctx, commentBlockTextsQuery, nodes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	texts := make(map[string]string, len(nodes))
	split := map[string][]itemblocks.Block{}
	for rows.Next() {
		var nodeID, sum, excerpt, commentID, body string
		var position int
		var recorded *string
		if err := rows.Scan(&nodeID, &position, &sum, &excerpt, &commentID, &body, &recorded); err != nil {
			return nil, err
		}
		if recorded != nil {
			texts[nodeID] = *recorded
			continue
		}
		blocks, held := split[commentID]
		if !held {
			blocks = itemblocks.Split(body)
			split[commentID] = blocks
		}
		texts[nodeID] = commentBlockText(blocks, position, sum, excerpt)
	}
	return texts, rows.Err()
}

// commentBlockText is the text of a current block of a comment, at position with identity hash
// sum, that comment_block_texts records nothing of at the block's own changed_revision: the block
// of the comment's current body, split as the index split it (itemblocks.Split), at its position
// where the hash confirms it, else the first of equal hash, else the stored excerpt. The comment
// route's index records the text of every block it changes at once, so such a block is one a
// carried write of a moved post changed, whose revision the texts arm has not drained yet. Each
// block is judged by its own revision, never by the comment's: a comment-route edit after a
// carried one records its own revision's texts at once, and leaves the blocks the carried edit
// changed with no text at their revision.
func commentBlockText(blocks []itemblocks.Block, position int, sum, excerpt string) string {
	if position >= 0 && position < len(blocks) && blocks[position].Hash == sum {
		return blocks[position].Text
	}
	for _, block := range blocks {
		if block.Hash == sum {
			return block.Text
		}
	}
	return excerpt
}

// itemBlockParent is the block node nodeID, a reply's replies_to_block ('<item kind>/<item
// id>#<block id>', read by ParseItemBlockNode), as the reply's parent: a block of an item in the
// reply's own thread, so addressed under the reply's owner.
func itemBlockParent(issueKey *string, project, slug, nodeID string) *model.NodeParent {
	kind, itemID, blockID, _ := ParseItemBlockNode(nodeID)
	return &model.NodeParent{Kind: "block", ID: nodeID, Ref: BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), blockID)}
}

type ItemBlockRevision struct {
	// Current is the item's current revision, 0 while no block-aware build indexed it.
	Current int
	// Text is the block's whole text at the revision: the latest text recorded at or before it.
	// It is nil when the revision does not hold the block.
	Text *string
	// RemovedRevision is the latest revision that recorded the block removed, or 0.
	RemovedRevision int
}

// ItemBlockAt reads block blockID of the item of kind whose uuid is itemID as revision records
// it: a block of a comment as that revision of the comment records it, a part of an ask as that
// revision of the ask's parts does, over the kind's state and texts tables, where the text at
// revision N is the latest row with revision <= N. A revision past Current is one the item has
// not reached; its Text is still the block's latest, which the caller does not read. A deleted
// comment gives no text at any revision, so each revision reads as one that does not hold the
// block and no pinned read serves the withdrawn body.
//
// A comment's current block is judged by its own changed_revision: from that revision on its
// text is its current one (commentBlockTexts), whether or not the texts arm has recorded the
// carried revision that changed it. A comment's block no current revision holds has no text at
// the comment's current revision or past it, whether or not the arm has recorded the removal,
// which sets no changed_revision. A message's block is the block of the comment with the same id.
func ItemBlockAt(ctx context.Context, q store.Queryer, kind ItemKind, itemID, blockID string, revision int) (ItemBlockRevision, error) {
	if kind == ItemMessage {
		kind = ItemComment
	}
	tables, err := kind.tables()
	if err != nil {
		return ItemBlockRevision{}, err
	}
	var read ItemBlockRevision
	var removed *int
	if kind != ItemComment {
		if err := q.QueryRow(ctx, `
			select coalesce((select s.revision from `+tables.state+` s where s.`+tables.item+` = $1::uuid), 0),
			       (select t.text from `+tables.texts+` t where t.`+tables.item+` = $1::uuid and t.block_id = $2 and t.revision <= $3::bigint
			        order by t.revision desc limit 1),
			       `+itemRemovedAtSQL(tables, "$1::uuid", "$2")+`
		`, itemID, blockID, revision).Scan(&read.Current, &read.Text, &removed); err != nil {
			return ItemBlockRevision{}, fmt.Errorf("read block %q of %s %s at revision %d: %w", blockID, string(kind), itemID, revision, err)
		}
		if removed != nil {
			read.RemovedRevision = *removed
		}
		return read, nil
	}
	var deleted bool
	var position, changed *int
	var sum, excerpt *string
	var body string
	var recorded *string
	err = q.QueryRow(ctx, `
		select coalesce(s.revision, 0), c.deleted_at is not null, b.position, b.changed_revision, b.text_sha256, b.excerpt, c.body, recorded.text,
		       (select t.text from comment_block_texts t where t.comment_id = c.id and t.block_id = $2 and t.revision <= $3::bigint
		        order by t.revision desc limit 1),
		       `+itemRemovedAtSQL(tables, "c.id", "$2")+`
		from comments c
		left join comment_block_state s on s.comment_id = c.id
		left join comment_blocks b on b.comment_id = c.id and b.block_id = $2
		left join comment_block_texts recorded on recorded.comment_id = c.id and recorded.block_id = $2 and recorded.revision = b.changed_revision
		where c.id = $1::uuid
	`, itemID, blockID, revision).Scan(&read.Current, &deleted, &position, &changed, &sum, &excerpt, &body, &recorded, &read.Text, &removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemBlockRevision{}, nil
	}
	if err != nil {
		return ItemBlockRevision{}, fmt.Errorf("read block %q of comment %s at revision %d: %w", blockID, itemID, revision, err)
	}
	if removed != nil {
		read.RemovedRevision = *removed
	}
	switch {
	case deleted:
		read.Text = nil
	case position != nil && *changed <= revision:
		if recorded == nil {
			text := commentBlockText(itemblocks.Split(body), *position, *sum, *excerpt)
			recorded = &text
		}
		read.Text = recorded
	case position == nil && revision >= read.Current:
		read.Text = nil
	}
	return read, nil
}

// itemRemovedAtSQL is the latest revision of the item whose uuid is the SQL item that recorded its
// block block removed, over the kind's tables, as a scalar expression over the SQL item and block,
// null where none did: ItemBlockRevision's RemovedRevision, and the revision above the one a lens on
// a block no current revision holds names it at (pinnedParentSQL), as removedAtSQL is a document's.
func itemRemovedAtSQL(tables itemTables, item, block string) string {
	return `(select max(removal.revision) from ` + tables.texts + ` removal
		where removal.` + tables.item + ` = ` + item + ` and removal.block_id = ` + block + ` and removal.text is null)`
}

// RemovedItemBlockNode is the node of block nodeID of an item of kind — a block of a comment, a
// part of an ask — which no current revision holds since revision removedRevision removed it,
// built as a current block's but with no changed revision: made as it was made, last changed by
// that removal (by the block's maker, at the block's removed_at), and part of the item at the
// revision before it, the last one to hold it. found is false when the item has no such block.
// The caller adds its pin.
func RemovedItemBlockNode(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, nodeID string, removedRevision int) (model.GraphNode, bool, error) {
	blocks, err := itemBlockNodes(ctx, q, who, kind, []string{nodeID}, true)
	if err != nil || len(blocks) == 0 {
		return model.GraphNode{}, false, err
	}
	node := blocks[0].node
	node.ChangedVersion, node.ChangedAt, node.ParentVersion = 0, blocks[0].removedAt, nil
	if held := removedRevision - 1; held > 0 {
		node.ParentVersion = &held
	}
	return node, true, nil
}
