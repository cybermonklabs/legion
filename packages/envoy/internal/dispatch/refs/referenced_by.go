package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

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

// ReferencedByIssue is query's issue as Node reads it for who, with query.Viewer as who's viewer,
// and whether the list has one to read: false for an issue that does not exist, that who may not
// see, or that the viewer may not read (nodeKind.access), each answered alike, as the whole read
// answers an issue that does not exist.
func ReferencedByIssue(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery) (model.GraphNode, bool, error) {
	return Node(ctx, q, query.reading(who), "issue", query.Issue, true)
}

// ReferencedByIssueReadable is whether ReferencedByIssue finds query's issue, read from the issue's
// row alone and loading no node: the issue's own predicate (VisibleKind) for who, and the issue's
// access rule (nodeKind.access) for query.Viewer, as the issue's loader holds them.
func ReferencedByIssueReadable(ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery) (bool, error) {
	args := []any{query.Issue, VisibilityArg(who)}
	readable, err := heldAccess(&args, query.reading(who), graphstore.KindIssue, "i.key", false)
	if err != nil {
		return false, err
	}
	var found bool
	err = q.QueryRow(ctx, referencedByIssueRowStatement()+readable, args...).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the issue %s is readable: %w", query.Issue, err)
	}
	return found, nil
}

var referencedByIssueRowStatement = sync.OnceValue(func() string {
	return `select true from issues i where i.key = $1 and ` + VisibleKind(graphstore.KindIssue, "i.key", "$2")
})

type listRead struct {
	checked bool
	keys    []inEdgeKey
}

func checkRead(keys []inEdgeKey) listRead {
	return listRead{checked: true, keys: keys}
}

func (query ReferencedByQuery) reading(who model.Actor) model.Actor {
	who.Viewer = &query.Viewer
	return who
}

// ReferencedByRows is the page of limit rows at offset of the surface's list of query's issue,
// for who. A surface that is neither ReferencedByHeader nor ReferencedByDetails, a query that
// names no issue, a negative offset and a limit below one are refused. The issue is read first
// (ReferencedByIssue), and an issue the list has none of answers a page with no node and no row
// having read none of its links. A row is the reader's where the whole read answers it for
// query.Viewer: its statement holds each source to the access rule of its kind (sourceReadable),
// and each loader holds the node it reads to it too. Every node it reads is read with query.Viewer
// as who's viewer.
func ReferencedByRows(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, offset, limit int) (ReferencedByPage, error) {
	if offset < 0 || limit < 1 {
		return ReferencedByPage{}, fmt.Errorf("read the referenced by rows of %s: offset %d and limit %d must be at least 0 and 1", query.Issue, offset, limit)
	}
	if err := query.valid(); err != nil {
		return ReferencedByPage{}, err
	}
	who = query.reading(who)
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
	return page, nil
}

// ReferencedByCount is how many rows the surface's list of query's issue holds for who: the rows
// its pages hold joined, for an issue ReferencedByIssue finds. It neither reads nor tests the issue
// itself, so a caller tests it first (ReferencedByIssueReadable); for an issue it does not find,
// the count is of rows no page holds. It is one statement, which reads no node
// (referencedByCountStatement): the candidates that a page's walk starts from
// (referencedByArms), each kept where the whole read lists it (referencedByArm) and held
// to the access rule of its source's kind for query.Viewer (sourceReadable), and decided from the
// row's kind and its source's kind and id where a page decides it from the node the row resolves to
// (resolveEdges, ReferencedByQuery.lists, nodeKind.countTest). The links out of the blocks of
// documents it counts for each document first, and then reads each document once and holds it to
// those rules (countedRows.documentBlocks): one document can hold many of an issue's links.
//
// q is a pool, one connection or the caller's transaction. On a pool or a connection the count
// reads in a transaction of its own, which opens, sets its plan, counts and commits in one
// pipeline (BatchQueryer), one round trip on a connection that has the statement prepared and
// two on its first count, where pgx prepares it; in a transaction, the caller's snapshot, which
// holds the reader's grants too, it sets its plan and counts in one pipeline and leaves the
// transaction open, its settings set for the rest of it. A count that fails on a pool or a
// connection leaves that connection in its failed transaction, since the pipeline skips the
// commit after a failed statement: the pool closes such a connection as it takes it back, and a
// caller that passes one connection rolls it back. The statement is pgx's cached one, planned once
// for each connection under force_generic_plan and read again under that plan until an analyze
// invalidates it.
func ReferencedByCount(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery) (int, error) {
	if err := query.valid(); err != nil {
		return 0, err
	}
	statement, args, err := referencedByCountStatement(query.reading(who), query)
	if err != nil {
		return 0, err
	}
	_, inTransaction := q.(pgx.Tx)
	var count int
	batch := &pgx.Batch{}
	if !inTransaction {
		store.QueueExec(batch, "begin the count's read", "begin")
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
		store.QueueExec(batch, "end the count's read", "commit")
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	return count, nil
}

func referencedByCountStatement(who model.Actor, query ReferencedByQuery) (string, []any, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return "", nil, err
	}
	args := []any{query.Issue, VisibilityArg(who)}
	bind := binder(&args)
	var viewer func() string
	readable := ""
	if argument != nil {
		viewer = boundOnce(bind, argument)
		readable = ` and ` + sourceReadable("e.other_kind", "e.other_id", false, viewer)
	}
	counted, drawn := query.counted(), `e.kind = any(`+bind(slices.Sorted(maps.Keys(query.EdgeKinds.held)))+`)`
	rest := append(referencedByCountArms(false), `select * from of_blocks where other_kind <> '`+BlockNodeKind+`'`)
	return `with of_blocks (kind, other_kind, other_id, item) as materialized (` + strings.Join(referencedByCountArms(true), `
		union all
		`) + `)
		select (select count(*) from (` + strings.Join(rest, `
		union all
		`) + `) as e (kind, other_kind, other_id, item)
			where ` + gatedEnd("e.other_kind", "e.other_id", false, "$2") + readable + `
			and ` + drawn + ` and ` + counted.condition(bind) + `) + ` + counted.documentBlocks(drawn, viewer), args, nil
}

// ReferencedByFootnoteDocuments is the uuids of the first max documents, in today's order, among
// the edges of the issue's whole read (refs.Edges for Query{Direction: "in", Kind: "issue", ID:
// query.Issue}: every kind, whatever the surface and the kinds the page draws) held to the
// reader's access rule, whose excerpt is cut from a document's block and calls a footnote
// (FootnotedDocumentBlock): a block node whose parent is a document, and a document's own
// mention whose stored excerpt names a block the reader may see (SetDocumentMentionExcerpts). These
// are the documents today's whole read gives footnotes to (core's ReadGraphFootnotes and
// FootnoteDocumentsMax), each counted at the first such edge of it, but for a document of a source
// the reader may not read, which takes no place. It reads only the candidates whose stored excerpt
// calls a footnote (footnoteCandidatesStatement), checks them as a page's rows are checked, and
// stops at max documents.
func ReferencedByFootnoteDocuments(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, max int) ([]string, error) {
	documents := []string{}
	if max < 1 {
		return documents, nil
	}
	if query.Issue == "" {
		return nil, errors.New("read the footnote documents of an issue: no issue named")
	}
	who = query.reading(who)
	candidates, err := readReferencedByCandidates(ctx, q, footnoteCandidatesStatement(), query.Issue)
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
		checked.list = checkRead(only)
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

const (
	referencedByFirstChecks = 32
	referencedByMostChecks  = 1000
)

var candidatesStatement = sync.OnceValue(func() string {
	return referencedByCandidatesStatement(func(referencedByArm) (string, bool) { return "", true })
})

var footnoteCandidatesStatement = sync.OnceValue(func() string { return referencedByCandidatesStatement(footnoteCandidate) })

func footnoteCandidate(arm referencedByArm) (string, bool) {
	block := `exists (select 1 from ` + store.RowByKey(`document_blocks`, `d`, `node_id`, arm.fromID) + ` where strpos(d.excerpt, '[^') > 0)`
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
	kind, fromKind, fromID, literalKind, at, refKey, row, item string
}

func referencedByCandidatesStatement(test func(referencedByArm) (string, bool)) string {
	return `select kind, from_kind, from_id, ref_key from (` + strings.Join(referencedByArms(test, func(arm referencedByArm) []string {
		return []string{arm.kind, arm.fromKind, arm.fromID, arm.at, arm.refKey}
	}), `
		union all
		`) + `) as c (kind, from_kind, from_id, created_at, ref_key)
		order by created_at desc, kind, from_kind, from_id`
}

func referencedByCountArms(ofBlocks bool) []string {
	return referencedByArms(func(arm referencedByArm) (string, bool) {
		return arm.row, ofBlocks == (arm.literalKind == "" || arm.literalKind == BlockNodeKind)
	}, func(arm referencedByArm) []string {
		return []string{arm.kind, arm.fromKind, arm.fromID, cmp.Or(arm.item, `null::uuid`)}
	})
}

func referencedByArms(test func(referencedByArm) (string, bool), columns func(referencedByArm) []string) []string {
	var arms []string
	add := func(arm referencedByArm, from, where string) {
		condition, read := test(arm)
		if !read {
			return
		}
		if condition != "" {
			where += ` and ` + condition
		}
		arms = append(arms, `select `+strings.Join(columns(arm), `, `)+` from `+from+` where `+where)
	}
	for _, structural := range backlinkArms["issue"] {
		if len(structural.storedFrom) > 0 {
			continue
		}
		fromID, refKey := structural.fromID, `''`
		if structural.fromKind == "artifact" {
			fromID, refKey = structural.alias+`.id::text`, structural.fromID
		}
		where := structural.toID + ` = ` + nodeIDParam
		if structural.where != "" {
			where = structural.where + ` and ` + where
		}
		add(referencedByArm{kind: `'` + structural.kind + `'`, fromKind: `'` + structural.fromKind + `'`, fromID: fromID, literalKind: structural.fromKind,
			at: structural.alias + `.created_at`, refKey: refKey}, structural.from, where)
	}
	add(referencedByArm{kind: `r.kind`, fromKind: `r.from_kind`, fromID: `r.from_id`, row: `not ` + heldByABlockOfTheIssue("r", nodeIDParam),
		at: `r.created_at`, refKey: `coalesce(case when r.from_kind = 'artifact' then ` + artifactStoreAddress(`r.from_id`) + ` end, '')`},
		`refs r`, `r.to_kind = 'issue' and `+LinkTargetID("refs", "r")+` = `+nodeIDParam)
	add(referencedByArm{kind: `r.kind`, fromKind: `'` + BlockNodeKind + `'`, fromID: `r.from_node`, literalKind: BlockNodeKind, at: `r.created_at`, refKey: `''`},
		`block_refs r`, `r.to_kind = 'issue' and r.to_id = `+nodeIDParam+` and `+rowNamesNoNode(`r.node_kind`)+`
			and `+blockRefListed("r", "r.to_id"))
	add(referencedByArm{kind: `r.kind`, fromKind: graphstore.AddressKindSQL(`r.from_kind`, `r.from_id`), fromID: edgeFrom("r"), row: edgeTupleStands("r", nodeIDParam),
		at: `r.at`, refKey: `''`}, `(`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.kind, t.from_kind, t.from_id, t.at, t.legacy_source_seq, t.asserted`,
		`t.to_kind = 'issue' and t.to_id = `+nodeIDParam+` and `+edgeTuple("t"))+`) r`, `r.asserted`)
	for _, item := range itemKinds {
		tables, _ := item.tables()
		add(referencedByArm{kind: `r.kind`, fromKind: `'` + item.BlockKind() + `'`, fromID: linkFromNode(tables.refs, "r"), literalKind: item.BlockKind(), item: `r.` + tables.item,
			at: `r.created_at`, refKey: `''`}, tables.refs+` r`, `r.to_kind = 'issue' and `+LinkTargetID(tables.refs, "r")+` = `+nodeIDParam)
	}
	return arms
}

type referencedByCandidate struct {
	key    inEdgeKey
	source string
}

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
	sourceKinds []string
	ownIssue    string
}

func (query ReferencedByQuery) counted() *countedRows {
	counted := &countedRows{}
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

func (c *countedRows) condition(bind func(value any) string) string {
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
	condition.WriteString(`case e.other_kind`)
	for _, kind := range tested {
		condition.WriteString(`
			when '` + kind + `' then ` + nodeRegistry[kind].countTest(own))
	}
	condition.WriteString(`
			else false end`)
	return condition.String()
}

type sourceNodeTest func(own func() string) string

func referencedByIssueTest(func() string) string {
	return `exists (select 1 from issues x where x.key = e.other_id)`
}

func referencedByArtifactTest(func() string) string {
	return `exists (select 1 from ` + store.RowByKey(`artifacts`, `x`, `id`, store.CanonicalUUID(`e.other_id`)) + `)`
}

func (c *countedRows) documentBlocks(drawn string, viewer func() string) string {
	if !slices.Contains(c.sourceKinds, BlockNodeKind) {
		return `0`
	}
	return `(select coalesce(sum(d.links), 0)::bigint from (
			select x.artifact_id, split_part(e.other_id, '#', 1) as address, count(*) as links
			from of_blocks e join document_blocks x on x.node_id = e.other_id
			where e.other_kind = '` + BlockNodeKind + `' and ` + drawn + ` and ` + gatedEnd("e.other_kind", "e.other_id", false, "$2") + `
			group by 1, 2 offset 0) d
		join artifacts source_document on source_document.id = d.artifact_id
		where ` + documentKept("d") + ` and source_document.ref_key = d.address` + documentAccess("source_document", viewer) + `)`
}

func documentKept(block string) string {
	return `not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = ` + block + `.artifact_id and deletion.deleted_at is not null)`
}

func referencedByItemTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string) string {
		test := `exists (select 1 from ` + store.RowByKey(tables.items, `x`, `id`, store.CanonicalUUID(`e.other_id`)) + ` where true` + kind.andOwned("x")
		if issue := own(); issue != "" {
			test += ` and x.issue_key is distinct from ` + issue
		}
		return test + `)`
	}
}

func referencedByItemBlockTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string) string {
		where := ""
		if kind == ItemMessage {
			where = ` and t.issue_key is not null`
		}
		if issue := own(); issue != "" {
			where += ` and t.issue_key is distinct from ` + issue
		}
		return `exists (select 1 from ` + store.RowByKey(tables.items, `t`, `id`, `coalesce(e.item, (select b.`+tables.item+` from `+tables.blocks+` b
			where b.node_id = e.other_id and `+itemBlockCurrent+`))`) + ` where true` + kind.andOwned("t") + where + ` offset 0)`
	}
}

func referencedByStoreNodeTest(kind string) sourceNodeTest {
	return func(func() string) string {
		return `exists (select 1 from graph_nodes x where x.kind = '` + StoredKindOf(kind) + `' and x.id = e.other_id and x.state <> '` +
			graphstore.StateGone + `')`
	}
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
	candidates, err := readReferencedByCandidates(ctx, q, candidatesStatement(), query.Issue)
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
		if !query.EdgeKinds.held[candidate.key.kind] || !drawnSourceKinds[candidate.key.fromKind] {
			walk.checked[at] = true
			continue
		}
		walk.ofCandidateKey[candidate.source] = append(walk.ofCandidateKey[candidate.source], at)
	}
	return walk, nil
}

func (w *referencedByWalk) place(need int) ([]placedSource, error) {
	placed := []placedSource{}
	seen := map[string]bool{}
	total, next := 0, 0
	batch := len(w.candidates)
	if need < batch/2 {
		batch = 2 * need
	}
	for total < need && next < len(w.candidates) {
		var err error
		if next == 0 {
			err = w.checkSources(batch)
		} else {
			err = w.checkInOrder(next, batch)
		}
		if err != nil {
			return nil, err
		}
		batch = min(max(2*batch, referencedByFirstChecks), referencedByMostChecks)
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

func (w *referencedByWalk) checkSources(count int) error {
	var batch []int
	for at := 0; at < len(w.candidates) && len(batch) < count; at++ {
		if key := w.candidates[at].source; !w.checked[at] && w.ofCandidateKey[key][0] == at {
			batch = append(batch, w.ofCandidateKey[key]...)
		}
	}
	return w.checkAll(batch)
}

func (w *referencedByWalk) checkInOrder(start, count int) error {
	var batch []int
	for at := start; at < len(w.candidates) && len(batch) < count; at++ {
		if !w.checked[at] {
			batch = append(batch, at)
		}
	}
	return w.checkAll(batch)
}

func (w *referencedByWalk) unchecked(key string) []int {
	return slices.DeleteFunc(slices.Clone(w.ofCandidateKey[key]), func(at int) bool { return w.checked[at] })
}

func (w *referencedByWalk) checkAll(places []int) error {
	slices.Sort(places)
	for batch := range slices.Chunk(places, referencedByMostChecks) {
		if err := w.check(batch); err != nil {
			return err
		}
	}
	return nil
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
				pending = append(pending, w.unchecked(key)...)
			}
		}
		if len(pending) == 0 {
			return nil
		}
		if err := w.checkAll(pending); err != nil {
			return err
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
	only := make([]inEdgeKey, len(places))
	back := make(map[inEdgeKey]int, len(places))
	for index, at := range places {
		key := w.candidates[at].key
		only[index] = key
		back[inEdgeKey{kind: key.kind, fromKind: resolvedNodeKind(key.fromKind), fromID: key.fromID}] = at
		w.checked[at] = true
	}
	edges, err := resolveEdges(w.ctx, w.q, w.who, Query{
		Origins: w.query.Origins, Direction: "in", Kind: "issue", ID: w.query.Issue, list: checkRead(only),
	})
	if err != nil {
		return err
	}
	for _, edge := range edges {
		at, found := back[inEdgeKey{kind: edge.Kind, fromKind: edge.Node.Kind, fromID: edge.Node.ID}]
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
