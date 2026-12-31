package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
				select t.present, t.text from document_block_history t
				where t.artifact_id = d.artifact_id and t.block_id = d.block_id
				order by t.version desc limit 1
			) held on true
			where d.node_id = any($1) and held.present`, nodes)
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
		owned := ""
		if clause := item.andOwned("item"); clause != "" {
			owned = ` and exists (select from ` + tables.items + ` item where item.id = b.` + tables.item + clause + `)`
		}
		shown, args := "held.text", []any{nodes}
		if item == ItemComment {
			viewer, err := readerArgument(binder(&args), who)
			if err != nil {
				return nil, nil, err
			}
			if viewer != nil {
				author := `(select item.author from ` + tables.items + ` item where item.id = b.` + tables.item + `)`
				shown = StatusCommentBodySQL("held.text", author, viewer())
			}
		}
		rows, err := q.Query(ctx, `
			select b.node_id, `+shown+`
			from `+tables.blocks+` b
			join lateral (
				select t.text from `+tables.texts+` t
				where t.`+tables.item+` = b.`+tables.item+` and t.block_id = b.block_id
				order by t.revision desc limit 1
			) held on true
			where b.node_id = any($1) and b.position is not null and held.text is not null`+owned, args...)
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
