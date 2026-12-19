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
// edgesBySource and sourceKey, referenced-by-sources.ts), each source in the place of its newest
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
// (packages/dispatch/web/src/features/refs/referenced-by-sources.ts, referencedBySourceKey), and
// how many distinct citing nodes (kind and id) all of its listed rows name, the page's and the
// rest.
type ReferencedBySource struct {
	Key   string
	Nodes int
}

// ReferencedByPage is one page of a surface's list.
type ReferencedByPage struct {
	// Node is the issue, as Node answers it for the reader; its zero value where no issue of the
	// key is one the reader may see or the issue's project is none the reader reads
	// (ReferencedByQuery.Viewer), and the page then holds no row.
	Node model.GraphNode
	// Edges are the page's rows in the surface's order, each exactly as refs.Edges answers it.
	Edges []Edge
	// Sources are the sources the page holds rows of, in the order of their first row on it.
	Sources []ReferencedBySource
	// More says the surface's list holds a row after this page.
	More bool
}

// ReferencedByRows is the page of limit rows at offset of the surface's list of query's issue,
// for who. A surface that is neither ReferencedByHeader nor ReferencedByDetails, a query that
// names no issue, a negative offset and a limit below one are refused. The issue is read first,
// and an issue that is no node of the page (ReferencedByPage.Node) answers a page with no row
// having read none of its links.
func ReferencedByRows(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery, offset, limit int) (ReferencedByPage, error) {
	if offset < 0 || limit < 1 {
		return ReferencedByPage{}, fmt.Errorf("read the referenced by rows of %s: offset %d and limit %d must be at least 0 and 1", query.Issue, offset, limit)
	}
	if err := query.valid(); err != nil {
		return ReferencedByPage{}, err
	}
	page := ReferencedByPage{Edges: []Edge{}, Sources: []ReferencedBySource{}}
	node, found, err := Node(ctx, q, who, "issue", query.Issue, true)
	if err != nil || !found || !(query.Viewer.All || slices.Contains(query.Viewer.Sees, node.Project)) {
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
// its pages hold joined. It is one statement, which reads no node (referencedByCountStatement):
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
// kind's test holds the row's source to it, over the row the test reads.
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
	return `select count(*) from (` + rows + `) as e where ` + query.counted().condition(bind, seen, viewer), args, nil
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
// (footnoteCandidatesStatement), checks them as a page's rows are checked, and stops at max
// documents.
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
		checked.onlyEdges, checked.viewer = only, &query.Viewer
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
// (packages/dispatch/web/src/features/refs/referenced-by-sources.ts): its document, else the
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
// (packages/dispatch/web/src/features/refs/referenced-by-sources.ts): the ask, comment or message
// a block node that names no document belongs to, its parent, else nil.
func referencedByBlockItem(node model.GraphNode) *model.NodeParent {
	if node.Kind == BlockNodeKind && node.Document == "" && node.Parent != nil && slices.Contains(itemKinds, ItemKind(node.Parent.Kind)) {
		return node.Parent
	}
	return nil
}

// lists is whether the surface's list draws edge: drawsEdge for the page's kinds
// (packages/dispatch/web/src/features/refs/referenced-by-kinds.ts), and on the new page
// listedEdges' rule (ReferencedBy.tsx; citesFromIssueConversation, referenced-by-sources.ts) that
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

// sourceNodeTest is the test of a source kind nodeRegistry resolves (nodeKind.countTest) that its
// loader answers a node for a row's source, e.other_id, for the credential bound at seen: an exists
// over the kind's own table by the conditions the loader reads its rows by (resolveNodesWith), and
// each join the loader makes that finds a row for every row it starts from, a foreign key's (a
// document block's document, an item block's item) or a left join's. Of the visibility predicate
// the loader binds whole, the test binds what the whole read's statement spares through the gate
// (authorOnlyGate, loaderVisible): the statement binds the rest over the same row of graph_nodes
// (gatedEnd). own answers "" on today's page and on the new page the placeholder of the issue's
// key, and the test of an ask, a comment or a message, or of a block of one, then also requires
// that item to belong to no issue or to another (listedEdges). A kind whose entry carries no test
// is no row of the count; TestReferencedByCountIsTheRowsItsPagesHold refuses a kind the registry
// resolves whose entry carries none, and writes a source of each kind that names no node.
//
// viewer is nil or answers the placeholder of the reader's access argument, and then the test
// also holds the source to the access rule, calling viewer only where it writes the argument, as
// own is called: the rule of a page reads no viewer, and Postgres refuses a statement that binds an
// argument no parameter reads. A document, a document's block, an item and an item's block are
// held to it over the rows the test reads already, in the same exists, as their access rules
// (nodeKind.access) hold them with access's own clauses: a block's node id names one row of its
// table (its document's or its item's id, '#' and its block id), so the one row passing both tests
// is each row passing its own. Measured on a preview seeded to production's links, the count read
// each of those rows twice with the two tests apart, 25 ms of its 133. Every other kind is held to
// its access rule beside its test (accessOf).
type sourceNodeTest func(own func() string, seen string, viewer func() string) string

// referencedByIssueTest is the test of an issue (loadIssueNodes).
func referencedByIssueTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from issues x where x.key = e.other_id` + loaderVisible(graphstore.KindIssue, "x.key", seen) + `)` +
		accessOf(graphstore.KindIssue, viewer)
}

// referencedByArtifactTest is the test of a document (loadArtifactNodes), by uuid, as the from
// side of an edge names a document, whose predicate reads the store's row by its ref_key.
func referencedByArtifactTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from artifacts x where x.id::text = e.other_id` + loaderVisible(graphstore.KindArtifact, "x.ref_key", seen) +
		documentAccess("x", viewer) + `)`
}

// referencedByComponentTest is the test of a component (loadComponentNodes).
func referencedByComponentTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from components x where x.project_key || '/' || x.id = e.other_id` +
		loaderVisible("component", "x.project_key || '/' || x.id", seen) + `)` + accessOf("component", viewer)
}

// referencedByBlockTest is the test of a document's block (loadBlockNodes): a current block of a
// document its delete has not marked.
func referencedByBlockTest(_ func() string, seen string, viewer func() string) string {
	document := ""
	if viewer != nil {
		document = ` join artifacts source_document on source_document.id = x.artifact_id`
	}
	return `exists (select 1 from document_blocks x` + document + ` where x.node_id = e.other_id
			and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = x.artifact_id and deletion.deleted_at is not null)` +
		loaderVisible(BlockNodeKind, "x.node_id", seen) + documentAccess("source_document", viewer) + `)`
}

// referencedByResultTest is the test of a result, which none passes: loadResultNodes resolves a
// result only for a read that opts in (WithResultNodes), which neither this list nor its count is.
func referencedByResultTest(func() string, string, func() string) string { return `false` }

// accessOf is ` and ` the access rule of kind's source, e.other_id, for the viewer whose
// placeholder viewer answers (nodeKind.access), and "" where viewer is nil.
func accessOf(kind string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	return ` and ` + nodeRegistry[kind].access("e.other_id", viewer)
}

// documentAccess is ` and ` access's clause over the artifacts row alias names, the last condition
// of the exists that reads it, which `offset 0` ends so it stays a probe of the row's key for each
// row, as the access rules' probes stay (sourceAccessRule); "" where viewer is nil.
func documentAccess(alias string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	return ` and ` + access.DocumentClause(alias, viewer()) + ` offset 0`
}

// loaderVisible is ` and ` the predicate of kind at address, for the credential bound at seen,
// where the whole read's statement spares it through the gate (endGateKeeps), and "" where the
// statement binds it. The gate spares the predicate of a kind the store reserves for nobody, which
// holds of every row a writer stores; a node's loader binds it whole all the same, so a row no
// writer stores, a node of such a kind reserved for its author, is no node of the pages, and the
// count must leave it out too. It reads the store's small index of the rows a predicate can refuse
// (unhiddenKind), not each source's row.
func loaderVisible(kind, address, seen string) string {
	if endGateKeeps(kind) {
		return ""
	}
	return ` and ` + unhiddenKind(kind, address, seen)
}

// endGateKeeps is whether the whole read's statement binds kind's predicate over a source of that
// kind (gatedEnd). Its gate decides by the kind as the graph addresses the source
// (authorOnlyGate), which for a source the count tests as kind is kind itself, so it spares a
// document's block, which gateKeeps keeps since the store keys a lens's finding as a block. It
// keeps the predicate of a kind the store admits `author` for, and of a standing kind or one the
// registry does not hold, as gateKeeps does.
func endGateKeeps(kind string) bool {
	if !rowAloneRefuses(kind) {
		return true
	}
	admitted, _ := storeAdmitsAuthor()
	return slices.Contains(admitted, kind)
}

// referencedByItemTest is the test of an ask, a comment or a message of kind: the item, by the
// uuid its edges name it by, and where viewer names the reader's access argument, readable by it
// (itemReadable) in the same exists.
func referencedByItemTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, seen string, viewer func() string) string {
		owners, rule := "", ""
		if viewer != nil {
			owners, rule = itemReadable(kind, "x", viewer())
			rule = ` and ` + rule + ` offset 0`
		}
		test := `exists (select 1 from ` + tables.items + ` x` + owners + ` where x.id::text = e.other_id` + loaderVisible(string(kind), "x.id::text", seen)
		if issue := own(); issue != "" {
			test += ` and x.issue_key is distinct from ` + issue
		}
		return test + rule + `)`
	}
}

// referencedByItemBlockTest is the test of a block of an item of kind: a block its item holds now,
// and of a message only where the message has an issue, since a direct message has no address and
// loadMessageBlockNodes resolves none of its blocks; where viewer names the reader's access
// argument, its item readable by it (itemReadable) in the same exists.
func referencedByItemBlockTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, seen string, viewer func() string) string {
		where := ""
		if kind == ItemMessage {
			where = ` and t.issue_key is not null`
		}
		issue := own()
		if issue != "" {
			where += ` and t.issue_key is distinct from ` + issue
		}
		join, rule := "", ""
		if viewer != nil {
			var owners string
			owners, rule = itemReadable(kind, "t", viewer())
			join, rule = owners, ` and `+rule+` offset 0`
		}
		if where != "" || rule != "" {
			join = ` join ` + tables.items + ` t on t.id = x.` + tables.item + join
		}
		return `exists (select 1 from ` + tables.blocks + ` x` + join + ` where x.node_id = e.other_id and ` +
			`x.position is not null` + where + loaderVisible(kind.BlockKind(), "x.node_id", seen) + rule + `)`
	}
}

// referencedByStoreNodeTest is the test of a node of kind the store holds itself: its row, under
// the kind the store keys it by (StoredKindOf: a finding of a lens is a block whose id names its
// lens), not gone, and visible by the predicate over that row where the gate spares it.
func referencedByStoreNodeTest(kind string) sourceNodeTest {
	return func(_ func() string, seen string, viewer func() string) string {
		test := `exists (select 1 from graph_nodes x where x.kind = '` + StoredKindOf(kind) + `' and x.id = e.other_id and x.state <> '` +
			graphstore.StateGone + `'`
		if kind == graphstore.KindLensBlock {
			test += ` and ` + graphstore.FindingIDSQL(`x.id`)
		}
		if !gateKeeps(kind) {
			test += ` and ` + VisibleKindRow(kind, "x", seen)
		}
		return test + `)` + accessOf(kind, viewer)
	}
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
	for at, candidate := range candidates {
		// A candidate of a kind the page does not draw, or of a source kind this build resolves
		// no node of, is no row: it is checked as it stands, with no read.
		if !slices.Contains(query.EdgeKinds, candidate.key.kind) || !drawnSourceKinds[candidate.key.fromKind] {
			walk.checked[at] = true
			continue
		}
		walk.ofCandidateKey[candidate.source] = append(walk.ofCandidateKey[candidate.source], at)
	}
	return walk, nil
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
		Origins: w.query.Origins, Direction: "in", Kind: "issue", ID: w.query.Issue, onlyEdges: only, viewer: &w.query.Viewer,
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
