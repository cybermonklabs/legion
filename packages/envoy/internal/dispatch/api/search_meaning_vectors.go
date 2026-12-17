package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The document and comment meaning arms of a search of the present read meaning_vectors
// (migration 20261212052520): one list partition of every project's searchable windows, each
// named project's partition with an HNSW index of its own over the first 1,024 dimensions of each
// window's vector (store.BuildMeaningVectorIndexes). The arms run only over the partitions of the
// projects the statement binds as their projects parameter, which runMeaningSearch reads for each
// search (meaningVectorProjects): projects the search reads whose graph is valid and which this
// process holds warm (MeaningVectorResidency). A search with no such project runs the statement it
// ran before the arms, byte for byte, and a project without one keeps that statement's meaning
// half within a search that has others: its documents and comments take the meaning of their own
// windows where their keyword arms keep them (searchOwnWindowLegs, which leaves out the items of
// the arms' projects so that no item's meaning is counted twice).
//
// Each arm walks the partitions of its projects in one ordered scan, a merge of each partition's
// graph walk by the prefix distance (meaningVectorPrefixDistance), and joins each walked window
// to its owner, its source embeddings row and q inside the walk, so that a window the reader may
// not see, one whose owner has moved to another project since the vector was copied (the owner's
// project is not the partition's key until a repair moves it), one whose source changed since it
// was embedded (embedded_hash is not content_hash), or one q's filters leave out takes no place in
// the walk's limit. The walk stops at meaningVectorWalkDepth windows; the arm keeps the
// searchWindowCandidates of them nearest by the full vector, the window's whole halfvec(1536) in
// meaning_vectors, which the partition's prewarm reads with its TOAST: no vector the arm reads
// leaves the partition, and its only other reads are its owner's and its source's rows.
// Its cosine distance is the full vector's at half precision: on the production-shaped seeded
// corpus of 2026-12-09 it differed from the vector(1536) distance every other arm reads off
// embeddings by at most 1.7e-5 over the windows the two re-ranks shared, so it sits on the scale
// the fusion's meaning list and the floor read (searchBM25FusedSQL, searchMeaningFloor).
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

// searchMeaningVectorParam is where a meaning statement of the present numbered by p binds the
// projects its vector arms walk: after the bm25 read's four arrays (searchBM25Top), the last of
// what searchBM25StatementArguments appends, so runMeaningSearch appends them last.
func searchMeaningVectorParam(p searchBM25Params) int {
	return p.top + 4
}

// hasVectorArm reports whether this set ranks a kind whose meaning arm reads meaning_vectors: a
// document or a comment.
func (k searchKinds) hasVectorArm() bool {
	return k&searchMeaningUnindexedKinds != searchMeaningUnindexedKinds
}

// searchMeaningVectorArms is the document and comment arms over meaning_vectors of the kinds of
// searchMeaningUnindexedKinds the set ranks, each in the CTE names and columns the arm it replaces
// gave the page (searchMeaningDocumentProjection, searchMeaningCommentJoinedProjection), under
// window's filters, with the acting credential at seen and the arms' projects at projects.
func searchMeaningVectorArms(window searchWindow, seen, projects int, kinds searchKinds) string {
	var arms string
	if kinds&(1<<searchDocumentKind) == 0 {
		arms += searchMeaningVectorDocumentArm(window, seen, projects)
	}
	if kinds&(1<<searchCommentKind) == 0 {
		arms += searchMeaningVectorCommentArm(window, seen, projects)
	}
	return arms
}

// searchMeaningVectorWalk is a vector arm's walk and its re-ranked candidates (name_walk and
// name_candidates): the windows selection reads from meaning_vectors v, of kind and of the
// projects at projects, nearest first by the prefix distance, up to meaningVectorWalkDepth, then
// the searchWindowCandidates of them nearest by distance, the full halfvec's.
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
func searchMeaningVectorWalk(name, kind, selection, joins, where string, projects int) string {
	return name + `_walk as materialized (
  select ` + selection + `,
         v.embedding <=> $9::vector::halfvec(1536) as distance
    from meaning_vectors v` + joins + meaningVectorSourceRead(kind, "$11") + `, q
   where v.project_key = any(` + searchParam(projects) + `::text[]) and v.kind = '` + kind + `' and v.model = $11` + where + `
   order by ` + meaningVectorPrefixDistance + `
   limit ` + strconv.Itoa(meaningVectorWalkDepth) + `
),
` + name + `_candidates as (
  select * from ` + name + `_walk
   order by distance
   ` + searchWindowLimit + `
),
`
}

// meaningVectorTestNeutral writes test, true, false or null, as a null test of the same value
// that passes where test is true, as searchPlanNeutral writes an access test and for the same
// reason: the planner prices a null test of an expression it has no statistics of as passing
// nearly every row (searchMeaningVectorWalk).
func meaningVectorTestNeutral(test string) string {
	return `(nullif(` + test + `, false) is not null)`
}

// meaningVectorDocumentReads is the document arm's reads of a walked window's owner: its artifact
// by its key, the artifact's issue, its project and its document's search row. The arm's walk
// (searchMeaningVectorDocumentArm) and the prewarm of the rows it reads (meaningVectorRowsSQL)
// both join it, so the prewarm reads what a walk reads.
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
// (meaningVectorBlocksSeen), with the acting credential at seen.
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
     and ` + meaningVectorBlocksSeen(refs.BlockNodeKind, "a.ref_key", seen)
}

// meaningVectorCommentLive is the comment arm's tests of a walked window's live rows that read a
// table: the comment is not deleted, its project is the walked partition's, the reader may see its
// node, and the reader may see every block the window covers, as meaningVectorDocumentLive is the
// document arm's.
func meaningVectorCommentLive(seen string) string {
	return `c.deleted_at is null and ` + meaningVectorTestNeutral("coalesce(i.project_key, a.project_key) = v.project_key") + `
     and ` + refs.VisibleKind("comment", "c.id::text", seen) + `
     and ` + meaningVectorBlocksSeen(refs.ItemComment.BlockKind(), "'"+refs.ItemComment.WindowOwnerKey("")+"' || c.id", seen)
}

// meaningVectorBlocksSeen is true of a walked window whose every covered block (e.covers, the
// source row's) the reader may see: the test the own-window legs make of a window
// (searchOwnWindowLeg's seen), over blocks of blockKind whose node is keyed owner || '#' || the
// block's id. A window over a block the reader may not see gives them no meaning, even where they
// may see its owner.
func meaningVectorBlocksSeen(blockKind, owner, seen string) string {
	return `not exists (
           select from unnest(e.covers) covered(block_id)
            where (` + refs.VisibleEnd(searchBlockKinds, "'"+blockKind+"'", owner+" || '#' || covered.block_id", true, seen) + `) is not true
         )`
}

// searchMeaningVectorDocumentArm is the document arm over meaning_vectors: a document block's
// window, owned by its artifact (meaning_vectors.owner_id), of a document whose project is the
// partition's, with the document arm's tests (searchMeaningArms) and the document projection.
func searchMeaningVectorDocumentArm(window searchWindow, seen, projects int) string {
	return searchMeaningVectorWalk("meaning_document", refs.DocumentWindowKind,
		`a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at`, meaningVectorDocumentReads, `
     and `+meaningVectorDocumentLive(searchParam(seen))+`
     and `+searchJoinedReadable("p.key")+
			searchRowFilters("i.status", "a.created_by", "ds.created_at", window), projects) +
		searchMeaningDocumentProjection
}

// searchMeaningVectorCommentArm is the comment arm over meaning_vectors: a comment block's window,
// owned by its comment, of a comment not deleted whose project, its issue's or its document's
// (searchMeaningCommentProject), is the partition's, with the joined comment arm's tests
// (searchMeaningCommentArmJoined) and its projection.
func searchMeaningVectorCommentArm(window searchWindow, seen, projects int) string {
	return searchMeaningVectorWalk("meaning_comment", refs.ItemComment.WindowKind(),
		`c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at`, meaningVectorCommentReads, `
     and `+meaningVectorCommentLive(searchParam(seen))+`
     and `+searchOwnedReadable(searchMeaningCommentProject, "a.session_id")+
			searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window), projects) +
		searchMeaningCommentJoinedProjection + ",\n"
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

// meaningVectorRowsSQL reads, for the next $4 windows of kind after the window $3 of the partition
// of the project at $1, every row a search with the arms reads for each window beside the
// partition: the window's source embeddings row, the owner's rows, the owner's graph_nodes row and
// the graph_nodes row of each block the window covers, which the walk reads (with the acting
// credential at $2), and the owner item's search_items row and, for a document, its artifact by its
// text key, which the page's count and visibility reads take for each candidate the arms add. It
// answers the windows it read, the last of them by key, and the rows the joins read. Hash and merge
// joins are off for the read (prewarmMeaningVectorRowsBatch), so each row is read by the same index
// probe the search makes and the read leaves that index's pages and the row's page in shared
// buffers. Each joined row's columns are counted, so no join is removed as unused.
func meaningVectorRowsSQL(kind string) string {
	batch := `with v as materialized (
  select v.project_key, v.kind, v.id, v.owner_id, v.model from meaning_vectors v
   where v.project_key = $1 and v.kind = '` + kind + `' and v.id > $3 order by v.id limit $4
)
select (select count(*) from v), (select max(v.id) from v), `
	if kind == refs.DocumentWindowKind {
		return batch + `(select count(e.covers) + count(i.updated_at) + count(p.key) + count(ds.created_at) + count(s.search) + count(x.slug)
          from v` + meaningVectorDocumentReads + meaningVectorSourceRead(kind, "v.model") + `
          left join lateral (select s.search from search_items s where s.kind = 'document' and s.id = a.id::text limit 1) s on true
          left join lateral (select x.slug from artifacts x where x.id::text = a.id::text limit 1) x on true
         where ` + meaningVectorDocumentLive("$2") + `)`
	}
	return batch + `(select count(e.covers) + count(i.updated_at) + count(a.slug) + count(p.key) + count(s.search)
          from v` + meaningVectorCommentReads + meaningVectorSourceRead(kind, "v.model") + `
          left join lateral (select s.search from search_items s where s.kind = 'comment' and s.id = c.id::text limit 1) s on true
         where ` + meaningVectorCommentLive("$2") + `)`
}

// meaningVectorCandidates is the projects a search of the present reads whose partitions warm
// holds warm and the caller may read: its one project, the projects it names, or, for a search of
// every project, each warm one. None for a search at a cut, for a set that ranks neither documents
// nor comments, and on a server with no residency (Deps.MeaningVectors).
func meaningVectorCandidates(warm *meaningVectorsWarm, parameters searchParameters) []string {
	if warm == nil || len(warm.projects) == 0 || parameters.versions != nil || !parameters.kinds.hasVectorArm() {
		return nil
	}
	searched := parameters.projects
	switch {
	case parameters.projectScope() == searchSeveralProjects:
	case parameters.project != "":
		searched = []string{parameters.project}
	default:
		searched = slices.Collect(maps.Keys(warm.projects))
	}
	var projects []string
	for _, project := range searched {
		if _, ok := warm.projects[project]; ok && (parameters.viewer.All || slices.Contains(parameters.viewer.Sees, project)) {
			projects = append(projects, project)
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

// meaningVectorsMayRun reports whether a search's statement may run a vector arm, by this
// process's residency alone (meaningVectorCandidates): runSearch reads it before it takes a
// meaning slot, as it reads whether the set runs any other meaning arm.
func (s *server) meaningVectorsMayRun(parameters searchParameters) bool {
	return s.deps.MeaningVectors != nil && len(meaningVectorCandidates(s.deps.MeaningVectors.warm.Load(), parameters)) > 0
}

// meaningVectorProjects is the projects whose partitions a search's vector arms walk, read on its
// own transaction tx: of meaningVectorCandidates, each whose graph the catalog still names valid
// and the database records as read into shared buffers, by the files it holds now, in the epoch of
// the server's current start, with no dirty row of its project standing
// (store.MeaningVectorIndex.Resident). A graph rebuilt, dropped or made invalid since, a partition
// or graph whose file a rewrite replaced, every graph after a crash or a restart, and the graph of
// a project a write has since hidden an owner of drop out here until a prewarm reads them again, so
// no search walks a graph no pass has read into shared buffers, nor one that may still hold a hidden
// owner's copies or their dead entries. tx's snapshot is the walk's: a write it sees has its dirty
// row seen too, and a write it does not see hid nothing from it. The read runs in a savepoint of
// its own, as embeddingProjectKeysFilled's does: a failure answers no project, which is the
// statement the search ran before the arms, and rolls the savepoint back. A read that answers
// releases it, so the locks the read took on each partition and graph (pg_relation_size's) last to
// the transaction's end, and no rebuild can swap a graph in between the read and the statement
// that walks it.
func (s *server) meaningVectorProjects(ctx context.Context, tx pgx.Tx, parameters searchParameters) []string {
	if s.deps.MeaningVectors == nil {
		return nil
	}
	candidates := meaningVectorCandidates(s.deps.MeaningVectors.warm.Load(), parameters)
	if len(candidates) == 0 {
		return nil
	}
	read, err := tx.Begin(ctx)
	if err != nil {
		slog.Warn(meaningVectorReadFailedLine, "error", err)
		return nil
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, read, candidates)
	if err == nil {
		err = read.Commit(ctx)
	}
	if err != nil {
		_ = read.Rollback(context.WithoutCancel(ctx))
		slog.Warn(meaningVectorReadFailedLine, "error", err)
		return nil
	}
	var projects []string
	for _, index := range indexes {
		if index.Resident {
			projects = append(projects, index.Project)
		}
	}
	slices.Sort(projects)
	return projects
}

const meaningVectorReadFailedLine = "dispatch search: reading the meaning vector graphs failed, so the search ranks documents and comments without them"
