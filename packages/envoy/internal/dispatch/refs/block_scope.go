package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockScope struct {
	alone     bool
	documents []string
	rows      bool
	placed    map[string]blockScope
}

func blockScopeOf(ids []string) blockScope {
	return blockScope{alone: len(ids) == 1}
}

func (s *blockScope) registry() map[string]nodeKind {
	if s == nil {
		return nodeRegistry
	}
	loaders := map[string]nodeLoader{}
	if s.rows {
		scope := *s
		loaders[BlockNodeKind] = func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return loadBlockNodesIn(ctx, q, who, ids, scope, nodes)
		}
	}
	for kind, parents := range s.placed {
		loaders[kind] = func(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
			return loadPlacedReasoningNodes(ctx, q, who, kind, ids, &parents, nodes)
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
	scope := &blockScope{alone: blocks == 1, rows: true}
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
	query := Query{Direction: "in", Kind: "issue", ID: issue, onlyEdges: keys}
	rows, args, seen, _, err := edgeRowsStatement(who, query)
	if err != nil {
		return 0, nil, err
	}
	statement := blockScopeSelect(rows, `'issue'`, `$1`, seen, readerArgument(binder(&args), viewer))
	var blocks int
	var documents []string
	if err := q.QueryRow(ctx, statement, plannedWithValues(args)...).Scan(&blocks, &documents); err != nil {
		return 0, nil, fmt.Errorf("read the scope of %s's blocks for %s: %w", issue, who.ID, err)
	}
	return blocks, documents, nil
}

func readPlacedScopes(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, issue string, keys []inEdgeKey) (map[string]blockScope, error) {
	query := Query{Direction: "in", Kind: "issue", ID: issue, onlyEdges: keys, viewer: &viewer}
	rows, args, seen, _, err := edgeRowsStatement(who, query)
	if err != nil {
		return nil, err
	}
	placed := `(` + CurrentFarEndSQL(`held.kind`, `held.id`, graphstore.TuplePartOf) + `)`
	statement := `select e.other_kind, array_agg(distinct placed.to_id)
		from (` + rows + `) as e
		join graph_nodes held on held.kind = ` + storedKindSQL(`e.other_kind`) + ` and held.id = e.other_id
		cross join lateral ` + placed + ` placed
		left join lateral (
			select parent_row.state from graph_nodes parent_row where parent_row.kind = placed.to_kind and parent_row.id = placed.to_id offset 0
		) placed_parent on true
		left join lateral (` + pinnedParentSQL(`placed.to_kind`, `placed.to_id`) + `) pinned on true
		where e.other_kind in (` + store.QuoteLiterals(placedReasoningKinds) + `) and held.state <> '` + graphstore.StateGone + `'
			and ` + VisibleRow("held", seen) + ` and ` + documentBlockAddress(`placed.to_kind`, `placed.to_id`) + `
			and placed_parent.state is distinct from '` + graphstore.StateGone + `' and pinned.version is null
		group by e.other_kind`
	scanned, err := q.Query(ctx, statement, plannedWithValues(args)...)
	if err != nil {
		return nil, fmt.Errorf("read the placements of %s's reasoning nodes for %s: %w", issue, who.ID, err)
	}
	defer scanned.Close()
	scopes := map[string]blockScope{}
	for scanned.Next() {
		var kind string
		var parents []string
		if err := scanned.Scan(&kind, &parents); err != nil {
			return nil, fmt.Errorf("scan the placements of %s's reasoning nodes: %w", issue, err)
		}
		scopes[kind] = blockScope{alone: len(parents) == 1, documents: blockDocuments(parents)}
	}
	if err := scanned.Err(); err != nil {
		return nil, fmt.Errorf("read the placements of %s's reasoning nodes for %s: %w", issue, who.ID, err)
	}
	return scopes, nil
}

func documentBlockAddress(kindExpr, idExpr string) string {
	items := make([]string, len(itemKinds))
	for index, item := range itemKinds {
		items[index] = string(item)
	}
	return `(` + kindExpr + ` = '` + BlockNodeKind + `' and ` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` = '` + BlockNodeKind + `'
		and split_part(` + idExpr + `, '/', 1) not in (` + store.QuoteLiterals(items) + `))`
}

func pinnedBlockReadable(id, seen string, viewer func() string) string {
	return `exists (select 1 from (` + pinnedParentSQL(`'`+BlockNodeKind+`'`, id) + `) pinned_parent
		join artifacts pinned_owner on pinned_owner.id = pinned_parent.id where ` + documentReadable("pinned_owner", seen, viewer) + `)`
}

func readableBlock(id, seen string, viewer func() string) string {
	return `not exists (select 1 from document_blocks withheld_block where withheld_block.node_id = ` + id + `
		and not ` + documentBlockReadable("withheld_block", seen, viewer) + `)`
}

func documentBlockReadable(block, seen string, viewer func() string) string {
	return `(exists (select 1 from artifacts block_document where block_document.id = ` + block + `.artifact_id
		and ` + documentReadable("block_document", seen, viewer) + ` offset 0) and ` + unhiddenKind(BlockNodeKind, block+`.node_id`, seen) + `)`
}

func documentBlockRowReadable(artifactID, blockID, seen string, viewer func() string) string {
	return `exists (select 1 from document_blocks block_row where block_row.artifact_id = ` + artifactID + `
		and block_row.block_id = ` + blockID + ` and ` + documentBlockReadable("block_row", seen, viewer) + `)`
}

func writtenBlockReadable(artifactID, blockID, seen string, viewer func() string) string {
	return `(exists (select 1 from artifacts written_document where written_document.id = ` + artifactID + `
			and ` + documentReadable("written_document", seen, viewer) + ` offset 0)
		and not exists (select 1 from document_blocks written_block where written_block.artifact_id = ` + artifactID + `
			and written_block.block_id = ` + blockID + ` and not ` + unhiddenKind(BlockNodeKind, "written_block.node_id", seen) + `))`
}

func blockLinkReadable(row, toKind, toID, seen string, viewer func() string) string {
	return blockLinkWriters(row, toKind, toID, writtenBlockReadable(`link_writer.artifact_id`, `link_writer.block_id`, seen, viewer))
}

func blockLinkWriters(row, toKind, toID, condition string) string {
	writer := func(spelled string) string {
		return `exists (select 1 from block_refs link_writer where ` + spelled + ` and link_writer.kind = ` + row + `.kind
			and link_writer.to_kind = ` + toKind + ` and link_writer.to_id = ` + toID + ` and ` + condition + `)`
	}
	return `(` + writer(`link_writer.from_node = `+row+`.other_id and link_writer.created_at = `+row+`.created_at`) +
		` or ` + writer(`link_writer.node_kind = '`+BlockNodeKind+`' and link_writer.node_address = `+row+`.other_id`) + `)`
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

func blockScopeSelect(rows, toKind, toID, seen string, viewer func() string) string {
	return `select count(distinct b.other_id), coalesce(array_agg(distinct split_part(b.other_id, '#', 1)), '{}')
		from (` + rows + `) as b where b.other_kind = '` + BlockNodeKind + `' and ` + blockLinkReadable("b", toKind, toID, seen, viewer)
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
