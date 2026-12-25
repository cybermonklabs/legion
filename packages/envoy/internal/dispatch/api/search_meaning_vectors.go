package api

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The document and comment meaning arms of a search of the present read meaning_vectors
// (migration 20261212052520): one list partition of every project's searchable windows. Each
// project's partition holds one HNSW graph on each of document_bits and comment_bits, the binary
// quantization of the vector's first 1,024 values, null on every other kind and on a window that
// repeats another window's text of the same item (store.MeaningGraphKinds). A partition holds only
// copies every reader of its project may read: a write that hides an owner deletes its copies in
// its own transaction (migration 20261222230001), and no searchable kind's window covers a block
// only some readers may see (TestNoMeaningVectorKindCoversANodeReservedForItsAuthor). So no reader's
// walk passes a vector that reader may not read, and rows outside a reader's access change none of
// that reader's results.
//
// They take the issue, ask and message arms' queue (meaningQueue): a slice of at most the kind's
// bound, 10,000 copies, is read exactly; a larger one whose graph is recorded warm is walked by
// Hamming distance to the query's bits to the kind's L and merged to its D, then reranked by key for
// the full vector's distance; a larger one whose graph is cold or missing is left out, marked
// graph_cold or graph_missing, and its documents and comments take the meaning of their own windows
// where their keyword arms keep them (searchOwnWindowLegs). In a search filtered by status, author
// or a written time, a larger slice waits for its kind's one count pass over every such slice of
// the search: a complete count of at most T windows reads those windows' codes exactly, whatever
// the graph's state, and any other end of the pass walks the graph, where it can, with the filter
// before the limit at hnsw.max_scan_tuples 1, marked filter_budget where the walk comes back short
// of what the pass proved (meaningFilteredSQL, meaningQueue.markFiltered). Neither arm reads a
// whole large slice exactly or a short walk's slice again (exactWhenUnwalkable, exactWhenShort): at
// ten times a whole-slice read sorts tens of millions of copies. A comment of no project, one on an
// agent conversation's file, has no copy in any partition: a search of every project reads such
// comments exactly from embeddings, its owner rule tested before any limit.
//
// Each item joins each window to its owner, its source embeddings row and q inside its read, so a
// window the reader may not see, one whose owner is in another project than the partition's (a move
// a repair has not reached yet), one whose source changed since it was embedded (embedded_hash is
// not content_hash), or one q's filters leave out takes no place in the item's limit. The rerank's
// cosine distance is the full vector's at half precision: on the production-shaped seeded corpus of
// 2026-12-09 it differed from the vector(1536) distance every other arm reads off embeddings by at
// most 1.7e-5 over the windows the two re-ranks shared, so it sits on the scale the fusion's meaning
// list and the floor read (searchBM25FusedSQL, searchMeaningFloor).
//
// Neither arm runs while DISPATCH_MEANING_VECTOR_ARMS is off (meaningVectorsMayRun), nor at a cut;
// those kinds are then found by their own-window legs.

// meaningVectorDocumentArm and meaningVectorCommentArm are the document and comment arms
// (meaningVectorFormArms). Neither reads an unwalkable slice exactly or a short walk's slice again
// (meaningVectorArmKind.exactWhenUnwalkable, exactWhenShort).
var (
	meaningVectorDocumentArm = meaningVectorArmKind{
		name: "meaning_document", kind: refs.DocumentWindowKind, search: searchDocumentKind,
		graph: meaningGraphKind("document"), relations: []string{"artifacts", "issues", "projects", "document_search", "artifact_deletions"},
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
		itemLive: `
    join lateral (select 1 from artifacts la
                   where la.id = ` + store.CanonicalUUID("s.id") + `
                     and ` + meaningVectorTestNeutral("not exists (select 1 from artifact_deletions ad where ad.artifact_id = la.id and ad.deleted_at is not null)") + `
                   limit 1) live on true`,
	}
	meaningVectorCommentArm = meaningVectorArmKind{
		name: "meaning_comment", kind: refs.ItemComment.WindowKind(), search: searchCommentKind,
		graph: meaningGraphKind("comment"), relations: []string{"comments", "issues", "artifacts", "projects", "session_projects_filled"},
		noneColumns: []meaningColumn{{"issue_key", "text"}, {"artifact_id", "uuid"}, {"anchor", "jsonb"}, {"id", "uuid"},
			{"window_id", "text"}, {"covers", "text[]"}, {"issue_title", "text"}, {"issue_status", "text"},
			{"owner_project", "text"}, {"owner_slug", "text"}, {"owner_name", "text"}, {"updated_at", "timestamptz"}},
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
    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true`,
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
		itemLive: `
    join lateral (select 1 from comments lc where lc.id = ` + store.CanonicalUUID("s.id") + ` and lc.deleted_at is null limit 1) live on true`,
	}
)

// meaningVectorFormArms is the document and comment arms in their binding order
// (meaningVectorParams), which follow the issue, ask and message arms in meaningVectorArmKinds: the
// page they bind beside the issue, ask and message arms read before the fill (searchStatements.vectors)
// and the prewarm of the rows they read (prewarmMeaningVectorRows) read this list.
var meaningVectorFormArms = []*meaningVectorArmKind{&meaningVectorDocumentArm, &meaningVectorCommentArm}

// hasVectorFormArm reports whether this set ranks a kind of the document and comment arms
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

// withStatementArms is p ranking, of its kinds, only those of the issue, ask and message arms
// (searchMeaningVectorArms), whose reach a statement that holds them inline binds.
func (p searchParameters) withStatementArms() searchParameters {
	p.kinds |= searchMeaningUnindexedKinds
	return p
}

// meaningVectorDocumentReads is the document arm's reads of a walked window's owner: its artifact
// by its key, the artifact's issue, its project and its document's search row, each a lateral probe
// of its key (meaningVectorAskOwners says why). The arm's walk (meaningVectorDocumentArm) and the
// prewarm of the rows it reads (meaningVectorRowsSQL) both join it, so the prewarm reads what a walk
// reads.
var meaningVectorDocumentReads = `
    join lateral (select * from artifacts a where a.id = ` + store.CanonicalUUID("v.owner_id") + ` limit 1) a on true
    left join lateral (select * from issues i where i.key = a.issue_key limit 1) i on true
    join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true`

// meaningVectorCommentReads is the comment arm's reads of a walked window's owner: its comment by
// its key, the comment's issue, its document and that document's project, as
// meaningVectorDocumentReads is the document arm's.
var meaningVectorCommentReads = `
    join lateral (select * from comments c where c.id = ` + store.CanonicalUUID("v.owner_id") + ` limit 1) c on true
    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true`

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

// meaningVectorArmFinds is true where the vector arm of own's kind, arm, can find the leg's row l
// (searchOwnWindowLeg) in its project's partition: the partition holds a copy of it, of the
// search's model, whose source holds the vector of its current text and whose blocks the reader may
// see. A candidate the arm can find takes its meaning from the arm, so its leg reads none of its
// windows. It sits beside the walk it must match: the walk's own project rule for a comment is
// searchMeaningCommentProject over the walked row's aliases, and this is the same rule, a comment's
// issue's project or its document's, over the leg's (searchOwnWindowComment's project).
//
// The read also keeps to the projects arm walks or reads exactly, at the places p gives them. l's
// project is a value of each row, by which PostgreSQL prunes no partition when it plans, so the plan
// would list every project's partition, those the reader may not read among them; the reached
// projects are constants of a plan made for the bound values (searchMeaningScan's
// force_custom_plan), so it lists theirs alone. They are one array because PostgreSQL prunes by no
// OR of two = any tests one of whose arrays is empty. Only a candidate of a project arm reaches
// asks (meaningVectorReached), so the bound leaves out no copy the read could find.
func meaningVectorArmFinds(own searchOwnWindowKind, arm *meaningVectorArmKind, p meaningVectorParams, credential string) string {
	reached := searchParam(p.walked(arm)) + "::text[] || " + searchParam(p.exact(arm)) + "::text[]"
	return `select from meaning_vectors v` + meaningVectorSourceRead(own.windowKind, "$11", "") + `
                            where v.project_key = ` + own.project + ` and v.project_key = any(` + reached + `)
                              and v.kind = '` + own.windowKind + `'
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
          from v` + arm.reads + meaningVectorSourceRead(arm.kind, "v.model", "") + arm.rowsJoins + `
         where ` + arm.live("$2") + `)`
}

// with is r, the reach of the issue, ask and message arms read before the fill, beside the meaning
// queue's reach of the document and comment arms (meaningQueue.reach): the two reach disjoint kinds,
// and what the page binds is their union, the rows of no project read where either reads them.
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

// meaningVectorsMayRun reports whether a search runs its document and comment arms: the server has
// the arms on (Deps.MeaningVectors, DISPATCH_MEANING_VECTOR_ARMS), the search is of the present,
// since no past-time document or comment arm exists, and its set ranks documents or comments.
// runSearch reads it before it takes a meaning slot, as it reads whether the set runs any other
// meaning arm.
func (s *server) meaningVectorsMayRun(parameters searchParameters) bool {
	return s.deps.MeaningVectors != nil && parameters.versions == nil && parameters.kinds.hasVectorFormArm()
}

// meaningVectorReachColumns is the typed columns of what the arms reach, at the parameters p places
// them, that the page statement's meaning_vector_graphs names (meaningArmsBoundSQL): for each arm in
// meaningVectorArmKinds' order its walked projects and its exact projects, which the own-window legs
// read (meaningVectorReached), then whether the rows of no project are read.
func meaningVectorReachColumns(p meaningVectorParams) []string {
	var columns []string
	for _, arm := range meaningVectorArmKinds {
		columns = append(columns, searchParam(p.walked(arm))+"::text[] as "+arm.name+"_walked",
			searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	return append(columns, searchParam(p.noProject())+"::boolean as no_project")
}
