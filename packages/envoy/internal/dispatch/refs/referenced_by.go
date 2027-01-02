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
	texts   []string
}

func checkRead(candidates []referencedByCandidate) listRead {
	list := listRead{checked: true, keys: make([]inEdgeKey, len(candidates)), texts: []string{}}
	for index, candidate := range candidates {
		list.keys[index] = candidate.key
		if candidate.text != "" {
			list.texts = append(list.texts, candidate.text)
		}
	}
	return list
}

func (query ReferencedByQuery) reading(who model.Actor) model.Actor {
	who.Viewer = &query.Viewer
	return who
}

// ReferencedByRows is the page of limit rows at offset of the surface's list of query's issue,
// for who. A surface that is neither ReferencedByHeader nor ReferencedByDetails, a query that
// names no issue, a negative offset and a limit below one are refused. The issue is read first
// (ReferencedByIssue), and an issue the list has none of answers a page with no node and no row
// having read none of its links. It looks for its rows among the newest texts that link to the issue
// (newestSources), and reads every link only where those hold too few rows for the reader. A row is
// the reader's where the whole read answers it for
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
	end, need := math.MaxInt, math.MaxInt
	if offset < math.MaxInt-limit {
		end, need = offset+limit, offset+limit+1
	}
	sources, err := query.newestSources(ctx, q, who, need)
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
// (referencedByCountStatement): the mentions, a text at a time (countedRows.mentions), and the other
// candidates that a page's walk starts from (referencedByArmsOver), each kept where the whole read lists it (referencedByArm) and held
// to the access rule of its source's kind for query.Viewer (sourceReadable), and decided from the
// row's kind and its source's kind and id where a page decides it from the node the row resolves to
// (resolveEdges, ReferencedByQuery.lists, nodeKind.countTest).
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
	arms := referencedByArmsOver(`text_links l`, LinkedTo("l", `'issue'`, nodeIDParam)+` and l.kind <> 'mentions'`, func(arm referencedByArm) (string, bool) { return arm.row, true })
	statement := `select (select count(*) from (` + strings.Join(arms, `
		union all
		`) + `) as e (kind, other_kind, other_id, created_at, ref_key, item)
		where ` + gatedEnd("e.other_kind", "e.other_id", false, "$2")
	if argument != nil {
		viewer = boundOnce(bind, argument)
		statement += ` and ` + sourceReadable("e.other_kind", "e.other_id", false, viewer)
	}
	counted := query.counted()
	return statement + ` and ` + counted.condition(bind) + `) + ` + counted.mentions(bind, viewer), args, nil
}

// mentions counts the links of kind mentions, which are nearly all of an issue's, and holds each text to the
// rules once, whatever number of its blocks mention the issue.
func (c *countedRows) mentions(bind func(any) string, viewer func() string) string {
	if !c.edgeKinds.held["mentions"] {
		return `0`
	}
	drawn := func(kind, count string) string {
		if !slices.Contains(c.sourceKinds, kind) {
			return `0`
		}
		return count
	}
	counts := `case t.from_kind`
	for _, kind := range itemKinds {
		counts += `
				when '` + string(kind) + `' then ` + drawn(string(kind), `t.whole`) + ` + ` + drawn(kind.BlockKind(), `cardinality(t.blocks)`)
	}
	return `(
		select coalesce(sum(` + counts + `
				else ` + drawn("artifact", `t.whole`) + ` + ` + drawn(BlockNodeKind, `(
					select count(*) from artifacts d
					cross join unnest(t.blocks) block (id)
					cross join lateral (select 1 from `+store.RowByKey(`document_blocks`, `x`, `node_id`, `d.ref_key || '#' || block.id`)+` offset 0) x
					where d.id = t.from_id and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
				)`) + ` end), 0)::bigint
		from (
			select l.from_kind, l.from_id, count(*) filter (where l.block_id = '') as whole,
			       coalesce(array_agg(l.block_id) filter (where l.block_id <> ''), '{}') as blocks
			from text_links l where ` + LinkedTo("l", `'issue'`, nodeIDParam) + ` and l.kind = 'mentions'
			group by l.from_kind, l.from_id offset 0
		) t
		where ` + c.textTest("t", bind, viewer) + `)`
}

// textTest is the condition that the text of a link, alias's from_kind and from_id, is there for the reader and
// that the list can hold it. A block of a text follows its text in both.
func (c *countedRows) textTest(alias string, bind func(any) string, viewer func() string) string {
	test := `case ` + alias + `.from_kind`
	own := ``
	if c.ownIssue != "" {
		own = ` and x.issue_key is distinct from ` + bind(c.ownIssue)
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		test += `
			when '` + string(kind) + `' then exists (select 1 from ` + tables.items + ` x where x.id = ` + alias + `.from_id` + kind.andOwned("x") + own + itemAccess(kind, "x", viewer) + ` offset 0)`
	}
	return test + `
			else exists (select 1 from artifacts x where x.id = ` + alias + `.from_id` + documentAccess("x", viewer) + ` offset 0) end`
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
		only := candidates[start:end]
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

	referencedByTextsGrowth = 8
	referencedByMostTexts   = 4000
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
		return arm.fromKind + ` = '` + BlockNodeKind + `' and ` + block, true
	}
	return "", false
}

type referencedByArm struct {
	kind, fromKind, fromID, literalKind, row, item string
}

func referencedByCandidatesStatement(test func(referencedByArm) (string, bool)) string {
	return `select kind, from_kind, from_id, ref_key, coalesce(item::text, '') from (` + strings.Join(referencedByCandidateArms(test), `
		union all
		`) + `) as c (kind, from_kind, from_id, created_at, ref_key, item)
		order by created_at desc, kind, from_kind, from_id`
}

func referencedByCandidateArms(test func(referencedByArm) (string, bool)) []string {
	return referencedByArmsOver(`text_links l`, LinkedTo("l", `'issue'`, nodeIDParam), test)
}

// links and linked are the rows of text_links that lead to the issue: what to read, and its condition.
func referencedByArmsOver(links, linked string, test func(referencedByArm) (string, bool)) []string {
	var arms []string
	add := func(arm referencedByArm, at, refKey, from, where string) {
		condition, read := test(arm)
		if !read {
			return
		}
		if condition != "" {
			where += ` and ` + condition
		}
		arms = append(arms, `select `+arm.kind+`, `+arm.fromKind+`, `+arm.fromID+`, `+at+`, `+refKey+`, `+cmp.Or(arm.item, `null::uuid`)+` from `+from+` where `+where)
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
		add(referencedByArm{kind: `'` + structural.kind + `'`, fromKind: `'` + structural.fromKind + `'`, fromID: fromID, literalKind: structural.fromKind},
			structural.alias+`.created_at`, refKey, structural.from, where)
	}
	add(referencedByArm{kind: `l.kind`, fromKind: linkSourceKind, fromID: linkSourceID, row: linkListed, item: `l.from_id`},
		`l.created_at`, `case when l.block_id = '' then coalesce(doc.ref_key, '') else '' end`, links+` `+linkSources, linked)
	add(referencedByArm{kind: `r.kind`, fromKind: graphstore.AddressKindSQL(`r.from_kind`, `r.from_id`), fromID: edgeFrom("r"), row: sourceLives("r")},
		`r.at`, `''`, `(`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.kind, t.from_kind, t.from_id, t.at, t.legacy_source_seq, t.asserted`,
			`t.to_kind = 'issue' and t.to_id = `+nodeIDParam+` and `+storeTie("t"))+`) r`, `r.asserted and `+releaseOneEdge("r"))
	return arms
}

// newestCandidatesStatement answers the candidates of the newest texts that the reader may read, and of every
// source that one of them can share, in the order of candidatesStatement. The last column says that a candidate
// is newer than every text left out, so no source that the statement does not know stands before it.
func newestCandidatesStatement(who model.Actor, query ReferencedByQuery, texts int) (string, []any, error) {
	args := []any{query.Issue}
	bind := binder(&args)
	viewer, err := readerArgument(bind, who)
	if err != nil {
		return "", nil, err
	}
	rest := referencedByArmsOver(``, ``, func(arm referencedByArm) (string, bool) { return ``, arm.kind != `l.kind` })
	taken := referencedByArmsOver(`(select link.* from taken t cross join lateral (
				select * from text_links l where l.from_kind = t.from_kind and l.from_id = t.from_id and `+LinkedTo("l", `'issue'`, nodeIDParam)+` offset 0
			) link) l`, `true`, func(arm referencedByArm) (string, bool) { return ``, arm.kind == `l.kind` })
	columns := ` (kind, from_kind, from_id, created_at, ref_key, item)`
	most := bind(texts)
	return `with rest` + columns + ` as materialized (
			` + strings.Join(rest, `
			union all
			`) + `
		),
		texts as materialized (
			select l.from_kind, l.from_id, max(l.created_at) as at, bool_or(l.kind = 'shaped') as shapes
			from text_links l where ` + LinkedTo("l", `'issue'`, nodeIDParam) + ` group by l.from_kind, l.from_id
		),
		newest as materialized (
			select t.from_kind, t.from_id, t.at from (select * from texts t order by t.at desc offset 0) t
			where ` + query.counted().textTest("t", bind, viewer) + ` limit ` + most + `
		),
		taken (from_kind, from_id) as (
			select n.from_kind, n.from_id from newest n
			union select t.from_kind, t.from_id from texts t where t.shapes or t.from_kind = '` + string(ItemAsk) + `'
			union select 'artifact', ` + store.CastableUUID(`r.from_id`) + ` from rest r where r.from_kind = 'artifact'
		)
		select kind, from_kind, from_id, ref_key, coalesce(item::text, ''),
		       created_at > coalesce((select min(n.at) from newest n having count(*) = ` + most + `), '-infinity')
		from (select * from rest union all ` + strings.Join(taken, ``) + `) as c` + columns + `
		order by created_at desc, kind, from_kind, from_id`, args, nil
}

func readNewestCandidates(ctx context.Context, q BatchQueryer, statement string, args []any) (candidates []referencedByCandidate, placeable int, err error) {
	seen := map[inEdgeKey]bool{}
	var key inEdgeKey
	var refKey, text string
	var newer bool
	err = sendEdgeRead(ctx, q, statement, args, true, func(rows pgx.Rows) error {
		_, err := pgx.ForEachRow(rows, []any{&key.kind, &key.fromKind, &key.fromID, &refKey, &text, &newer}, func() error {
			if seen[key] {
				return nil
			}
			seen[key] = true
			candidates = append(candidates, referencedByCandidate{key: key, source: referencedByCandidateKey(key.fromKind, key.fromID, refKey), text: text})
			if newer {
				placeable = len(candidates)
			}
			return nil
		})
		return err
	})
	return candidates, placeable, err
}

type referencedByCandidate struct {
	key          inEdgeKey
	source, text string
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
		var refKey, text string
		if err := rows.Scan(&key.kind, &key.fromKind, &key.fromID, &refKey, &text); err != nil {
			return nil, fmt.Errorf("scan a candidate link of %s: %w", issue, err)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, referencedByCandidate{key: key, source: referencedByCandidateKey(key.fromKind, key.fromID, refKey), text: text})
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
	if !query.EdgeKinds.held[edge.Kind] || !query.NodeKinds.lists(graphstore.AddressKind(edge.Node.Kind, edge.Node.ID)) {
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

func resolvedNodeKind(kind string) string {
	if kind == ItemMessage.BlockKind() {
		return BlockNodeKind
	}
	return graphstore.StoredLinkKind(kind)
}

func (kinds ReferencedByKinds) lists(kind string) bool {
	return kinds.held[resolvedNodeKind(kind)] || kind == graphstore.KindLensBlock && kinds.held[kind]
}

type countedRows struct {
	edgeKinds   ReferencedByKinds
	sourceKinds []string
	ownIssue    string
}

func (query ReferencedByQuery) counted() *countedRows {
	counted := &countedRows{edgeKinds: query.EdgeKinds}
	for _, kind := range nodeKinds {
		if query.NodeKinds.lists(kind) {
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
	condition.WriteString(`e.kind = any(` + bind(slices.Sorted(maps.Keys(c.edgeKinds.held))) + `) and case e.other_kind`)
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

func referencedByBlockTest(func() string) string {
	return `exists (select 1 from ` + store.RowByKey(`document_blocks`, `x`, `node_id`, `e.other_id`) + `
			where ` + documentKept("x") + `
			and (select source_document.ref_key from artifacts source_document where source_document.id = x.artifact_id) = split_part(e.other_id, '#', 1))`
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
		if issue := own(); issue != "" {
			where = ` and t.issue_key is distinct from ` + issue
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
	placeable      int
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

// newestSources places sources until they hold need rows. It reads the links of the newest texts alone, and
// of more of them where too few rows are the reader's.
func (query ReferencedByQuery) newestSources(ctx context.Context, q BatchQueryer, who model.Actor, need int) ([]placedSource, error) {
	if need <= referencedByMostChecks {
		for texts := need + referencedByFirstChecks; texts <= referencedByMostTexts; texts *= referencedByTextsGrowth {
			statement, args, err := newestCandidatesStatement(who, query, texts)
			if err != nil {
				return nil, err
			}
			candidates, placeable, err := readNewestCandidates(ctx, q, statement, args)
			if err != nil {
				return nil, fmt.Errorf("read the newest candidate links of %s: %w", query.Issue, err)
			}
			placed, rows, err := newReferencedByWalk(ctx, q, who, query, candidates, placeable).place(need)
			if err != nil || rows >= need || placeable == len(candidates) {
				return placed, err
			}
		}
	}
	candidates, err := readReferencedByCandidates(ctx, q, candidatesStatement(), query.Issue)
	if err != nil {
		return nil, err
	}
	placed, _, err := newReferencedByWalk(ctx, q, who, query, candidates, len(candidates)).place(need)
	return placed, err
}

func newReferencedByWalk(ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, candidates []referencedByCandidate, placeable int) *referencedByWalk {
	walk := &referencedByWalk{
		ctx: ctx, q: q, who: who, query: query, candidates: candidates, placeable: placeable,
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
	return walk
}

func (w *referencedByWalk) place(need int) (placed []placedSource, total int, err error) {
	placed = []placedSource{}
	seen := map[string]bool{}
	next := 0
	batch := min(need, w.placeable)
	for total < need && next < w.placeable {
		if err := w.checkFrom(next, batch); err != nil {
			return nil, 0, err
		}
		batch = min(max(2*batch, referencedByFirstChecks), referencedByMostChecks)
		var order []string
		for ; next < w.placeable && w.checked[next]; next++ {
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
				return nil, 0, err
			}
			for _, key := range group {
				source := w.source(key)
				placed = append(placed, source)
				total += len(source.edges)
			}
		}
	}
	return placed, total, nil
}

func (w *referencedByWalk) checkFrom(start, count int) error {
	var batch []int
	taken := map[string]bool{}
	for at := start; at < w.placeable && len(batch) < count; at++ {
		if key := w.candidates[at].source; !w.checked[at] && !taken[key] {
			taken[key] = true
			batch = append(batch, w.unchecked(key)...)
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
	only := make([]referencedByCandidate, len(places))
	back := make(map[inEdgeKey]int, len(places))
	for index, at := range places {
		key := w.candidates[at].key
		only[index] = w.candidates[at]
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
