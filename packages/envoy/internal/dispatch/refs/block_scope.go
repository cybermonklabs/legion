package refs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// blockScope is the list of blocks a read of some of them answers them as part of, as
// loadBlockNodesIn keeps each block it reads: alone where the list holds one block, read by its
// node id alone, and else documents, the ref_keys beyond those its own ids name that the list's
// ids name, to which it keeps its blocks too.
type blockScope struct {
	alone     bool
	documents []string
}

// blockScopeOf is the scope of a read of ids alone, which loadBlockNodes reads them in.
func blockScopeOf(ids []string) blockScope {
	return blockScope{alone: len(ids) == 1}
}

// readMovedBlocks is, of the blocks of issue's list that the keys blocks name, each that a row of
// document_blocks holds under a document whose ref_key its node id does not name, with that
// ref_key: a block of a document that moved keeps its node id, which names the document's old
// ref_key. Only such a block can be answered otherwise by a read of some of the list's blocks than
// by the whole read, which reads them all: a block whose document's ref_key is its node id's prefix
// is answered by any read that names it (blockNodesAddressed).
//
// It is planned with its values, under QueryExecModeDescribeExec, as the walk's checks are: the
// plan a connection keeps for the statement from its sixth execution reads the array as one of
// unknown length, and on a preview seeded to production's links the first page then took about
// 150 ms more, from 106 to 110 ms under the plans made with the values to 244 to 270 ms.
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

// movedBlocksStatement reads, of the block node ids bound as $1, each that a row of
// document_blocks holds under a document whose ref_key is not the part of the id before its '#',
// with that ref_key.
const movedBlocksStatement = `select x.node_id, a.ref_key from document_blocks x join artifacts a on a.id = x.artifact_id
	where x.node_id = any($1::text[]) and a.ref_key <> split_part(x.node_id, '#', 1)`

// readBlockScope is the scope a read of some of issue's blocks answers them in for the reader: the
// scope the whole read hands loadBlockNodes, taken over the blocks the reader may read
// (readableBlock), where moved holds the list's moved blocks and their documents' ref_keys
// (readMovedBlocks) and keys is every block candidate key of the list, whatever its edge kind, in
// today's order. The whole read hands loadBlockNodes the block ids of every row of its statement:
// one alone, or several kept to the documents their ids name. A read of some of them names its own
// blocks' documents, which are among those, so its scope adds only the moved blocks' ref_keys that
// a row of the statement names. Both are read from the statement restricted to block keys
// (Query.onlyEdges) by the select the count reads them by (blockScopeSelect): the first
// referencedByScopeChecks keys and every key under one of those ref_keys, and every key only where
// the first read finds fewer than two blocks. A block the reader may not read decides no visible
// block's place, though the whole read, whose statement spares a document block's predicate
// (gatedEnd), counts it.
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

// referencedByScopeChecks is how many of a list's block keys readBlockScope reads first, which
// name two blocks wherever a list holds a few blocks that are rows.
const referencedByScopeChecks = 32

// readableScope is blockScopeSelect over the whole read of issue's statement restricted to keys:
// how many blocks of its rows the reader may read, and the ref_key each of them names.
func readableScope(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, issue string, keys []inEdgeKey) (int, []string, error) {
	rows, args, seen, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: issue, onlyEdges: keys})
	if err != nil {
		return 0, nil, err
	}
	var blocks int
	var documents []string
	if err := q.QueryRow(ctx, blockScopeSelect(rows, seen, readerPlaceholder(&args, viewer)), args...).Scan(&blocks, &documents); err != nil {
		return 0, nil, fmt.Errorf("read the scope of %s's blocks for %s: %w", issue, who.ID, err)
	}
	return blocks, documents, nil
}

// readableBlocks is the blocks of ids the reader may read (readableBlock), in their order.
func readableBlocks(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, ids []string) ([]string, error) {
	args := []any{ids, VisibilityArg(who)}
	rule := readableBlock("u.id", "$2", readerPlaceholder(&args, viewer))
	rows, err := q.Query(ctx, `select u.id from unnest($1::text[]) with ordinality as u (id, place) where true`+rule+` order by u.place`, args...)
	if err != nil {
		return nil, fmt.Errorf("read which of %d blocks %s reads: %w", len(ids), who.ID, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// readerPlaceholder binds viewer's access argument into args and answers its placeholder, and
// answers nil for a reader who sees every row, whom no access test reads. A leading
// pgx.QueryExecMode, which edgeRowsStatement puts first for a restricted read, is no parameter.
func readerPlaceholder(args *[]any, viewer model.Viewer) func() string {
	if viewer.All {
		return nil
	}
	*args = append(*args, access.VisibilityArgument(viewer))
	position := len(*args)
	if _, mode := (*args)[0].(pgx.QueryExecMode); mode {
		position--
	}
	placeholder := "$" + strconv.Itoa(position)
	return func() string { return placeholder }
}

// readableBlock is ` and ` the test that the reader may read the block whose node id is id: its own
// visibility shows it to the acting credential whose visibility argument seen names, and no
// document of a project the reader may not read holds it, where viewer answers the placeholder of
// the reader's access argument (nil for a reader who sees every row). A block no document holds
// passes, as no rule withholds it.
func readableBlock(id, seen string, viewer func() string) string {
	rule := loaderVisible(BlockNodeKind, id, seen)
	if viewer != nil {
		rule += ` and not exists (select 1 from document_blocks withheld_block
			join artifacts withheld_document on withheld_document.id = withheld_block.artifact_id
			where withheld_block.node_id = ` + id + ` and not coalesce(` + access.DocumentClause("withheld_document", viewer()) + `, false))`
	}
	return rule
}

// referencedByBlockKeys is the keys of the candidates whose source is a document's block, in
// their order.
func referencedByBlockKeys(candidates []referencedByCandidate) []inEdgeKey {
	var keys []inEdgeKey
	for _, candidate := range candidates {
		if candidate.key.fromKind == BlockNodeKind {
			keys = append(keys, candidate.key)
		}
	}
	return keys
}

// blockScopeSelect is a select, from rows, the whole read's statement, of how many blocks of its
// rows the reader may read (readableBlock), and of the ref_key each of them names: the scope the
// count reads as block_scope, the documents whole, since its test of a block reads no batch of its
// own, and the scope a page reads over the statement restricted to its keys (readableScope). seen
// is the placeholder of who's visibility argument, and viewer answers the reader's access
// argument's (nil for a reader who sees every row).
func blockScopeSelect(rows, seen string, viewer func() string) string {
	return `select count(distinct b.other_id), coalesce(array_agg(distinct split_part(b.other_id, '#', 1)), '{}')
		from (` + rows + `) as b where b.other_kind = '` + BlockNodeKind + `'` + readableBlock("b.other_id", seen, viewer)
}

// referencedByKeyAliases is the candidate source key each key a moved block joins to another is
// filed under (moved: each moved block's node id and the ref_keys it is held under,
// readMovedBlocks). A moved block's candidate key names the old ref_key its node id
// holds, while its resolved node, and so its source, is the document its row is held under, whose
// other candidates have the key of the document's ref_key: the walk completes a source by the keys
// of the rows it found of it (complete), so both keys must be one for it to check every candidate
// of the source. Each set of keys so joined is filed under the least of them.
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
