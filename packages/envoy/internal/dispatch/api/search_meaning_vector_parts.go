package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningVectorWalkDepth is how many windows a vector arm walks before it re-ranks them by the
// full vector. On the INFRA partition of the production-shaped seeded corpus of 2026-12-09 (149,057
// windows, m 48, ef_construction 400) re-ranking 3,000 walked candidates by the full halfvec gave
// recall@100 of 0.986 mean and 0.939 at the fifth percentile against an exact search, and 2,000
// gave 0.976 and 0.91. Only a test assigns it, to walk a small fixture's graph to its limit.
var meaningVectorWalkDepth = 3000

// meaningVectorPrefixDistance is the walk's order: the cosine distance between a window's stored
// embedding_prefix, its vector's first 1,024 dimensions, which each partition's HNSW index holds,
// and the same prefix of the query's ($9). The planner folds the query's side to a constant under
// the custom plan every meaning scan takes (searchMeaningScan's plan_cache_mode), so the index can
// serve it, and the walk reads no full vector to order a window.
const meaningVectorPrefixDistance = `v.embedding_prefix <=> subvector($9::vector, 1, 1024)::halfvec(1024)`

// meaningVectorParams locates each arm's walked and exact project arrays and the shared no-project
// flag in a statement. meaningVectorArmKinds holds the arms in their binding order, and a
// statement binds every arm's arrays unless arms names the ones it binds, in their order: a
// statement whose own parameters follow the reach at fixed places names them, so an arm added to
// meaningVectorArmKinds moves none of those places. beforeFill writes each arm's exact read of the
// present over embeddings rather than meaning_vectors: until meaning_vectors_fill has recorded
// itself done (meaningVectorsFilled), meaning_vectors lacks every vector written before its
// migration (20261212052520); an exact read at a cut reads embeddings either way. cut, a
// timestamptz literal, writes each arm as a search at that past time reads it, and perProject walks
// each walked project alone to that many windows (searchMeaningVectorArmAt); a statement of the
// present leaves both zero. labelled records that the embeddings project_key fill has recorded
// itself done (embeddingProjectKeysFilledAtACut), so that an exact read at a cut takes only the
// rows labelled with a project it reads; until then it also takes the rows labelled with none, as a
// row stored before migration 20261109120000 may still be (searchMeaningVectorArmAt).
type meaningVectorParams struct {
	first      int
	arms       []*meaningVectorArmKind
	beforeFill bool
	cut        string
	perProject int
	labelled   bool
}

// bound is the arms whose arrays p places: arms, or every registered arm.
func (p meaningVectorParams) bound() []*meaningVectorArmKind {
	if p.arms != nil {
		return p.arms
	}
	return meaningVectorArmKinds
}

func (p meaningVectorParams) walked(arm *meaningVectorArmKind) int {
	return p.first + 2*slices.Index(p.bound(), arm)
}
func (p meaningVectorParams) exact(arm *meaningVectorArmKind) int { return p.walked(arm) + 1 }
func (p meaningVectorParams) noProject() int                      { return p.first + 2*len(p.bound()) }

// meaningVectorArmKind supplies one kind's owner joins, visibility and filters to the shared walk.
// A statement writes meaningVectorGraphs before its arms and binds the project arrays of the arms
// meaningVectorParams places, and the no-project flag, where it places them.
type meaningVectorArmKind struct {
	name, kind string
	// search is the kind's place in searchIndexedKinds; a statement binds what the arm reaches at
	// its own place among the arms meaningVectorParams places.
	search     int
	selection  string
	reads      string
	live       func(credential string) string
	readable   string
	filters    func(window searchWindow) string
	projection string
	none       *meaningVectorNoProjectRead
	// exactWhenUnwalkable makes the reach (meaningVectorReachOf) read a project exactly where the
	// arm would otherwise skip it: above store.MeaningVectorExactWindows copies of the kind, with no
	// graph a search may walk, or one this process may not walk. The arm then never leaves a
	// project out, at the cost of an exact read of every copy of the kind there. The document and
	// comment arms leave it false and skip such a project, marked degraded.
	exactWhenUnwalkable bool
	// exactWhenShort makes a walk that comes back short give way to an exact read: near-duplicate
	// vectors can end a graph's walk before its limit whatever its settings (the note beside
	// beginMeaningScan), so where the walk hands up fewer windows than its limit, a count of the
	// rows that qualify, at most one more than the walk handed up, decides whether the walk holds
	// every one of them, and where it does not, the arm reads its walked projects exactly in its
	// place (searchMeaningVectorArmAt). The document and comment arms leave it false and keep the
	// walk's approximate reach.
	exactWhenShort bool
	// atCut is the kind's tests of a window at a cut, a timestamptz literal, with the acting
	// credential at credential: its item's text at the cut its present text, and its visibility and
	// project at the cut. Only an arm written at a cut (meaningVectorParams.cut) reads it, inside
	// its walk before the walk's limit.
	atCut func(cut, credential string) string
	// cutReads is joined after q in each read of an arm written at a cut, the walk, the count, the
	// exact read and the read of no project, where the window's source row is e: the laterals that
	// test the window's item at the cut once for each window, which atCut and selection read.
	cutReads string
	// projectAtCut is the project of a window's item at a cut, an expression over the window's
	// source row e and its test (cutReads), which an exact read at a cut takes before the project_key
	// fill is done (meaningVectorParams.labelled): a row labelled with no project is kept only where
	// its item is of a project the read reads exactly. An arm that tests no item at a cut, as the
	// parts' tests' arms do, leaves it empty and keeps each such row.
	projectAtCut string
	// rowsJoins and rowsCounted are the prewarm's own reads of each window's rows beside the arm's
	// (meaningVectorRowsSQL): its joins after the owner's reads and the source's, and the count of
	// a column of every row they and the arm's reads join, so the planner removes no join as unused.
	// Only the document and comment arms, whose rows the prewarm reads (prewarmMeaningVectorRows), set them.
	rowsJoins, rowsCounted string
	// graph is the graph kind each project's partition holds for the arm (store.MeaningGraphKinds):
	// its column and operator class order the arm's walk item, and its bounds and depths, as the
	// server tunes them (server.meaningGraphKinds), size its items in the meaning queue.
	graph store.MeaningGraphKind
	// noneColumns types the selection of the arm's read of the rows of no project (none), which a
	// no-project item hands up as jsonb and the arm's candidate statement reads back; and an arm at
	// a cut types its whole selection so, since every item at a cut hands up its rows as jsonb.
	noneColumns []meaningColumn
	// relations are the tables the arm's reads name beside meaning_vectors, embeddings and
	// graph_nodes, which the first helper of a meaning queue locks before any item
	// (meaningQueueLocks), so an item a lock wait ends on another connection runs there.
	relations []string
}

// meaningColumn is one typed column of a selection read back from jsonb (jsonb_to_recordset).
type meaningColumn struct{ name, typeName string }

// meaningColumnsSQL is columns as a column definition list, and meaningColumnNames their names
// alone, each qualified by alias.
func meaningColumnsSQL(columns []meaningColumn) string {
	typed := make([]string, len(columns))
	for index, column := range columns {
		typed[index] = column.name + " " + column.typeName
	}
	return strings.Join(typed, ", ")
}

func meaningColumnNames(columns []meaningColumn, alias string) string {
	names := make([]string, len(columns))
	for index, column := range columns {
		names[index] = alias + "." + column.name
	}
	return strings.Join(names, ", ")
}

// meaningGraphKind is the graph kind of key in store.MeaningGraphKinds, which every arm names at
// package initialization: a key the store does not list stops the process there.
func meaningGraphKind(key string) store.MeaningGraphKind {
	kind, ok := store.MeaningGraphKindOf(key)
	if !ok {
		panic("dispatch search: no meaning graph kind " + key)
	}
	return kind
}

// meaningGraphBits reports whether the graph kind indexes a bits column under Hamming distance,
// as the document and comment graphs do, rather than the prefix under cosine distance.
func meaningGraphBits(kind store.MeaningGraphKind) bool {
	return kind.OpClass == "bit_hamming_ops"
}

// walkOrder is the walk item's order over the copy v and the walk's query vector at the parameter
// query (meaningWalkVector): the prefix's cosine distance from the query's prefix, or the bits'
// Hamming distance from the query's bits, the expression the arm's graph serves.
func (arm *meaningVectorArmKind) walkOrder(query string) string {
	if meaningGraphBits(arm.graph) {
		return "v." + arm.graph.Column + " <~> " + query + "::bit(1024)"
	}
	return "v." + arm.graph.Column + " <=> " + query + "::halfvec(1024)"
}

// meaningWalkVector is what a walk item of graph binds as its query (walkOrder): the text of the
// query's first 1,024 values as a halfvec, or their binary quantization as a bit string, one where
// a value is above zero as pgvector's binary_quantize writes it.
func meaningWalkVector(graph store.MeaningGraphKind, vector []float32) string {
	prefix := vector[:min(len(vector), 1024)]
	if !meaningGraphBits(graph) {
		return embed.Literal(prefix)
	}
	bits := make([]byte, len(prefix))
	for index, value := range prefix {
		bits[index] = '0'
		if value > 0 {
			bits[index] = '1'
		}
	}
	return string(bits)
}

// meaningVectorNoProjectRead is a kind's exact read of its windows of no project, from embeddings
// e, whose label (project_key) is null: reads joins the window's owner from e, and where holds
// every test the owner must pass - that the row has an owner, and its owner rule for a row of no
// project among them - so that a row the reader may not read takes no place in the read's limit.
// The read orders by the distance plus 0, an expression no index serves: ordered by the bare
// distance, the planner served it with embeddings_cosine, the HNSW graph of every project's
// vectors, an approximate walk that returned 997 of 1,001 windows on
// TestAHiddenRowChangesNoReadersMeaningResults's fixture and that rows of other projects could
// steer. That graph is retired (store.RetiredIndexes) and a process drops it once it serves; the
// order keeps the read exact through a rollback, whose rebuild builds it again.
type meaningVectorNoProjectRead struct {
	reads string
	where func(credential string) string
}

// meaningVectorArmKinds is every vector arm in its binding order: the issue, ask and message arms
// (searchMeaningVectorArms), then the document and comment arms (meaningVectorFormArms). It is one
// variable built from both lists: Go initializes a package
// variable only after every variable its initializer refers to, through the functions it calls as
// well, so a statement written at package initialization from this list holds every arm. A list
// that other initializers appended to as a side effect would give no such order.
var meaningVectorArmKinds = slices.Concat(searchMeaningVectorArms, meaningVectorFormArms)

// hasVectorArm reports whether this set ranks a kind whose meaning arm reads meaning_vectors: the
// kind of an arm of meaningVectorArmKinds.
func (k searchKinds) hasVectorArm() bool {
	return slices.ContainsFunc(meaningVectorArmKinds, func(arm *meaningVectorArmKind) bool { return arm.rankedIn(k) })
}

// rankedIn reports whether a set of kinds, kinds, ranks arm's kind: searchKinds marks the kinds a
// set leaves out.
func (arm *meaningVectorArmKind) rankedIn(kinds searchKinds) bool {
	return kinds&(1<<arm.search) == 0
}

// searchMeaningVectorArm builds a registered kind's arm at its own place in the statement
// (meaningVectorParams), as searchMeaningVectorArmAt writes it.
func searchMeaningVectorArm(k *meaningVectorArmKind, window searchWindow, seen int, p meaningVectorParams) string {
	return searchMeaningVectorArmAt(k, window, seen, p.walked(k), p.exact(k), p.noProject(), p)
}

// searchMeaningVectorArmAt builds a kind's partition walk, exact read, optional no-project read and
// full-vector rerank, with the projects it walks at parameter walked, the ones it reads exactly at
// exact and the no-project flag at noProject: a registered arm's places (searchMeaningVectorArm),
// or a statement's own for an arm outside meaningVectorArmKinds, such as the related-item check's
// cross-project leg. Every owner, visibility and query filter applies before the candidate limit.
//
// At a cut (meaningVectorParams.cut) every copy's source row must have been embedded at or before
// the cut, and the kind's tests at the cut (meaningVectorArmKind.atCut) join its other tests, all
// inside the walk before its limit. Where perProject is above 0 the walk walks each walked project
// alone, to perProject windows, and every branch carries the project it was read for
// (walk_project). Without them the arm is the present's: one walk of every walked project under one
// limit of meaningVectorWalkDepth.
//
// A search at a cut answers what it answered then, so every distance an arm at a cut keeps is its
// window's full vector's, as main measures it. The walk and its halfvec rerank (walk_distance)
// still choose what the walk hands up, and each window it hands up takes its distance from the
// source row its probe already reads; the floor, the order and the limits read that distance. The
// projects it reads exactly it reads from embeddings, each row its own source row, so no copy is
// scanned and no row probed again; until the project_key fill is done (meaningVectorParams.labelled)
// it also reads the rows labelled with no project whose item is of one of those projects.
//
// With exactWhenShort, a walk that hands up its whole limit is used as it is. A shorter one is
// counted against the rows that qualify, at most one more than it handed up, which reads no vector:
// where that count equals the walk's, the walk holds every qualifying row and is used; where it does
// not, the walked projects are read exactly in its place. The present's arm makes that test once
// for the walk (<name>_walk_full) and reads exactly in <name>_walk_exact, whose one-time filter on
// the test keeps it from reading a partition at all where the walk is used. Per project, a project
// whose walk fails the test is read exactly in the arm's exact read (<name>_short), its walked
// windows left out.
func searchMeaningVectorArmAt(k *meaningVectorArmKind, window searchWindow, seen, walked, exact, noProject int, p meaningVectorParams) string {
	credential := searchParam(seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(window)
	if p.cut != "" {
		tests += `
     and ` + k.atCut(p.cut, credential)
	}
	source := meaningVectorSourceRead(k.kind, "$11", p.cut, false)
	walkSource, walkDistance, walkRank, rerank := source, `v.embedding <=> $9::vector::halfvec(1536) as distance`, "", "distance"
	exactSource, cutRank := source, ""
	if p.cut != "" {
		walkSource, walkDistance, walkRank, rerank = meaningVectorSourceRead(k.kind, "$11", p.cut, true), `e.distance`,
			`, v.embedding <=> $9::vector::halfvec(1536) as walk_distance`, "walk_distance"
		exactSource, cutRank = `
    cross join lateral (select v.id, v.covers) e`, ", null::float8 as walk_distance"
	}
	walkedProjects := searchParam(walked) + "::text[]"
	exactProjects := "v.project_key = any(" + searchParam(exact) + "::text[])"
	beforeFillProjects := "w.project_key = any(" + searchParam(exact) + "::text[])"
	exactProject, noneProject := "", ""
	walk := k.name + `_walk as materialized (
  select ` + k.selection + `,
         ` + walkDistance + walkRank + `
    from meaning_vectors v` + k.reads + walkSource + `, q` + k.cutReads + `
   where ` + meaningVectorGraphsGate + ` and v.project_key = any(` + walkedProjects + `) and v.kind = '` + k.kind + `' and v.model = $11` + tests + `
   order by ` + meaningVectorPrefixDistance + `
   limit ` + strconv.Itoa(meaningVectorWalkDepth) + `
),
`
	// qualifying is every copy of the kind in projects that passes the walk's tests, unordered and
	// unscored: what a walk that met no limit would hand up.
	qualifying := func(projects string) string {
		return `select 1
      from meaning_vectors v` + k.reads + source + `, q` + k.cutReads + `
     where ` + meaningVectorGraphsGate + ` and ` + projects + ` and v.kind = '` + k.kind + `' and v.model = $11` + tests
	}
	// exactFrom orders copies, a select of meaning_vectors' or embeddings' rows with their distance,
	// by that distance, and keeps the arm's candidates of them that pass its tests and where.
	exactFrom := func(name, copies, where, project string) string {
		return name + ` as materialized (
  select ` + k.selection + `,
         v.distance` + project + `
    from (` + copies + `
           order by distance) v` + k.reads + exactSource + `, q` + k.cutReads + `
   where ` + where + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
	}
	copiesOf := func(projects string) string {
		if p.cut != "" {
			return `select v.project_key, v.kind, v.id, v.model, v.covers, (v.embedding <=> $9::vector) + 0 as distance
            from embeddings v
           where ` + projects + ` and v.kind = '` + k.kind + `' and v.model = $11 and v.embedding is not null
             and v.embedded_at <= ` + p.cut + ` and ` + meaningVectorTestNeutral("v.embedded_hash = v.content_hash")
		}
		return `select v.project_key, v.kind, v.id, v.owner_id, v.model, v.embedding <=> $9::vector::halfvec(1536) as distance
            from meaning_vectors v
           where ` + projects + ` and v.kind = '` + k.kind + `' and v.model = $11`
	}
	walkRows := k.name + "_walk"
	walkedExactly := ""
	// readExactly is the test that project, an expression, is one the exact read reads.
	readExactly := func(project string) string { return project + " = any(" + searchParam(exact) + "::text[])" }
	if p.perProject > 0 {
		limit := strconv.Itoa(p.perProject)
		short := k.name + "_short"
		// The project each lateral walk reads is a column, which prunes meaning_vectors only as the
		// walk runs; naming the walked projects too prunes it as the statement is planned, so the
		// walk orders by a graph of each walked partition rather than sorting every partition.
		walk = k.name + `_walk as materialized (
  select w.* from unnest(` + walkedProjects + `) walk_projects(project)
  cross join lateral (
    select ` + k.selection + `,
           ` + walkDistance + `, v.project_key as walk_project` + walkRank + `
      from meaning_vectors v` + k.reads + walkSource + `, q` + k.cutReads + `
     where ` + meaningVectorGraphsGate + ` and v.project_key = walk_projects.project and v.project_key = any(` + walkedProjects + `)
       and v.kind = '` + k.kind + `' and v.model = $11` + tests + `
     order by ` + meaningVectorPrefixDistance + `
     limit ` + limit + `
  ) w
),
`
		if k.exactWhenShort {
			walk += short + ` as materialized (
  select walk_projects.project from unnest(` + walkedProjects + `) walk_projects(project)
  cross join lateral (select count(*) as n from ` + k.name + `_walk w where w.walk_project = walk_projects.project) walked
   where walked.n < ` + limit + ` and walked.n < (
    select count(*) from (` + qualifying("v.project_key = walk_projects.project and v.project_key = any("+walkedProjects+")") + `
     limit walked.n + 1) exact_scope)
),
`
			walkRows = "(select * from " + k.name + "_walk where walk_project not in (select project from " + short + ")) walked"
			// The projects a short walk leaves to the exact read are known only as it runs. The exact
			// read binds them with the exact projects as one array, computed once before it reads, so
			// its index condition takes that array alone: a walked project whose walk was whole is not
			// read again, and a project in no array is not read at all.
			readProjects := "(" + searchParam(exact) + "::text[] || (select coalesce(array_agg(project), '{}') from " + short + "))"
			exactProjects = "v.project_key = any(" + readProjects + ")"
			readExactly = func(project string) string { return project + " = any(" + readProjects + ")" }
		}
		exactProject, noneProject = ", v.project_key as walk_project", ", null::text as walk_project"
	} else if k.exactWhenShort {
		full := k.name + "_walk_full"
		walk += full + ` as materialized (
  select case when walked.n = ` + strconv.Itoa(meaningVectorWalkDepth) + ` then true else walked.n = (
    select count(*) from (` + qualifying("v.project_key = any("+walkedProjects+")") + `
     limit walked.n + 1) exact_scope) end as complete
    from (select count(*) as n from ` + k.name + `_walk) walked
),
` + exactFrom(k.name+"_walk_exact", copiesOf("v.project_key = any("+walkedProjects+")"), "not (select complete from "+full+")", cutRank)
		walkRows = "(select * from " + k.name + "_walk where (select complete from " + full + ")) walked"
		walkedExactly = "\n   union all select * from " + k.name + "_walk_exact"
	}
	// The exact read orders the copies of the kind in the projects it reads by their full vector's
	// distance: meaning_vectors' copies, or before the fill, the embeddings rows they are copied
	// from, each with the owner and project meaning_vectors_sync would copy it under, or at a cut
	// the embeddings rows themselves (copiesOf). The embeddings rows' distance is written with + 0,
	// an expression no index serves, as the no-project read writes it: ordered by the bare
	// distance, the planner may serve it with the kind's HNSW graph of embeddings, an approximate
	// walk.
	copies := copiesOf(exactProjects)
	if p.beforeFill && p.cut == "" {
		copies = `select o.project_key, w.kind, w.id, o.owner_id, w.model, (w.embedding <=> $9::vector) + 0 as distance
            from embeddings w cross join lateral public.meaning_vectors_owner(w.kind, w.id) o
           where ` + beforeFillProjects + ` and w.kind = '` + k.kind + `' and w.model = $11
             and w.embedding is not null`
	}
	exactWhere := "true"
	if p.cut != "" && !p.labelled {
		// Until the project_key fill records itself done, a row stored before migration
		// 20261109120000 may be labelled with no project, and only its item says which project it
		// is of. The exact read takes those rows too, in a scan of their own beside the scan of its
		// projects' rows, so each scan's index condition binds the kind and its labels, and the two
		// read no row twice. It keeps a row labelled with none only where its item is of a project
		// the read reads exactly, so a row of a walked project stays the walk's and a row of no
		// project stays the read of no project's: each window is read by one read.
		copies = copiesOf(exactProjects) + "\n           union all\n" + copiesOf("v.project_key is null")
		if k.projectAtCut != "" {
			exactWhere = "(v.project_key is not null or " + readExactly(k.projectAtCut) + ")"
		}
	}
	exactRead := exactFrom(k.name+"_exact", copies, exactWhere, exactProject+cutRank)
	reads := "select * from (select * from " + walkRows + " order by " + rerank + " " + searchWindowLimit + ") w\n   union all select * from " + k.name + "_exact" + walkedExactly
	none := ""
	noneAtCut := ""
	if p.cut != "" {
		noneAtCut = "\n     and e.embedded_at <= " + p.cut + " and " + k.atCut(p.cut, credential)
	}
	if k.none != nil {
		none = k.name + `_none as materialized (
  select ` + k.selection + `,
         e.embedding <=> $9::vector as distance` + noneProject + cutRank + `
    from embeddings e` + k.none.reads + `, q` + k.cutReads + `
   where ` + searchParam(noProject) + `::boolean and e.kind = '` + k.kind + `' and e.project_key is null
     and e.embedding is not null and e.model = $11
     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + noneAtCut + `
     and ` + k.none.where(credential) + k.filters(window) + `
   order by (e.embedding <=> $9::vector) + 0
   ` + searchWindowLimit + `
),
`
		reads += "\n   union all select * from " + k.name + "_none"
	}
	return walk + exactRead + none + k.name + `_candidates as (
  select * from (` + reads + `) u
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
}

// meaningVectorTestNeutral keeps a true/false/null test equivalent while avoiding the planner's
// default equality selectivity for comparisons between columns.
func meaningVectorTestNeutral(test string) string {
	return `(nullif(` + test + `, false) is not null)`
}

// meaningVectorSourceRead joins the current source row for the copy's kind, id and model, and at a
// cut, a timestamptz literal, only a row embedded at or before it. distance adds that row's full
// vector's distance from the query's, which an arm at a cut keeps for each window its walk hands up
// (searchMeaningVectorArmAt).
func meaningVectorSourceRead(kind, model, cut string, distance bool) string {
	atCut := ""
	if cut != "" {
		atCut = " and e.embedded_at <= " + cut
	}
	columns := "e.id, e.covers"
	if distance {
		columns += ", e.embedding <=> $9::vector as distance"
	}
	return `
    join lateral (select ` + columns + ` from embeddings e
                   where e.kind = '` + kind + `' and e.id = v.id and e.embedding is not null and e.model = ` + model + atCut + `
                     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
                   limit 1) e on true`
}

// meaningVectorLocksSQL takes ACCESS SHARE on the selected partitions and their indexes until the
// transaction ends. With force_custom_plan, it does not lock unselected partitions.
const meaningVectorLocksSQL = `select 1 from public.meaning_vectors where $1::text[] is null or project_key = any($1::text[]) limit 0`

// meaningVectorGraphsSQL compares the snapshot's named partition and graph with the catalog view
// of a statement. A previously prepared standalone gate can still see the old graph once after a
// swap, so the gate belongs in the same statement as the walk, not in a preceding read. The
// post-walk check detects a replacement once the backend sees it. An empty or missing graph set
// is not current. The transaction must use repeatable read.
func meaningVectorGraphsSQL(projects string) string {
	return `select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid) end), false) as current
    from unnest(` + projects + `) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on ` + store.MeaningVectorGraphOf("c", "x")
}

// meaningVectorGraphs is the CTE meaningVectorGraphsGate reads, over the projects every arm p places
// walks. It also names every such arm's exact projects and the no-project flag, so a parameter that
// an arm the statement does not rank leaves unread still has a type, as PostgreSQL requires of every
// bound parameter.
func meaningVectorGraphs(p meaningVectorParams) string {
	arms := p.bound()
	walked := make([]string, 0, len(arms))
	columns := []string{"g.current"}
	for _, arm := range arms {
		walked = append(walked, searchParam(p.walked(arm))+"::text[]")
		columns = append(columns, searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	columns = append(columns, searchParam(p.noProject())+"::boolean as no_project")
	return `meaning_vector_graphs as materialized (
  select ` + strings.Join(columns, ", ") + `
    from (` + meaningVectorGraphsSQL(strings.Join(walked, " || ")) + `) g
),
`
}

// meaningVectorGraphsGate is evaluated before a walk and prevents it from using a swapped graph.
const meaningVectorGraphsGate = `(select current from meaning_vector_graphs)`

// meaningVectorGraphsHeld reports whether the walked graphs still match the transaction's snapshot.
// A failed check is not evidence that a graph is held.
func meaningVectorGraphsHeld(ctx context.Context, tx pgx.Tx, walked []string) bool {
	var held bool
	if err := tx.QueryRow(ctx, meaningVectorGraphsSQL("$1::text[]"), walked).Scan(&held); err != nil {
		slog.Warn(meaningVectorReadFailedLine, "error", err)
		return false
	}
	return held
}

// meaningVectorReach is how a statement's arms reach the projects it reads: for each kind they
// rank, by its place in searchIndexedKinds, the projects walked and the projects read exactly, the
// projects skipped, whether the arms read the rows of no project (a search of every project), and
// whether reading it failed. A page binds it for its own-window legs (meaningVectorReached), from
// the arms it holds inline (meaningVectorReachBeforeFill) and its meaning queue's
// (meaningQueue.reach); the related-item check reads it for the arms it holds inline
// (meaningVectorReachOf).
type meaningVectorReach struct {
	walked, exact, skipped map[int][]string
	noProject, failed      bool
}

// walks reports whether any arm walks a graph.
func (r meaningVectorReach) walks() bool {
	return len(r.walked) > 0
}

// argumentsOf is what a statement binds where meaningVectorParams places the arrays of arms: each
// arm's walked and exact projects, an empty list where it reaches none, then whether the rows of no
// project are read.
func (r meaningVectorReach) argumentsOf(arms []*meaningVectorArmKind) []any {
	list := func(projects []string) []string {
		if projects == nil {
			return []string{}
		}
		return projects
	}
	arguments := make([]any, 0, 2*len(arms)+1)
	for _, arm := range arms {
		arguments = append(arguments, list(r.walked[arm.search]), list(r.exact[arm.search]))
	}
	return append(arguments, r.noProject)
}

// walkedProjects is every project some arm walks, sorted, the projects the gate reads
// (meaningVectorGraphs).
func (r meaningVectorReach) walkedProjects() []string {
	var projects []string
	for _, walked := range r.walked {
		projects = append(projects, walked...)
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

// meaningVectorReadProjects is the projects a search reads, of the present or at a cut: its one
// project, the projects it names, each kept where the caller may read it, or nil for a search of
// every project, which reads each project the caller may read (viewer.All) or the ones it names
// (viewer.Sees).
func meaningVectorReadProjects(parameters searchParameters) []string {
	readable := func(projects []string) []string {
		out := []string{}
		for _, project := range projects {
			if parameters.viewer.All || slices.Contains(parameters.viewer.Sees, project) {
				out = append(out, project)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	switch {
	case parameters.projectScope() == searchSeveralProjects:
		return readable(parameters.projects)
	case parameters.project != "":
		return readable([]string{parameters.project})
	case parameters.viewer.All:
		return nil
	}
	return readable(parameters.viewer.Sees)
}

// meaningVectorReadsNoProject reports whether a search's vector arms read the rows of no project:
// a search that names no project, ranking a kind whose arm has such a read
// (meaningVectorArmKind.none), whatever its caller may read.
func meaningVectorReadsNoProject(parameters searchParameters) bool {
	if parameters.projectScope() == searchSeveralProjects || parameters.project != "" {
		return false
	}
	for _, arm := range meaningVectorArmKinds {
		if arm.none != nil && arm.rankedIn(parameters.kinds) {
			return true
		}
	}
	return false
}

// meaningVectorReachOf reads, on q, how the arms of parameters' kinds that a statement holds inline
// reach the projects it reads (store.ReadMeaningVectorReach), walking a project only where walkable
// says it may, with exact as the size bound of an exact read: the related-item check's statements
// read it. A project an arm can neither read exactly nor walk is skipped, or read exactly by an arm
// that asks for that (meaningVectorArmKind.exactWhenUnwalkable). A set that ranks no registered
// arm's kind, and a search of no readable project, reach nothing. A search reads its slices for its
// meaning queue (readMeaningSlices).
func meaningVectorReachOf(ctx context.Context, q store.Queryer, parameters searchParameters, exact int64, walkable func(project string) bool) (meaningVectorReach, error) {
	var reach meaningVectorReach
	if !parameters.kinds.hasVectorArm() {
		return reach, nil
	}
	var ranked []*meaningVectorArmKind
	var kinds []string
	for _, arm := range meaningVectorArmKinds {
		if arm.rankedIn(parameters.kinds) {
			ranked, kinds = append(ranked, arm), append(kinds, arm.kind)
		}
	}
	projects := meaningVectorReadProjects(parameters)
	reach.noProject = meaningVectorReadsNoProject(parameters)
	if projects != nil && len(projects) == 0 {
		return reach, nil
	}
	read, err := store.ReadMeaningVectorReach(ctx, q, projects, kinds, exact)
	if err != nil {
		return meaningVectorReach{}, err
	}
	add := func(m *map[int][]string, kind int, project string) {
		if *m == nil {
			*m = map[int][]string{}
		}
		(*m)[kind] = append((*m)[kind], project)
	}
	for _, arm := range ranked {
		byProject := read[arm.kind]
		for _, project := range slices.Sorted(maps.Keys(byProject)) {
			switch byProject[project] {
			case store.MeaningVectorExact:
				add(&reach.exact, arm.search, project)
			case store.MeaningVectorWalked:
				switch {
				case walkable(project):
					add(&reach.walked, arm.search, project)
				case arm.exactWhenUnwalkable:
					add(&reach.exact, arm.search, project)
				default:
					add(&reach.skipped, arm.search, project)
				}
			default:
				if arm.exactWhenUnwalkable {
					add(&reach.exact, arm.search, project)
				} else {
					add(&reach.skipped, arm.search, project)
				}
			}
		}
	}
	return reach, nil
}

// meaningVectorsFilled answers whether a search reads its vector arms' copies from meaning_vectors:
// whether meaning_vectors_fill has recorded itself done (store.MeaningVectorsFillDone). Until it
// has, meaning_vectors lacks every vector written before its migration and no partition has a graph,
// so the arms read exactly from embeddings (meaningVectorReachBeforeFill,
// meaningVectorParams.beforeFill). A search at a cut reads the record as one of the present does,
// past fillRecordRead.done's answer of not done at a cut: its arms read the present copies, which
// hold every vector a window at the cut may keep (searchAsOfMeaningBody). It reads the record as
// the server reads its other fills' records: a true answer is kept for the life of the process, and
// a false one is read again at most once a fillRecordReread.
func (s *server) meaningVectorsFilled(ctx context.Context) bool {
	return s.meaningVectorsFill.done(asof.WithoutCut(ctx), s.clock(), s.deps.Store.MeaningVectorsFillDone,
		"dispatch search: read whether the meaning vector fill is finished; the vector arms read embeddings exactly until a read answers")
}

// meaningVectorReachBeforeFill is how a search's vector arms reach its projects while
// meaning_vectors_fill has not recorded itself done (meaningVectorsFilled): each arm of a kind the
// set ranks reads every project the search reads exactly, from embeddings
// (meaningVectorParams.beforeFill), and walks none, since no partition has a graph yet. A search of
// every project reads each project q holds; the rows of no project are read as after the fill
// (meaningVectorReadsNoProject).
func meaningVectorReachBeforeFill(ctx context.Context, q store.Queryer, parameters searchParameters) (meaningVectorReach, error) {
	var reach meaningVectorReach
	if !parameters.kinds.hasVectorArm() {
		return reach, nil
	}
	reach.noProject = meaningVectorReadsNoProject(parameters)
	projects := meaningVectorReadProjects(parameters)
	if projects == nil {
		rows, err := q.Query(ctx, `select key from public.projects order by key`)
		if err != nil {
			return meaningVectorReach{}, fmt.Errorf("read the projects the meaning arms read exactly: %w", err)
		}
		if projects, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return meaningVectorReach{}, fmt.Errorf("read the projects the meaning arms read exactly: %w", err)
		}
	}
	if len(projects) == 0 {
		return reach, nil
	}
	for _, arm := range meaningVectorArmKinds {
		if arm.rankedIn(parameters.kinds) {
			if reach.exact == nil {
				reach.exact = map[int][]string{}
			}
			reach.exact[arm.search] = slices.Clone(projects)
		}
	}
	return reach, nil
}

// meaningVectorReached is true of a candidate whose project, as the expression project writes it
// from the candidate's row l, is one arm reaches: one it walks, while those walks start
// (meaningVectorGraphsGate), or one it reads exactly. It is the own-window legs' test of a
// candidate whose windows they may leave to an arm (searchOwnWindowLegs), beside
// meaningVectorNoProjectReached for a candidate of no project. It reads the gate's CTE
// (meaningVectorGraphs), which the statement writes before its arms.
func meaningVectorReached(arm *meaningVectorArmKind, project string, p meaningVectorParams) string {
	return "((coalesce(" + project + " = any(" + searchParam(p.walked(arm)) + "::text[]), false) and " + meaningVectorGraphsGate + ")" +
		" or coalesce(" + project + " = any(" + searchParam(p.exact(arm)) + "::text[]), false))"
}

// meaningVectorNoProjectReached is true of a candidate of no project, as the expression project
// writes it, where the statement binds the arms' read of the rows of no project on; only an arm
// with that read (meaningVectorArmKind.none) asks it.
func meaningVectorNoProjectReached(project string, p meaningVectorParams) string {
	return "(" + project + " is null and " + searchParam(p.noProject()) + "::boolean)"
}

const meaningVectorReadFailedLine = "dispatch search: reading how the meaning arms reach their projects failed, so the search ranks without them, marked degraded"

// meaningItemKind is what one item of a search's meaning queue reads (meaningQueue): the walk of
// one slice's graph, the exact read of one slice, the short read after a walk that handed up fewer
// rows than its limit, the read of the rows of no project, or one arm's candidate statement after
// the merge.
type meaningItemKind int

const (
	meaningWalkItem meaningItemKind = iota
	meaningExactItem
	meaningShortItem
	meaningNoneItem
	meaningCandidatesItem
)

// meaningItemMarker names each item kind in the comment that opens its statement, which a test's
// tracer and pg_stat_activity read: /* meaning walk issue */ and so on.
var meaningItemMarker = [...]string{"walk", "exact", "short", "none", "candidates"}

// meaningItemStatement is one item kind's statement for one arm: its text, the first parameter it
// binds after searchMeaningQueryArguments' own, and each parameter its text reads nowhere, which
// the item binds null and its last CTE types (meaningArmsUnreadSQL).
type meaningItemStatement struct {
	sql    string
	first  int
	unread []int
}

// meaningItemArm is an arm as its items read it: arm, whose reads and tests every item applies
// inside its read and before its limit; the q the statement opens with; at a cut, the CTEs its
// tests read (the hidden items and the item map), the cut and whether the project_key fill is done;
// the parameter of the acting credential; the name of the arm's projection, which the candidate
// statement answers; and at a cut the typed columns of the arm's selection, which every item there
// hands up as jsonb, the window test being run by the items alone.
type meaningItemArm struct {
	arm       *meaningVectorArmKind
	opener    string
	prelude   string
	window    searchWindow
	seen      int
	cut       string
	labelled  bool
	projected string
	columns   []meaningColumn
}

// meaningItemArmOf is arm's items in a search of the present, whose window and project scope choose
// their q.
func meaningItemArmOf(arm *meaningVectorArmKind, window searchWindow, projects searchProjectScope) meaningItemArm {
	seen := searchMeaningSeenParam
	if window == searchUntil {
		seen = searchMeaningSeenParamUntil
	}
	return meaningItemArm{arm: arm, opener: searchQOpenerIn(12, window, true, projects), window: window, seen: seen, projected: arm.name}
}

// meaningItemFormKey is what a statement of the present's meaning queue is written over.
type meaningItemFormKey struct {
	arm      *meaningVectorArmKind
	kind     meaningItemKind
	window   searchWindow
	projects searchProjectScope
}

// meaningItemForms keeps each statement of the present's meaning queue for the process, written
// on its first use: every value the statement reads is bound, so each is one text.
var meaningItemForms sync.Map

// meaningItemSQL is the statement of kind for arm in a search of the present over window and
// projects (meaningItemArm.statement), kept in meaningItemForms.
func meaningItemSQL(arm *meaningVectorArmKind, kind meaningItemKind, window searchWindow, projects searchProjectScope) meaningItemStatement {
	key := meaningItemFormKey{arm: arm, kind: kind, window: window, projects: projects}
	if built, ok := meaningItemForms.Load(key); ok {
		return built.(meaningItemStatement)
	}
	built, _ := meaningItemForms.LoadOrStore(key, meaningItemArmOf(arm, window, projects).statement(kind))
	return built.(meaningItemStatement)
}

// meaningItemRows is every row of the CTE cte as one jsonb array, '[]' where it holds none.
func meaningItemRows(cte string) string {
	return "coalesce((select jsonb_agg(to_jsonb(x)) from " + cte + " x), '[]')::text"
}

// statement is the item of kind's statement for a: it opens with a's q, binds
// searchMeaningQueryArguments' values, then its own from the parameter after them, so a search with
// an end date shifts none of its own; and it answers one row of a flag and its rows as one jsonb
// array of objects (meaningRow), each holding the window's copy id (meaning_id), at the present its
// owner (meaning_owner) and at a cut its project (meaning_project) and the arm's selection, and the
// distance the item ranks it by (meaning_distance).
//
//   - The walk (own: the project, the query's prefix or bits, the limit) reads the one graph of the
//     project's partition of the arm's kind, its every test inside the walk before the limit, the
//     project a scalar, so its plan reads and locks one partition, and the kind a literal, so the
//     planner proves the graph's predicate. It answers its graph's gate (meaningGraphCurrentSQL).
//     The answer is unordered: Go orders it. At a cut it computes the arm's selection before its
//     limit and reads no source vector.
//   - The exact read (own: the project) orders every copy of the kind in the partition by its full
//     vector's distance and keeps the arm's candidates of those that pass its tests; at a cut it
//     reads embeddings by kind and label as the arm at a cut does, and until the project_key fill
//     is done also the rows labelled with no project whose item is of the project.
//   - The short read (own: the project, the rows the walk handed up) counts the copies that pass
//     the walk's tests, at most one more than the walk handed up, and reads the slice exactly where
//     it found more; its flag is that choice.
//   - The read of the rows of no project reads them exactly from embeddings, under the owner's rule,
//     before its limit, with the arm's selection.
//   - The candidate statement (own at the present: the kept walk rows' projects, ids and owners,
//     the projects they come from, the kept exact rows' projects, ids, owners and distances, and for
//     an arm with a read of the rows of no project those rows as jsonb; at a cut the kept walk rows'
//     objects and every other kept row's) reads each kept walk row's full vector by its partition's
//     primary key, the partitions pruned to the walk rows' projects, keeps the arm's candidates of
//     those and the other kept rows by distance, and answers the arm's projection as jsonb in the
//     page's column shape (meaningArmRow). It applies no test again: each item applied every test
//     on the same snapshot. At a cut it reads each kept walk row's source vector by embeddings'
//     primary key and builds no item map.
func (a meaningItemArm) statement(kind meaningItemKind) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	credential := searchParam(a.seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(a.window)
	if a.cut != "" {
		tests += `
     and ` + k.atCut(a.cut, credential)
	}
	source := meaningVectorSourceRead(k.kind, "$11", a.cut, false)
	scope := ` and v.kind = '` + k.kind + `' and v.model = $11`
	row := func(project, distance string) string {
		if a.cut == "" {
			return "v.id as meaning_id, v.owner_id as meaning_owner, " + distance + " as meaning_distance"
		}
		return "v.id as meaning_id, " + project + " as meaning_project, " + k.selection + ",\n         " + distance + " as meaning_distance"
	}
	marker := "/* meaning " + meaningItemMarker[kind] + " " + k.graph.Key
	if a.cut != "" {
		marker += " cut"
	}
	var body, answer string
	own := 0
	switch kind {
	case meaningWalkItem:
		project, order := param(0), k.walkOrder(param(1))
		own = 3
		body = `meaning_vector_graphs as materialized (
  ` + meaningGraphCurrentSQL("array["+project+"::text]", k.graph.Key) + `
),
` + k.name + `_walk as materialized (
  select ` + row("v.project_key", "("+order+")::float8") + `
    from meaning_vectors v` + k.reads + source + `, q` + k.cutReads + `
   where ` + meaningVectorGraphsGate + ` and v.project_key = ` + project + scope + tests + `
   order by ` + order + `
   limit ` + param(2) + `
),
`
		answer = "select (select current from meaning_vector_graphs), " + meaningItemRows(k.name+"_walk")
	case meaningExactItem, meaningShortItem:
		project := param(0)
		own = 1
		copies := `select v.project_key, v.kind, v.id, v.owner_id, v.model, v.embedding <=> $9::vector::halfvec(1536) as distance
            from meaning_vectors v
           where v.project_key = ` + project + scope
		exactSource, where := source, "true"
		if a.cut != "" {
			labelled := func(labels string) string {
				return `select v.project_key, v.kind, v.id, v.model, v.covers, (v.embedding <=> $9::vector) + 0 as distance
            from embeddings v
           where ` + labels + scope + ` and v.embedding is not null
             and v.embedded_at <= ` + a.cut + ` and ` + meaningVectorTestNeutral("v.embedded_hash = v.content_hash")
			}
			copies, exactSource = labelled("v.project_key = "+project), `
    cross join lateral (select v.id, v.covers) e`
			if !a.labelled {
				copies += "\n           union all\n" + labelled("v.project_key is null")
				if k.projectAtCut != "" {
					where = "(v.project_key is not null or " + k.projectAtCut + " = " + project + ")"
				}
			}
		}
		flag := "true"
		if kind == meaningShortItem {
			walked := param(1)
			own = 2
			body = `counted as materialized (
  select count(*) as n from (
    select 1
      from meaning_vectors v` + k.reads + source + `, q` + k.cutReads + `
     where v.project_key = ` + project + scope + tests + `
     limit ` + walked + ` + 1) s
),
`
			where += " and (select n from counted) > " + walked
			flag = "(select n from counted) > " + walked
		}
		body += k.name + `_exact as materialized (
  select ` + row(project+"::text", "v.distance") + `
    from (` + copies + `
           order by distance) v` + k.reads + exactSource + `, q` + k.cutReads + `
   where ` + where + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
		answer = "select " + flag + ", " + meaningItemRows(k.name+"_exact")
	case meaningNoneItem:
		selection := "e.id as meaning_id, " + k.selection + ",\n         e.embedding <=> $9::vector as meaning_distance"
		atCut := ""
		if a.cut != "" {
			selection = "e.id as meaning_id, null::text as meaning_project, " + k.selection + ",\n         e.embedding <=> $9::vector as meaning_distance"
			atCut = "\n     and e.embedded_at <= " + a.cut + " and " + k.atCut(a.cut, credential)
		}
		body = k.name + `_none as materialized (
  select ` + selection + `
    from embeddings e` + k.none.reads + `, q` + k.cutReads + `
   where e.kind = '` + k.kind + `' and e.project_key is null
     and e.embedding is not null and e.model = $11
     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + atCut + `
     and ` + k.none.where(credential) + k.filters(a.window) + `
   order by (e.embedding <=> $9::vector) + 0
   ` + searchWindowLimit + `
),
`
		answer = "select true, " + meaningItemRows(k.name+"_none")
	case meaningCandidatesItem:
		if a.cut == "" {
			own = 8
			none := ""
			if k.none != nil {
				own = 9
				none = `
    union all
    select * from jsonb_to_recordset(` + param(8) + `::jsonb) as n(` + meaningColumnsSQL(k.noneColumns) + `, meaning_distance float8)`
			}
			body = `meaning_keyed as (
  select w.project_key, w.id, w.owner_id, m.embedding <=> $9::vector::halfvec(1536) as distance
    from unnest(` + param(0) + `::text[], ` + param(1) + `::text[], ` + param(2) + `::text[]) as w(project_key, id, owner_id)
    cross join lateral (select m.embedding from meaning_vectors m
                         where m.project_key = w.project_key and m.project_key = any(` + param(3) + `::text[])
                           and m.kind = '` + k.kind + `' and m.id = w.id
                        offset 0) m
  union all
  select * from unnest(` + param(4) + `::text[], ` + param(5) + `::text[], ` + param(6) + `::text[], ` + param(7) + `::float8[]) as x(project_key, id, owner_id, distance)
),
` + k.name + `_candidates as (
  select * from (
    select ` + k.selection + `, v.distance
      from (select * from meaning_keyed order by distance ` + searchWindowLimit + `) v` + k.reads + source + `, q` + none + `
  ) u
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
		} else {
			own = 2
			body = k.name + `_candidates as (
  select * from (
    select ` + meaningColumnNames(a.columns, "w") + `, s.embedding <=> $9::vector as distance
      from jsonb_to_recordset(` + param(0) + `::jsonb) as w(meaning_id text, ` + meaningColumnsSQL(a.columns) + `)
      cross join lateral (select s.embedding from embeddings s
                           where s.kind = '` + k.kind + `' and s.id = w.meaning_id
                          offset 0) s
    union all
    select ` + meaningColumnNames(a.columns, "x") + `, x.meaning_distance
      from jsonb_to_recordset(` + param(1) + `::jsonb) as x(` + meaningColumnsSQL(a.columns) + `, meaning_distance float8)
  ) u
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
		}
		answer = "select true, coalesce((select jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + ") from " + a.projected + " a(" + meaningArmColumnNames + ")), '[]')::text"
	}
	prelude := a.prelude
	if kind == meaningCandidatesItem {
		prelude = ""
	}
	text := marker + " */" + a.opener + prelude + body
	unread := searchParamsUnread(text+answer, first+own-1)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}

// meaningGraphCurrentSQL is true where the graph of kind key of every project of projects, an
// expression of a text array, is the graph the transaction's snapshot names, by its OID and its
// file, and its partition's file is too, and false where any project has no such graph: the gate
// each walk reads in its own statement, since a gate read before the walk, prepared earlier, can
// still see an old graph once after a swap, and the check its batch makes after it, which sees a
// swap that landed after the walk planned. The graph's name is store.MeaningGraphName's.
func meaningGraphCurrentSQL(projects, key string) string {
	return `select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid) end), false) as current
    from unnest(` + projects + `) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '` + store.MeaningGraphName("", key) + `'`
}

// meaningSlice is one arm's slice of one project, as the reach read it: whether it is read
// exactly, walked, or its graph is cold or missing, and its copies, the statistics' estimate
// uncapped (store.ReadMeaningReach).
type meaningSlice struct {
	arm     *meaningVectorArmKind
	project string
	reach   store.MeaningReach
}

// meaningGraphKindOf is arm's graph kind as this server runs it: a test's bound of exact reads
// (meaningVectorExactWindows, a negative one or forceMeaningVectorWalk reading no slice exactly) and
// its tuning (meaningGraphTuning) applied to the store's.
func (s *server) meaningGraphKindOf(arm *meaningVectorArmKind) store.MeaningGraphKind {
	kind := arm.graph
	switch {
	case s.forceMeaningVectorWalk, s.meaningVectorExactWindows < 0:
		kind.ExactBound = 0
	case s.meaningVectorExactWindows > 0:
		kind.ExactBound = int(s.meaningVectorExactWindows)
	}
	if s.meaningGraphTuning != nil {
		kind = s.meaningGraphTuning(kind)
	}
	return kind
}

// readMeaningSlices reads, on q, each slice of arms in projects (nil for every project) by its
// kind's bound as this server runs it (store.ReadMeaningReach, meaningGraphKindOf), in arms' order,
// each arm's projects sorted: q's catalog names the graphs its walks walk, and q's snapshot is
// theirs.
func (s *server) readMeaningSlices(ctx context.Context, q store.Queryer, arms []*meaningVectorArmKind, projects []string) ([]meaningSlice, error) {
	if len(arms) == 0 || (projects != nil && len(projects) == 0) {
		return nil, nil
	}
	kinds := make([]store.MeaningGraphKind, len(arms))
	for index, arm := range arms {
		kinds[index] = s.meaningGraphKindOf(arm)
	}
	read, err := store.ReadMeaningReach(ctx, q, projects, kinds)
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	var out []meaningSlice
	for _, arm := range arms {
		byProject := read[arm.graph.Key]
		for _, project := range slices.Sorted(maps.Keys(byProject)) {
			out = append(out, meaningSlice{arm: arm, project: project, reach: byProject[project]})
		}
	}
	return out, nil
}
