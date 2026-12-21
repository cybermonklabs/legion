package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The document and comment meaning arms of a search of the present read meaning_vectors
// (migration 20261212052520): one list partition of every project's searchable windows, each
// named project's partition with an HNSW index of its own over the first 1,024 dimensions of each
// window's vector (store.BuildMeaningVectorIndexes). A partition holds only copies every reader of
// its project may read: a write that hides an owner deletes its copies in its own transaction
// (migration 20261215200438), and no searchable kind's window covers a block only some readers
// may see (TestNoMeaningVectorKindCoversANodeReservedForItsAuthor). So no reader's walk passes a
// vector that reader may not read, and rows outside a reader's access change none of that
// reader's results (TestAHiddenRowChangesNoReadersMeaningResults).
//
// Each arm reaches each project the search reads one of three ways, decided per kind and per
// project in the search's own transaction (meaningVectorReach, store.ReadMeaningVectorReach): a
// project whose partition holds at most store.MeaningVectorExactWindows copies of the arm's kind
// is read exactly, every such copy by its full vector's distance; a larger one is walked through
// its graph where a pass has read the graph into shared buffers (MeaningVectorResidency); and a
// larger one whose graph is not so read, in the seconds after the server starts, in the minutes
// after the database restarts, and until the pass after a rebuild of the graph, is skipped: its
// documents and comments take the meaning of their own windows where their keyword arms keep them
// (searchOwnWindowLegs), and the answer is marked degraded (contracts.SearchDegradedMeaningPartial).
// No arm reads a graph of every project's vectors. A comment of no project, one on an agent
// conversation's file, has no copy in any partition: a search of every project reads such
// comments exactly from embeddings, its owner rule tested before any limit.
//
// Each arm walks the partitions of its walked projects in one ordered scan, a merge of each
// partition's graph walk by the prefix distance (meaningVectorPrefixDistance), and joins each
// walked window to its owner, its source embeddings row and q inside the walk, so that a window
// the reader may not see, one whose owner is in another project than the partition's (a move a
// repair has not reached yet), one whose source changed since it was embedded (embedded_hash is
// not content_hash), or one q's filters leave out takes no place in the walk's limit. The walk
// stops at meaningVectorWalkDepth windows; the arm keeps the searchWindowCandidates of them
// nearest by the full vector, the window's whole halfvec(1536) in meaning_vectors, which the
// partition's prewarm reads with its TOAST. The exact read takes the same tests in the order of
// the full vector's distance. Its cosine distance is the full vector's at half precision: on the
// production-shaped seeded corpus of 2026-12-09 it differed from the vector(1536) distance every
// other arm reads off embeddings by at most 1.7e-5 over the windows the two re-ranks shared, so it
// sits on the scale the fusion's meaning list and the floor read (searchBM25FusedSQL,
// searchMeaningFloor).
//
// The walk runs under the meaning scan's own settings (searchMeaningScan): hnsw.ef_search 400,
// hnsw.iterative_scan relaxed_order, and pgvector's default hnsw.max_scan_tuples, 20,000. On the
// INFRA partition of the production-shaped seeded corpus of 2026-12-09 (synthetic vectors), 20,000
// tuples left the document walk at 2,354 windows on average (documents are 11.6% of the partition)
// and 100,000 at 2,781; recall@100 against an exact search was 1.0 either way, and 0.999 for
// comments, so the walk keeps the default.

// meaningVectorWalkDepth is how many windows a vector arm walks before it re-ranks them by the
// full vector. On the INFRA partition of the production-shaped seeded corpus of 2026-12-09 (149,057
// windows, m 48, ef_construction 400) re-ranking 3,000 walked candidates by the full halfvec gave
// recall@100 of 0.986 mean and 0.939 at the fifth percentile against an exact search, and 2,000
// gave 0.976 and 0.91.
const meaningVectorWalkDepth = 3000

// meaningVectorPrefixDistance is the walk's order: the cosine distance between a window's stored
// embedding_prefix, its vector's first 1,024 dimensions, which each partition's HNSW index holds,
// and the same prefix of the query's ($9). The planner folds the query's side to a constant under
// the custom plan every meaning scan takes (searchMeaningScan's plan_cache_mode), so the index can
// serve it, and the walk reads no full vector to order a window.
const meaningVectorPrefixDistance = `v.embedding_prefix <=> subvector($9::vector, 1, 1024)::halfvec(1024)`

// hasVectorArm reports whether this set ranks a kind whose meaning arm reads meaning_vectors: a
// document or a comment.
func (k searchKinds) hasVectorArm() bool {
	return k&searchMeaningUnindexedKinds != searchMeaningUnindexedKinds
}

// meaningVectorParams is where a statement whose vector arms read meaning_vectors binds what they
// reach, in the order meaningVectorReach.arguments gives it, from its parameter first
// (searchBM25Params.vectors): for each arm of meaningVectorArmKinds, in that order, the projects
// it walks and the projects it reads exactly, each a text[] (walked, exact), and after them
// whether the arms read the rows of no project (noProject, a boolean). A statement with no such
// arm has first 0, and binds none of them.
type meaningVectorParams struct{ first int }

// walked is where the statement binds the projects arm walks, and exact the projects it reads
// exactly, which follow them: two places for each arm before it in meaningVectorArmKinds.
func (p meaningVectorParams) walked(arm *meaningVectorArmKind) int {
	return p.first + 2*slices.Index(meaningVectorArmKinds[:], arm)
}
func (p meaningVectorParams) exact(arm *meaningVectorArmKind) int { return p.walked(arm) + 1 }

// noProject is where the statement binds whether the arms read the rows of no project, after
// every arm's projects.
func (p meaningVectorParams) noProject() int { return p.first + 2*len(meaningVectorArmKinds) }

// meaningVectorArmKind is one kind's part of the shared walk (searchMeaningVectorArm): everything
// that differs between the kinds, and nothing else. The skeleton reads the kind's copies from
// meaning_vectors v, its source embeddings row e (meaningVectorSourceRead) and q; the kind gives
// the owner it joins (reads, over v.owner_id), the columns the kind's projection reads (selection,
// whose window columns are e's), its live-row and visibility tests (live, over the acting
// credential), its project rule (readable) and q's filters on the kind's own columns (filters),
// and the projection that ranks its candidates. none, where the kind holds rows of no project,
// reads those rows exactly from embeddings: no partition holds a copy of them. The issue, ask and
// message arms take the same shape, each with its own owner table and join, visibility test and
// project rule.
type meaningVectorArmKind struct {
	name, kind string
	// search is the kind's place in searchIndexedKinds; a statement binds what the arm reaches at
	// its own place in meaningVectorArmKinds (meaningVectorParams).
	search     int
	selection  string
	reads      string
	live       func(credential string) string
	readable   string
	filters    func(window searchWindow) string
	projection string
	none       *meaningVectorNoProjectRead
	// rowsJoins and rowsCounted are the prewarm's own reads of each window's rows beside the arm's
	// (meaningVectorRowsSQL): its joins after the owner's reads and the source's, and the count of
	// a column of every row they and the arm's reads join, so the planner removes no join as unused.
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

// meaningVectorDocumentArm and meaningVectorCommentArm are the two kinds whose arms read
// meaning_vectors in this build, the rows of meaningVectorArmKinds.
var (
	meaningVectorDocumentArm = meaningVectorArmKind{
		name: "meaning_document", kind: refs.DocumentWindowKind, search: searchDocumentKind,
		selection: `a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at`,
		reads:    meaningVectorDocumentReads,
		live:     meaningVectorDocumentLive,
		readable: searchJoinedReadable("p.key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "a.created_by", "ds.created_at", window)
		},
		projection: searchMeaningDocumentProjection,
		rowsJoins: `
          left join lateral (select s.search from search_items s where s.kind = 'document' and s.id = a.id::text limit 1) s on true
          left join lateral (select x.slug from artifacts x where x.id::text = a.id::text limit 1) x on true`,
		rowsCounted: `count(e.covers) + count(i.updated_at) + count(p.key) + count(ds.created_at) + count(s.search) + count(x.slug)`,
	}
	meaningVectorCommentArm = meaningVectorArmKind{
		name: "meaning_comment", kind: refs.ItemComment.WindowKind(), search: searchCommentKind,
		selection: `c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at`,
		reads:    meaningVectorCommentReads,
		live:     meaningVectorCommentLive,
		readable: searchOwnedReadable(searchMeaningCommentProject, "a.session_id"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
		},
		projection: searchMeaningCommentJoinedProjection + ",\n",
		none: &meaningVectorNoProjectRead{
			reads: `
    join lateral (select * from comments c where c.id = ` + windowItemUUID + ` limit 1) c on true
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key`,
			// A comment of no project is one on a document of none, a file of an agent's
			// conversation. c.artifact_id is not null leaves out a direct post, a comment of no issue
			// and no document, which a later release writes once it drops comments_one_owner
			// (INFRA-9373) and which this build may serve beside it. a.project_key is null alone does
			// not: such a comment joins no artifact, and the null row's project_key is null too, so
			// the owner rule would read the post as a conversation that names no party, which an open
			// reader passes.
			where: func(credential string) string {
				return `c.deleted_at is null and c.issue_key is null and c.artifact_id is not null and a.project_key is null
     and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") + `
     and ` + refs.VisibleKind("comment", "c.id::text", credential) + `
     and ` + searchOwnWindowComment.blocksSeen("e", "c", credential)
			},
		},
		rowsJoins: `
          left join lateral (select s.search from search_items s where s.kind = 'comment' and s.id = c.id::text limit 1) s on true`,
		rowsCounted: `count(e.covers) + count(i.updated_at) + count(a.slug) + count(p.key) + count(s.search)`,
	}
)

// meaningVectorArmKinds is each kind whose arm reads meaning_vectors, in the order a statement
// binds what they reach (meaningVectorParams). A kind that gains a vector arm gains it by its row
// here: the arms, their parameters, the reach read, the own-window legs and the prewarm all read
// this table.
var meaningVectorArmKinds = [...]*meaningVectorArmKind{&meaningVectorDocumentArm, &meaningVectorCommentArm}

// rankedIn reports whether a set of kinds, kinds, ranks arm's kind: searchKinds marks the kinds a
// set leaves out.
func (arm *meaningVectorArmKind) rankedIn(kinds searchKinds) bool {
	return kinds&(1<<arm.search) == 0
}

// meaningVectorArmOf is the vector arm of each search kind that has one, by its place in
// searchIndexedKinds, and nil for each other kind: the own-window legs read it
// (searchOwnWindowLegs).
var meaningVectorArmOf = func() (of [len(searchIndexedKinds)]*meaningVectorArmKind) {
	for _, arm := range meaningVectorArmKinds {
		of[arm.search] = arm
	}
	return of
}()

// searchMeaningVectorArms is the arms over meaning_vectors of the kinds of meaningVectorArmKinds the
// set ranks, each in the CTE names and columns the arm it replaces gave the page
// (searchMeaningDocumentProjection, searchMeaningCommentJoinedProjection), under window's filters,
// with the acting credential at seen and what they reach at p, after the CTE their walks' gate reads
// (meaningVectorGraphs).
func searchMeaningVectorArms(window searchWindow, seen int, p meaningVectorParams, kinds searchKinds) string {
	arms := meaningVectorGraphs(p)
	for _, arm := range meaningVectorArmKinds {
		if arm.rankedIn(kinds) {
			arms += searchMeaningVectorArm(arm, window, seen, p)
		}
	}
	return arms
}

// searchMeaningVectorArm is the shared walk of one kind (k): the windows of its walked projects
// (name_walk), read from meaning_vectors v in the graph's order by the prefix distance up to
// meaningVectorWalkDepth, where meaningVectorGraphsGate holds; the windows of its exactly read
// projects (name_exact), read in the order of the full vector's distance; where k reads its rows of
// no project, those rows where the statement binds them read (name_none), read from embeddings in
// the same order; and of all of them the searchWindowCandidates nearest by the full vector
// (name_candidates), which k's projection ranks. Each read makes every test of k before its limit,
// so a window the reader may not read takes no place in it.
//
// e is the window's embeddings row, read by its key inside the walk for its covers and for the
// tests that it holds the vector of the current text (embedded_hash is content_hash) under the
// query embedder's model; its vector is never read. v's own model is tested in the walk's scan, so
// a vector of another model spends no owner read.
//
// Each test that compares two columns, the source's hashes and the owner's project with the
// partition's, is written in meaningVectorTestNeutral's form. As written, the planner prices such a
// test at Postgres's default equality selectivity, 0.5%, so it believes the walk must read 200
// times its limit to fill it, more windows than the partition holds; it then prices the ordered
// walk of the graph above a read of every window of the kind joined to its owner and sorted. On the
// production-shaped seeded corpus of 2026-12-09 that plan joined all 114,474 INFRA comment windows
// and took 37.8 s. The tests pass nearly every window, as the neutral form says.
//
// The exact read orders the partition's copies of the kind by distance in a subquery, which the
// planner keeps whole (a subquery that sorts is not pulled up), and reads the owner and tests of
// each in that order until searchWindowCandidates pass: it tests the fewest windows an exact
// answer can.
func searchMeaningVectorArm(k *meaningVectorArmKind, window searchWindow, seen int, p meaningVectorParams) string {
	credential := searchParam(seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(window)
	walk := k.name + `_walk as materialized (
  select ` + k.selection + `,
         v.embedding <=> $9::vector::halfvec(1536) as distance
    from meaning_vectors v` + k.reads + meaningVectorSourceRead(k.kind, "$11") + `, q
   where ` + meaningVectorGraphsGate + ` and v.project_key = any(` + searchParam(p.walked(k)) + `::text[]) and v.kind = '` + k.kind + `' and v.model = $11` + tests + `
   order by ` + meaningVectorPrefixDistance + `
   limit ` + strconv.Itoa(meaningVectorWalkDepth) + `
),
`
	exact := k.name + `_exact as materialized (
  select ` + k.selection + `,
         v.distance
    from (select v.project_key, v.kind, v.id, v.owner_id, v.model, v.embedding <=> $9::vector::halfvec(1536) as distance
            from meaning_vectors v
           where v.project_key = any(` + searchParam(p.exact(k)) + `::text[]) and v.kind = '` + k.kind + `' and v.model = $11
           order by distance) v` + k.reads + meaningVectorSourceRead(k.kind, "$11") + `, q
   where true` + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
	reads := "select * from (select * from " + k.name + "_walk order by distance " + searchWindowLimit + ") w\n   union all select * from " + k.name + "_exact"
	none := ""
	if k.none != nil {
		none = k.name + `_none as materialized (
  select ` + k.selection + `,
         e.embedding <=> $9::vector as distance
    from embeddings e` + k.none.reads + `, q
   where ` + searchParam(p.noProject()) + `::boolean and e.kind = '` + k.kind + `' and e.project_key is null
     and e.embedding is not null and e.model = $11
     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
     and ` + k.none.where(credential) + k.filters(window) + `
   order by (e.embedding <=> $9::vector) + 0
   ` + searchWindowLimit + `
),
`
		reads += "\n   union all select * from " + k.name + "_none"
	}
	return walk + exact + none + k.name + `_candidates as (
  select * from (` + reads + `) u
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
}

// meaningVectorTestNeutral writes test, true, false or null, as a null test of the same value
// that passes where test is true, as searchPlanNeutral writes an access test and for the same
// reason: the planner prices a null test of an expression it has no statistics of as passing
// nearly every row (searchMeaningVectorArm).
func meaningVectorTestNeutral(test string) string {
	return `(nullif(` + test + `, false) is not null)`
}

// meaningVectorDocumentReads is the document arm's reads of a walked window's owner: its artifact
// by its key, the artifact's issue, its project and its document's search row. The arm's walk
// (meaningVectorDocumentArm) and the prewarm of the rows it reads (meaningVectorRowsSQL) both join
// it, so the prewarm reads what a walk reads.
var meaningVectorDocumentReads = `
    join lateral (select * from artifacts a where a.id = ` + store.CanonicalUUID("v.owner_id") + ` limit 1) a on true
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true`

// meaningVectorCommentReads is the comment arm's reads of a walked window's owner: its comment by
// its key, the comment's issue, its document and that document's project, as
// meaningVectorDocumentReads is the document arm's.
var meaningVectorCommentReads = `
    join lateral (select * from comments c where c.id = ` + store.CanonicalUUID("v.owner_id") + ` limit 1) c on true
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key`

// meaningVectorDocumentLive is the document arm's tests of a walked window's live rows that read a
// table: the owner is a document of the walked partition's project that is not deleted (a delete of
// an earlier build kept the artifact's rows and marked it in artifact_deletions; this build's
// removes the artifact row, which no walk then joins; the arm over embeddings and the keyword arms
// read the mark the same way), the reader may see its node (refs.VisibleKind, one read of
// graph_nodes by its key), and the reader may see every block the window covers
// (searchOwnWindowKind.blocksSeen, the test the own-window legs make), with the acting credential
// at seen. A hiding write deletes the owner's copies in its own transaction, so these tests find
// no hidden owner in a search's snapshot; they stay for a write made with the hiding triggers
// disabled, and for a text change, which hides nothing.
//
// The deleted test is written in meaningVectorTestNeutral's form. A bare not exists becomes an
// anti join, and over an artifact_deletions without statistics (empty, as production's is) the
// planner took it to pass 80 of 17,490 INFRA document windows, gave up the graph walk for a read
// of every window sorted by distance, and ran every test of the walk on all of them: 798 ms of
// the arm's 1,328 on the production-shaped seeded corpus of 2026-12-09. Inside the expression it
// stays one probe of artifact_deletions' key for each window the walk reaches.
func meaningVectorDocumentLive(seen string) string {
	return `a.kind = 'doc' and ` + meaningVectorTestNeutral("a.project_key = v.project_key") + `
     and ` + meaningVectorTestNeutral("not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)") + `
     and ` + refs.VisibleKind("artifact", "a.ref_key", seen) + `
     and ` + searchOwnWindowDocument.blocksSeen("e", "a", seen)
}

// meaningVectorCommentLive is the comment arm's tests of a walked window's live rows that read a
// table: the comment is not deleted, its project (searchMeaningCommentProject) is the walked
// partition's, the reader may see its node, and the reader may see every block the window covers,
// as meaningVectorDocumentLive is the document arm's.
func meaningVectorCommentLive(seen string) string {
	return `c.deleted_at is null and ` + meaningVectorTestNeutral(searchMeaningCommentProject+" = v.project_key") + `
     and ` + refs.VisibleKind("comment", "c.id::text", seen) + `
     and ` + searchOwnWindowComment.blocksSeen("e", "c", seen)
}

// meaningVectorArmFinds is true where the vector arm of own's kind can find the leg's row l
// (searchOwnWindowLeg) in its project's partition: the partition holds a copy of it, of the
// search's model, whose source holds the vector of its current text and whose blocks the reader may
// see. A candidate the arm can find takes its meaning from the arm, so its leg reads none of its
// windows. It sits beside the walk it must match: the walk's own project rule for a comment is
// searchMeaningCommentProject over the walked row's aliases, and this is the same rule, a comment's
// issue's project or its document's, over the leg's (searchOwnWindowComment's project).
func meaningVectorArmFinds(own searchOwnWindowKind, credential string) string {
	return `select from meaning_vectors v` + meaningVectorSourceRead(own.windowKind, "$11") + `
                            where v.project_key = ` + own.project + ` and v.kind = '` + own.windowKind + `'
                              and v.owner_id = l.id and v.model = $11
                              and ` + own.blocksSeen("e", own.blockRow, credential)
}

// meaningVectorNoProjectFinds is meaningVectorArmFinds for a leg's row l of no project, which the
// arm reads from embeddings (meaningVectorNoProjectRead): l holds a window of the search's model
// whose source holds the vector of its current text and whose blocks the reader may see. The leg's
// keyword read tested l's owner rule already.
func meaningVectorNoProjectFinds(own searchOwnWindowKind, credential string) string {
	return `select from embeddings e
                            where e.kind = '` + own.windowKind + `' and split_part(e.id, '#', 1) = ` + own.ownerKey + `
                              and e.embedding is not null and e.model = $11
                              and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
                              and ` + own.blocksSeen("e", own.blockRow, credential)
}

// meaningVectorSourceRead is a walk's read of a window's source embeddings row by its key, for
// kind, under the model at model: its covers, and its hashes and model, which the walk tests.
func meaningVectorSourceRead(kind, model string) string {
	return `
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = '` + kind + `' and e.id = v.id and e.embedding is not null and e.model = ` + model + `
                     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
                   limit 1) e on true`
}

// meaningVectorRowsSQL reads, for the next $4 windows of arm's kind after the window $3 of the
// partition of the project at $1, every row a search with the arms reads for each window beside the
// partition: the window's source embeddings row, the owner's rows, the owner's graph_nodes row and
// the graph_nodes row of each block the window covers, which the walk reads (with the acting
// credential at $2), and the owner item's search_items row and, for a document, its artifact by its
// text key, which the page's count and visibility reads take for each candidate the arms add
// (arm.rowsJoins). It answers the windows it read, the last of them by key, and the rows the joins
// read. Hash and merge joins are off for the read (prewarmMeaningVectorRowsBatch), so each row is
// read by the same index probe the search makes and the read leaves that index's pages and the
// row's page in shared buffers. Each joined row's columns are counted (arm.rowsCounted), so no join
// is removed as unused.
func meaningVectorRowsSQL(arm *meaningVectorArmKind) string {
	return `with v as materialized (
  select v.project_key, v.kind, v.id, v.owner_id, v.model from meaning_vectors v
   where v.project_key = $1 and v.kind = '` + arm.kind + `' and v.id > $3 order by v.id limit $4
)
select (select count(*) from v), (select max(v.id) from v), (select ` + arm.rowsCounted + `
          from v` + arm.reads + meaningVectorSourceRead(arm.kind, "v.model") + arm.rowsJoins + `
         where ` + arm.live("$2") + `)`
}

// meaningVectorReach is how a search's vector arms reach the projects it reads, read in its own
// transaction (meaningVectorReachOf): for each kind they rank, by its place in searchIndexedKinds,
// the projects walked and the projects read exactly, the projects skipped, whether the arms read
// the rows of no project (a search of every project), and whether reading it failed. A search runs
// the vector forms where any arm reaches anything (forms), and is degraded where any project is
// skipped or the read failed (partial).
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

// forms is the meaning statements of set a search with this reach runs: set's vector forms where
// any arm reaches anything, and its own otherwise.
func (r meaningVectorReach) forms(set *searchStatements) *searchMeaningForms {
	if r.runs() {
		return set.vectors
	}
	return &set.searchMeaningForms
}

// shapeSuffix is what a search with this reach adds to the shape its record names:
// searchShapeVectors where it runs the vector forms, and nothing otherwise.
func (r meaningVectorReach) shapeSuffix() string {
	if r.runs() {
		return searchShapeVectors
	}
	return ""
}

// arguments is what the vector forms bind after everything else, in meaningVectorParams' order,
// and nothing where the search runs no vector form.
func (r meaningVectorReach) arguments() []any {
	if !r.runs() {
		return nil
	}
	list := func(projects []string) []string {
		if projects == nil {
			return []string{}
		}
		return projects
	}
	arguments := make([]any, 0, 2*len(meaningVectorArmKinds)+1)
	for _, arm := range meaningVectorArmKinds {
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

// meaningVectorReadProjects is the projects a search of the present reads: its one project, the
// projects it names, each kept where the caller may read it, or nil for a search of every project,
// which reads each project the caller may read (viewer.All) or the ones it names (viewer.Sees).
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
// (meaningVectorWalkable), with exact as the size bound of an exact read. A search at a cut, a set
// that ranks neither documents nor comments, and a search of no readable project reach nothing.
func meaningVectorReachOf(ctx context.Context, q store.Queryer, parameters searchParameters, exact int64, walkable func(project string) bool) (meaningVectorReach, error) {
	var reach meaningVectorReach
	if parameters.versions != nil || !parameters.kinds.hasVectorArm() {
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
				if walkable(project) {
					add(&reach.walked, arm.search, project)
				} else {
					add(&reach.skipped, arm.search, project)
				}
			default:
				add(&reach.skipped, arm.search, project)
			}
		}
	}
	return reach, nil
}

// meaningVectorWalkable is whether this process may walk project's graph: its last pass published
// it (MeaningVectorResidency). The database's record decides the rest (store.ReadMeaningVectorReach).
func (s *server) meaningVectorWalkable(project string) bool {
	if s.forceMeaningVectorWalk {
		return true
	}
	warm := s.deps.MeaningVectors.warm.Load()
	if warm == nil {
		return false
	}
	_, ok := warm.projects[project]
	return ok
}

// meaningVectorExact is the size bound of an exact read this server runs under:
// store.MeaningVectorExactWindows, a test's bound (meaningVectorExactBound), or -1 where a test
// makes every arm walk (forceMeaningVectorWalk), which no project's copies are at or below.
func (s *server) meaningVectorExact() int64 {
	switch {
	case s.forceMeaningVectorWalk:
		return -1
	case s.meaningVectorExactBound != 0:
		return s.meaningVectorExactBound
	}
	return store.MeaningVectorExactWindows
}

// explainSearchReach answers how the vector arms of a search like parameters reach its projects on
// this database (meaningVectorReachOf), with no process's published state: ExplainSearch runs from
// a pool, so it walks each graph the database records as read into shared buffers under the epoch
// of the server's current start.
func explainSearchReach(ctx context.Context, tx pgx.Tx, parameters searchParameters) (meaningVectorReach, error) {
	return meaningVectorReachOf(ctx, tx, parameters, store.MeaningVectorExactWindows, func(string) bool { return true })
}

// meaningVectorsMayRun reports whether a search's statement may run a vector arm: the server has
// the arms (Deps.MeaningVectors), the search is of the present and its set ranks documents or
// comments. runSearch reads it before it takes a meaning slot, as it reads whether the set runs any
// other meaning arm: a project small enough is read exactly whatever is warm.
func (s *server) meaningVectorsMayRun(parameters searchParameters) bool {
	return s.deps.MeaningVectors != nil && parameters.versions == nil && parameters.kinds.hasVectorArm()
}

// meaningVectorReachIn is how a search's vector arms reach its projects, read on its own
// transaction tx (meaningVectorReachOf): tx's catalog names the graphs it walks and their files,
// and tx's snapshot is the walk's. The read runs in a savepoint of its own, as
// embeddingProjectKeysFilled's does: a failure answers no reach, marked failed, which runs the
// statement without the vector arms, marked degraded where the set ranks their kinds
// (meaningVectorReach.partial), and rolls the savepoint back.
//
// Before the read, the savepoint plans a statement over the partitions of the projects the search
// reads (meaningVectorLocksSQL), which takes ACCESS SHARE on each partition and on each of its
// indexes, and a read that answers releases the savepoint, so those locks last to the transaction's
// end. A rebuild that gives the partition or the graph a new file under the same OID, a REINDEX, a
// VACUUM FULL or a CLUSTER, needs a lock that conflicts with them, so one started after the read
// waits for the search to end rather than land between the read and the statement that walks.
//
// REINDEX CONCURRENTLY is not held off by any lock a search can take: its swap takes none that
// conflicts with ACCESS SHARE, and it waits only for transactions whose snapshot predates the
// rebuild's validation. On PostgreSQL 18.6 it swapped a new graph in under a search that began
// after that validation and held these locks, whose next statement planned its walk over the new
// graph; only the marking of the old graph dead waited for the search. The swap changes which
// index the name `<partition>_hnsw` names, and the search's repeatable-read snapshot
// (beginSearchScan) still shows the old one, so the statement that walks reads again, once
// planned, whether the catalog names the graphs and files the snapshot named
// (meaningVectorGraphsGate). Where a swap landed, no walk starts, the own-window legs read the
// windows of the walked projects' candidates, and the search is marked degraded
// (meaningVectorGraphsHeld).
func (s *server) meaningVectorReachIn(ctx context.Context, tx pgx.Tx, parameters searchParameters) meaningVectorReach {
	if !s.meaningVectorsMayRun(parameters) {
		return meaningVectorReach{}
	}
	read, err := tx.Begin(ctx)
	if err != nil {
		slog.Warn(meaningVectorReadFailedLine, "error", err)
		return meaningVectorReach{failed: true}
	}
	var reach meaningVectorReach
	_, err = read.Exec(ctx, meaningVectorLocksSQL, meaningVectorReadProjects(parameters))
	if err == nil {
		reach, err = meaningVectorReachOf(ctx, read, parameters, s.meaningVectorExact(), s.meaningVectorWalkable)
	}
	if err == nil {
		err = read.Commit(ctx)
	}
	if err != nil {
		_ = read.Rollback(context.WithoutCancel(ctx))
		slog.Warn(meaningVectorReadFailedLine, "error", err)
		return meaningVectorReach{failed: true}
	}
	return reach
}

// meaningVectorLocksSQL takes ACCESS SHARE on the partition of each project at $1, every
// partition where $1 is null, and on each of its indexes, its graph among them, until the
// transaction it runs in ends, and reads no row: the planner opens and locks every partition
// pruning leaves in, with its indexes, and it plans under the custom plan every meaning scan takes
// (searchMeaningScan's plan_cache_mode), so it prunes by $1 and locks no other project's
// partition. On a test database of 22 projects in a local container it took 0.23 ms for one
// project and 0.91 ms for 22 (medians of 200 warm runs, round trip included).
const meaningVectorLocksSQL = `select 1 from public.meaning_vectors where $1::text[] is null or project_key = any($1::text[]) limit 0`

// meaningVectorGraphsSQL is one row whose current is true where, for every project in the text[]
// expression projects, the index the transaction's snapshot names `<partition>_hnsw` is the one
// the catalog names so now, and the partition and that index hold the files the snapshot gives
// them, and false where projects is empty. The snapshot's view is read from pg_class; the
// catalog's current one through to_regclass and pg_relation_filenode, which read the catalog's own
// cache, as the planner does, so a swap the planner saw is seen here too. The snapshot is the one
// the search read the graphs in only because a search of the present is a repeatable-read
// transaction (beginSearchScan): under read committed both views would be the statement's own and
// the gate would hold whatever was swapped. In one project's statement the read took 0.05 ms, and
// the statement's median moved from 62.2 to 62.5 ms against the same text with the gate written
// true.
func meaningVectorGraphsSQL(projects string) string {
	return `select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid) end), false) as current
    from unnest(` + projects + `) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on ` + store.MeaningVectorGraphOf("c", "x")
}

// meaningVectorGraphs is the CTE meaningVectorGraphsGate reads, over the projects every arm walks
// (p's walked parameters). It also names the parameters a statement binds that an arm the set does
// not rank leaves unread - that arm's projects and whether the rows of no project are read - so each
// has a type, as PostgreSQL requires of every parameter bound (meaningVectorReachColumns).
func meaningVectorGraphs(p meaningVectorParams) string {
	walked := make([]string, 0, len(meaningVectorArmKinds))
	for _, arm := range meaningVectorArmKinds {
		walked = append(walked, searchParam(p.walked(arm))+"::text[]")
	}
	return `meaning_vector_graphs as materialized (
  select ` + strings.Join(append([]string{"g.current"}, meaningVectorReachColumns(p, false)...), ", ") + `
    from (` + meaningVectorGraphsSQL(strings.Join(walked, " || ")) + `) g
),
`
}

// meaningVectorReachColumns is the typed columns of what the vector arms reach, at the parameters p
// places them, that a statement's meaning_vector_graphs names: for each arm in
// meaningVectorArmKinds' order its walked projects where walked is set (the page statement, which
// binds them in place of the walks) and its exact projects, then whether the rows of no project are
// read. The vector forms and the page statement both name them through it (meaningVectorGraphs,
// meaningArmsBoundSQL).
func meaningVectorReachColumns(p meaningVectorParams, walked bool) []string {
	var columns []string
	for _, arm := range meaningVectorArmKinds {
		if walked {
			columns = append(columns, searchParam(p.walked(arm))+"::text[] as "+arm.name+"_walked")
		}
		columns = append(columns, searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	return append(columns, searchParam(p.noProject())+"::boolean as no_project")
}

// meaningVectorGraphsGate is true where no rebuild has swapped a walked project's graph since the
// search read which graphs it walks (meaningVectorGraphs). It holds no column of the statement, so
// the planner evaluates it once, before the walk it guards starts. AND-ed into the own-window
// legs' test of a walked project's candidate (searchOwnWindowLegs), it lets those legs read the
// candidate's windows where the walks do not start.
const meaningVectorGraphsGate = `(select current from meaning_vector_graphs)`

// meaningVectorGraphsHeld answers, on the search's transaction tx after its statement, whether the
// graphs it walked are still the ones its snapshot names (meaningVectorGraphsSQL): false where a
// rebuild's swap landed before the check, so the gate kept the walks from starting, or after the
// statement, which marks a search degraded whose walk ran. A failed check answers false.
func meaningVectorGraphsHeld(ctx context.Context, tx pgx.Tx, walked []string) bool {
	var held bool
	if err := tx.QueryRow(ctx, meaningVectorGraphsSQL("$1::text[]"), walked).Scan(&held); err != nil {
		slog.Warn(meaningVectorReadFailedLine, "error", err)
		return false
	}
	return held
}

// meaningVectorReached is true of a candidate whose project, as the expression project writes it
// from the candidate's row l, is one arm reaches: one it walks, while those walks start
// (meaningVectorGraphsGate), or one it reads exactly. It is the own-window legs' test of a
// candidate whose windows they may leave to an arm (searchOwnWindowLegs), beside
// meaningVectorNoProjectReached for a candidate of no project. It reads the gate's CTE, which
// searchMeaningVectorArms writes.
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
