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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockScope struct {
	alone     bool
	placement bool
	documents []string
	counts    lookupCounted
}

type lookupCounted func(id, seen string, viewer func() string, bind func(any) string) string

func anyHolderReadable(id, seen string, viewer func() string, _ func(any) string) string {
	return `coalesce((select bool_or(` + documentBlockReadable("counted_holder", seen, viewer) + `)
		from document_blocks counted_holder where counted_holder.node_id = ` + id + `), true)`
}

func countedLookups(query Query, rows []edgeRow) lookupCounted {
	if query.Direction == "out" {
		texts := []string{}
		for _, row := range rows {
			if row.otherKind == BlockNodeKind && (row.kind == "mentions" || slices.Contains(pmdoc.LinkKinds(), row.kind)) {
				texts = append(texts, row.otherID)
			}
		}
		return func(id, seen string, viewer func() string, bind func(any) string) string {
			return `(` + id + ` = any(` + bind(texts) + `::text[]) or ` + anyHolderReadable(id, seen, viewer, bind) + `)`
		}
	}
	return func(id, seen string, viewer func() string, bind func(any) string) string {
		writers := `(select w.artifact_id, w.block_id, w.to_kind, w.to_id from block_refs w where w.node_kind = '` + BlockNodeKind + `' and w.node_address = ` + id + `
			union all
			select w.artifact_id, w.block_id, w.to_kind, w.to_id from block_refs w where w.node_kind is null and w.from_node = ` + id + `) counted_writer`
		wrote := `true`
		if query.Kind == graphstore.KindIssue {
			wrote = `counted_writer.to_kind = '` + graphstore.KindIssue + `' and counted_writer.to_id = ` + bind(query.ID)
		}
		return `(case when exists (select 1 from ` + writers + ` where ` + wrote + `)
			then exists (select 1 from ` + writers + ` where ` + wrote + ` and ` + writtenBlockReadable(`counted_writer.artifact_id`, `counted_writer.block_id`, seen, viewer) + `)
			else ` + anyHolderReadable(id, seen, viewer, bind) + ` end)`
	}
}

func blockScopeOf(ids []string) blockScope {
	return blockScope{alone: len(ids) == 1}
}

type listScope struct {
	viewer    *model.Viewer
	moved     *blockScope
	placed    map[string]placedParents
	placement bool
	counts    lookupCounted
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
	if viewer != nil || moved != nil || s.placement || s.counts != nil {
		loaders[BlockNodeKind] = func(ctx context.Context, q store.Queryer, who model.Actor, _ string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
			scope := blockScopeOf(ids)
			if moved != nil {
				scope = *moved
			}
			scope.placement, scope.counts = s.placement, s.counts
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
	query := Query{Direction: "in", Kind: "issue", ID: issue, list: checkRead(viewer, keys, nil)}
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

func readableBlock(id, seen string, viewer func() string) string {
	return `(not exists (select 1 from document_blocks addressed_block where addressed_block.node_id = ` + id + `)
		or exists (select 1 from document_blocks readable_block where readable_block.node_id = ` + id + `
			and ` + documentBlockReadable("readable_block", seen, viewer) + `))`
}

func documentBlockReadable(block, seen string, viewer func() string) string {
	return `(` + documentOfBlockReadable(block+`.artifact_id`, seen, viewer) + ` and ` + unhiddenKind(BlockNodeKind, blockStoreAddress(block), seen) + `)`
}

func blockStoreAddress(block string) string {
	return `coalesce(` + block + `.node_address, ` + block + `.node_id)`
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

func documentOfBlockReadable(artifactID, seen string, viewer func() string) string {
	return `exists (select 1 from artifacts block_document where block_document.id = ` + artifactID + `
		and ` + documentReadable("block_document", seen, viewer) + ` offset 0)`
}

func writtenBlockReadable(artifactID, blockID, seen string, viewer func() string) string {
	return `(` + documentOfBlockReadable(artifactID, seen, viewer) + `
		and not exists (select 1 from document_blocks written_block where written_block.artifact_id = ` + artifactID + `
			and written_block.block_id = ` + blockID + ` and not ` + unhiddenKind(BlockNodeKind, blockStoreAddress("written_block"), seen) + `))`
}

func linkReadable(row, seen string, viewer func() string) string {
	return linkWritten(row, writtenBlockReadable(`row_writer.artifact_id`, `row_writer.block_id`, seen, viewer))
}

func linkWritten(row, condition string) string {
	return `exists (select 1 from unnest(` + row + `.artifact_ids, ` + row + `.block_ids) as row_writer (artifact_id, block_id) where ` + condition + `)`
}

func blockLinkRows(toKind, toID, seen string, viewer func() string) string {
	return `select link.kind, link.from_id, link.at, link.seq,
				array_agg(link.artifact_id order by link.artifact_id, link.block_id) as artifact_ids,
				array_agg(link.block_id order by link.artifact_id, link.block_id) as block_ids
			from (` + rowArmLinks(toKind, toID) + `
				union all
				` + tupleArmLinks(toKind, toID, seen, viewer) + `) link
			group by link.kind, link.from_id, link.at, link.seq`
}

func rowArmLinks(toKind, toID string) string {
	return `select unnoded.kind, unnoded.from_node as from_id, unnoded.created_at as at, unnoded.source_seq as seq, unnoded.artifact_id, unnoded.block_id
				from block_refs unnoded
				where unnoded.to_kind = ` + toKind + ` and unnoded.to_id = ` + toID + ` and ` + rowNamesNoNode(`unnoded.node_kind`) + `
					and ` + blockRefListed("unnoded", "unnoded.to_id")
}

func tupleArmLinks(toKind, toID, seen string, viewer func() string) string {
	sameLink := `link_writer.kind = t.kind and link_writer.to_kind = t.to_kind and link_writer.to_id = t.to_id`
	byEvent := `(select bool_or(not ` + writtenBlockReadable(`writing_document.id`, `substr(t.from_id, strpos(t.from_id, '#') + 1)`, seen, viewer) + `) from events writing_event
						join artifacts writing_document on writing_document.id = ` + store.CastableUUID(`case writing_event.type
							when 'artifact.version' then writing_event.payload->>'artifact_id' when 'artifact.created' then writing_event.payload->'artifact'->>'id'
							when 'issue.created' then writing_event.payload->>'primary_artifact_id' end`) + `
						where writing_event.id = t.source_event and writing_event.type in ('artifact.version', 'artifact.created', 'issue.created'))`
	exactly := `link_writer.created_at = t.at and link_writer.source_seq is not distinct from t.legacy_source_seq`
	writtenAt := `(` + exactly + `
						or link_writer.created_at = t.at and (link_writer.source_seq is null or t.legacy_source_seq is null)
							and not exists (select 1 from ` + addressWriters(`t.from_id`) + ` where ` + sameLink + ` and ` + exactly + `))`
	byRows := `t.asserted
						and exists (select 1 from ` + addressWriters(`t.from_id`) + ` where ` + sameLink + ` and not (` + writtenAt + `))
						and coalesce((select bool_and(not ` + writtenBlockReadable(`link_writer.artifact_id`, `link_writer.block_id`, seen, viewer) + `)
							from ` + addressWriters(`t.from_id`) + ` where ` + sameLink + ` and ` + writtenAt + `), false)`
	skipped := `coalesce(` + byEvent + `,
						` + byRows + `)`
	narrow := `t.to_kind = ` + toKind + ` and t.to_id = ` + toID + ` and t.from_kind = '` + BlockNodeKind + `' and not ` + graphstore.FindingIDSQL(`t.from_id`) + `
					and t.kind <> '` + TupleInDocument + `' and t.kind <> '` + graphstore.TuplePartOf + `'
					and not ` + skipped
	return `select newest.kind, newest.from_id, newest.at, newest.legacy_source_seq, link_writer.artifact_id, link_writer.block_id
				from (` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.kind, t.from_id, t.at, t.legacy_source_seq, t.asserted`, narrow) + `) newest
				cross join lateral ` + addressWriters(`newest.from_id`) + `
				where newest.asserted
					and link_writer.kind = newest.kind and link_writer.to_kind = ` + toKind + ` and link_writer.to_id = ` + toID + `
					and (newest.kind = 'mentions' or block_ref_listed(block_pointer_targets(newest.from_id, newest.kind), ` + toID + `))
					and exists (select 1 from graph_nodes live
						where live.kind = '` + BlockNodeKind + `' and live.id = newest.from_id and live.state <> '` + graphstore.StateGone + `' offset 0)`
}

func addressWriters(address string) string {
	return `(select * from block_refs link_writer
					where link_writer.node_kind = '` + BlockNodeKind + `' and link_writer.node_address = ` + address + ` offset 0) link_writer`
}

func readableLinks(toKind, toID, seen string, viewer func() string) string {
	return `select link.kind, link.from_id, link.at, link.seq from (` + blockLinkRows(toKind, toID, seen, viewer) + `) link
			where ` + linkReadable("link", seen, viewer)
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
