package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockScope struct {
	alone     bool
	placement bool
	documents []string
}

func blockScopeOf(ids []string) blockScope {
	return blockScope{alone: len(ids) == 1}
}

type listScope struct {
	viewer    *model.Viewer
	moved     *blockScope
	placed    map[string]placedParents
	placement bool
}

type placedParents []string

func (p placedParents) blocks() blockScope {
	return blockScope{alone: len(p) == 1, documents: blockDocuments(p)}
}

func (s *listScope) registry() map[string]nodeKind {
	if s == nil {
		return nodeRegistry
	}
	loaders := map[string]nodeLoader{}
	viewer, moved := s.viewer, s.moved
	if viewer != nil || moved != nil || s.placement {
		loaders[BlockNodeKind] = func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
			scope := blockScopeOf(ids)
			if moved != nil {
				scope = *moved
			}
			scope.placement = s.placement
			return loadBlockNodesIn(ctx, q, who, ids, scope, viewer, nodes)
		}
	}
	for _, kind := range placedReasoningKinds {
		parents, placed := s.placed[kind]
		if !placed && viewer == nil {
			continue
		}
		var placement *placedParents
		if placed {
			placement = &parents
		}
		loaders[kind] = func(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
			return loadPlacedReasoningNodes(ctx, q, who, kind, ids, placement, viewer, nodes)
		}
	}
	return withLoaders(loaders)
}

func readMovedBlocks(ctx context.Context, q store.Queryer, issue string, blocks []inEdgeKey) (map[string][]string, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	ids := make([]string, len(blocks))
	for index, key := range blocks {
		ids[index] = key.fromID
	}
	rows, err := q.Query(ctx, movedBlocksStatement, pgx.QueryExecModeDescribeExec, ids)
	if err != nil {
		return nil, fmt.Errorf("read the moved blocks of %s's list: %w", issue, err)
	}
	defer rows.Close()
	moved := map[string][]string{}
	for rows.Next() {
		var id, refKey string
		if err := rows.Scan(&id, &refKey); err != nil {
			return nil, fmt.Errorf("scan a moved block of %s's list: %w", issue, err)
		}
		moved[id] = append(moved[id], refKey)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the moved blocks of %s's list: %w", issue, err)
	}
	return moved, nil
}

const movedBlocksStatement = `select x.node_id, a.ref_key from document_blocks x join artifacts a on a.id = x.artifact_id
	where x.node_id = any($1::text[]) and a.ref_key <> split_part(x.node_id, '#', 1)`

func readBlockScope(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, issue string, keys []inEdgeKey, moved map[string][]string) (*blockScope, error) {
	refKeys := map[string]bool{}
	for _, held := range moved {
		for _, refKey := range held {
			refKeys[refKey] = true
		}
	}
	first := slices.Clone(keys[:min(referencedByScopeChecks, len(keys))])
	for _, key := range keys[len(first):] {
		if document, _, _ := strings.Cut(key.fromID, "#"); refKeys[document] {
			first = append(first, key)
		}
	}
	blocks, documents, err := readableScope(ctx, q, who, viewer, issue, first)
	if err != nil {
		return nil, err
	}
	if blocks < 2 && len(first) < len(keys) {
		if blocks, documents, err = readableScope(ctx, q, who, viewer, issue, keys); err != nil {
			return nil, err
		}
	}
	scope := &blockScope{alone: blocks == 1}
	for _, document := range documents {
		if refKeys[document] {
			scope.documents = append(scope.documents, document)
		}
	}
	slices.Sort(scope.documents)
	return scope, nil
}

const referencedByScopeChecks = 32

func readableScope(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, issue string, keys []inEdgeKey) (int, []string, error) {
	query := Query{Direction: "in", Kind: "issue", ID: issue, onlyEdges: keys, viewer: &viewer}
	rows, args, _, _, err := edgeRowsStatement(who, query)
	if err != nil {
		return 0, nil, err
	}
	statement := blockScopeSelect(rows, everyRowTrue)
	var blocks int
	var documents []string
	if err := q.QueryRow(ctx, statement, plannedWithValues(args)...).Scan(&blocks, &documents); err != nil {
		return 0, nil, fmt.Errorf("read the scope of %s's blocks for %s: %w", issue, who.ID, err)
	}
	return blocks, documents, nil
}

func documentBlockAddress(kindExpr, idExpr string) string {
	items := make([]string, len(itemKinds))
	for index, item := range itemKinds {
		items[index] = string(item)
	}
	return `(` + kindExpr + ` = '` + BlockNodeKind + `' and ` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` = '` + BlockNodeKind + `'
		and split_part(` + idExpr + `, '/', 1) not in (` + store.QuoteLiterals(items) + `))`
}

func shownBlockAddress(block, seen string, viewer func() string) string {
	return `(case when ` + blockStoreAddress(block) + ` = ` + block + `.node_id then ` + block + `.node_id
			when coalesce((select bool_or(` + documentBlockReadable("holder", seen, viewer) + `) from ` + blocksHeldAt("holder", block+`.node_id`) + `), true) then ` + block + `.node_id
			else ` + blockStoreAddress(block) + ` end)`
}

func blocksHeldAt(block, address string) string {
	return `(select ` + block + `.* from document_blocks ` + block + `
					where ` + block + `.node_kind = '` + BlockNodeKind + `' and ` + block + `.node_address = ` + address + `
				union all
				select ` + block + `.* from document_blocks ` + block + `
					where ` + block + `.node_address is null and ` + block + `.node_id = ` + address + `) ` + block
}

func loaderAdmits(block, document, address, alone, documents string) string {
	return `not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = ` + block + `.artifact_id and deletion.deleted_at is not null)
			and (` + document + `.ref_key = split_part(` + address + `, '#', 1) or ` + alone + ` or ` + document + `.ref_key = any(` + documents + `))`
}

func namedLinks(bind func(any) string, edges []inEdgeKey, seen string, viewer func() string) string {
	var kinds, fromIDs, artifactIDs, blockIDs []string
	var ats []time.Time
	var seqs []*int64
	for _, edge := range edges {
		if edge.link == nil {
			continue
		}
		for range edge.link.artifactIDs {
			kinds, fromIDs, ats, seqs = append(kinds, edge.kind), append(fromIDs, edge.fromID), append(ats, edge.link.at), append(seqs, edge.link.seq)
		}
		artifactIDs, blockIDs = append(artifactIDs, edge.link.artifactIDs...), append(blockIDs, edge.link.blockIDs...)
	}
	if len(kinds) == 0 {
		return ""
	}
	return `select named_writer.kind, named_writer.from_id, named_writer.at, named_writer.seq
			from unnest(` + bind(kinds) + `::text[], ` + bind(fromIDs) + `::text[], ` + bind(ats) + `::timestamptz[], ` + bind(seqs) + `::bigint[], ` +
		bind(artifactIDs) + `::uuid[], ` + bind(blockIDs) + `::text[]) as named_writer (kind, from_id, at, seq, artifact_id, block_id)
			where ` + writtenBlockReadable(`named_writer.artifact_id`, `named_writer.block_id`, seen, viewer)
}

func referencedByBlockKeys(candidates []referencedByCandidate) []inEdgeKey {
	var keys []inEdgeKey
	for _, candidate := range candidates {
		if candidate.key.fromKind == BlockNodeKind {
			keys = append(keys, candidate.key)
		}
	}
	return keys
}

func blockScopeSelect(rows, readable string) string {
	return `select count(distinct b.other_id), coalesce(array_agg(distinct split_part(b.other_id, '#', 1)), '{}')
		from (` + rows + `) as b where b.other_kind = '` + BlockNodeKind + `' and ` + readable
}

func referencedByKeyAliases(moved map[string][]string) map[string]string {
	parent := map[string]string{}
	root := func(key string) string {
		for {
			next, found := parent[key]
			if !found {
				return key
			}
			key = next
		}
	}
	for id, refKeys := range moved {
		for _, refKey := range refKeys {
			left, right := root(referencedByCandidateKey(BlockNodeKind, id, "")), root(referencedByCandidateKey("artifact", "", refKey))
			if left == right {
				continue
			}
			if right < left {
				left, right = right, left
			}
			parent[right] = left
		}
	}
	aliases := make(map[string]string, len(parent))
	for key := range parent {
		aliases[key] = root(key)
	}
	return aliases
}
