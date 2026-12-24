package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type blockScope struct {
	alone     bool
	documents []string
	reader    model.Viewer
}

func blockScopeOf(ids []string) blockScope {
	return blockScope{alone: len(ids) == 1}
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
	scope := &blockScope{alone: blocks == 1, reader: viewer}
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
	rows, args, seen, err := edgeRowsStatement(who, query)
	if err != nil {
		return 0, nil, err
	}
	statement := blockScopeSelect(rows, seen, readerArgument(binder(&args), viewer))
	var blocks int
	var documents []string
	if err := q.QueryRow(ctx, statement, plannedWithValues(args)...).Scan(&blocks, &documents); err != nil {
		return 0, nil, fmt.Errorf("read the scope of %s's blocks for %s: %w", issue, who.ID, err)
	}
	return blocks, documents, nil
}

func readableBlocks(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, ids []string) ([]string, error) {
	args := []any{ids, VisibilityArg(who)}
	rule := readableBlock("u.id", "$2", readerArgument(binder(&args), viewer))
	rows, err := q.Query(ctx, `select u.id from unnest($1::text[]) with ordinality as u (id, place) where true`+rule+` order by u.place`, args...)
	if err != nil {
		return nil, fmt.Errorf("read which of %d blocks %s reads: %w", len(ids), who.ID, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func readableBlock(id, seen string, viewer func() string) string {
	return loaderVisible(BlockNodeKind, id, seen) + ` and ` + blockHoldersReadable(id, seen, viewer, `true`,
		`not exists (select 1 from artifacts named_document where named_document.ref_key = split_part(`+id+`, '#', 1)
			and not coalesce(`+documentReadable("named_document", seen, viewer)+`, false))`)
}

func blockHoldersReadable(id, seen string, viewer func() string, held, unheld string) string {
	return `coalesce((select case when count(*) = 0 then ` + unheld + `
			else bool_and(coalesce(` + documentReadable("holding_document", seen, viewer) + `, false)) and bool_or(` + held + `) end
		from document_blocks holding_block join artifacts holding_document on holding_document.id = holding_block.artifact_id
		where holding_block.node_id = ` + id + `), false)`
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

func blockScopeSelect(rows, seen string, viewer func() string) string {
	return `select count(distinct b.other_id), coalesce(array_agg(distinct split_part(b.other_id, '#', 1)), '{}')
		from (` + rows + `) as b where b.other_kind = '` + BlockNodeKind + `'` + readableBlock("b.other_id", seen, viewer)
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
