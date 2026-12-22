package api

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The search by meaning of the moved posts (the arm meaning_moved_comment) finds a post that was a
// message before release 1 moved it to the comment with its id, as the base's message arm found
// it: by its own windows' vectors, which the copies triggers keep in moved_comment_vectors, a table
// partitioned by project. It reads no embeddings row and no message table. A post written since,
// through any route, is a plain comment, found by its words and its own windows
// (searchOwnWindowLegs), never by this arm.
//
// It reads the comments of an issue alone, so within a project every row has the project's readers
// alone. Each project the search reads and its caller may read is read apart
// (store.MovedCommentVectorPaths): exactly, at or below the bound of an exact read, and in the
// default partition, which is never indexed; through its partition's own HNSW index above it; and
// not at all above it while that index is not valid, which marks the answer meaning_partial. The
// projects of each path reach the statement as two arguments appended after every other
// (movedCommentArguments), so each plan names the partitions it reads.

// searchMovedParams is where a meaning statement binds the arm's two arguments: the projects it
// reads exactly and the projects whose partitions it walks through their indexes, each a text[].
type searchMovedParams struct{ exact, walked int }

// searchMovedParamsAfter numbers the arm's two arguments after last, a statement's last parameter.
func searchMovedParamsAfter(last int) searchMovedParams {
	return searchMovedParams{exact: last + 1, walked: last + 2}
}

// readsMovedComments is whether a meaning statement over this set unions the arm and binds its
// arguments: whether it ranks comments, which a set that names messages does too.
func (k searchKinds) readsMovedComments() bool {
	return k.candidateKinds()&(1<<searchCommentKind) == 0
}

// searchCommentArm is one more comment meaning arm a statement unions into kinds beside the moved
// posts' own: a CTE named name over sql, whose rows have the keyword arms' columns. Only a test
// server adds one (testServerOptions' commentMeaningArms), to hold that every comment arm passes
// the comment kind's one meaning list (searchCommentMeaningList).
type searchCommentArm struct {
	name, sql string
}

// searchCommentMeaningArms is the comment kind's meaning arms of a statement over kinds: the CTEs
// of the moved posts' arm (moved writes them) and of each of extra, and the name of each CTE that
// kinds unions, none where the set leaves comments out. The moved posts' arm's CTEs are written
// whatever the set, so every meaning statement binds its two arguments and a kind left out binds
// no parameter of its own (TestSearchKindFilterIsLiteralSQLThatBindsNothing); PostgreSQL runs no
// CTE that nothing reads.
func searchCommentMeaningArms(kinds searchKinds, moved func() string, extra []searchCommentArm) (ctes string, names []string) {
	var sql strings.Builder
	sql.WriteString(moved())
	if !kinds.readsMovedComments() {
		return sql.String(), nil
	}
	names = append(names, "meaning_moved_comment")
	for _, arm := range extra {
		sql.WriteString(arm.name + " as (" + arm.sql + "),\n")
		names = append(names, arm.name)
	}
	return sql.String(), names
}

// searchCommentMeaningList is the step every meaning statement's kinds passes before ranked numbers
// its rows: the comment kind's meaning list. Of the comment kind's meaning rows, whichever arm gave
// them, it keeps one row per comment, the nearest, then the lowest window id, so where two arms tie
// the kept row and its covers do not change from run to run; it drops a comment with no issue and
// no document; every other row passes as it is. So a comment takes one place of its kind's depth
// ($7) however many arms find it, and a post of no issue and no document none whatever arm offers
// it. In a comment's row owner_artifact_id is the comment's own document, where artifact_id also
// takes a document an anchor names. ranked and the count of a statement that counts from its arms
// read this step, never kinds (TestEveryRankedReadsTheCommentList).
const searchCommentMeaningList = `listed as (
  select * from kinds where kind <> 'comment' or list <> 'meaning'
  union all
  (select distinct on (id) * from kinds
    where kind = 'comment' and list = 'meaning' and (issue_key is not null or owner_artifact_id is not null)
    order by id, r desc, window_id)
),
`

// searchMeaningListCTE is searchKindsCTE for a meaning statement, followed by the comment kind's
// meaning list (searchCommentMeaningList), over arms and the names of the comment meaning arms
// unioned after them.
func searchMeaningListCTE(arms string, comments []string, exclude string, seen int) string {
	for _, name := range comments {
		arms += "\n  union all select * from " + name
	}
	return searchKindsCTE(arms, exclude, seen) + searchCommentMeaningList
}

// searchMovedCommentArm is the moved posts' arm of a meaning statement of the present, with the
// acting credential at seen and its two arguments at moved: the walk of the projects at
// moved.walked through their partitions' indexes, in the shape of the base's message arm
// (searchMeaningCandidates, at most searchWindowCandidates windows), and the exact read of the
// projects at moved.exact, ordered by `distance + 0` over an `offset 0` subquery so no index serves
// it, each with the post's tests before its limit: a standing comment of an issue of a project the
// caller may read, that the acting person may see, under q's three filters. Each post is answered
// at its nearest window at or above the floor.
func searchMovedCommentArm(window searchWindow, seen int, moved searchMovedParams) string {
	selection := func(projects int) string {
		return `
  select c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from moved_comment_vectors e
    join lateral (select * from comments c where c.id = e.comment_id limit 1) c on true
    join issues i on i.key = c.issue_key, q
   where e.project_key = any(` + searchParam(projects) + `::text[]) and e.model = $11 and c.deleted_at is null
     and ` + searchJoinedReadable("i.project_key") + `
     and ` + refs.VisibleKind("comment", "c.id::text", searchParam(seen)) +
			searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
	}
	return searchMeaningCandidates("meaning_moved_comment", selection(moved.walked), "window_id", "e.embedding <=> $9::vector", strconv.Itoa(searchWindowCandidates)) +
		`meaning_moved_comment_exact as materialized (
  select scored.* from (` + selection(moved.exact) + `
     offset 0
  ) scored
   order by scored.distance + 0
   ` + searchWindowLimit + `
),
` + searchMovedCommentProjection("select * from meaning_moved_comment_candidates union all select * from meaning_moved_comment_exact")
}

// searchMovedCommentProjection is meaning_moved_comment over the candidates source selects, each
// post at its nearest window at or above the floor ($10), in the keyword arms' columns.
func searchMovedCommentProjection(source string) string {
	return `meaning_moved_comment as (
  select distinct on (x.id) 'comment' as kind, 'meaning' as list, x.issue_key, x.artifact_id, coalesce(x.artifact_id, (x.anchor->>'artifact_id')::uuid), x.id::text, null::text,
         x.window_id, x.covers,
         x.issue_title, x.issue_status, null::text, null::text, null::text, x.updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from (` + source + `) x
   where ` + searchMeaningSimilarity + ` >= $10
   order by x.id, r desc, x.window_id
),
`
}

// searchAsOfMovedCommentArm is the moved posts' arm at the cut, a timestamptz literal, in the shape
// of the base's message arm at a cut: the copies of the projects at moved.walked, walked through
// their partitions' indexes, and of those at moved.exact, read whole and sorted by `distance + 0`,
// each walk keeping a copy embedded at or before the cut whose post passes a scalar test of its own
// (searchAsOfMovedCommentTest), at most searchWindowCandidates of each, then each kept window's
// issue as it stood at the cut, read once for each issue (searchAsOfKeptIssues).
func searchAsOfMovedCommentArm(cut string, seen int, moved searchMovedParams) string {
	walk := func(projects int, exact bool) string {
		windows := `
              select x.id, x.covers, x.comment_id, x.embedding <=> $9::vector as distance
                from moved_comment_vectors x
               where x.project_key = any(` + searchParam(projects) + `::text[]) and x.model = $11 and x.embedded_at <= ` + cut + `
               order by x.embedding <=> $9::vector
              offset 0`
		if exact {
			windows = `
              select scored.* from (
                select x.id, x.covers, x.comment_id, x.embedding <=> $9::vector as distance
                  from moved_comment_vectors x
                 where x.project_key = any(` + searchParam(projects) + `::text[]) and x.model = $11 and x.embedded_at <= ` + cut + `
                offset 0
              ) scored
               order by scored.distance + 0
              offset 0`
		}
		return `(
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, e.comment_id::text as item, e.distance,
                 (select ` + searchAsOfMovedCommentTest(cut, seen) + `
                   limit 1) as kept
            from (` + windows + `
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       ` + searchWindowLimit + `
    )`
	}
	walks := `(select * from ` + walk(moved.walked, false) + ` walked
              union all
              select * from ` + walk(moved.exact, true) + ` exact) w`
	return searchAsOfKeptIssues("moved_comment", cut, `w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         w.kept->'anchor' as anchor, w.item as id, w.window_id, w.covers`, walks) + `,
` + searchMovedCommentProjection("select * from meaning_moved_comment_candidates")
}

// searchAsOfMovedCommentTest is the scalar test at the cut, a timestamptz literal, of the post of a
// copy e that the walk hands up, answering what the arm keeps of the post, or no row: a comment of
// an issue that stands now and was written at or before the cut, whose text did not change after
// the cut (its version at the cut, of either kind, searchAsOfPostVersionThen, holds its present
// body), that the acting person at seen may see, of a project the caller may read now (the
// version's project, the post's at every cut since no route moves a post between projects), whose
// issue exists at the cut, under q's author filter and the status and written filters at the cut.
func searchAsOfMovedCommentTest(cut string, seen int) string {
	return `jsonb_build_object('issue_key', c.issue_key, 'created_at', c.created_at, 'artifact_id', c.artifact_id, 'anchor', c.anchor)
                from public.comments c
                join ` + searchAsOfPostVersionThen("c", cut) + ` on v.body = c.body, q
               where c.id = e.comment_id and c.deleted_at is null and c.issue_key is not null and c.created_at <= ` + cut + `
                 and ` + searchAsOfVisibleItem("comment", "c.id::text", seen) + `
                 and ` + asof.IssueAtCut("c.issue_key", cut) + `
                 and ` + searchAsOfReadable("v.project_key") + searchAuthorFilter("c.author") +
		searchStatusFilter(searchAsOfIssueStatusOf("c.issue_key", cut)) +
		searchAsOfWrittenSince(searchAsOfEditedAt("comments", "c.id"), "c.created_at")
}

// searchAsOfPostVersionThen is searchAsOfVersionThen for a post that may have been a message: the
// version at the cut of the post aliased post, a timestamptz literal, of either kind, since an
// earlier build wrote a moved post's versions under kind message and this build writes them under
// kind comment, both in the order of its owner's events (store.TextVersionKinds). Each kind is one
// probe of search_text_versions_item_start, the newest version that started at or before the cut.
func searchAsOfPostVersionThen(post, cut string) string {
	probe := func(kind string) string {
		return `(select n.body, n.project_key, n.event_seq from public.search_text_versions n
                     where n.kind = '` + kind + `' and n.id = ` + post + `.id::text and n.started_at <= ` + cut + `
                     order by n.event_seq desc limit 1)`
	}
	return `lateral (
                  select n.body, n.project_key from (` + probe("comment") + `
                    union all ` + probe("message") + `) n
                   order by n.event_seq desc limit 1
                ) v`
}

// movedCommentArguments is the arm's two arguments for paths, each project's path
// (store.MovedCommentVectorPaths): the projects read exactly and the projects walked, each sorted,
// and a project skipped in neither. A statement that binds no path, as a test's, reads nothing of
// the arm.
func movedCommentArguments(paths map[string]store.MovedCommentVectorPath) []any {
	exact, walked := []string{}, []string{}
	for project, path := range paths {
		switch path {
		case store.MovedCommentVectorExact:
			exact = append(exact, project)
		case store.MovedCommentVectorIndex:
			walked = append(walked, project)
		}
	}
	slices.Sort(exact)
	slices.Sort(walked)
	return []any{exact, walked}
}

// movedCommentPlan is how one meaning statement reads the moved posts' copies: each project's path.
type movedCommentPlan struct {
	paths map[string]store.MovedCommentVectorPath
}

// partial is whether the plan leaves a project out (store.MovedCommentVectorSkipped), which marks
// its answer meaning_partial.
func (p movedCommentPlan) partial() bool {
	for _, path := range p.paths {
		if path == store.MovedCommentVectorSkipped {
			return true
		}
	}
	return false
}

// movedCommentVectorBound is the bound of an exact read of one project's copies on s:
// store.MovedCommentVectorExactWindows on every server the deployment builds, which sets none.
func (s *server) movedCommentVectorBound() int {
	if s.movedVectorBound > 0 {
		return s.movedVectorBound
	}
	return store.MovedCommentVectorExactWindows
}

// readMovedCommentPlan reads in q the path of each project a meaning statement reads the moved
// posts of (movedCommentPlanProjects). A search of the present queues that read on its count's
// batch instead (queueMovedCommentPlan), so the arm reads the copies it counted in the search's own
// transaction at no round trip of its own; a search at a cut reads them unbound
// (asof.WithoutCut) on the pool before it opens its transaction, since each path is a fact of the
// copies and their indexes as they stand now, which the store keeps no history of, and the search
// holds one connection at a time; the related-item check reads them in its own transaction.
func (s *server) readMovedCommentPlan(ctx context.Context, q store.Queryer, viewer model.Viewer, named []string, every bool) (movedCommentPlan, error) {
	projects, all := movedCommentPlanProjects(viewer, named, every)
	paths, err := store.MovedCommentVectorPaths(asof.WithoutCut(ctx), q, projects, all, s.movedCommentVectorBound())
	if err != nil {
		return movedCommentPlan{}, err
	}
	return s.movedCommentPlanOf(paths), nil
}

// queueMovedCommentPlan queues on batch the read readMovedCommentPlan makes, and sets *paths
// from it once the batch's results are read; movedCommentPlanOf then makes the plan of them.
func (s *server) queueMovedCommentPlan(batch *pgx.Batch, viewer model.Viewer, named []string, every bool, paths *map[string]store.MovedCommentVectorPath) {
	projects, all := movedCommentPlanProjects(viewer, named, every)
	store.QueueMovedCommentVectorPaths(batch, projects, all, s.movedCommentVectorBound(), paths)
}

// movedCommentPlanProjects is the projects a meaning statement reads the moved posts of: each of
// named that viewer may read, or, for a statement of every project (every), each project viewer
// may read. Project access is read as it stands now, at a cut too, since the repository keeps no
// history of it, so only a project the caller may read is ever counted or skipped, and a skip
// tells no reader of a project it cannot read.
func movedCommentPlanProjects(viewer model.Viewer, named []string, every bool) (projects []string, all bool) {
	if every {
		return viewer.Sees, viewer.All
	}
	return slices.DeleteFunc(slices.Clone(named), func(project string) bool { return !viewerReads(viewer, project) }), false
}

// movedCommentPlanOf is the plan of paths, which s's test hook sees (movedVectorPathsRead).
func (s *server) movedCommentPlanOf(paths map[string]store.MovedCommentVectorPath) movedCommentPlan {
	if s.movedVectorPathsRead != nil {
		s.movedVectorPathsRead(paths)
	}
	return movedCommentPlan{paths: paths}
}
