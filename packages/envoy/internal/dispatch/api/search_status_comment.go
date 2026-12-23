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

// Match projectSeen's all-project shortcut, including a deployment with no private projects.
func searchStatusProjectFilterSQL(viewer string) string {
	return `(not (` + access.ViewerFlag(viewer, "all") + ` or (` +
		access.ViewerFlag(viewer, "open") + ` and not ` + access.ViewerFlag(viewer, "private") + `)))`
}

func searchStatusCommentBodySQL(body, author, viewer string) string {
	return `(case when ` + searchStatusProjectFilterSQL(viewer) + ` and ` + searchStatusCommentAuthorSQL(author) +
		` then ` + searchStatusProjectedBodySQL(body, viewer) + ` else ` + body + ` end)`
}

// SQL must apply the shared legacy grammar before PostgreSQL can match, rank or count the text.
// Only a generated comment under a viewer with project restrictions reaches this expression.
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
	intro := `line.text`
	var joins strings.Builder
	for index, phrase := range contracts.DispatchStatusCommentIntroPhrases() {
		// The shared parser examines only the first occurrence of each phrase on the line.
		n := index + 1
		fmt.Fprintf(&joins, `
    cross join lateral (select strpos(%[1]s, %[2]s) as at) phrase%[3]d
    cross join lateral (select case when phrase%[3]d.at > 0 then phrase%[3]d.at + %[4]d end as at) key%[3]d
    cross join lateral (select substring(substr(%[1]s, key%[3]d.at) collate "C" from %[5]s) as name) match%[3]d
    cross join lateral (select case when %[6]s
      then overlay(%[1]s placing %[7]s from key%[3]d.at for char_length(match%[3]d.name))
      else %[1]s end as text offset 0) intro%[3]d`, intro, literal(phrase), n, len(phrase),
			introKeyPattern,
			hidden(fmt.Sprintf("match%d.name", n)), literal(contracts.DispatchStatusCommentHiddenIssue))
		intro = fmt.Sprintf("intro%d.text", n)
	}
	return `(select coalesce(string_agg(case
    when ` + repairLine + ` then case when ` + hidden("b.key") + `
      then ` + literal(contracts.DispatchStatusCommentHiddenRepair) + ` else line.text end
    when ` + hidden("b.key") + ` then case
      when ` + starts(verb, contracts.DispatchStatusCommentMovePrefix) + ` then ` + literal(contracts.DispatchStatusCommentHiddenMove) + `
      when ` + starts(verb, contracts.DispatchStatusCommentUnlinkPrefix) + ` then ` + literal(contracts.DispatchStatusCommentHiddenUnlink) + `
      else ` + literal(contracts.DispatchStatusCommentHiddenBullet) + ` end
    when ` + starts("line.text", contracts.DispatchStatusCommentIntroPrefix) + ` then
      (select ` + intro + ` from (select line.text) intro_source` + joins.String() + `)
    else line.text end, chr(10) order by line.n), ` + body + `)
    from string_to_table(` + body + `, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when ` + repairLine + ` then ` + repairKey + `
      when ` + starts("line.text", bullet) + ` then ` + bulletKey + ` end as key) b)`
}

func searchStatusCommentVectorSQL(body string) string {
	return `public.search_vector('', public.search_text(` + body + `))`
}

// Historical text comes from the selected version, but a comment's author does not change.
func searchStatusStoredAuthorSQL(id string) string {
	return `(select c.author from public.comments c where c.id = ` + store.CanonicalUUID(id) + `)`
}

func searchBM25StatusComment(viewer string) string {
	return `(` + searchStatusProjectFilterSQL(viewer) + ` and ` + searchStatusCommentAuthorSQL("s.author") + `)`
}

func searchBM25NewestCommentVector(viewer string) string {
	return `(case when ` + searchBM25StatusComment(viewer) + ` then
      (select ` + searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("c.body", viewer)) + `
         from public.comments c where c.id = ` + store.CanonicalUUID("s.id") + `)
      else s.search end)`
}

// Keep the ordinary ranked index scan intact. A projection can add a match or change its score,
// so the indexed raw candidates cannot bound the generated comments' own scan.
func searchBM25RankProjectedComments(projects searchProjectScope, p searchBM25Params, index string) string {
	return `(select '` + searchListKeyword + `' as list, 'comment' as kind, candidate.id, candidate.written_at,
          ` + searchBM25TextScoreOf("normalized.text", index) + ` as first, null::float8 as second
   ` + searchBM25ProjectedComments(projects, p, `numnode(plainto_tsquery('english', $1)) > 0`) + `
  where projected.search @@ ` + searchBM25AnyWord("$1") + searchBM25ProjectedCondition(p) + `
  order by first, candidate.written_at desc, candidate.id
  limit ` + strconv.Itoa(contracts.SearchKindDepth) + `)`
}

// Only the system author's metadata passes the inner scan; ordinary bodies are never parsed
// here. OFFSET 0 keeps projection after the candidate and owner filters.
func searchBM25ProjectedComments(projects searchProjectScope, p searchBM25Params, gate string) string {
	viewer := searchParam(p.viewer)
	author := searchParam(p.author)
	return `from (select s.id, s.written_at, c.body
          from (select c.id, c.body from public.comments c
                 where ` + gate + ` and ` + searchStatusProjectFilterSQL(viewer) + `
                   and (` + author + ` = '' or ` + author + ` = ` + store.QuoteLiteral(contracts.DispatchStatusCommentActor) + `)
                   and c.deleted_at is null and ` + searchStatusCommentAuthorSQL("c.author") + `
                 offset 0) c
         cross join lateral (
           select status_item.* from search_items status_item
            where status_item.kind = 'comment' and status_item.id = c.id::text
           offset 0) s
         where ` + projects.of("s.project_key") + searchBM25FiltersOn(projects, 0, p, "") + `
        offset 0) candidate
   cross join lateral (select public.search_text(` + searchStatusProjectedBodySQL("candidate.body", viewer) + `) as text offset 0) normalized
   cross join lateral (select public.search_vector('', normalized.text) as search offset 0) projected`
}

func searchBM25ProjectedCondition(p searchBM25Params) string {
	must := searchParam(p.must)
	return ` and (` + must + ` = '' or projected.search @@ ` + must + `::tsquery)`
}
