package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DocumentBlock is where a document's block stands, as document_blocks records it: the id of its
// document and its own block id.
type DocumentBlock struct {
	ArtifactID, BlockID string
}

// BlockTexts is the whole current text of each block targets names, by target, for who: a
// document's block (kind block, addressed '<document ref_key>#<block id>') as its latest indexed
// version holds it (CurrentBlockText); a block of a comment or of an ask (the item's block kind,
// ItemKind.BlockKind) as CurrentItemBlockText reads it, and a block of a message as the block of
// the comment with the same id; and a finding of a lens (kind
// lens_block, addressed 'lens/<uuid>#<block id>') as the newest value of its text tuple, the text
// the lens read answers for it and its loader cuts its name from (standingText). A target of any
// other kind is passed over, and a block no current version or revision holds has no entry, which
// is the block TargetNames answers nothing for either. Its second answer is, by target, where each
// document's block it holds a text of stands (DocumentBlock), read by the statement that reads
// the text; it holds no other kind of block.
//
// A finding's text is read off its own node in the store, whose row says who may see it, so its
// statement holds each row to the condition the finding's loader (loadReasoningNodes) holds it to
// (heldNodesWhere), the predicate of its kind for who over that row (VisibleKindRow) among it: a
// finding the store holds gone, or one reserved for an author who is not who, has no entry,
// whatever the caller resolved first. A block of a document or of an item is read for a caller
// that has already resolved it for who through TargetNames, which binds each block kind's
// predicate, so its statement binds none.
//
// It is TargetNames' companion for a reader that draws a block whole rather than by its name,
// which stops at the block's stored excerpt: each kind is read in one statement whatever the
// number of targets, so a batch costs a statement per kind of block it names and none for a
// kind it does not.
func BlockTexts(ctx context.Context, q store.Queryer, who model.Actor, targets []Target) (map[Target]string, map[Target]DocumentBlock, error) {
	ids := map[string][]string{}
	for _, target := range targets {
		ids[target.Kind] = append(ids[target.Kind], target.ID)
	}
	texts := make(map[Target]string, len(targets))
	var documents map[Target]DocumentBlock
	if nodes := ids["block"]; len(nodes) > 0 {
		rows, err := q.Query(ctx, `
			select d.node_id, d.artifact_id::text, d.block_id, held.text
			from document_blocks d
			join lateral (
				select t.text from document_block_texts t
				where t.artifact_id = d.artifact_id and t.block_id = d.block_id
				order by t.version desc limit 1
			) held on true
			where d.node_id = any($1) and held.text is not null`, nodes)
		if err != nil {
			return nil, nil, fmt.Errorf("read the texts of document blocks: %w", err)
		}
		documents = make(map[Target]DocumentBlock, len(nodes))
		if err := scanDocumentBlockTexts(rows, texts, documents); err != nil {
			return nil, nil, fmt.Errorf("read the texts of document blocks: %w", err)
		}
	}
	if err := itemBlockTexts(ctx, q, ids, texts); err != nil {
		return nil, nil, err
	}
	if nodes := ids[ItemAsk.BlockKind()]; len(nodes) > 0 {
		tables, err := ItemAsk.tables()
		if err != nil {
			return nil, nil, err
		}
		rows, err := q.Query(ctx, `
			select b.node_id, held.text
			from `+tables.blocks+` b
			join lateral (
				select t.text from `+tables.texts+` t
				where t.`+tables.item+` = b.`+tables.item+` and t.block_id = b.block_id
				order by t.revision desc limit 1
			) held on true
			where b.node_id = any($1) and b.position is not null and held.text is not null`, nodes)
		if err != nil {
			return nil, nil, fmt.Errorf("read the texts of ask blocks: %w", err)
		}
		if err := scanBlockTexts(rows, ItemAsk.BlockKind(), texts); err != nil {
			return nil, nil, fmt.Errorf("read the texts of ask blocks: %w", err)
		}
	}
	if nodes := ids[graphstore.KindLensBlock]; len(nodes) > 0 {
		rows, err := q.Query(ctx, `
			select held.id, `+standingText[graphstore.KindLensBlock]("held", "$4")+`
			from graph_nodes held
			where `+heldNodesWhere(graphstore.KindLensBlock),
			StoredKindOf(graphstore.KindLensBlock), nodes, graphstore.StateGone, VisibilityArg(who))
		if err != nil {
			return nil, nil, fmt.Errorf("read the texts of findings: %w", err)
		}
		if err := scanBlockTexts(rows, graphstore.KindLensBlock, texts); err != nil {
			return nil, nil, fmt.Errorf("read the texts of findings: %w", err)
		}
	}
	return texts, documents, nil
}

func scanDocumentBlockTexts(rows pgx.Rows, texts map[Target]string, documents map[Target]DocumentBlock) error {
	defer rows.Close()
	for rows.Next() {
		var nodeID, held string
		var document DocumentBlock
		if err := rows.Scan(&nodeID, &document.ArtifactID, &document.BlockID, &held); err != nil {
			return err
		}
		target := Target{Kind: "block", ID: nodeID}
		texts[target], documents[target] = held, document
	}
	return rows.Err()
}

func scanBlockTexts(rows pgx.Rows, kind string, texts map[Target]string) error {
	defer rows.Close()
	for rows.Next() {
		var nodeID, held string
		if err := rows.Scan(&nodeID, &held); err != nil {
			return err
		}
		texts[Target{Kind: kind, ID: nodeID}] = held
	}
	return rows.Err()
}

// itemBlockTexts enters into texts the text of each block of a comment that ids names under the
// comment's block kind, and of each block of a message it names under the message's, as the
// block of the comment with the same id, in one statement for both kinds (commentBlockTexts).
func itemBlockTexts(ctx context.Context, q store.Queryer, ids map[string][]string, texts map[Target]string) error {
	asked := map[string][]Target{}
	var nodes []string
	for _, kind := range []ItemKind{ItemComment, ItemMessage} {
		for _, id := range ids[kind.BlockKind()] {
			comment := movedPostBlockNode(id)
			if _, held := asked[comment]; !held {
				nodes = append(nodes, comment)
			}
			asked[comment] = append(asked[comment], Target{Kind: kind.BlockKind(), ID: id})
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	read, err := commentBlockTexts(ctx, q, nodes)
	if err != nil {
		return fmt.Errorf("read the texts of comment blocks: %w", err)
	}
	for comment, text := range read {
		for _, target := range asked[comment] {
			texts[target] = text
		}
	}
	return nil
}
