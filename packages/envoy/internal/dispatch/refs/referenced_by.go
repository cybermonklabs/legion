package refs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The Referenced by list of an issue, one page at a time.
//
// Today's whole read of an issue's links is refs.Edges for Query{Direction: "in", Kind: "issue"},
// newest first (readEdgeRows' order: created_at desc, then kind, the source's kind and its id).
// The web draws a surface's list of it: the edges drawsEdge draws (packages/dispatch/web/src/
// features/refs/referenced-by-kinds.ts) and, on the new issue page, none of the issue's own
// conversation (listedEdges, ReferencedBy.tsx), grouped by source (groupBySource, ReferencedBy.tsx;
// edgesBySource and sourceKey, referenced-by-keys.ts), each source in the place of its newest
// listed row and its rows in today's order. A page is offset and limit over that flattened
// sequence.
//
// A page reads the issue's candidate links first, in one statement over the tables of every arm of
// graph_edges that can point at an issue, each read through its own index of targets, with none
// of the tests a row of the view or of the whole read makes of the source but which tuples assert
// (referencedByCandidateArms), each candidate with a source key of its own made from its ids
// (referencedByCandidateKey). It then checks candidates a batch at a time, in today's order,
// through the whole read's own statement restricted to them and to the reader's access rule
// (Query.onlyEdges, Query.viewer), resolves them as the whole read resolves them (resolveEdges),
// keeps the rows the surface lists, and places each source where its first listed row stands. A
// placed source's other candidates are found by their candidate key and checked too, so its rows
// and its count of citing nodes are whole wherever its links stand in time; the key of the
// resolved node (referencedBySourceKey) decides the grouping. The walk stops as soon as the page's
// rows and whether a row follows them are decided, so the first page checks and resolves the
// candidates of its own sources and a batch beyond, not the issue's every link.
//
// The count of a surface's list is one statement (ReferencedByCount): the whole read's own
// statement, held to the same access rule, counting the rows the surface lists, each decided from
// the row's kind and its source's kind and id (countedRows), so it reads no candidate and resolves
// no node.

// ReferencedBySurface is one of the two surfaces that draw an issue's Referenced by list.
type ReferencedBySurface string

const (
	// ReferencedByHeader is today's issue page's list, listedEdges(edges, ref, false).
	ReferencedByHeader ReferencedBySurface = "header"
	// ReferencedByDetails is the new issue page's list, listedEdges(edges, ref, true), which
	// also leaves out each row whose citing item is an ask, a comment or a message of the issue.
	ReferencedByDetails ReferencedBySurface = "details"
)

// ReferencedByQuery names an issue's list on one surface, read as the page that sends it draws
// it, for one reader.
type ReferencedByQuery struct {
	// Issue is the issue's key.
	Issue   string
	Surface ReferencedBySurface
	// EdgeKinds are the edge kinds the page draws, and NodeKinds the citing node kinds it draws;
	// an edge of any other kind, or whose node is of another kind, is no row.
	EdgeKinds, NodeKinds []string
	// Viewer is what the reader reads of the projects and the conversations (access.Resolve): a
	// row whose source belongs to one it may not read is no row of the list, of its count or of
	// its footnoted documents (sourceReadable). Its zero value reads no project.
	Viewer model.Viewer
	// Origins are the server's origins, which each row's excerpt is cut around (Query.Origins).
	Origins text.Origins
}

// ReferencedBySource is a source a page holds rows of: its key, by sourceKey's rule
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts, referencedBySourceKey), and
// how many distinct citing nodes (kind and id) all of its listed rows name, the page's and the
// rest.
type ReferencedBySource struct {
	Key   string
	Nodes int
}

// ReferencedByPage is one page of a surface's list.
type ReferencedByPage struct {
	// Node is the issue, as Node answers it for the reader; its zero value where ReferencedByIssue
	// finds none, and the page then holds no row.
	Node model.GraphNode
	// Edges are the page's rows in the surface's order, each exactly as refs.Edges answers it.
	Edges []Edge
	// Sources are the sources the page holds rows of, in the order of their first row on it.
	Sources []ReferencedBySource
	// More says the surface's list holds a row after this page.
	More bool
}

// ReferencedByIssue is query's issue as Node reads it for who, and whether the list has one to
// read: false for an issue that does not exist, that who may not see, or of a project the reader
// may not read (query.Viewer), each answered alike, as the whole read answers an issue that does
// not exist.
func ReferencedByIssue(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery) (model.GraphNode, bool, error) {
	node, found, err := Node(ctx, q, who, "issue", query.Issue, true)
	if err != nil || !found || !(query.Viewer.All || slices.Contains(query.Viewer.Sees, node.Project)) {
		return model.GraphNode{}, false, err
	}
	return node, true, nil
}

// ReferencedByRows is the page of limit rows at offset of the surface's list of query's issue,
// for who. A surface that is neither ReferencedByHeader nor ReferencedByDetails, a query that
// names no issue, a negative offset and a limit below one are refused. The issue is read first
// (ReferencedByIssue), and an issue the list has none of answers a page with no node and no row
// having read none of its links.
func ReferencedByRows(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery, offset, limit int) (ReferencedByPage, error) {
	if offset < 0 || limit < 1 {
		return ReferencedByPage{}, fmt.Errorf("read the referenced by rows of %s: offset %d and limit %d must be at least 0 and 1", query.Issue, offset, limit)
	}
	if err := query.valid(); err != nil {
		return ReferencedByPage{}, err
	}
	page := ReferencedByPage{Edges: []Edge{}, Sources: []ReferencedBySource{}}
	node, found, err := ReferencedByIssue(ctx, q, who, query)
	if err != nil || !found {
		return page, err
	}
	page.Node = node
	walk, err := newReferencedByWalk(ctx, q, who, query)
	if err != nil {
		return ReferencedByPage{}, err
	}
	// The page ends at end, and one row past it decides whether a row follows it.
	end, need := math.MaxInt, math.MaxInt
	if offset < math.MaxInt-limit {
		end, need = offset+limit, offset+limit+1
	}
	sources, err := walk.place(need)
	if err != nil {
		return ReferencedByPage{}, err
	}
	at := 0
	for _, source := range sources {
		for _, edge := range source.edges {
			switch {
			case at >= end:
				page.More = true
			case at >= offset:
				page.Edges = append(page.Edges, edge)
				if len(page.Sources) == 0 || page.Sources[len(page.Sources)-1].Key != source.key {
					page.Sources = append(page.Sources, ReferencedBySource{Key: source.key, Nodes: source.nodes})
				}
			}
			at++
		}
	}
	return page, nil
}

// ReferencedByCount is how many rows the surface's list of query's issue holds for who: the rows
// its pages hold joined, for an issue ReferencedByIssue finds. It neither reads nor tests the issue
// itself, so a caller tests it first (ReferencedByIssue); for an issue it does not find, the count
// is of rows no page holds. It is one statement, which reads no node (referencedByCountStatement):
// the rows of the whole read's own statement that the surface lists, held to the reader's access
// rule, counted, each decided from the row's kind and its source's kind and id where a page
// decides it from the node the row resolves to (resolveEdges, ReferencedByQuery.lists). Every row
// of that statement is a candidate of the walk the pages take
// (TestEveryArmThatPointsAtAnIssueFeedsTheReferencedByCandidates), so the count reads no
// candidates; TestReferencedByCountIsTheRowsItsPagesHold holds it to the pages joined.
//
// q is a pool or one connection, and a transaction is refused: the count reads in a read-only
// transaction of its own, whose rollback would end the caller's, and which opens, sets its plan,
// counts and rolls back in one pipeline (BatchSender), one round trip on a connection that has the
// statement prepared and two on its first count, where pgx prepares it. A count that fails leaves
// its connection in its failed transaction, since the pipeline skips the rollback after a failed
// statement: the pool closes such a connection as it takes it back, and a caller that passes one
// connection rolls it back. The statement is pgx's cached one, planned once for each connection
// under force_generic_plan and read again under that plan until an analyze invalidates it.
// Planning it with its values took 25 of the count's 133 ms on every request on a preview seeded
// to production's links, for a plan no better: the issue's id is read behind `(select $1::text)`
// in either plan, and the generic plan of this statement held after each of 8 analyzes there.
func ReferencedByCount(ctx context.Context, q BatchSender, who model.Actor, query ReferencedByQuery) (int, error) {
	if _, ok := q.(pgx.Tx); ok {
		return 0, fmt.Errorf("count the referenced by rows of %s: the count reads in a transaction of its own, and was passed one", query.Issue)
	}
	if err := query.valid(); err != nil {
		return 0, err
	}
	statement, args, err := referencedByCountStatement(who, query)
	if err != nil {
		return 0, err
	}
	var count int
	batch := &pgx.Batch{}
	store.QueueExec(batch, "begin the count's read", "begin transaction read only")
	store.QueueExec(batch, "turn jit off for the count", "set local jit = off")
	store.QueueExec(batch, "plan the count generically", "set local plan_cache_mode = force_generic_plan")
	batch.Queue(statement, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&count); err != nil {
			return fmt.Errorf("count the referenced by rows of %s: %w", query.Issue, err)
		}
		return nil
	})
	store.QueueExec(batch, "end the count's read", "rollback")
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	return count, nil
}

// referencedByCountStatement is ReferencedByCount's statement and its arguments: a count of the
// rows of the whole read's own statement (edgeRowsStatement for Query{Direction: "in", Kind:
// "issue", ID: query.Issue}, with every arm and predicate it binds) that the surface lists
// (countedRows.condition). It binds no access rule of the rows' own (Query.viewer): each counted
// kind's test holds the row's source to it, over the row the test reads. It names the scope the
// whole read answers its blocks in as block_scope (blockScopeSelect), which a block's test reads
// only for a block of a document that moved (referencedByBlockTest).
func referencedByCountStatement(who model.Actor, query ReferencedByQuery) (string, []any, error) {
	rows, args, seen, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue})
	if err != nil {
		return "", nil, err
	}
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	// viewer is the placeholder of the reader's access argument, bound where a test first names it.
	var viewer func() string
	if !query.Viewer.All {
		placeholder := ""
		viewer = func() string {
			if placeholder == "" {
				placeholder = bind(access.VisibilityArgument(query.Viewer))
			}
			return placeholder
		}
	}
	// The statement is built before args is read: condition appends to args through bind.
	statement := `with block_scope (alone, documents) as (` + blockScopeSelect(rows) + `)
		select count(*) from (` + rows + `) as e where ` + query.counted().condition(bind, seen, viewer)
	return statement, args, nil
}

// BatchSender sends a batch of statements in one pipeline on one connection: a store.Pool, which
// sends it on a pooled connection, or one connection of its own. A pgx.Tx sends one too, and
// ReferencedByCount refuses it.
type BatchSender interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// ReferencedByFootnoteDocuments is the uuids of the first max documents, in today's order, among
// the edges of the issue's whole read (refs.Edges for Query{Direction: "in", Kind: "issue", ID:
// query.Issue}: every kind, whatever the surface and the kinds the page draws) held to the
// reader's access rule (Query.viewer), whose excerpt is cut from a document's block and calls a
// footnote (FootnotedDocumentBlock): a block node whose parent is a document, and a document's own
// mention whose stored excerpt (SetDocumentMentionExcerpts) names a block. These are the documents
// today's whole read gives footnotes to (api's readGraphFootnotes and footnoteDocumentsMax), each
// counted at the first such edge of it, but for a document of a source the reader may not read,
// which takes no place. It reads only the candidates whose stored excerpt calls a footnote
// (footnoteCandidatesStatement), checks them as a page's rows are checked, its blocks answered as
// the whole read answers them (referencedByMovedBlocks), and stops at max documents.
func ReferencedByFootnoteDocuments(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery, max int) ([]string, error) {
	documents := []string{}
	if max < 1 {
		return documents, nil
	}
	if query.Issue == "" {
		return nil, errors.New("read the footnote documents of an issue: no issue named")
	}
	candidates, err := readReferencedByCandidates(ctx, q, footnoteCandidatesStatement, query.Issue)
	if err != nil {
		return nil, err
	}
	var blocks []string
	for _, candidate := range candidates {
		if candidate.key.fromKind == BlockNodeKind {
			blocks = append(blocks, candidate.key.fromID)
		}
	}
	scope, _, err := referencedByMovedBlocks(ctx, q, who, query.Issue, blocks)
	if err != nil {
		return nil, err
	}
	whole := Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue}
	batch := referencedByFirstChecks
	for start := 0; start < len(candidates) && len(documents) < max; {
		end := min(start+batch, len(candidates))
		only := make([]inEdgeKey, 0, end-start)
		for _, candidate := range candidates[start:end] {
			only = append(only, candidate.key)
		}
		start, batch = end, min(2*batch, referencedByMostChecks)
		checked := whole
		checked.onlyEdges, checked.viewer, checked.blocks = only, &query.Viewer, scope
		edges, err := Edges(ctx, q, who, checked)
		if err != nil {
			return nil, err
		}
		if err := SetDocumentMentionExcerpts(ctx, q, who, whole, edges); err != nil {
			return nil, err
		}
		for _, edge := range edges {
			if block, ok := FootnotedDocumentBlock(edge.GraphEdge); ok && !slices.Contains(documents, block.ArtifactID) && len(documents) < max {
				documents = append(documents, block.ArtifactID)
			}
		}
	}
	return documents, nil
}

// referencedByMovedBlocks is, for a read of issue's list that names the blocks ids of it, the scope
// it answers its blocks in, which is the whole read's (readBlockScope), and the ref_keys each
// block of ids is held under that its node id does not name (movedBlocksStatement): a block of a
// document that moved keeps its node id, which names the document's old ref_key. It is nil and
// none where no block of ids is so held, the read answering each block as the whole read does in
// its own scope: a block whose document's ref_key is its node id's prefix is answered in any
// scope that names it (blockNodesAddressed), so only a moved block can be answered otherwise. The
// scope is read only then, since it reads every block row of the whole read's statement.
func referencedByMovedBlocks(ctx context.Context, q store.Queryer, who model.Actor, issue string, ids []string) (*blockScope, map[string][]string, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	rows, err := q.Query(ctx, movedBlocksStatement, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("read the moved blocks of %s's list: %w", issue, err)
	}
	moved := map[string][]string{}
	for rows.Next() {
		var id, refKey string
		if err := rows.Scan(&id, &refKey); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan a moved block of %s's list: %w", issue, err)
		}
		moved[id] = append(moved[id], refKey)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the moved blocks of %s's list: %w", issue, err)
	}
	if len(moved) == 0 {
		return nil, nil, nil
	}
	scope, err := readBlockScope(ctx, q, who, issue)
	if err != nil {
		return nil, nil, err
	}
	return &scope, moved, nil
}

// movedBlocksStatement reads, of the block node ids bound as $1, each that a row of
// document_blocks holds under a document whose ref_key is not the part of the id before its '#',
// with that ref_key.
const movedBlocksStatement = `select x.node_id, a.ref_key from document_blocks x join artifacts a on a.id = x.artifact_id
	where x.node_id = any($1::text[]) and a.ref_key <> split_part(x.node_id, '#', 1)`

// readBlockScope is the scope the whole read of issue's list answers its blocks in, for who: the
// blocks of its statement's rows, whatever their edge kind, as resolveNodes hands them to
// loadBlockNodes in one call. A block the reader may not see is one of them: the statement spares
// a document block's predicate (gatedEnd), and the loader leaves the block out.
func readBlockScope(ctx context.Context, q store.Queryer, who model.Actor, issue string) (blockScope, error) {
	rows, args, _, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: issue})
	if err != nil {
		return blockScope{}, err
	}
	var scope blockScope
	if err := q.QueryRow(ctx, blockScopeSelect(rows), args...).Scan(&scope.alone, &scope.documents); err != nil {
		return blockScope{}, fmt.Errorf("read the blocks of %s's list: %w", issue, err)
	}
	return scope, nil
}

// blockScopeSelect is a select of the blockScope of rows, the whole read's statement: whether
// its rows name one block, and the ref_key each block they name names (blockDocuments).
func blockScopeSelect(rows string) string {
	return `select count(distinct b.other_id) = 1, coalesce(array_agg(distinct split_part(b.other_id, '#', 1)), '{}')
		from (` + rows + `) as b where b.other_kind = '` + BlockNodeKind + `'`
}

// referencedByFirstChecks is how many candidates the walk's first batch checks at the least, and
// referencedByMostChecks how many one batch checks at the most. The first batch of a page checks
// as many candidates as the page and the row after it hold, and each later batch of the walk in
// today's order twice as many as the one before it.
const (
	referencedByFirstChecks = 32
	referencedByMostChecks  = 1000
)

// candidatesStatement reads every candidate link of an issue, bound as $1, in readEdgeRows'
// order, so a candidate stands where its row would: each with its kind, its source's kind and id,
// and the ref_key of a document that is its source (empty for any other), which its candidate
// source key is made of (referencedByCandidateKey).
var candidatesStatement = referencedByCandidatesStatement(func(referencedByArm) (string, bool) { return "", true })

// footnoteCandidatesStatement reads, of the candidates candidatesStatement reads, those whose
// stored excerpt calls a footnote (`[^`): a document's block whose excerpt does, and a document's
// own mention whose stored excerpt, which names a block, does (StoredExcerptsOf). No other arm's
// candidate is read: an item's block is no document's, and a document attached to the issue is
// listed by its name.
var footnoteCandidatesStatement = referencedByCandidatesStatement(func(arm referencedByArm) (string, bool) {
	block := `exists (select 1 from document_blocks d where d.node_id = ` + arm.fromID + ` and strpos(d.excerpt, '[^') > 0)`
	switch arm.literalKind {
	case BlockNodeKind:
		return block, true
	case "":
		return `case ` + arm.fromKind + ` when '` + BlockNodeKind + `' then ` + block + ` when 'artifact' then ` + arm.kind + ` = 'mentions' and exists (
			select 1 from refs x where x.from_kind = 'artifact' and x.from_id = ` + arm.fromID + ` and x.to_kind = 'issue' and x.to_id = $1
			and x.excerpt_version is not null and x.excerpt_block_id <> '' and strpos(x.excerpt_text, '[^') > 0) else false end`, true
	}
	return "", false
})

// referencedByArm is one arm of the candidate read as a narrower read tests it: the SQL of its
// edge kind, its source's kind and its source's id, and the source kind it states as a literal,
// "" where the kind is a column of its table.
type referencedByArm struct {
	kind, fromKind, fromID, literalKind string
}

// referencedByCandidatesStatement is the candidate read over every arm of graph_edges that can
// point at an issue (referencedByCandidateArms), each arm narrowed by what test answers for it and
// left out where test says it reads nothing, in readEdgeRows' order.
func referencedByCandidatesStatement(test func(referencedByArm) (string, bool)) string {
	return `select kind, from_kind, from_id, ref_key from (` + strings.Join(referencedByCandidateArms(test), `
		union all
		`) + `) as c (kind, from_kind, from_id, created_at, ref_key)
		order by created_at desc, kind, from_kind, from_id`
}

// referencedByCandidateArms is a select of each arm of graph_edges that can point at an issue, the
// one bound as $1: the structural arms backlinkArms declares for an issue, the arms of the tables
// mentionBacklinkArms reads, whose kinds are columns, and the store's own tuples into the issue,
// which the view's tuple arm answers out of a document's block (its class block_ref) and out of
// any other node of the store (its class store, an arm of backlinkArms with storedFrom among
// them), and its arm beside that one out of a finding of a lens, as lens_block. Each selects its
// candidate's kind, source kind and source id as the view names them, its time as the view dates
// it, and a source document's ref_key, and reads its table by its index of targets, as the count's
// arm does. None makes a test of its row that the view's arm or the whole read makes of the source
// - whether the source's block is current, whether a typed pointer is listed, whether the tuple's
// projection row carries it and its node stands, whether a block of the source holds the link,
// whether the reader may see or read the source - since each candidate is checked through the
// whole read's own statement before it is a row. Nor do the tuple arms read which tuple of a
// relation is the store's current one (currentTuple): each reads every tuple that asserts a link.
// The view dates a link by the newest tuple of its relation and keeps it only while that one
// asserts, and a relation's tuples are written in the order of their times, so the first candidate
// of a key in today's order, which is the one the walk keeps (readReferencedByCandidates), stands
// where the view's row does, and a key whose newest tuple retracts it is a candidate its check
// refuses. Measured on a seed of 8,160 links into an issue, 3,240 of them tuples, the
// current-tuple probe made the planner read all of the issue's tuples once for each tuple
// (graph_tuples_as_of_in by to_kind, to_id and kind): 3.15 s, against about 1 ms for the read of
// the tuples themselves.
func referencedByCandidateArms(test func(referencedByArm) (string, bool)) []string {
	var arms []string
	add := func(arm referencedByArm, at, refKey, from, where string) {
		condition, read := test(arm)
		if !read {
			return
		}
		if condition != "" {
			where += ` and ` + condition
		}
		arms = append(arms, `select `+arm.kind+`, `+arm.fromKind+`, `+arm.fromID+`, `+at+`, `+refKey+` from `+from+` where `+where)
	}
	for _, structural := range backlinkArms["issue"] {
		if len(structural.storedFrom) > 0 {
			// An arm of the store alone is the store's tuples, which the store's arm below reads.
			continue
		}
		// Each arm reads one table, which its from names and aliases, dated as the view dates it,
		// by that table's created_at; the view names a document at the from side of an edge by
		// its uuid, where the arm's own fromID is its ref_key.
		alias := structural.from[strings.LastIndexByte(structural.from, ' ')+1:]
		fromID, refKey := structural.fromID, `''`
		if structural.fromKind == "artifact" {
			fromID, refKey = alias+`.id::text`, structural.fromID
		}
		where := structural.toID + ` = $1`
		if structural.where != "" {
			where = structural.where + ` and ` + where
		}
		add(referencedByArm{kind: `'` + structural.kind + `'`, fromKind: `'` + structural.fromKind + `'`, fromID: fromID, literalKind: structural.fromKind},
			alias+`.created_at`, refKey, structural.from, where)
	}
	add(referencedByArm{kind: `r.kind`, fromKind: `r.from_kind`, fromID: `r.from_id`},
		`r.created_at`, `coalesce(case when r.from_kind = 'artifact' then `+artifactStoreAddress(`r.from_id`)+` end, '')`,
		`refs r`, `r.to_kind = 'issue' and r.to_id = $1`)
	add(referencedByArm{kind: `r.kind`, fromKind: `'` + BlockNodeKind + `'`, fromID: `r.from_node`, literalKind: BlockNodeKind},
		`r.created_at`, `''`, `block_refs r`, `r.to_kind = 'issue' and r.to_id = $1 and `+rowNamesNoNode(`r.node_kind`))
	add(referencedByArm{kind: `r.kind`, fromKind: `'` + BlockNodeKind + `'`, fromID: `r.from_id`, literalKind: BlockNodeKind},
		`r.at`, `''`, `graph_tuples r`, `r.to_kind = 'issue' and r.to_id = $1 and r.from_kind = '`+BlockNodeKind+`'
			and not `+graphstore.FindingIDSQL(`r.from_id`)+` and r.kind <> '`+TupleInDocument+`' and r.kind <> '`+graphstore.TuplePartOf+`' and r.asserted`)
	// Every other source's tuples into the issue, its id as the from side names it (edgeFrom)
	// and its kind as the view addresses it: a finding of a lens, a block of the store whose id
	// names its lens, as lens_block.
	add(referencedByArm{kind: `r.kind`, fromKind: graphstore.AddressKindSQL(`r.from_kind`, `r.from_id`), fromID: edgeFrom("r")},
		`r.at`, `''`, `graph_tuples r`, `r.to_kind = 'issue' and r.to_id = $1
			and (r.from_kind <> '`+BlockNodeKind+`' or `+graphstore.FindingIDSQL(`r.from_id`)+`) and r.asserted`)
	for _, item := range itemKinds {
		tables, _ := item.tables()
		add(referencedByArm{kind: `r.kind`, fromKind: `'` + item.BlockKind() + `'`, fromID: `r.from_node`, literalKind: item.BlockKind()},
			`r.created_at`, `''`, tables.refs+` r`, `r.to_kind = 'issue' and r.to_id = $1`)
	}
	return arms
}

// referencedByCandidate is one candidate link of an issue: its key and its candidate source key.
type referencedByCandidate struct {
	key    inEdgeKey
	source string
}

// readReferencedByCandidates reads the candidates statement answers for issue, each key once, at
// the place of its first row.
func readReferencedByCandidates(ctx context.Context, q store.Queryer, statement, issue string) ([]referencedByCandidate, error) {
	rows, err := q.Query(ctx, statement, issue)
	if err != nil {
		return nil, fmt.Errorf("read the candidate links of %s: %w", issue, err)
	}
	defer rows.Close()
	candidates := []referencedByCandidate{}
	seen := map[inEdgeKey]bool{}
	for rows.Next() {
		var key inEdgeKey
		var refKey string
		if err := rows.Scan(&key.kind, &key.fromKind, &key.fromID, &refKey); err != nil {
			return nil, fmt.Errorf("scan a candidate link of %s: %w", issue, err)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, referencedByCandidate{key: key, source: referencedByCandidateKey(key.fromKind, key.fromID, refKey)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the candidate links of %s: %w", issue, err)
	}
	return candidates, nil
}

// referencedByCandidateKey is a candidate's own source key, made from its ids without resolving
// it: the ref_key of a document, whether the document is the source (refKey) or a block of it is
// (its node id before `#`); the item of a block of an ask, a comment or a message, as the item's
// own link names it; else the source's kind and id. Two candidates share it where their resolved
// nodes share a source (referencedBySourceKey), which TestReferencedBySourceKeysAreTheDrawnGroups
// holds for each shape of link production's read answered; where they do not, the walk checks a
// candidate it did not need, and the resolved key still decides the grouping.
func referencedByCandidateKey(fromKind, fromID, refKey string) string {
	switch fromKind {
	case "artifact":
		if refKey != "" {
			return "artifact:" + refKey
		}
	case BlockNodeKind:
		if document, _, found := strings.Cut(fromID, "#"); found {
			return "artifact:" + document
		}
	default:
		if kind, item, _, ok := ParseItemBlockNode(fromID); ok && kind.BlockKind() == fromKind {
			return string(kind) + ":" + item
		}
	}
	return fromKind + ":" + fromID
}

// referencedBySourceKey is sourceKey's key of a row's citing node
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts): its document, else the
// reference of the ask, comment or message a block of one belongs to (referencedByBlockItem), else
// its own reference, else its kind and id. An empty field is one the node's JSON leaves out, which
// the web's `??` reads past.
func referencedBySourceKey(node model.GraphNode) string {
	if node.Document != "" {
		return node.Document
	}
	if item := referencedByBlockItem(node); item != nil && item.Ref != "" {
		return item.Ref
	}
	if node.Ref != "" {
		return node.Ref
	}
	return node.Kind + ":" + node.ID
}

// referencedByBlockItem is blockItem
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts): the ask, comment or message
// a block node that names no document belongs to, its parent, else nil.
func referencedByBlockItem(node model.GraphNode) *model.NodeParent {
	if node.Kind == BlockNodeKind && node.Document == "" && node.Parent != nil && slices.Contains(itemKinds, ItemKind(node.Parent.Kind)) {
		return node.Parent
	}
	return nil
}

// lists is whether the surface's list draws edge: drawsEdge for the page's kinds
// (packages/dispatch/web/src/features/refs/referenced-by-kinds.ts), and on the new page
// listedEdges' rule (ReferencedBy.tsx; citesFromIssueConversation, referenced-by-keys.ts) that
// a row whose citing item, the node or the ask, comment or message a block of one belongs to, is
// an ask, a comment or a message of the issue itself is none.
func (query ReferencedByQuery) lists(edge model.GraphEdge) bool {
	if !slices.Contains(query.EdgeKinds, edge.Kind) || !slices.Contains(query.NodeKinds, edge.Node.Kind) {
		return false
	}
	if query.Surface != ReferencedByDetails {
		return true
	}
	item := edge.Node.Kind
	if parent := referencedByBlockItem(edge.Node); parent != nil {
		item = parent.Kind
	}
	return !slices.Contains(itemKinds, ItemKind(item)) || edge.Node.IssueKey == nil || *edge.Node.IssueKey != query.Issue
}

// resolvedNodeKind is the kind of node a source of kind fromKind resolves to: a block of an ask,
// a comment or a message resolves to a block, as a document's does (nodeRegistry), and every other
// kind to itself.
func resolvedNodeKind(fromKind string) string {
	for _, item := range itemKinds {
		if item.BlockKind() == fromKind {
			return BlockNodeKind
		}
	}
	return fromKind
}

// countedRows is what ReferencedByCount keeps a row of the whole read's statement by
// (referencedByCountStatement): that the surface lists it (ReferencedByQuery.lists), decided from
// the row's kind and its source's kind and id, where a page decides it from the node the row
// resolves to.
type countedRows struct {
	// edgeKinds are the edge kinds the page draws.
	edgeKinds []string
	// sourceKinds are the source kinds the registry resolves into a node of a kind the page draws
	// (resolvedNodeKind), each tested by its loader's conditions (nodeKind.countTest).
	sourceKinds []string
	// ownIssue is, on the new page, the issue whose own asks, comments and messages, and their
	// blocks, the list leaves out; "" on today's page.
	ownIssue string
}

// counted is the countedRows of query's surface.
func (query ReferencedByQuery) counted() *countedRows {
	counted := &countedRows{edgeKinds: query.EdgeKinds}
	for _, kind := range nodeKinds {
		if slices.Contains(query.NodeKinds, resolvedNodeKind(kind)) {
			counted.sourceKinds = append(counted.sourceKinds, kind)
		}
	}
	if query.Surface == ReferencedByDetails {
		counted.ownIssue = query.Issue
	}
	return counted
}

// condition is the SQL of what c keeps, over the row's kind and its source's kind and id (e.kind,
// e.other_kind, e.other_id), each value it needs bound through bind, which answers the value's
// placeholder, and the acting credential the statement binds at seen. The row's kind is one the
// page draws, and its source's kind one of c.sourceKinds, each written into the statement as a
// literal, so an arm of graph_edges whose own literal source kind is none of them reads nothing;
// and that kind's loader answers a node for the row's source, on the new page one that is, or
// belongs to, no ask, comment or message of the issue itself. viewer, where it is not nil, answers
// the placeholder of the reader's access argument, and each kind's test then also holds the
// source to the access rule (nodeKind.access), reading the source's row once for both where its
// test reads that row.
func (c *countedRows) condition(bind func(value any) string, seen string, viewer func() string) string {
	var tested []string
	for _, kind := range c.sourceKinds {
		if nodeRegistry[kind].countTest != nil {
			tested = append(tested, kind)
		}
	}
	if len(tested) == 0 {
		return `false`
	}
	// The issue's key is bound where a test names it, and only there: Postgres refuses a statement
	// with a parameter it does not read, whose type it cannot tell.
	issue := ""
	own := func() string {
		if c.ownIssue != "" && issue == "" {
			issue = bind(c.ownIssue)
		}
		return issue
	}
	var condition strings.Builder
	condition.WriteString(`e.kind = any(` + bind(c.edgeKinds) + `) and case e.other_kind`)
	for _, kind := range tested {
		condition.WriteString(`
			when '` + kind + `' then ` + nodeRegistry[kind].countTest(own, seen, viewer))
	}
	condition.WriteString(`
			else false end`)
	return condition.String()
}

// referencedByWalk is one walk of a surface's list: the issue's candidates and what checking
// them has found.
type referencedByWalk struct {
	ctx        context.Context
	q          store.Queryer
	who        model.Actor
	query      ReferencedByQuery
	candidates []referencedByCandidate
	// ofCandidateKey is the places in candidates of the candidates of each candidate source key,
	// in today's order.
	ofCandidateKey map[string][]int
	// checked says which candidates have been checked, and rows holds each checked one's rows
	// the surface lists, each with its resolved source key.
	checked []bool
	rows    [][]referencedByRow
	// ofSource is the places of the checked candidates with rows of each resolved source key.
	ofSource map[string][]int
	// blocks is the scope each check answers its blocks in (Query.blocks): the whole read's where a
	// block among the candidates is of a document that moved, and else nil (referencedByMovedBlocks).
	blocks *blockScope
}

// referencedByRow is one listed row and its source key.
type referencedByRow struct {
	edge   Edge
	source string
}

// placedSource is a source the walk has placed: its key, all of its listed rows in today's order,
// and the count of distinct citing nodes they name.
type placedSource struct {
	key   string
	edges []Edge
	nodes int
}

// valid refuses a query whose surface is neither ReferencedByHeader nor ReferencedByDetails, and
// one that names no issue.
func (query ReferencedByQuery) valid() error {
	if query.Surface != ReferencedByHeader && query.Surface != ReferencedByDetails {
		return fmt.Errorf("read the referenced by list of %s: surface %q is neither %q nor %q", query.Issue, query.Surface, ReferencedByHeader, ReferencedByDetails)
	}
	if query.Issue == "" {
		return errors.New("read the referenced by list of an issue: no issue named")
	}
	return nil
}

func newReferencedByWalk(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery) (*referencedByWalk, error) {
	candidates, err := readReferencedByCandidates(ctx, q, candidatesStatement, query.Issue)
	if err != nil {
		return nil, err
	}
	walk := &referencedByWalk{
		ctx: ctx, q: q, who: who, query: query, candidates: candidates,
		ofCandidateKey: map[string][]int{},
		checked:        make([]bool, len(candidates)),
		rows:           make([][]referencedByRow, len(candidates)),
		ofSource:       map[string][]int{},
	}
	drawnSourceKinds := map[string]bool{}
	for _, kind := range query.counted().sourceKinds {
		drawnSourceKinds[kind] = true
	}
	var blocks []string
	for at, candidate := range candidates {
		// A candidate of a kind the page does not draw, or of a source kind this build resolves
		// no node of, is no row: it is checked as it stands, with no read.
		if !slices.Contains(query.EdgeKinds, candidate.key.kind) || !drawnSourceKinds[candidate.key.fromKind] {
			walk.checked[at] = true
			continue
		}
		if candidate.key.fromKind == BlockNodeKind {
			blocks = append(blocks, candidate.key.fromID)
		}
	}
	scope, moved, err := referencedByMovedBlocks(ctx, q, who, query.Issue, blocks)
	if err != nil {
		return nil, err
	}
	walk.blocks = scope
	aliases := referencedByKeyAliases(moved)
	for at := range candidates {
		if walk.checked[at] {
			continue
		}
		if alias, found := aliases[candidates[at].source]; found {
			candidates[at].source = alias
		}
		walk.ofCandidateKey[candidates[at].source] = append(walk.ofCandidateKey[candidates[at].source], at)
	}
	return walk, nil
}

// referencedByKeyAliases is the candidate source key each key a moved block joins to another is
// filed under (moved: each moved block's node id and the ref_keys it is held under,
// referencedByMovedBlocks). A moved block's candidate key names the old ref_key its node id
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

// place places the list's sources in order, each with all of its rows, until they hold need rows
// or the candidates end, and answers them. It checks the candidates in today's order a batch at a
// time; each source whose first listed row the checked candidates hold, before any candidate not
// checked yet, is placed there, and its other candidates are checked (complete), several sources
// at once where each of them is needed whatever the ones before it hold.
func (w *referencedByWalk) place(need int) ([]placedSource, error) {
	placed := []placedSource{}
	seen := map[string]bool{}
	total, next := 0, 0
	batch := min(max(need, referencedByFirstChecks), referencedByMostChecks)
	for total < need && next < len(w.candidates) {
		if err := w.checkFrom(next, batch); err != nil {
			return nil, err
		}
		batch = min(2*batch, referencedByMostChecks)
		// The sources whose first rows stand among the candidates checked before the first one
		// that is not, in order.
		var order []string
		for ; next < len(w.candidates) && w.checked[next]; next++ {
			for _, row := range w.rows[next] {
				if !seen[row.source] {
					seen[row.source] = true
					order = append(order, row.source)
				}
			}
		}
		for len(order) > 0 && total < need {
			// A source is completed with the ones before it where the list would be short of
			// need even if each of those held a row for every candidate it may have
			// (candidatesOf): the first is needed, and so is each the most rows before it leave
			// short. A document of many blocks is so completed alone, and the sources after it
			// only once its rows are known to leave the list short.
			count, most := 0, 0
			for count < len(order) && (count == 0 || total+most < need) {
				most += w.candidatesOf(order[count])
				count++
			}
			group := order[:count]
			order = order[count:]
			if err := w.complete(group); err != nil {
				return nil, err
			}
			for _, key := range group {
				source := w.source(key)
				placed = append(placed, source)
				total += len(source.edges)
			}
		}
	}
	return placed, nil
}

// checkFrom checks the first count candidates not checked yet from place start on.
func (w *referencedByWalk) checkFrom(start, count int) error {
	var batch []int
	for at := start; at < len(w.candidates) && len(batch) < count; at++ {
		if !w.checked[at] {
			batch = append(batch, at)
		}
	}
	return w.check(batch)
}

// complete checks every candidate of the sources of group, those that share a candidate source
// key with one of their rows, and again for each key a row so found brings, until none is left.
func (w *referencedByWalk) complete(group []string) error {
	expanded := map[string]bool{}
	for {
		var pending []int
		for _, source := range group {
			for _, at := range w.ofSource[source] {
				key := w.candidates[at].source
				if expanded[key] {
					continue
				}
				expanded[key] = true
				for _, other := range w.ofCandidateKey[key] {
					if !w.checked[other] {
						pending = append(pending, other)
					}
				}
			}
		}
		if len(pending) == 0 {
			return nil
		}
		slices.Sort(pending)
		pending = slices.Compact(pending)
		for start := 0; start < len(pending); start += referencedByMostChecks {
			if err := w.check(pending[start:min(start+referencedByMostChecks, len(pending))]); err != nil {
				return err
			}
		}
	}
}

// candidatesOf is how many candidates share a candidate source key with a row the walk has found
// of source: the most rows the source can hold, so far as its rows' keys tell.
func (w *referencedByWalk) candidatesOf(source string) int {
	keys := map[string]bool{}
	count := 0
	for _, at := range w.ofSource[source] {
		if key := w.candidates[at].source; !keys[key] {
			keys[key] = true
			count += len(w.ofCandidateKey[key])
		}
	}
	return count
}

// check checks the candidates at places: the whole read's statement restricted to their keys and
// to the reader's access rule (Query.onlyEdges, Query.viewer), each row resolved as the whole read
// resolves it (resolveEdges), and each row the surface lists kept beside its candidate, with its
// source key. A row is found again by its kind and its resolved node, whose id is the source's own
// and whose kind is the one the source's kind resolves to: a block of an item and a block of a
// document have ids of different forms, so no two candidates share one, and the restricted read
// answers no row of another candidate.
func (w *referencedByWalk) check(places []int) error {
	if len(places) == 0 {
		return nil
	}
	only := make([]inEdgeKey, len(places))
	back := make(map[[3]string]int, len(places))
	for index, at := range places {
		key := w.candidates[at].key
		only[index] = key
		back[[3]string{key.kind, resolvedNodeKind(key.fromKind), key.fromID}] = at
		w.checked[at] = true
	}
	edges, err := resolveEdges(w.ctx, w.q, w.who, Query{
		Origins: w.query.Origins, Direction: "in", Kind: "issue", ID: w.query.Issue, onlyEdges: only, viewer: &w.query.Viewer, blocks: w.blocks,
	})
	if err != nil {
		return err
	}
	for _, edge := range edges {
		at, found := back[[3]string{edge.Kind, edge.Node.Kind, edge.Node.ID}]
		if !found {
			return fmt.Errorf("check the referenced by candidates of %s: the read answered %s from %s %s, which the batch did not name",
				w.query.Issue, edge.Kind, edge.Node.Kind, edge.Node.ID)
		}
		if !w.query.lists(edge.GraphEdge) {
			continue
		}
		source := referencedBySourceKey(edge.Node)
		w.rows[at] = append(w.rows[at], referencedByRow{edge: edge.Edge, source: source})
		if places := w.ofSource[source]; len(places) == 0 || places[len(places)-1] != at {
			w.ofSource[source] = append(places, at)
		}
	}
	return nil
}

// source is the source of key as the walk has found it: its rows, in today's order, and the
// count of distinct citing nodes they name.
func (w *referencedByWalk) source(key string) placedSource {
	places := slices.Clone(w.ofSource[key])
	slices.Sort(places)
	source := placedSource{key: key}
	nodes := map[[2]string]bool{}
	for _, at := range places {
		for _, row := range w.rows[at] {
			if row.source != key {
				continue
			}
			source.edges = append(source.edges, row.edge)
			nodes[[2]string{row.edge.Node.Kind, row.edge.Node.ID}] = true
		}
	}
	source.nodes = len(nodes)
	return source
}
