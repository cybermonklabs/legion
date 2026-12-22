package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	// Only the vector forms' arms, whose rows the prewarm reads (prewarmMeaningVectorRows), set them.
	rowsJoins, rowsCounted string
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
// (searchMeaningVectorArms), then the vector forms' document and comment arms
// (meaningVectorFormArms). It is one variable built from both lists: Go initializes a package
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

// meaningVectorReach is how a search's vector arms reach the projects it reads, read in its own
// transaction (meaningVectorReachOf): for each kind they rank, by its place in searchIndexedKinds,
// the projects walked and the projects read exactly, the projects skipped, whether the arms read
// the rows of no project (a search of every project), and whether reading it failed. A search runs
// the vector forms where an arm of theirs reaches anything (meaningVectorReachIn, forms), and is
// degraded where such an arm skips a project or its read failed (partial).
type meaningVectorReach struct {
	walked, exact, skipped map[int][]string
	noProject, failed      bool
}

// runs reports whether any vector arm reaches a project or the rows of no project.
func (r meaningVectorReach) runs() bool {
	return r.noProject || len(r.walked) > 0 || len(r.exact) > 0
}

// walks reports whether any vector arm walks a graph.
func (r meaningVectorReach) walks() bool {
	return len(r.walked) > 0
}

// arguments is what the vector forms bind after everything else, in meaningVectorParams' order,
// and nothing where the search runs no vector form.
func (r meaningVectorReach) arguments() []any {
	if !r.runs() {
		return nil
	}
	return r.argumentsOf(meaningVectorArmKinds)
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

// partial reports, on the search's transaction tx after its statement, whether its answer falls
// short of the arms' meaning: reading the reach failed, an arm skipped a project whose graph no
// search may walk now, or a rebuild's swap kept a walk from starting or landed after it
// (meaningVectorGraphsHeld).
func (r meaningVectorReach) partial(ctx context.Context, tx pgx.Tx) bool {
	return r.failed || len(r.skipped) > 0 || (r.walks() && !meaningVectorGraphsHeld(ctx, tx, r.walkedProjects()))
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

// meaningVectorReachOf reads, on q, how the vector arms of parameters' kinds reach the projects it
// reads (store.ReadMeaningVectorReach), walking a project only where walkable says this process may
// (meaningVectorWalkable), with exact as the size bound of an exact read. A project an arm can
// neither read exactly nor walk is skipped, or read exactly by an arm that asks for that
// (meaningVectorArmKind.exactWhenUnwalkable). A set that ranks no registered arm's kind, and a
// search of no readable project, reach nothing.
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

// explainSearchReach answers how the vector arms of a search like parameters reach its projects on
// this database (meaningVectorReachOf), with no process's published state: ExplainSearch runs from
// a pool, so it walks each graph the database records as read into shared buffers under the epoch
// of the server's current start. Until meaning_vectors_fill has recorded itself done, read on tx
// (store.ReadMeaningVectorsFillDone), it is the reach before the fill
// (meaningVectorReachBeforeFill).
func explainSearchReach(ctx context.Context, tx pgx.Tx, parameters searchParameters) (meaningVectorReach, error) {
	if parameters.versions != nil || !parameters.kinds.hasVectorArm() {
		return meaningVectorReach{}, nil
	}
	filled, err := store.ReadMeaningVectorsFillDone(ctx, tx)
	if err != nil {
		return meaningVectorReach{}, err
	}
	if !filled {
		return meaningVectorReachBeforeFill(ctx, tx, parameters)
	}
	return meaningVectorReachOf(ctx, tx, parameters, store.MeaningVectorExactWindows, func(string) bool { return true })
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

const meaningVectorReadFailedLine = "dispatch search: reading how the meaning vector arms reach their projects failed, so the search ranks documents and comments without them, marked degraded"
