package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type DocumentBlock struct {
	ArtifactID, BlockID string
}

func GraphDocumentBlock(node model.GraphNode, blockID string) (DocumentBlock, bool) {
	switch {
	case node.Kind == BlockNodeKind && node.Parent != nil && node.Parent.Kind == "artifact":
		return DocumentBlock{ArtifactID: node.Parent.ID, BlockID: node.BlockID}, true
	case node.Kind == "artifact" && blockID != "":
		return DocumentBlock{ArtifactID: node.ID, BlockID: blockID}, true
	}
	return DocumentBlock{}, false
}

func FootnotedDocumentBlock(edge model.GraphEdge) (DocumentBlock, bool) {
	if edge.Excerpt == nil || !strings.Contains(edge.Excerpt.Text, "[^") {
		return DocumentBlock{}, false
	}
	return GraphDocumentBlock(edge.Node, edge.Excerpt.BlockID)
}

const newestDocumentBlockText = `select t.text from document_block_texts t
				where t.artifact_id = d.artifact_id and t.block_id = d.block_id
				order by t.version desc limit 1`

// DocumentBlockTexts is the whole text each of blocks holds now, read by the block's own document
// and block id, never by the address its node id spells, which moves keep and other documents
// reuse. A block no document holds now, or whose text no version recorded, is absent.
func DocumentBlockTexts(ctx context.Context, q store.Queryer, blocks []DocumentBlock) (map[DocumentBlock]string, error) {
	texts := make(map[DocumentBlock]string, len(blocks))
	if len(blocks) == 0 {
		return texts, nil
	}
	artifacts, ids := make([]string, len(blocks)), make([]string, len(blocks))
	for index, block := range blocks {
		artifacts[index], ids[index] = block.ArtifactID, block.BlockID
	}
	rows, err := q.Query(ctx, `
		select d.artifact_id::text, d.block_id, held.text
		from unnest($1::uuid[], $2::text[]) as named (artifact_id, block_id)
		join document_blocks d on d.artifact_id = named.artifact_id and d.block_id = named.block_id
		join lateral (
			`+newestDocumentBlockText+`
		) held on true
		where held.text is not null`, artifacts, ids)
	if err != nil {
		return nil, fmt.Errorf("read the texts of document blocks by their documents: %w", err)
	}
	var block DocumentBlock
	var text string
	if _, err := pgx.ForEachRow(rows, []any{&block.ArtifactID, &block.BlockID, &text}, func() error {
		texts[block] = text
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the texts of document blocks by their documents: %w", err)
	}
	return texts, nil
}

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
				`+newestDocumentBlockText+`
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
	for _, item := range itemKinds {
		kind := item.BlockKind()
		nodes := ids[kind]
		if len(nodes) == 0 {
			continue
		}
		tables, err := item.tables()
		if err != nil {
			return nil, nil, err
		}
		if !tables.revisions() {
			if err := messageBlockTexts(ctx, q, kind, nodes, texts); err != nil {
				return nil, nil, err
			}
			continue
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
			return nil, nil, fmt.Errorf("read the texts of %s blocks: %w", string(item), err)
		}
		if err := scanBlockTexts(rows, kind, texts); err != nil {
			return nil, nil, fmt.Errorf("read the texts of %s blocks: %w", string(item), err)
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

func messageBlockTexts(ctx context.Context, q store.Queryer, kind string, nodes []string, texts map[Target]string) error {
	rows, err := q.Query(ctx, `
		select b.node_id, b.position, b.text_sha256, b.excerpt, m.id::text, m.body
		from message_blocks b join messages m on m.id = b.message_id
		where b.node_id = any($1) and b.position is not null and m.issue_key is not null`, nodes)
	if err != nil {
		return fmt.Errorf("read the texts of message blocks: %w", err)
	}
	defer rows.Close()
	split := map[string][]itemblocks.Block{}
	for rows.Next() {
		var nodeID, sum, excerpt, messageID, body string
		var position int
		if err := rows.Scan(&nodeID, &position, &sum, &excerpt, &messageID, &body); err != nil {
			return fmt.Errorf("read the texts of message blocks: %w", err)
		}
		blocks, held := split[messageID]
		if !held {
			blocks = itemblocks.Split(body)
			split[messageID] = blocks
		}
		texts[Target{Kind: kind, ID: nodeID}] = messageBlockText(blocks, position, sum, excerpt)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the texts of message blocks: %w", err)
	}
	return nil
}
