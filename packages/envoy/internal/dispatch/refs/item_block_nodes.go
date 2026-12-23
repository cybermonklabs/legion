package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func loadCommentBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(ctx, q, who, ItemComment, kind, ids, nodes)
}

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
	rows, err := q.Query(ctx, `
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_revision, b.changed_at, b.removed_at,
		       t.id::text, t.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), `+maker+`,
		       `+part+`, `+storedColumns+`, `+kind.postMarkColumns("t")+`
		from `+tables.blocks+` b
		join `+tables.items+` t on t.id = b.`+tables.item+`
		left join issues i on i.key = t.issue_key
		left join artifacts a on a.id = t.artifact_id
		`+storedJoin+`
		where b.node_id = any($1) and ($2 or b.position is not null)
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

func loadMessageBlockNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedJoin, storedColumns, seen := visibleStoredKind("message_block", "b.node_id", "$2")
	rows, err := q.Query(ctx, `
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_at,
		       m.id::text, m.issue_key, coalesce(i.project_key, ''), m.author, `+storedColumns+`,
		       `+ItemMessage.postMarkColumns("m")+`
		from message_blocks b
		join messages m on m.id = b.message_id
		left join issues i on i.key = m.issue_key
		`+storedJoin+`
		where b.node_id = any($1) and b.position is not null and m.issue_key is not null
		and `+seen, ids, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load message block nodes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID, blockID, excerpt, messageID, project string
		var issueKey *string
		var author []byte
		var madeAt, changedAt time.Time
		var stored StoredNode
		var marks postMarks
		if err := rows.Scan(append([]any{&nodeID, &blockID, &excerpt, &madeAt, &changedAt, &messageID, &issueKey, &project, &author,
			&stored.State, &stored.Visibility}, marks.targets()...)...); err != nil {
			return fmt.Errorf("scan message block node: %w", err)
		}
		authors, err := storedActor(author)
		if err != nil {
			return fmt.Errorf("decode the author of message block %s: %w", nodeID, err)
		}
		node := model.GraphNode{
			Kind:      "block",
			ID:        nodeID,
			BlockID:   blockID,
			IssueKey:  issueKey,
			Project:   project,
			Ref:       BlockRef(itemRef("message", issueKey, project, "", messageID), blockID),
			MadeBy:    authors,
			MadeAt:    &madeAt,
			ChangedBy: authors,
			ChangedAt: &changedAt,
			Parent:    itemParent("message", issueKey, project, "", messageID),
			EditedAt:  marks.editedAt,
		}
		if node.DeletedAt, node.DeletedBy, err = marks.deleted(); err != nil {
			return fmt.Errorf("message block node %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{kind, nodeID}] = resolvedNode{GraphNode: node, text: excerpt}
	}
	return rows.Err()
}

// CurrentItemBlockText is the whole current text of block nodeID of an item of kind, the text a
// reference read's node carries. A comment block's and an ask part's is the latest text the
// kind's texts table records for it, "" once removed. A message block's is re-read from the
// message body: an edit re-indexes a message's blocks in the transaction that writes the new body
// (PATCH /api/v1/messages/{id}), so the body split as the index split it (itemblocks.Split) holds
// the block at its position, which its identity hash confirms; were the parser to read the body
// otherwise since, the block is the first of equal hash, else its stored excerpt stands in. A
// block the item does not hold has "".
func CurrentItemBlockText(ctx context.Context, q store.Queryer, kind ItemKind, nodeID string) (string, error) {
	tables, err := kind.tables()
	if err != nil {
		return "", err
	}
	if tables.revisions() {
		var current string
		if err := q.QueryRow(ctx, `
			select coalesce((select t.text from `+tables.blocks+` b
			                 join `+tables.texts+` t on t.`+tables.item+` = b.`+tables.item+` and t.block_id = b.block_id
			                 where b.node_id = $1 order by t.revision desc limit 1), '')`, nodeID).Scan(&current); err != nil {
			return "", fmt.Errorf("read the text of %s block %s: %w", string(kind), nodeID, err)
		}
		return current, nil
	}
	var position int
	var sum, excerpt, body string
	err = q.QueryRow(ctx, `
		select b.position, b.text_sha256, b.excerpt, m.body
		from message_blocks b join messages m on m.id = b.message_id
		where b.node_id = $1 and b.position is not null`, nodeID).Scan(&position, &sum, &excerpt, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the text of message block %s: %w", nodeID, err)
	}
	return messageBlockText(itemblocks.Split(body), position, sum, excerpt), nil
}

func messageBlockText(blocks []itemblocks.Block, position int, sum, excerpt string) string {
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

func itemBlockParent(issueKey *string, project, slug, nodeID string) *model.NodeParent {
	kind, itemID, blockID, _ := ParseItemBlockNode(nodeID)
	return &model.NodeParent{Kind: "block", ID: nodeID, Ref: BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), blockID)}
}

type ItemBlockRevision struct {
	Current         int
	Text            *string
	RemovedRevision int
}

// ItemBlockAt reads block blockID of the item of kind whose uuid is itemID as revision records
// it: a block of a comment as that revision of the comment records it, a part of an ask as that
// revision of the ask's parts does, over the kind's state and texts tables, where the text at
// revision N is the latest row with revision <= N. A revision past Current is one the item has
// not reached; its Text is still the block's latest, which the caller does not read. A deleted
// comment records no text at any revision, since the delete clears every text its rows hold
// (api/comment_delete.go), so each revision reads as one that does not hold the block and no
// pinned read serves the withdrawn body.
func ItemBlockAt(ctx context.Context, q store.Queryer, kind ItemKind, itemID, blockID string, revision int) (ItemBlockRevision, error) {
	tables, err := kind.tables()
	if err != nil {
		return ItemBlockRevision{}, err
	}
	var read ItemBlockRevision
	var removed *int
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
