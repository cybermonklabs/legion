package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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
	Issue                string
	Surface              ReferencedBySurface
	EdgeKinds, NodeKinds ReferencedByKinds
	Viewer               model.Viewer
	Origins              text.Origins
}

// ReferencedByKinds is a set of the kinds a Referenced by list draws, its edge kinds or its citing
// node kinds: each a kind this build reads, held once, so a set holds no more members than the
// build reads kinds however long the list it was parsed from (ReferencedByEdgeKinds,
// ReferencedByNodeKinds).
type ReferencedByKinds struct {
	held map[string]bool
}

// ReferencedByEdgeKinds is the set of the edge kinds listed names that this build reads: a
// structural edge kind (blockwire.GraphEdgeKinds) or a link kind of the installed block schema
// (pmdoc.LinkKinds), the kinds GET /api/v1/references reads. A blank member is skipped, and so is
// a member of any other kind, which names no edge: a page of another build can name a kind this
// one does not read. named is whether listed holds a member that is not blank.
func ReferencedByEdgeKinds(listed []string) (kinds ReferencedByKinds, named bool) {
	links := pmdoc.LinkKinds()
	return referencedByKindsOf(listed, func(kind string) bool {
		return slices.Contains(blockwire.GraphEdgeKinds, kind) || slices.Contains(links, kind)
	})
}

// ReferencedByNodeKinds is the set of the citing node kinds listed names that a loader of the
// registry resolves. A blank member is skipped, and so is a member of any other kind, which names
// no node. named is whether listed holds a member that is not blank.
func ReferencedByNodeKinds(listed []string) (kinds ReferencedByKinds, named bool) {
	return referencedByKindsOf(listed, func(kind string) bool {
		_, found := slices.BinarySearch(nodeKinds, kind)
		return found
	})
}

func referencedByKindsOf(listed []string, known func(string) bool) (ReferencedByKinds, bool) {
	kinds, named := ReferencedByKinds{held: map[string]bool{}}, false
	for _, kind := range listed {
		if kind = strings.TrimSpace(kind); kind == "" {
			continue
		}
		named = true
		if !kinds.held[kind] && known(kind) {
			kinds.held[kind] = true
		}
	}
	return kinds, named
}

// ReferencedBySource is a source a page holds rows of: its key, by the rule of sourceKey
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts), its total listed rows and how
// many distinct citing nodes (kind and id) those rows name, the page's and the rest.
type ReferencedBySource struct {
	Key   string
	Nodes int
	Rows  int
}

// ReferencedByPage is one page of a surface's list.
type ReferencedByPage struct {
	Node    model.GraphNode
	Edges   []Edge
	Sources []ReferencedBySource
	More    bool
}

// ReferencedByIssue is query's issue as Node reads it for who, and whether the list has one to
// read: false for an issue that does not exist, that who may not see, or of a project the reader
// may not read (query.Viewer), each answered alike, as the whole read answers an issue that does
// not exist.
func ReferencedByIssue(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery) (model.GraphNode, bool, error) {
	node, found, err := Node(ctx, q, who, "issue", query.Issue, true)
	if err != nil || !found || !query.readsProject(node.Project) {
		return model.GraphNode{}, false, err
	}
	return node, true, nil
}

// ReferencedByIssueReadable is whether ReferencedByIssue finds query's issue, read from the issue's
// row alone and loading no node: the issue's own predicate (VisibleKind) for who, and its project
// among those the reader may read (query.Viewer).
func ReferencedByIssueReadable(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery) (bool, error) {
	var project string
	err := q.QueryRow(ctx, referencedByIssueRowStatement(), query.Issue, VisibilityArg(who)).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the issue %s is readable: %w", query.Issue, err)
	}
	return query.readsProject(project), nil
}

var referencedByIssueRowStatement = sync.OnceValue(func() string {
	return `select i.project_key from issues i where i.key = $1 and ` + VisibleKind(graphstore.KindIssue, "i.key", "$2")
})

func (query ReferencedByQuery) readsProject(project string) bool {
	return query.Viewer.All || slices.Contains(query.Viewer.Sees, project)
}

type edgeReadMode uint8

const (
	wholeEdgeRead edgeReadMode = iota
	countedEdgeRead
	checkedEdgeRead
)

type listRead struct {
	mode   edgeReadMode
	viewer model.Viewer
	keys   []inEdgeKey
	scope  *listScope
}

func countRead(viewer model.Viewer) listRead {
	return listRead{mode: countedEdgeRead, viewer: viewer}
}

func checkRead(viewer model.Viewer, keys []inEdgeKey, scope *listScope) listRead {
	return listRead{mode: checkedEdgeRead, viewer: viewer, keys: keys, scope: scope}
}

// ReferencedByRows is the page of limit rows at offset of the surface's list of query's issue,
// for who. A surface that is neither ReferencedByHeader nor ReferencedByDetails, a query that
// names no issue, a negative offset and a limit below one are refused. The issue is read first
// (ReferencedByIssue), and an issue the list has none of answers a page with no node and no row
// having read none of its links. A document block's links are the reader's (blockLinkRows): a
// node's link stands at the newest of its tuples whose writer the reader may read (the block at
// the tuple's address of the document its event names, else the writer rows its time and
// sequence match), or that nothing attributes, and a row is the reader's when the reader may read
// one of its writers (the block_refs rows behind it). Rows no column tells apart are one row, and
// the block a row shows is its address's block among those the reader may read
// (loadBlockNodesIn), so a row whose address holds none of them answers as one whose address names
// no block. No node of the page names a node the reader may not read: a block parent and an issue
// key read through an item resolve only among the items the reader may read, and
// withholdUnreadNames withholds every other parent and issue key the reader may not read.
func ReferencedByRows(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, offset, limit int) (ReferencedByPage, error) {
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
					page.Sources = append(page.Sources, ReferencedBySource{Key: source.key, Nodes: source.nodes, Rows: len(source.edges)})
				}
			}
			at++
		}
	}
	if err := withholdUnreadNames(ctx, q, who, query.Viewer, &page); err != nil {
		return ReferencedByPage{}, err
	}
	return page, nil
}

// ReferencedByCount is how many rows the surface's list of query's issue holds for who: the rows
// its pages hold joined, for an issue ReferencedByIssue finds. It neither reads nor tests the issue
// itself, so a caller tests it first (ReferencedByIssueReadable); for an issue it does not find,
// the count is of rows no page holds. It is one statement, which reads no node
// (referencedByCountStatement): the distinct rows of the whole read's own statement that the
// surface lists, its document blocks' rows read as the reader's (blockLinkRows) in their place,
// held to the reader's access rule, counted, each decided from the row's kind and its source's
// kind and id where a page decides it
// from the node the row resolves to (resolveEdges, ReferencedByQuery.lists), and a document block's
// row from its writers and from its address's blocks the reader may read. It reads those rows
// once, for the count and for the scope of the blocks they name (block_scope). Every row of that
// statement is a candidate of the walk the pages take, so the count reads no candidates.
//
// q is a pool, one connection or the caller's transaction. On a pool or a connection the count
// reads in a read-only transaction of its own, which opens, sets its plan, counts and rolls back in
// one pipeline (BatchQueryer), one round trip on a connection that has the statement prepared and
// two on its first count, where pgx prepares it; in a transaction, the caller's snapshot, which
// holds the reader's grants too, it sets its plan and counts in one pipeline and leaves the
// transaction open, its settings set for the rest of it. A count that fails on a pool or a
// connection leaves that connection in its failed transaction, since the pipeline skips the
// rollback after a failed statement: the pool closes such a connection as it takes it back, and a
// caller that passes one connection rolls it back. The statement is pgx's cached one, planned once
// for each connection under force_generic_plan and read again under that plan until an analyze
// invalidates it.
func ReferencedByCount(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery) (int, error) {
	if err := query.valid(); err != nil {
		return 0, err
	}
	statement, args, err := referencedByCountStatement(who, query)
	if err != nil {
		return 0, err
	}
	_, inTransaction := q.(pgx.Tx)
	var count int
	batch := &pgx.Batch{}
	if !inTransaction {
		store.QueueExec(batch, "begin the count's read", "begin transaction read only")
	}
	store.QueueExec(batch, "turn jit off for the count", "set local jit = off")
	store.QueueExec(batch, "plan the count generically", "set local plan_cache_mode = force_generic_plan")
	batch.Queue(statement, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&count); err != nil {
			return fmt.Errorf("count the referenced by rows of %s: %w", query.Issue, err)
		}
		return nil
	})
	if !inTransaction {
		store.QueueExec(batch, "end the count's read", "rollback")
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	return count, nil
}

func referencedByCountStatement(who model.Actor, query ReferencedByQuery) (string, []any, error) {
	rows, args, seen, viewer, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, list: countRead(query.Viewer)})
	if err != nil {
		return "", nil, err
	}
	counted := query.counted()
	condition := counted.condition(binder(&args), seen, viewer)
	scope := ``
	if slices.Contains(counted.sourceKinds, BlockNodeKind) {
		scope = `,
		block_scope (blocks, documents) as (` + blockScopeSelect(`select * from e`, linkReadable("b", seen, viewer)) + `)`
	}
	return `with e as (` + rows + `)` + scope + `
		select count(*) from e where ` + condition, args, nil
}

// ReferencedByFootnoteDocuments is the uuids of the first max documents, in today's order, among
// the edges of the issue's whole read (refs.Edges for Query{Direction: "in", Kind: "issue", ID:
// query.Issue}: every kind, whatever the surface and the kinds the page draws) held to the
// reader's access rule, whose excerpt is cut from a document's block and calls a footnote
// (FootnotedDocumentBlock): a block node whose parent is a document, and a document's own
// mention whose stored excerpt names a block the reader may read (SetPageMentionExcerpts). These
// are the documents today's whole read gives footnotes to (api's readGraphFootnotes and
// footnoteDocumentsMax), each counted at the first such edge of it, but for a document of a source
// the reader may not read, a block the reader may not read, and a stored excerpt of a block the
// reader may not read, which take no place. It reads only the candidates whose stored excerpt
// calls a footnote (footnoteCandidatesStatement), checks them as a page's rows are checked, its
// blocks answered as a page answers them (readMovedBlocks, readBlockScope, loadBlockNodesIn), and
// stops at max documents.
func ReferencedByFootnoteDocuments(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, max int) ([]string, error) {
	documents := []string{}
	if max < 1 {
		return documents, nil
	}
	if query.Issue == "" {
		return nil, errors.New("read the footnote documents of an issue: no issue named")
	}
	candidates, err := readReferencedByCandidates(ctx, q, footnoteCandidatesStatement(), query.Issue, candidateReader(who, query.Viewer))
	if err != nil {
		return nil, err
	}
	moved, err := readMovedBlocks(ctx, q, query.Issue, referencedByBlockKeys(candidates))
	if err != nil {
		return nil, err
	}
	var scope *blockScope
	if len(moved) > 0 {
		every, err := readReferencedByCandidates(ctx, q, candidatesStatement(), query.Issue, candidateReader(who, query.Viewer))
		if err != nil {
			return nil, err
		}
		if scope, err = readBlockScope(ctx, q, who, query.Viewer, query.Issue, referencedByBlockKeys(every), moved); err != nil {
			return nil, err
		}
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
		checked.list = checkRead(query.Viewer, only, &listScope{viewer: &query.Viewer, moved: scope})
		edges, err := Edges(ctx, q, who, checked)
		if err != nil {
			return nil, err
		}
		if err := SetPageMentionExcerpts(ctx, q, who, query, edges); err != nil {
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

const (
	referencedByFirstChecks = 32
	referencedByMostChecks  = 1000
)

var candidatesStatement = sync.OnceValue(func() string {
	return referencedByCandidatesStatement(func(referencedByArm) (string, bool) { return "", true })
})

var footnoteCandidatesStatement = sync.OnceValue(func() string { return referencedByCandidatesStatement(footnoteCandidate) })

func footnoteCandidate(arm referencedByArm) (string, bool) {
	block := `exists (select 1 from document_blocks d where d.node_id = ` + arm.fromID + ` and strpos(d.excerpt, '[^') > 0)`
	switch arm.literalKind {
	case BlockNodeKind:
		return block, true
	case "":
		return `case ` + arm.fromKind + ` when '` + BlockNodeKind + `' then ` + block + ` when 'artifact' then ` + arm.kind + ` = 'mentions' and exists (
			select 1 from refs x where x.from_kind = 'artifact' and x.from_id = ` + arm.fromID + ` and x.to_kind = 'issue' and x.to_id = ` + nodeIDParam + `
			and x.excerpt_version is not null and x.excerpt_block_id <> '' and strpos(x.excerpt_text, '[^') > 0) else false end`, true
	}
	return "", false
}

type referencedByArm struct {
	kind, fromKind, fromID, literalKind string
	seq, artifactIDs, blockIDs          string
}

func referencedByCandidatesStatement(test func(referencedByArm) (string, bool)) string {
	return `select kind, from_kind, from_id, ref_key, created_at, seq, artifact_ids, block_ids from (` + strings.Join(referencedByCandidateArms(test), `
		union all
		`) + `) as c (kind, from_kind, from_id, created_at, ref_key, seq, artifact_ids, block_ids)
		order by created_at desc, kind, from_kind, from_id, seq`
}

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
		if arm.seq == "" {
			arm.seq, arm.artifactIDs, arm.blockIDs = `null::bigint`, `null::text[]`, `null::text[]`
		}
		arms = append(arms, `select `+arm.kind+`, `+arm.fromKind+`, `+arm.fromID+`, `+at+`, `+refKey+`, `+arm.seq+`, `+arm.artifactIDs+`, `+arm.blockIDs+` from `+from+` where `+where)
	}
	currentTuples := func(narrow string) string {
		return `(` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.kind, t.from_kind, t.from_id, t.at, t.legacy_source_seq, t.asserted`,
			`t.to_kind = 'issue' and t.to_id = `+nodeIDParam+` and `+narrow) + `) r`
	}
	for _, structural := range backlinkArms["issue"] {
		if len(structural.storedFrom) > 0 {
			continue
		}
		alias := structural.from[strings.LastIndexByte(structural.from, ' ')+1:]
		fromID, refKey := structural.fromID, `''`
		if structural.fromKind == "artifact" {
			fromID, refKey = alias+`.id::text`, structural.fromID
		}
		where := structural.toID + ` = ` + nodeIDParam
		if structural.where != "" {
			where = structural.where + ` and ` + where
		}
		add(referencedByArm{kind: `'` + structural.kind + `'`, fromKind: `'` + structural.fromKind + `'`, fromID: fromID, literalKind: structural.fromKind},
			alias+`.created_at`, refKey, structural.from, where)
	}
	add(referencedByArm{kind: `r.kind`, fromKind: `r.from_kind`, fromID: `r.from_id`},
		`r.created_at`, `coalesce(case when r.from_kind = 'artifact' then `+artifactStoreAddress(`r.from_id`)+` end, '')`,
		`refs r`, `r.to_kind = 'issue' and r.to_id = `+nodeIDParam)
	add(referencedByArm{kind: `w.kind`, fromKind: `'` + BlockNodeKind + `'`, fromID: `w.from_id`, literalKind: BlockNodeKind,
		seq: `w.seq`, artifactIDs: `w.artifact_ids::text[]`, blockIDs: `w.block_ids`},
		`w.at`, `''`, `(select `+candidateSeenParam+`::jsonb as seen, `+candidateViewerParam+`::jsonb as viewer) candidate_reader cross join lateral (`+
			blockLinkRows(`'issue'`, nodeIDParam, `candidate_reader.seen`, func() string { return `candidate_reader.viewer` })+`) w`, `true`)
	add(referencedByArm{kind: `r.kind`, fromKind: graphstore.AddressKindSQL(`r.from_kind`, `r.from_id`), fromID: edgeFrom("r")},
		`r.at`, `''`, currentTuples(`(t.from_kind <> '`+BlockNodeKind+`' or `+graphstore.FindingIDSQL(`t.from_id`)+`)`), `r.asserted`)
	for _, item := range itemKinds {
		tables, _ := item.tables()
		add(referencedByArm{kind: `r.kind`, fromKind: `'` + item.BlockKind() + `'`, fromID: `r.from_node`, literalKind: item.BlockKind()},
			`r.created_at`, `''`, tables.refs+` r`, `r.to_kind = 'issue' and r.to_id = `+nodeIDParam)
	}
	return arms
}

type referencedByCandidate struct {
	key    inEdgeKey
	source string
}

const (
	candidateSeenParam   = "$2"
	candidateViewerParam = "$3"
)

func candidateReader(who model.Actor, viewer model.Viewer) []any {
	return []any{VisibilityArg(who), access.VisibilityArgument(viewer)}
}

func readReferencedByCandidates(ctx context.Context, q store.Queryer, statement, issue string, reader []any) ([]referencedByCandidate, error) {
	rows, err := q.Query(ctx, statement, append([]any{issue}, reader...)...)
	if err != nil {
		return nil, fmt.Errorf("read the candidate links of %s: %w", issue, err)
	}
	defer rows.Close()
	candidates := []referencedByCandidate{}
	seen := map[edgeRowKey]bool{}
	for rows.Next() {
		var key inEdgeKey
		var refKey string
		var at time.Time
		var seq *int64
		var artifactIDs, blockIDs []string
		if err := rows.Scan(&key.kind, &key.fromKind, &key.fromID, &refKey, &at, &seq, &artifactIDs, &blockIDs); err != nil {
			return nil, fmt.Errorf("scan a candidate link of %s: %w", issue, err)
		}
		if artifactIDs != nil {
			key.link = &blockLinkRow{at: at, seq: seq, artifactIDs: artifactIDs, blockIDs: blockIDs}
		} else if named := (edgeRowKey{kind: key.kind, fromKind: key.fromKind, fromID: key.fromID}); seen[named] {
			continue
		} else {
			seen[named] = true
		}
		candidates = append(candidates, referencedByCandidate{key: key, source: referencedByCandidateKey(key.fromKind, key.fromID, refKey)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the candidate links of %s: %w", issue, err)
	}
	return candidates, nil
}

type edgeRowKey struct {
	kind, fromKind, fromID string
	at, seq                int64
	sequenced, link        bool
}

func linkRowKey(kind, fromKind, fromID string, at time.Time, seq *int64) edgeRowKey {
	key := edgeRowKey{kind: kind, fromKind: fromKind, fromID: fromID, at: at.UnixMicro(), link: true}
	if seq != nil {
		key.seq, key.sequenced = *seq, true
	}
	return key
}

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

func referencedByBlockItem(node model.GraphNode) *model.NodeParent {
	if node.Kind == BlockNodeKind && node.Document == "" && node.Parent != nil && slices.Contains(itemKinds, ItemKind(node.Parent.Kind)) {
		return node.Parent
	}
	return nil
}

func (query ReferencedByQuery) lists(edge model.GraphEdge) bool {
	if !query.EdgeKinds.held[edge.Kind] || !query.NodeKinds.held[edge.Node.Kind] {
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

func resolvedNodeKind(fromKind string) string {
	for _, item := range itemKinds {
		if item.BlockKind() == fromKind {
			return BlockNodeKind
		}
	}
	return fromKind
}

type countedRows struct {
	edgeKinds   ReferencedByKinds
	sourceKinds []string
	ownIssue    string
}

func (query ReferencedByQuery) counted() *countedRows {
	counted := &countedRows{edgeKinds: query.EdgeKinds}
	for _, kind := range nodeKinds {
		if query.NodeKinds.held[resolvedNodeKind(kind)] {
			counted.sourceKinds = append(counted.sourceKinds, kind)
		}
	}
	if query.Surface == ReferencedByDetails {
		counted.ownIssue = query.Issue
	}
	return counted
}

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
	issue := ""
	own := func() string {
		if c.ownIssue != "" && issue == "" {
			issue = bind(c.ownIssue)
		}
		return issue
	}
	var condition strings.Builder
	condition.WriteString(`e.kind = any(` + bind(slices.Sorted(maps.Keys(c.edgeKinds.held))) + `) and case e.other_kind`)
	for _, kind := range tested {
		condition.WriteString(`
			when '` + kind + `' then ` + nodeRegistry[kind].countTest(own, seen, viewer))
	}
	condition.WriteString(`
			else false end`)
	return condition.String()
}

type referencedByWalk struct {
	ctx            context.Context
	q              BatchQueryer
	who            model.Actor
	query          ReferencedByQuery
	candidates     []referencedByCandidate
	ofCandidateKey map[string][]int
	checked        []bool
	rows           [][]referencedByRow
	ofSource       map[string][]int
	scope          listScope
	placedKeys     map[string][]inEdgeKey
}

type referencedByRow struct {
	edge   Edge
	source string
}

type placedSource struct {
	key   string
	edges []Edge
	nodes int
}

func (query ReferencedByQuery) valid() error {
	if query.Surface != ReferencedByHeader && query.Surface != ReferencedByDetails {
		return fmt.Errorf("read the referenced by list of %s: surface %q is neither %q nor %q", query.Issue, query.Surface, ReferencedByHeader, ReferencedByDetails)
	}
	if query.Issue == "" {
		return errors.New("read the referenced by list of an issue: no issue named")
	}
	return nil
}

func newReferencedByWalk(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery) (*referencedByWalk, error) {
	candidates, err := readReferencedByCandidates(ctx, q, candidatesStatement(), query.Issue, candidateReader(who, query.Viewer))
	if err != nil {
		return nil, err
	}
	walk := &referencedByWalk{
		ctx: ctx, q: q, who: who, query: query, candidates: candidates,
		ofCandidateKey: map[string][]int{},
		checked:        make([]bool, len(candidates)),
		rows:           make([][]referencedByRow, len(candidates)),
		ofSource:       map[string][]int{},
		scope:          listScope{viewer: &query.Viewer},
	}
	drawnSourceKinds := map[string]bool{}
	for _, kind := range query.counted().sourceKinds {
		drawnSourceKinds[kind] = true
	}
	var checkable []inEdgeKey
	for at, candidate := range candidates {
		if !query.EdgeKinds.held[candidate.key.kind] || !drawnSourceKinds[candidate.key.fromKind] {
			walk.checked[at] = true
			continue
		}
		if candidate.key.fromKind == BlockNodeKind {
			checkable = append(checkable, candidate.key)
		}
	}
	moved, err := readMovedBlocks(ctx, q, query.Issue, checkable)
	if err != nil {
		return nil, err
	}
	if len(moved) > 0 {
		if walk.scope.moved, err = readBlockScope(ctx, q, who, query.Viewer, query.Issue, referencedByBlockKeys(candidates), moved); err != nil {
			return nil, err
		}
	}
	walk.placedKeys = placedCandidateKeys(candidates)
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

func placedCandidateKeys(candidates []referencedByCandidate) map[string][]inEdgeKey {
	nodes := map[string]map[string]bool{}
	for _, candidate := range candidates {
		if kind := candidate.key.fromKind; slices.Contains(placedReasoningKinds, kind) {
			if nodes[kind] == nil {
				nodes[kind] = map[string]bool{}
			}
			nodes[kind][candidate.key.fromID] = true
		}
	}
	keys := map[string][]inEdgeKey{}
	for _, candidate := range candidates {
		if kind := candidate.key.fromKind; len(nodes[kind]) > 1 {
			keys[kind] = append(keys[kind], candidate.key)
		}
	}
	return keys
}

func (w *referencedByWalk) readPlacedParentsOf(places []int) error {
	var kinds []string
	var keys []inEdgeKey
	for _, at := range places {
		kind := w.candidates[at].key.fromKind
		if _, read := w.scope.placed[kind]; read || len(w.placedKeys[kind]) == 0 || slices.Contains(kinds, kind) {
			continue
		}
		kinds = append(kinds, kind)
		keys = append(keys, w.placedKeys[kind]...)
	}
	if len(kinds) == 0 {
		return nil
	}
	parents, err := readPlacedParents(w.ctx, w.q, w.who, w.query.Viewer, w.query.Issue, keys, kinds)
	if err != nil {
		return err
	}
	if w.scope.placed == nil {
		w.scope.placed = map[string]placedParents{}
	}
	maps.Copy(w.scope.placed, parents)
	return nil
}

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

func (w *referencedByWalk) checkFrom(start, count int) error {
	var batch []int
	for at := start; at < len(w.candidates) && len(batch) < count; at++ {
		if !w.checked[at] {
			batch = append(batch, at)
		}
	}
	return w.check(batch)
}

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

func (w *referencedByWalk) check(places []int) error {
	if len(places) == 0 {
		return nil
	}
	only := make([]inEdgeKey, len(places))
	back := make(map[edgeRowKey]int, len(places))
	for index, at := range places {
		key := w.candidates[at].key
		only[index] = key
		row := edgeRowKey{kind: key.kind, fromKind: resolvedNodeKind(key.fromKind), fromID: key.fromID}
		if key.link != nil {
			row = linkRowKey(row.kind, row.fromKind, row.fromID, key.link.at, key.link.seq)
		}
		back[row] = at
		w.checked[at] = true
	}
	if err := w.readPlacedParentsOf(places); err != nil {
		return err
	}
	edges, err := resolveEdges(w.ctx, w.q, w.who, Query{
		Origins: w.query.Origins, Direction: "in", Kind: "issue", ID: w.query.Issue, list: checkRead(w.query.Viewer, only, &w.scope),
	})
	if err != nil {
		return err
	}
	for _, edge := range edges {
		at, found := back[linkRowKey(edge.Kind, edge.Node.Kind, edge.Node.ID, edge.CreatedAt, edge.SourceSeq)]
		if !found {
			at, found = back[edgeRowKey{kind: edge.Kind, fromKind: edge.Node.Kind, fromID: edge.Node.ID}]
		}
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

func (w *referencedByWalk) source(key string) placedSource {
	places := slices.Compact(slices.Sorted(slices.Values(w.ofSource[key])))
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
