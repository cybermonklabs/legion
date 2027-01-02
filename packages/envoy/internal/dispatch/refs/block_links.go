package refs

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// BlockLinks lists each link from a block of document fromArtifact to a block of document
// toArtifact (artifact uuids; the two may be one document), newest first, then by the source
// block's node id, then by the target's. A link counts only while both of its blocks are current
// blocks of their documents: a deleted block's links drop out, and its stored mentions bring them
// back when a version holds its id again. A link whose target no current version holds but whose
// moved_to tuples reach a block of toArtifact (graphstore.MovedTo) counts as a link to that block,
// which it names, so a citation written before its target moved still reaches it (R8); only a
// target no row holds is followed through moved_to_reach (movedTarget), so a link to a block that
// stands costs the probe alone. A mention whose target's moves end at an ask whose row names
// toArtifact - the heading of a section that cites an answered ask a person removed - counts as a
// link to that ask, which it names. A pointer's link counts only while the block it reaches has a
// type the pointer allows, tested as the arm of graph_edges that answers the row tests it
// (blockRefListed), and a pointer reaches no ask. A link either of whose ends who may not see
// drops out the same way, since that end resolves to no node.
//
// It reads no document's address and follows no document's move: it takes the two documents by
// uuid, and a document the pre-mortem conversion retired, whose address moved to a lens, keeps
// its row, its uuid, its versions and its blocks, so the links to its blocks from a third document
// read as they did before it was retired.
func BlockLinks(ctx context.Context, q store.Queryer, who model.Actor, fromArtifact, toArtifact string) ([]model.BlockLink, error) {
	edges, err := BlockLinkEdges(ctx, q, who, fromArtifact, toArtifact)
	if err != nil {
		return nil, err
	}
	links := make([]model.BlockLink, len(edges))
	for index, edge := range edges {
		links[index] = model.BlockLink{Kind: edge.Kind, From: edge.Node, To: *edge.Block, CreatedAt: edge.CreatedAt, CreatedVersion: edge.CreatedVersion}
	}
	return links, nil
}

// BlockLinkEdge is a link between blocks of two documents as an edge into the second: its node is
// the block that links, with that block's words as the excerpt, and its block the one it links to.
// CreatedVersion is the version of the first document that the link came with.
type BlockLinkEdge struct {
	Edge
	CreatedVersion int
}

// BlockLinkEdges is the links that BlockLinks lists, in its order.
func BlockLinkEdges(ctx context.Context, q store.Queryer, who model.Actor, fromArtifact, toArtifact string) ([]BlockLinkEdge, error) {
	rows, err := q.Query(ctx, `
		select r.kind, r.from_node, coalesce(t.node_id, k.id::text), case when t.node_id is null then '`+graphstore.KindAsk+`' else 'block' end,
		       r.created_at, r.created_version
		from block_refs r
		join document_blocks f on f.artifact_id = r.artifact_id and f.block_id = r.block_id
		cross join lateral (`+movedTarget(`r.to_id`)+`
		) target
		left join document_blocks t on t.node_id = target.node_id and t.artifact_id = $2::uuid
		left join asks k on k.id = case when target.ask_id is not null then target.ask_id::uuid end and k.block_artifact_id = $2::uuid
		where r.artifact_id = $1::uuid and r.to_kind = 'block'
		  and (t.node_id is not null and `+blockRefListed("r", "t.node_id")+` or k.id is not null and r.kind = 'mentions')
		order by r.created_at desc, r.from_node, coalesce(t.node_id, k.id::text)`, fromArtifact, toArtifact)
	if err != nil {
		return nil, fmt.Errorf("list the block links from %s to %s: %w", fromArtifact, toArtifact, err)
	}
	type linkRow struct {
		kind, from, to, toKind string
		createdAt              time.Time
		createdVersion         int
	}
	var links []linkRow
	var ends []edgeRow
	for rows.Next() {
		var link linkRow
		if err := rows.Scan(&link.kind, &link.from, &link.to, &link.toKind, &link.createdAt, &link.createdVersion); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a block link: %w", err)
		}
		links = append(links, link)
		ends = append(ends, edgeRow{otherKind: "block", otherID: link.from}, edgeRow{otherKind: link.toKind, otherID: link.to})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the block links from %s to %s: %w", fromArtifact, toArtifact, err)
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, ends)
	if err != nil {
		return nil, err
	}
	result := make([]BlockLinkEdge, 0, len(links))
	for _, link := range links {
		from, fromFound := nodes[[2]string{"block", link.from}]
		to, toFound := nodes[[2]string{link.toKind, link.to}]
		if !fromFound || !toFound {
			continue
		}
		edge := BlockLinkEdge{CreatedVersion: link.createdVersion, Edge: Edge{GraphEdge: model.GraphEdge{
			Kind: link.kind, Direction: "in", Node: from.GraphNode, Block: &to.GraphNode, CreatedAt: link.createdAt,
		}}}
		edge.ReplaceExcerpt(excerptOf(from, text.Origins{}), excerptSourceOf(from))
		result = append(result, edge)
	}
	return result, nil
}
