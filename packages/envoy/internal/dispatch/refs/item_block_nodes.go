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

var _ = declareNodeKind("comment_block", resolvedKind(loadCommentBlockNodes).withAccess(itemBlockSourceReadable(ItemComment)).withCountTest(referencedByItemBlockTest(ItemComment)))

func loadCommentBlockNodes(read *nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(read, ItemComment, kind, ids, nodes)
}

func loadItemBlockNodes(read *nodeRead, item ItemKind, kind string, ids []string, nodes map[[2]string]resolvedNode) error {
	return itemBlockNodes(read, item, ids, false, func(block itemBlockNode) {
		nodes[[2]string{kind, block.node.ID}] = resolvedNode{GraphNode: block.node, text: block.words, uncutBlock: !block.known || block.words != "",
			unsourced: !block.hides, askPart: block.askPart, documentName: block.documentName}
	})
}

type itemBlockNode struct {
	node         model.GraphNode
	words        string
	known, hides bool
	goneAt       *time.Time
	askPart      string
	documentName string
}

func itemBlockNodes(read *nodeRead, kind ItemKind, ids []string, includeRemoved bool, hold func(itemBlockNode)) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	kind = tables.kind
	if !tables.revisions() {
		return fmt.Errorf("read the block nodes of a %q: its revisions are not recorded", string(kind))
	}
	const partType = `(b.edition).part_types[b.place]`
	at := func(list string) string {
		return `(select ` + EditionTimeSQL("dated") + ` from text_editions dated where dated.` + tables.item + ` = b.item and dated.number = (b.edition).` + list + `[b.place])`
	}
	maker, part, with, join := "t.author", "''", "", ""
	words, body := partSaidSQL(kind, "t"), "null::text"
	if kind == ItemAsk {
		answeredBy := `(case when ` + partType + ` = '` + AskAnswerPart + `' then text_edition_answered_by(b.edition) end)`
		maker = `case when ` + answeredBy + ` is null then t.author else jsonb_build_object('kind', 'user', 'id', ` + answeredBy + `) end`
		part = partType
	}
	source := lastPartSQL(tables, "asked.node_id")
	if !includeRemoved {
		source = standingPartSQL(tables, "asked.node_id")
		if kind == ItemComment {
			with, join, words, body = presentWordsSQL(), presentWordsJoin, presentPart, `t.body`
		}
	}
	storedJoin, storedColumns, seen := visibleStoredKind(kind.BlockKind(), "asked.node_id", "$2")
	args := []any{ids, VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := itemAccess(kind, "t", viewer)
	scope := read.scopes.column(func() string { return itemBlockNodeScopes()[kind] })
	load := read.queue(string(kind)+" block", with+`
		select asked.node_id, b.part, b.place, said.words, case when said.words is null and `+notDeletedSQL(kind, "t")+` then `+body+` end,
		       `+at("part_made")+`, (b.edition).part_changed[b.place], coalesce(`+at("part_changed")+`, `+EditionTimeSQL("(b.edition)")+`, t.created_at), b.gone_at,
		       t.id::text, t.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), t.author, `+maker+`,
		       `+part+`, `+storedColumns+`, `+kind.postMarkColumns("t")+`, `+scope+`
		from `+askedParts+`
		cross join lateral `+source+` b
		join `+tables.items+` t on t.id = b.item
		`+join+`
		cross join lateral (select case when `+notDeletedSQL(kind, "t")+` then `+words+` end as words offset 0) said
		left join issues i on i.key = t.issue_key
		left join artifacts a on a.id = t.artifact_id
		`+storedJoin+`
		where true`+kind.andOwned("t")+`
		and `+seen+readable, args, func(row pgx.CollectableRow) error {
		var block itemBlockNode
		var nodeID, blockID, itemID, project, slug, name string
		var stated, changedSince *string
		var issueKey *string
		var madeAt *time.Time
		var changedAt time.Time
		var place, changedRevision int
		var author, maker []byte
		var stored StoredNode
		var marks postMarks
		var scope *string
		if err := row.Scan(append(append([]any{&nodeID, &blockID, &place, &stated, &changedSince, &madeAt, &changedRevision, &changedAt, &block.goneAt,
			&itemID, &issueKey, &project, &slug, &name, &author, &maker, &block.askPart, &stored.State, &stored.Visibility}, marks.targets()...), &scope)...); err != nil {
			return fmt.Errorf("scan %s block node: %w", string(kind), err)
		}
		block.documentName = projectDocumentName(issueKey, project, slug, name)
		whole, known := partWords(stated, changedSince, place)
		block.words, block.known = whole, known
		if kind == ItemComment {
			if block.words, err = shownPart(read.who, author, whole); err != nil {
				return fmt.Errorf("decode the author of comment block %s: %w", nodeID, err)
			}
		}
		block.hides = block.words != whole
		authors, err := storedActor(maker)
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
			Parent:         itemParentNamed(string(kind), issueKey, project, slug, itemID, read.scopes.named(scope)),
			ParentVersion:  &changedRevision,
			EditedAt:       marks.editedAt,
		}
		if block.node.DeletedAt, block.node.DeletedBy, err = marks.deleted(); err != nil {
			return fmt.Errorf("block node %s: %w", nodeID, err)
		}
		setStored(&block.node, stored)
		hold(block)
		return nil
	})
	load.ownPlan = true
	load.identity = rowIs("block", `node_id, _, _, _, _, _, _, _, _, _, _, node_project`)
	return nil
}

var _ = declareNodeKind("message_block", resolvedKind(loadMessageBlockNodes).withAccess(itemBlockSourceReadable(ItemMessage)).withCountTest(referencedByItemBlockTest(ItemMessage)))

func loadMessageBlockNodes(read *nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedJoin, storedColumns, seen := visibleStoredKind("message_block", "b.node_id", "$2")
	args := []any{ids, VisibilityArg(read.who)}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := itemAccess(ItemMessage, "m", viewer)
	load := read.queue("message block", `
		select b.node_id, b.block_id, b.excerpt, b.made_at, b.changed_at,
		       m.id::text, m.issue_key, coalesce(i.project_key, ''), m.author, `+storedColumns+`,
		       `+ItemMessage.postMarkColumns("m")+`,
		       `+read.scopes.column(messageBlockNodeScope)+`
		from message_blocks b
		join messages m on m.id = b.message_id
		left join issues i on i.key = m.issue_key
		`+storedJoin+`
		where b.node_id = any($1) and b.position is not null and m.issue_key is not null
		and `+seen+readable, args, func(row pgx.CollectableRow) error {
		var nodeID, blockID, excerpt, messageID, project string
		var issueKey *string
		var author []byte
		var madeAt, changedAt time.Time
		var stored StoredNode
		var marks postMarks
		var scope *string
		if err := row.Scan(append(append([]any{&nodeID, &blockID, &excerpt, &madeAt, &changedAt, &messageID, &issueKey, &project, &author,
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
			Parent:    itemParentNamed("message", issueKey, project, "", messageID, read.scopes.named(scope)),
			EditedAt:  marks.editedAt,
		}
		if node.DeletedAt, node.DeletedBy, err = marks.deleted(); err != nil {
			return fmt.Errorf("message block node %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{kind, nodeID}] = resolvedNode{GraphNode: node, text: excerpt}
		return nil
	})
	load.identity = rowIs("block", `node_id, _, _, _, _, _, _, node_project`)
	return nil
}

var (
	itemBlockNodeScopes = sync.OnceValue(func() map[ItemKind]string {
		return map[ItemKind]string{
			ItemAsk:     ScopeColumn(string(ItemAsk), "t.id", "$2"),
			ItemComment: ScopeColumn(string(ItemComment), "t.id", "$2"),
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
		err := readPartTexts(ctx, q, kind, []string{nodeID}, "", func(_ string, _ []byte, words string) error { current = words; return nil })
		return current, err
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
	body := "null::text"
	if kind == ItemComment {
		body = "case when e.words_in = 'item' then t.body end"
	}
	var read ItemBlockRevision
	var said, whole *string
	var place, gone *int
	if err := q.QueryRow(ctx, `
		select `+presentEditionSQL(tables, "$1::uuid")+`, pinned.place, pinned.words, case when pinned.words is null then pinned.body end, last.gone
		from (select) one
		left join lateral (
			select held.place, text_edition_part_words(e, held.place) as words, `+body+` as body
			from text_editions e
			join `+tables.items+` t on t.id = e.`+tables.item+`
			cross join lateral (select array_position(e.part_ids, $2::text) as place) held
			where e.`+tables.item+` = $1::uuid and e.number = $3 and held.place is not null and `+notDeletedSQL(kind, "t")+`
		) pinned on true
		left join lateral `+lastPartSQL(tables, "$4::text")+` last on true
	`, itemID, blockID, revision, kind.WindowOwnerKey(itemID)+"#"+blockID).Scan(&read.Current, &place, &said, &whole, &gone); err != nil {
		return ItemBlockRevision{}, fmt.Errorf("read block %q of %s %s at revision %d: %w", blockID, string(kind), itemID, revision, err)
	}
	if place != nil {
		if words, known := partWords(said, whole, *place); known {
			read.Text = &words
		}
	}
	if gone != nil {
		read.RemovedRevision = *gone
	}
	return read, nil
}

func RemovedItemBlockNode(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, nodeID string, removedRevision int) (model.GraphNode, bool, error) {
	if _, err := readerAccess(who); err != nil {
		return model.GraphNode{}, false, err
	}
	read := &nodeRead{who: who, scopes: allScopes}
	var removed *itemBlockNode
	if err := itemBlockNodes(read, kind, []string{nodeID}, true, func(block itemBlockNode) { removed = &block }); err != nil {
		return model.GraphNode{}, false, err
	}
	if err := read.send(ctx, q); err != nil || removed == nil {
		return model.GraphNode{}, false, err
	}
	node := removed.node
	node.ChangedVersion, node.ChangedAt, node.ParentVersion = 0, removed.goneAt, nil
	if held := removedRevision - 1; held > 0 {
		node.ParentVersion = &held
	}
	return node, true, nil
}
