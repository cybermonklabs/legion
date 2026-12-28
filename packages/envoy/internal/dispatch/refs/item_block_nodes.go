package refs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareNodeKind("comment_block", resolvedKind(loadCommentBlockNodes).withAccess(itemBlockSourceReadable(ItemComment)))

func loadCommentBlockNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(read, ItemComment, kind, ids, nodes)
}

func loadItemBlockNodes(read nodeRead, item ItemKind, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	return readItemBlockNodes(read, item, ids, false, func(block itemBlockNode) {
		nodes[[2]string{kind, block.node.ID}] = resolvedNode{
			GraphNode: block.node, text: block.excerpt, askPart: block.askPart, documentName: block.documentName,
		}
	})
}

type itemBlockNode struct {
	node         model.GraphNode
	excerpt      string
	removedAt    *time.Time
	askPart      string
	documentName string
}

func readItemBlockNodes(read nodeRead, kind ItemKind, ids []string, includeRemoved bool, apply func(itemBlockNode)) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	kind = tables.kind
	if !tables.revisions() {
		return fmt.Errorf("read the block nodes of a %q: its revisions are not recorded", string(kind))
	}
	maker := "t.author"
	if tables.makers {
		maker = "coalesce(b.made_by, t.author)"
	}
	storedJoin, storedColumns, seen := visibleStoredKind(kind.BlockKind(), "b.node_id", "$3")
	args := []any{ids, includeRemoved, read.credential}
	readable, err := heldAccess(&args, read.who, kind.BlockKind(), "b.node_id", false)
	if err != nil {
		return err
	}
	part := "''"
	if kind == ItemAsk {
		part = "b.type"
	}
	scope := read.scopes.column(func() string { return itemBlockNodeScopes()[kind] })
	return read.query(string(kind)+" block", `
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_revision, b.changed_at, b.removed_at,
		       t.id::text, t.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), `+maker+`,
		       `+part+`, `+storedColumns+`, `+kind.postMarkColumns("t")+`, `+scope+`
		from `+tables.blocks+` b
		join `+tables.items+` t on t.id = b.`+tables.item+`
		left join issues i on i.key = t.issue_key
		left join artifacts a on a.id = t.artifact_id
		`+storedJoin+`
		where b.node_id = any($1) and ($2 or b.position is not null)
		and `+seen+readable,
		func(rows pgx.Rows) error { return scanItemBlockNodes(rows, kind, read.scopes, apply) }, args...)
}

func scanItemBlockNodes(rows pgx.Rows, kind ItemKind, scopes nodeScopes, apply func(itemBlockNode)) error {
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
		var scope *string
		if err := rows.Scan(append(append([]any{&nodeID, &blockID, &block.excerpt, &madeAt, &changedRevision, &changedAt, &block.removedAt,
			&itemID, &issueKey, &project, &slug, &name, &author, &block.askPart, &stored.State, &stored.Visibility}, marks.targets()...), &scope)...); err != nil {
			return fmt.Errorf("scan %s block node: %w", string(kind), err)
		}
		block.documentName = projectDocumentName(issueKey, project, slug, name)
		authors, err := storedActor(author)
		if err != nil {
			return fmt.Errorf("decode the author of block %s: %w", nodeID, err)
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
			Parent:         itemParentNamed(string(kind), issueKey, project, slug, itemID, scopes.named(scope)),
			ParentVersion:  &changedRevision,
			EditedAt:       marks.editedAt,
		}
		if block.node.DeletedAt, block.node.DeletedBy, err = marks.deleted(); err != nil {
			return fmt.Errorf("block node %s: %w", nodeID, err)
		}
		setStored(&block.node, stored)
		apply(block)
	}
	return rows.Err()
}

var _ = declareNodeKind("message_block", resolvedKind(loadMessageBlockNodes).withAccess(itemBlockSourceReadable(ItemMessage)))

func loadMessageBlockNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedJoin, storedColumns, seen := visibleStoredKind("message_block", "b.node_id", "$2")
	args := []any{ids, read.credential}
	readable, err := heldAccess(&args, read.who, "message_block", "b.node_id", false)
	if err != nil {
		return err
	}
	return read.query("message block", `
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_at,
		       m.id::text, m.issue_key, coalesce(i.project_key, ''), m.author, `+storedColumns+`,
		       `+ItemMessage.postMarkColumns("m")+`,
		       `+read.scopes.column(messageBlockNodeScope)+`
		from message_blocks b
		join messages m on m.id = b.message_id
		left join issues i on i.key = m.issue_key
		`+storedJoin+`
		where b.node_id = any($1) and b.position is not null and m.issue_key is not null
		and `+seen+readable,
		func(rows pgx.Rows) error { return scanMessageBlockNodes(rows, kind, read.scopes, nodes) }, args...)
}

func scanMessageBlockNodes(rows pgx.Rows, kind string, scopes nodeScopes, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var nodeID, blockID, excerpt, messageID, project string
		var issueKey *string
		var author []byte
		var madeAt, changedAt time.Time
		var stored StoredNode
		var marks postMarks
		var scope *string
		if err := rows.Scan(append(append([]any{&nodeID, &blockID, &excerpt, &madeAt, &changedAt, &messageID, &issueKey, &project, &author,
			&stored.State, &stored.Visibility}, marks.targets()...), &scope)...); err != nil {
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
			Parent:    itemParentNamed("message", issueKey, project, "", messageID, scopes.named(scope)),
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

var (
	itemBlockNodeScopes = sync.OnceValue(func() map[ItemKind]string {
		return map[ItemKind]string{
			ItemAsk:     ScopeColumn(string(ItemAsk), "t.id", "$3"),
			ItemComment: ScopeColumn(string(ItemComment), "t.id", "$3"),
		}
	})
	messageBlockNodeScope = sync.OnceValue(func() string { return ScopeColumn("message", "m.id", "$2") })
)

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

func itemBlockParent(issueKey *string, project, slug, nodeID string, named model.NamedDocument) *model.NodeParent {
	kind, itemID, blockID, _ := ParseItemBlockNode(nodeID)
	return &model.NodeParent{Kind: "block", ID: nodeID, Ref: BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), blockID), NamedDocument: named}
}

type ItemBlockRevision struct {
	Current         int
	Text            *string
	RemovedRevision int
}

func ItemBlockAt(ctx context.Context, q store.Queryer, kind ItemKind, itemID, blockID string, revision int) (ItemBlockRevision, error) {
	tables, err := kind.tables()
	if err != nil {
		return ItemBlockRevision{}, err
	}
	var read ItemBlockRevision
	var removed *int
	if err := q.QueryRow(ctx, `
		select coalesce((select s.revision from `+tables.state+` s where s.`+tables.item+` = $1::uuid), 0),
		       `+itemBlockTextAtSQL(tables, "$1::uuid", "$2", "$3::bigint")+`,
		       `+itemRemovedAtSQL(tables, "$1::uuid", "$2")+`
	`, itemID, blockID, revision).Scan(&read.Current, &read.Text, &removed); err != nil {
		return ItemBlockRevision{}, fmt.Errorf("read block %q of %s %s at revision %d: %w", blockID, string(kind), itemID, revision, err)
	}
	if removed != nil {
		read.RemovedRevision = *removed
	}
	return read, nil
}

// ItemTextsAt reads, in one statement, the recorded text of each already-authorized block node
// at its requested revision, and the whole current body of each already-authorized comment that
// bodies names, keyed by its id. An absent or removed block has no entry in the answer.
func ItemTextsAt(ctx context.Context, q store.Queryer, kind ItemKind, revisions map[string]int, bodies []string) (map[string]string, error) {
	if len(revisions) == 0 && len(bodies) == 0 {
		return nil, nil
	}
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	if !tables.revisions() {
		return nil, fmt.Errorf("read %s block texts: its revisions are not recorded", kind)
	}
	if len(bodies) > 0 && kind != ItemComment {
		return nil, fmt.Errorf("read whole %s bodies: only a comment's body is read whole", kind)
	}
	nodes := make([]string, 0, len(revisions))
	items := make([]string, 0, len(revisions))
	blocks := make([]string, 0, len(revisions))
	versions := make([]int64, 0, len(revisions))
	for nodeID, revision := range revisions {
		itemKind, itemID, blockID, ok := ParseItemBlockNode(nodeID)
		if !ok || itemKind != kind {
			return nil, fmt.Errorf("read %s block text for invalid node %q", kind, nodeID)
		}
		nodes = append(nodes, nodeID)
		items = append(items, itemID)
		blocks = append(blocks, blockID)
		versions = append(versions, int64(revision))
	}
	statement := `
		select requested.node_id, ` + itemBlockTextAtSQL(tables, "requested.item_id::uuid", "requested.block_id", "requested.revision") + `
		from unnest($1::text[], $2::text[], $3::text[], $4::bigint[]) requested(node_id, item_id, block_id, revision)`
	args := []any{nodes, items, blocks, versions}
	if len(bodies) > 0 {
		statement += `
		union all
		select whole.id::text, whole.body from ` + tables.items + ` whole where whole.id = any($5::uuid[])`
		args = append(args, bodies)
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s block texts at revisions: %w", kind, err)
	}
	defer rows.Close()
	answer := make(map[string]string, len(revisions)+len(bodies))
	for rows.Next() {
		var node string
		var body *string
		if err := rows.Scan(&node, &body); err != nil {
			return nil, fmt.Errorf("scan %s block text at revision: %w", kind, err)
		}
		if body != nil {
			answer[node] = *body
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s block texts at revisions: %w", kind, err)
	}
	return answer, nil
}

func itemBlockTextAtSQL(tables itemTables, item, block, revision string) string {
	return `(select t.text from ` + tables.texts + ` t
		where t.` + tables.item + ` = ` + item + ` and t.block_id = ` + block + ` and t.revision <= ` + revision + `
		order by t.revision desc limit 1)`
}

func itemRemovedAtSQL(tables itemTables, item, block string) string {
	return `(select max(removal.revision) from ` + tables.texts + ` removal
		where removal.` + tables.item + ` = ` + item + ` and removal.block_id = ` + block + ` and removal.text is null)`
}

func RemovedItemBlockNode(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, nodeID string, removedRevision int) (model.GraphNode, bool, error) {
	var block itemBlockNode
	read, err := newNodeRead(ctx, q, who, allScopes)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	err = readItemBlockNodes(read, kind, []string{nodeID}, true, func(found itemBlockNode) {
		if block.node.ID == "" {
			block = found
		}
	})
	if err != nil || block.node.ID == "" {
		return model.GraphNode{}, false, err
	}
	node := block.node
	node.ChangedVersion, node.ChangedAt, node.ParentVersion = 0, block.removedAt, nil
	if held := removedRevision - 1; held > 0 {
		node.ParentVersion = &held
	}
	return node, true, nil
}
