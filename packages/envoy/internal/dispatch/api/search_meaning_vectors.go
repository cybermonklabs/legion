package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The document and comment meaning arms of a search of the present read meaning_vectors
// (migration 20261212052520): one list partition of every project's searchable windows, each
// named project's partition with an HNSW index of its own over the first 1,024 dimensions of each
// window's vector (store.BuildMeaningVectorIndexes). A partition holds only copies every reader of
// its project may read: a write that hides an owner deletes its copies in its own transaction
// (migration 20261222230001), and no searchable kind's window covers a block only some readers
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
//
// Unlike the issue, ask and message arms, which every meaning statement of the present holds
// (searchMeaningVectorArms), the document and comment arms are held only by a set's vector forms
// (searchStatements.vectors), which a search runs where the server has the arms
// (meaningVectorsMayRun) and they reach a project it reads (meaningVectorReachIn); each of those
// forms is also cut in two at these arms, so they can run beside the keyword read
// (search_meaning_vectors_parallel.go).

// meaningVectorDocumentArm and meaningVectorCommentArm are the arms of the vector forms
// (meaningVectorFormArms). Neither reads an unwalkable project exactly or a short walk's projects
// again (meaningVectorArmKind.exactWhenUnwalkable, exactWhenShort): each skips such a project, marked
// degraded, and keeps the walk's approximate reach.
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
			// and no document, which a later release writes once it drops comments_one_owner and which
			// this build may serve beside it. a.project_key is null alone does not: such a comment
			// joins no artifact, and the null row's project_key is null too, so the owner rule would
			// read the post as a conversation that names no party, which an open reader passes.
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

// meaningVectorFormArms is the arms of the vector forms in their binding order (meaningVectorParams),
// which follow the issue, ask and message arms in meaningVectorArmKinds: the vector forms' writer
// (searchMeaningVectorFormArms), their split (searchMeaningSplit) and the prewarm of the rows they
// read (prewarmMeaningVectorRows) read this list.
var meaningVectorFormArms = []*meaningVectorArmKind{&meaningVectorDocumentArm, &meaningVectorCommentArm}

// hasVectorFormArm reports whether this set ranks a kind of an arm of the vector forms
// (meaningVectorFormArms): a document or a comment.
func (k searchKinds) hasVectorFormArm() bool {
	return slices.ContainsFunc(meaningVectorFormArms, func(arm *meaningVectorArmKind) bool { return arm.rankedIn(k) })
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

// withStatementArms is p ranking, of its kinds, only those whose vector arm every meaning
// statement of the present holds (searchMeaningVectorArms): the reach those arms bind leaves the
// vector forms' arms out, which only a vector form holds and which read their own reach
// (meaningVectorReachIn).
func (p searchParameters) withStatementArms() searchParameters {
	p.kinds |= searchMeaningUnindexedKinds
	return p
}

// withVectorFormArms is p ranking, of its kinds, only those of the vector forms' arms
// (meaningVectorFormArms).
func (p searchParameters) withVectorFormArms() searchParameters {
	p.kinds |= searchNoKind &^ searchMeaningUnindexedKinds
	return p
}

// searchMeaningVectorFormArms is the vector forms' arms over meaning_vectors of the kinds the set
// ranks, each in the CTE names and columns the arm it replaces gave the page
// (searchMeaningDocumentProjection, searchMeaningCommentJoinedProjection), under window's filters,
// with the acting credential at seen and what they reach at p. They read the CTE their walks' gate
// reads (meaningVectorGraphs), which the statement writes before them.
func searchMeaningVectorFormArms(window searchWindow, seen int, p meaningVectorParams, kinds searchKinds) string {
	arms := ""
	for _, arm := range meaningVectorFormArms {
		if arm.rankedIn(kinds) {
			arms += searchMeaningVectorArm(arm, window, seen, p)
		}
	}
	return arms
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
	return `select from meaning_vectors v` + meaningVectorSourceRead(own.windowKind, "$11", "", false) + `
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
          from v` + arm.reads + meaningVectorSourceRead(arm.kind, "v.model", "", false) + arm.rowsJoins + `
         where ` + arm.live("$2") + `)`
}

// forms is the meaning statements of set a search runs whose vector forms' arms reach as r does
// (meaningVectorReachIn): set's vector forms where those arms reach anything, and its own
// otherwise.
func (r meaningVectorReach) forms(set *searchStatements) *searchMeaningForms {
	if r.runs() {
		return set.vectors
	}
	return &set.searchMeaningForms
}

// shapeSuffix is what a search whose vector forms' arms reach as r does adds to the shape its
// record names: searchShapeVectors where it runs the vector forms, and nothing otherwise.
func (r meaningVectorReach) shapeSuffix() string {
	if r.runs() {
		return searchShapeVectors
	}
	return ""
}

// with is r, the reach of the arms every statement holds, beside forms, the vector forms' arms'
// (meaningVectorReachIn): the two reach disjoint kinds, and what a statement of both binds is
// their union, the rows of no project read where either reads them.
func (r meaningVectorReach) with(forms meaningVectorReach) meaningVectorReach {
	union := func(own, theirs map[int][]string) map[int][]string {
		if len(theirs) == 0 {
			return own
		}
		joined := maps.Clone(own)
		if joined == nil {
			joined = map[int][]string{}
		}
		maps.Copy(joined, theirs)
		return joined
	}
	return meaningVectorReach{
		walked: union(r.walked, forms.walked), exact: union(r.exact, forms.exact), skipped: union(r.skipped, forms.skipped),
		noProject: r.noProject || forms.noProject, failed: r.failed || forms.failed,
	}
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

// meaningVectorExact is the size bound of an exact read the vector forms' arms of this server run
// under: meaningVectorExactBound's, or -1 where a test makes every arm walk
// (forceMeaningVectorWalk), which no project's copies are at or below.
func (s *server) meaningVectorExact() int64 {
	if s.forceMeaningVectorWalk {
		return -1
	}
	return s.meaningVectorExactBound()
}

// meaningVectorsMayRun reports whether a search's statement may run a vector form's arm: the
// server has the arms (Deps.MeaningVectors), the search is of the present and its set ranks
// documents or comments. runSearch reads it before it takes a meaning slot, as it reads whether
// the set runs any other meaning arm: a project small enough is read exactly whatever is warm.
func (s *server) meaningVectorsMayRun(parameters searchParameters) bool {
	return s.deps.MeaningVectors != nil && parameters.versions == nil && parameters.kinds.hasVectorFormArm()
}

// meaningVectorReachIn is how a search's vector forms' arms reach its projects, read on its own
// transaction tx (meaningVectorReachOf): tx's catalog names the graphs they walk and their files,
// and tx's snapshot is the walk's. The read runs in a savepoint of its own, as
// embeddingProjectKeysFilled's does: a failure answers no reach, marked failed, which runs the
// statement without those arms, marked degraded where the set ranks their kinds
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
		reach, err = meaningVectorReachOf(ctx, read, parameters.withVectorFormArms(), s.meaningVectorExact(), s.meaningVectorWalkable)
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

// meaningVectorReachColumns is the typed columns of what the vector arms reach, at the parameters p
// places them, that the page statement's meaning_vector_graphs names (meaningArmsBoundSQL): for
// each arm in meaningVectorArmKinds' order its walked projects, which the page binds in place of
// the vector forms' walks, and its exact projects, then whether the rows of no project are read.
func meaningVectorReachColumns(p meaningVectorParams) []string {
	var columns []string
	for _, arm := range meaningVectorArmKinds {
		columns = append(columns, searchParam(p.walked(arm))+"::text[] as "+arm.name+"_walked",
			searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	return append(columns, searchParam(p.noProject())+"::boolean as no_project")
}
