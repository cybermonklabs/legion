package api

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchStatusCommentVectorSQL(body string) string {
	return `public.search_vector('', public.search_text(` + body + `))`
}

func searchStatusStoredAuthorSQL(id string) string {
	return `(select c.author from public.comments c where c.id = ` + store.CanonicalUUID(id) + `)`
}

func searchBM25StatusComment(viewer string) string {
	return `(` + refs.ViewerHidesProjectsSQL(viewer) + ` and ` + refs.StatusCommentAuthorSQL("s.author") + `)`
}

func searchBM25StatusItem(p searchBM25Params) string {
	return `(s.kind = 'comment' and ` + searchBM25StatusComment(searchParam(p.viewer)) + `)`
}

func searchBM25StatusItem(p searchBM25Params) string {
	return `(s.kind = 'comment' and ` + searchBM25StatusComment(searchParam(p.viewer)) + `)`
}

func searchBM25NewestCommentVector(viewer string) string {
	return `(case when ` + searchBM25StatusComment(viewer) + ` then
      (select ` + searchStatusCommentVectorSQL(refs.StatusCommentProjectedSQL("c.body", viewer)) + `
         from public.comments c where c.id = ` + store.CanonicalUUID("s.id") + `)
      else s.search end)`
}

func searchBM25RankProjectedComments(projects searchProjectScope, p searchBM25Params, index string) string {
	return `(select '` + searchListKeyword + `' as list, 'comment' as kind, candidate.id, candidate.written_at,
          ` + searchBM25TextScoreOf("normalized.text", index) + ` as first, null::float8 as second
   ` + searchBM25ProjectedComments(projects, p, `numnode(plainto_tsquery('english', $1)) > 0`) + `
  where projected.search @@ ` + searchBM25AnyWord("$1") + searchBM25ProjectedCondition(p) + `
  order by first, candidate.written_at desc, candidate.id
  limit ` + strconv.Itoa(contracts.SearchKindDepth) + `)`
}

func searchBM25ProjectedComments(projects searchProjectScope, p searchBM25Params, gate string) string {
	viewer := searchParam(p.viewer)
	author := searchParam(p.author)
	return `from (select s.id, s.written_at, c.body
          from (select c.id, c.body from public.comments c
                 where ` + gate + ` and ` + refs.ViewerHidesProjectsSQL(viewer) + `
                   and (` + author + ` = '' or ` + author + ` = ` + store.QuoteLiteral(contracts.DispatchStatusCommentActor) + `)
                   and c.deleted_at is null and ` + refs.StatusCommentAuthorSQL("c.author") + `
                 offset 0) c
         cross join lateral (
           select status_item.* from search_items status_item
            where status_item.kind = 'comment' and status_item.id = c.id::text
           offset 0) s
         where ` + projects.of("s.project_key") + searchBM25FiltersOn(projects, 0, p, "") + `
        offset 0) candidate
   cross join lateral (select public.search_text(` + refs.StatusCommentProjectedSQL("candidate.body", viewer) + `) as text offset 0) normalized
   cross join lateral (select public.search_vector('', normalized.text) as search offset 0) projected`
}

func searchBM25ProjectedCondition(p searchBM25Params) string {
	must := searchParam(p.must)
	return ` and (` + must + ` = '' or projected.search @@ ` + must + `::tsquery)`
}
