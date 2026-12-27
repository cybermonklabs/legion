package api

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchStatusCommentAuthorSQL(author string) string {
	return `((` + author + `->>'kind' = 'system' and ` + author + `->>'id' = ` +
		store.QuoteLiteral(contracts.DispatchStatusCommentActor) + `) is true)`
}

func searchStatusProjectFilterSQL(viewer string) string {
	return `(not (` + access.ViewerFlag(viewer, "all") + ` or (` +
		access.ViewerFlag(viewer, "open") + ` and not ` + access.ViewerFlag(viewer, "private") + `)))`
}

func searchStatusCommentBodySQL(body, author, viewer string) string {
	return `(case when ` + searchStatusProjectFilterSQL(viewer) + ` and ` + searchStatusCommentAuthorSQL(author) +
		` then ` + searchStatusProjectedBodySQL(body, viewer) + ` else ` + body + ` end)`
}

func searchStatusProjectedBodySQL(body, viewer string) string {
	literal := store.QuoteLiteral
	keyPattern := strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$") + `-[0-9]+`
	introKeyPattern := literal(`^(` + keyPattern + `)(?:[` + contracts.DispatchStatusCommentIntroDelimiters + `]|$)`)
	starts := func(value, prefix string) string {
		return `starts_with(` + value + `, ` + literal(prefix) + `)`
	}
	hidden := func(key string) string {
		return key + ` is not null and not ` + access.ProjectClause(`split_part(`+key+`, '-', 1)`, viewer)
	}
	bullet := contracts.DispatchStatusCommentBulletPrefix
	bulletKey := `substring(substr(line.text, ` + strconv.Itoa(len(bullet)+1) + `) collate "C" from ` + literal(`^(`+keyPattern+`)(?: |$)`) + `)`
	verb := fmt.Sprintf(`substr(line.text, %d + char_length(b.key))`, len(bullet)+2)
	repair := contracts.DispatchStatusCommentRepairPrefix
	repairLine := starts("line.text", repair)
	repairKey := `substring(substr(line.text, ` + strconv.Itoa(len(repair)+1) + `) collate "C" from ` + introKeyPattern + `)`
	var intro strings.Builder
	intro.WriteString("with intro0 as materialized (select line.text)")
	for index, phrase := range contracts.DispatchStatusCommentIntroPhrases() {
		fmt.Fprintf(&intro, `,
    intro%[1]d as materialized (
      select case when %[6]s
        then overlay(i.text placing %[7]s from key.at for char_length(m.name))
        else i.text end as text
      from intro%[2]d i
      cross join lateral (select strpos(i.text, %[3]s) as at) p
      cross join lateral (select case when p.at > 0 then p.at + %[4]d end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from %[5]s) as name) m
    )`, index+1, index, literal(phrase), len(phrase), introKeyPattern,
			hidden("m.name"), literal(contracts.DispatchStatusCommentHiddenIssue))
	}
	fmt.Fprintf(&intro, " select text from intro%d", len(contracts.DispatchStatusCommentIntroPhrases()))
	return `(select coalesce(string_agg(case
    when ` + repairLine + ` then case when ` + hidden("b.key") + `
      then ` + literal(contracts.DispatchStatusCommentHiddenRepair) + ` else line.text end
    when ` + hidden("b.key") + ` then case
      when ` + starts(verb, contracts.DispatchStatusCommentMovePrefix) + ` then ` + literal(contracts.DispatchStatusCommentHiddenMove) + `
      when ` + starts(verb, contracts.DispatchStatusCommentUnlinkPrefix) + ` then ` + literal(contracts.DispatchStatusCommentHiddenUnlink) + `
      else ` + literal(contracts.DispatchStatusCommentHiddenBullet) + ` end
    when ` + starts("line.text", contracts.DispatchStatusCommentIntroPrefix) + ` then
      (` + intro.String() + `)
    else line.text end, chr(10) order by line.n), ` + body + `)
    from string_to_table(` + body + `, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when ` + repairLine + ` then ` + repairKey + `
      when ` + starts("line.text", bullet) + ` then ` + bulletKey + ` end as key) b)`
}

func searchStatusCommentVectorSQL(body string) string {
	return `public.search_vector('', public.search_text(` + body + `))`
}

func searchStatusStoredAuthorSQL(id string) string {
	return `(select c.author from public.comments c where c.id = ` + store.CanonicalUUID(id) + `)`
}

const searchBM25StatusCommentsName = "status_comments"

func searchBM25StatusCommentRows(projects searchProjectScope, p searchBM25Params, comments string) string {
	only, _ := parseSearchKinds([]string{"comment"})
	source := searchCandidateKeyed(projects, only, p, "null::tid[]", "array[c.id::text]", 1)
	// PostgreSQL expects a thousand rows from each call of the function, and a plan whose cost passes jit_above_cost is
	// compiled before it runs.
	return `select s.id, s.written_at, c.body
          from ` + comments + ` c
         cross join lateral (select k.id, k.written_at from ` + source + ` k limit 1) s
         where not (select public.dispatch_search_sees_every_project())`
}

func searchBM25StatusComments(projects searchProjectScope, p searchBM25Params) string {
	return searchBM25StatusCommentsName + ` as materialized (
  ` + searchBM25StatusCommentRows(projects, p, "public.dispatch_status_comments()") + `)`
}

func searchBM25StatusCommentsWhere(gate string) string {
	return `select s.id, s.written_at, s.body from ` + searchBM25StatusCommentsName + ` s where ` + gate
}

func searchBM25CountedStatusComments(projects searchProjectScope, p searchBM25Params) string {
	return searchBM25StatusCommentRows(projects, p, "public.comments") + `
           and c.deleted_at is null and ` + searchStatusCommentAuthorSQL("c.author")
}

func searchBM25RankProjectedComments(p searchBM25Params, index string) string {
	return `(select '` + searchListKeyword + `' as list, 'comment' as kind, candidate.id, candidate.written_at,
          ` + searchBM25TextScoreOf("normalized.text", index) + ` as first, null::float8 as second
   ` + searchBM25ProjectedComments(searchBM25StatusCommentsWhere(`numnode(plainto_tsquery('english', $1)) > 0`), p) + `
  where projected.search @@ ` + searchBM25AnyWord("$1") + searchBM25ProjectedCondition(p) + `
  order by first, candidate.written_at desc, candidate.id
  limit ` + strconv.Itoa(contracts.SearchKindDepth) + `)`
}

func searchBM25ProjectedComments(rows string, p searchBM25Params) string {
	return `from (` + rows + `
        offset 0) candidate
   cross join lateral (select public.search_text(` + searchStatusProjectedBodySQL("candidate.body", searchParam(p.viewer)) + `) as text offset 0) normalized
   cross join lateral (select public.search_vector('', normalized.text) as search offset 0) projected`
}

func searchBM25ProjectedCondition(p searchBM25Params) string {
	must := searchParam(p.must)
	return ` and (` + must + ` = '' or projected.search @@ ` + must + `::tsquery)`
}
