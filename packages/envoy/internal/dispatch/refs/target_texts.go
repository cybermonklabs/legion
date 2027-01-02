package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
	if err := itemBlockTexts(ctx, q, who, ids, texts); err != nil {
		return nil, nil, err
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

func itemBlockTexts(ctx context.Context, q store.Queryer, who model.Actor, ids map[string][]string, texts map[Target]string) error {
	for _, item := range []ItemKind{ItemComment, ItemAsk} {
		asked := map[string][]Target{}
		for _, id := range ids[item.BlockKind()] {
			asked[id] = append(asked[id], Target{Kind: item.BlockKind(), ID: id})
		}
		if item == ItemComment {
			for _, id := range ids[ItemMessage.BlockKind()] {
				comment := movedPostBlockNode(id)
				asked[comment] = append(asked[comment], Target{Kind: ItemMessage.BlockKind(), ID: id})
			}
		}
		if len(asked) == 0 {
			continue
		}
		if _, err := readerAccess(who); err != nil {
			return err
		}
		if err := readPartTexts(ctx, q, item, slices.Collect(maps.Keys(asked)), item.andOwned("t"), func(node string, author []byte, words string) (err error) {
			if item == ItemComment {
				words, err = shownPart(who, author, words)
			}
			for _, target := range asked[node] {
				texts[target] = words
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
