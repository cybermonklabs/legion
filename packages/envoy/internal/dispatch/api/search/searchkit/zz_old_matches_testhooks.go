//go:build testhooks

package searchkit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var ZZOldMatchesQuery = relatedMatchesQOpener(relatedMatchesSeen) + relatedTermWeights(3) + zzMatches(relatedMatchesSeen) + `select kind, id, written_at, r from keyword_matches`

func ZZOldMatchKeywords(ctx context.Context, q core.Queryer, project string, viewer model.Viewer, picked RelatedTerms) (RelatedMatches, error) {
	rows, err := q.Query(ctx, ZZOldMatchesQuery, append([]any{pgx.QueryExecModeCacheDescribe}, relatedMatchArguments(project, viewer, picked, nil)[:6]...)...)
	if err != nil {
		return RelatedMatches{}, err
	}
	defer rows.Close()
	matches := RelatedMatches{viewer: access.VisibilityArgument(viewer)}
	for rows.Next() {
		var (
			kind, id string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
			return RelatedMatches{}, err
		}
		matches.kinds, matches.ids = append(matches.kinds, kind), append(matches.ids, id)
		matches.writtenAt, matches.ranks = append(matches.writtenAt, written), append(matches.ranks, rank)
	}
	return matches, rows.Err()
}

func zzMatches(seen int) string {
	return `keyword_matches as (
  select s.kind, s.id, s.written_at, s.c as r
    from (` + zzCoordination() + `) s, q
   where ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
     and ` + refs.VisibleEndGated(SearchRowKinds, "s.node_kind", "s.node_id", true, searchParam(seen)) + `
)
`
}
func zzCoordination() string {
	return `select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at) as c
      from term_weights w
     cross join lateral (select s.kind, s.id, s.written_at, s.node_kind, s.node_id from search_items s
                          where s.search @@ w.tq and ` + searchOneProject.of("s.project_key") + relatedRawStatusCommentExclusion + `
                         offset 0) s
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    union all
    select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at)
      from (select c.id, c.body from public.comments c
             where ` + refs.ViewerHidesProjectsSQL(searchViewer) + `
               and c.deleted_at is null and ` + refs.StatusCommentAuthorSQL("c.author") + `
            offset 0) c
     cross join lateral (select status_item.* from search_items status_item
                          where status_item.kind = 'comment' and status_item.id = c.id::text
                         offset 0) s
     cross join lateral (select ` + searchStatusCommentVectorSQL(refs.StatusCommentProjectedSQL("c.body", searchViewer)) + ` as search
                         offset 0) projected
      join term_weights w on projected.search @@ w.tq
     where ` + searchOneProject.of("s.project_key") + `
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    offset 0`
}
