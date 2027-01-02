package searchkit

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchBM25Index       = "search_items_bm25"
	searchBM25NameIndex   = "search_items_name_bm25"
	searchBM25CountIndex  = "search_items_search"
	searchBM25NewestIndex = "search_items_kind_written_at"
)

func searchBM25KindIndex(kind string) string     { return "search_items_bm25_" + kind }
func searchBM25KindNameIndex(kind string) string { return "search_items_name_bm25_" + kind }

func searchBM25Named(kind string) bool { return kind == "issue" || kind == "document" }

const (
	searchListKeyword = "keyword"
	searchListTitle   = "title"
)

const searchTotalCap = contracts.SearchTotalCap

type searchBM25Params struct {
	words, must, status, author, since, until, seen, viewer, top, addIssue, count, vectors, without int
	rerank                                                                                          bool
	lists                                                                                           SearchKeywordLists
}

func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, viewer: seen + 1, words: seen + 4, must: seen + 5, top: seen + 6, addIssue: seen + 10, count: seen + 11}
	if window == searchUntil {
		p.until = base + 4
	}
	return p
}

func (p searchBM25Params) withVectors(missing store.SearchIndexSet) searchBM25Params {
	p.vectors = p.count + 1
	if missing.Has(searchBM25CountIndex) {
		p.vectors = p.count
	}
	return p
}

func searchBM25ReadParams(window searchWindow) searchBM25Params {
	p := searchBM25Params{words: 1, must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == searchUntil {
		p.until, p.seen = 7, 8
	}
	p.viewer = p.seen + 1
	return p
}

func searchBM25Filters(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	return searchBM25FiltersOn(projects, kinds, p, "s.search")
}

func searchBM25FiltersOn(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, vector string) string {
	return searchBM25FiltersBy(searchBM25OwnerFilter(projects, searchParam(p.viewer))+searchBM25KindFilter(kinds), p, vector)
}

func searchBM25FiltersOf(projects searchProjectScope, p searchBM25Params, vector string, kinds ...string) string {
	return searchBM25FiltersBy(searchBM25OwnerFilterOf(projects, searchParam(p.viewer), kinds...), p, vector)
}

const searchBM25Dated = `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`

func searchBM25FiltersBy(owner string, p searchBM25Params, vector string) string {
	filter := `
     and ` + owner + `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ` + searchBM25AuthorFilter(p) + searchBM25WrittenIn(p, searchBM25Dated)
	if vector != "" {
		filter += "\n     and " + searchBM25Condition(p, vector)
	}
	return filter + "\n     and " + refs.VisibleEndGated(SearchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen)) + searchBM25Without(p)
}

func searchBM25Without(p searchBM25Params) string {
	if p.without == 0 {
		return ""
	}
	return "\n     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest(" + searchParam(p.without) + "::text[], " + searchParam(p.without+1) + "::text[]) dropped(kind, id))"
}

func searchBM25WrittenIn(p searchBM25Params, written string) string {
	filter := `
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	return filter
}

func searchBM25Condition(p searchBM25Params, vector string) string {
	must := searchParam(p.must)
	return "(" + must + " = '' or " + vector + " @@ " + must + "::tsquery)"
}

func searchBM25OwnerFilter(projects searchProjectScope, viewer string) string {
	return searchBM25OwnerFilterOf(projects, viewer, SearchIndexedKinds[:]...)
}

func searchBM25OwnerFilterOf(projects searchProjectScope, viewer string, kinds ...string) string {
	var filter strings.Builder
	filter.WriteString("(case s.kind")
	for _, kind := range kinds {
		filter.WriteString("\n\t  when " + store.QuoteLiteral(kind) + " then " + searchBM25OwnerTest(projects, viewer, kind))
	}
	return filter.String() + "\n\t  else false end)"
}

func searchBM25OwnerTest(projects searchProjectScope, viewer, kind string) string {
	switch kind {
	case "issue":
		return `exists (select from issues i where i.key = s.id and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)`
	case "document":
		return `exists (select from ` + store.RowByKey("artifacts", "a", "id", store.CastableUUID("s.id")) + `
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ` + projects.ofReadableBy("a.project_key", viewer) + ` offset 0)`
	case "comment":
		return `exists (select from ` + store.RowByKey("comments", "c", "id", store.CastableUUID("s.id")) + `
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and ` + core.SearchCommentOwned("c") + ` and ` + projects.ofOwnedReadableBy("coalesce(i.project_key, a.project_key)", "a.session_id", viewer) + ` offset 0)`
	case "ask":
		return `exists (select from ` + store.RowByKey(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID), "k", "id", store.CastableUUID("s.id")) + `
	    left join issues i on i.key = k.issue_key
	    left join lateral ` + store.KeyOf("a", store.Key{Column: "id", Value: "coalesce(k.artifact_id, k.block_artifact_id)"}) + ` on true
	    left join artifacts a on a.id = a_key.id
	    where ` + projects.ofOwnedReadableBy("coalesce(i.project_key, a.project_key)", "a.session_id", viewer) + ` offset 0)`
	}
	return "false"
}

func searchBM25KindFilter(kinds SearchKinds) string {
	if kinds == 0 {
		return ""
	}
	var asked []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) == 0 {
			asked = append(asked, store.QuoteLiteral(kind))
		}
	}
	if len(asked) == 0 {
		return "\n     and false"
	}
	return "\n     and s.kind in (" + strings.Join(asked, ", ") + ")"
}

func searchBM25NameQuery(p searchBM25Params) string { return "$" + strconv.Itoa(p.viewer+1) }

func searchBM25DocumentNameQuery(p searchBM25Params) string { return "$" + strconv.Itoa(p.viewer+2) }

func searchBM25TitleName(p searchBM25Params, kind string) string {
	if kind == "document" {
		return searchBM25DocumentNameQuery(p)
	}
	return searchBM25NameQuery(p)
}

func searchBM25DocumentVector() string {
	return `(select case when ` + searchNameFits("w.search", "n.name") + ` then n.name || w.search else w.search end
        from (select setweight(s.search, 'D', '{}'::text[]) as search offset 0) w,
             (select to_tsvector('english', a.name)
                     || coalesce(` + SearchBM25NameGap + ` || to_tsvector('english', nullif(` + store.SearchDocumentNameStemSQL("a.name") + `, a.name)), '')
                     || ` + SearchBM25NameGap + ` as name
                from artifacts a where a.id = ` + store.CastableUUID("s.id") + `) n)`
}

func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchBM25Depths, without int) (read string, names bool) {
	titles := searchBM25ReadsTitles(missing)
	p := searchBM25ReadParams(window)
	p.without = without
	viewer := searchParam(p.viewer)
	rawComment := " and not " + searchBM25StatusComment(viewer)
	filters, unkinded := searchBM25Filters(projects, kinds, p), searchBM25Filters(projects, 0, p)
	label := searchBM25Label(projects)
	anyWord := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	allKindMissing := missing.Has(searchBM25Index)
	var scans, titleScans, scored, conditions, ctes []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		bodyFilters, conditionFilters := filters, unkinded
		if kind == "comment" {
			bodyFilters += rawComment
			conditionFilters += rawComment
		}
		if body, ok := searchBM25BodyScan(kind, anyWord, bodyFilters, path, missing, depths.rescore); ok {
			scored = append(scored, kind)
			if searchBM25ReadsKindIndex(path, missing) && !missing.Has(searchBM25CountIndex) {
				var condition string
				condition, body = searchBM25ConditionFirst(kind, anyWord, conditionFilters, searchParam(p.must), body, depths)
				conditions = append(conditions, condition)
			}
			if path == searchBM25Author {
				var authored string
				authored, body = searchBM25AuthorFirst(kind, anyWord, conditionFilters, searchParam(p.author), searchParam(p.must), body, depths.cutoff)
				ctes = append(ctes, authored)
			}
			scans = append(scans, body)
		}
		if titles && searchBM25Named(kind) {
			titleScans = append(titleScans, searchBM25TitleScans(kind, label, p,
				func(vector string) string { return searchBM25FiltersOn(projects, kinds, p, vector) },
				func(vector string) string { return searchBM25FiltersOn(projects, 0, p, vector) })...)
		}
	}
	scans = append(scans, titleScans...)
	var lists []string
	if len(scans) > 0 {
		score := "coalesce(c.score, " + searchBM25TermsScore("c.kind", "c.id") + ", " + searchBM25TextScore(searchBM25Index) + ")"
		if allKindMissing {
			score = "coalesce(c.score, " + searchBM25KindScore(scored) + ")"
		} else {
			ctes = append(ctes, searchBM25Probe())
		}
		title := ""
		if titles {
			title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), cs.score
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[2]s)`,
				store.QuoteLiteral(searchListTitle), searchBM25TitleNameOfRow(p), store.QuoteLiteral(searchBM25NameIndex))
		}
		lists = append(lists, fmt.Sprintf(`select v.list, c.kind, c.id, c.written_at, v.first, v.second
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item, min(score) as score
                  from (%[1]s) candidates
                 group by kind, id) c
         cross join lateral (select %[2]s as score offset 0) cs
         cross join lateral (select %[3]s as list, cs.score as first, null::float8 as second
                              where c.body%[4]s) v`,
			strings.Join(scans, "\nunion all\n"), score, store.QuoteLiteral(searchListKeyword), title))
	}
	if kinds&(1<<SearchCommentKind) == 0 {
		index := searchBM25Index
		if allKindMissing {
			index = searchBM25KindIndex("comment")
		}
		if !missing.Has(index) {
			lists = append(lists, searchBM25RankProjectedComments(projects, p, searchBM25TextScoreOf("normalized.text", index), "null::float8", contracts.SearchKindDepth, searchBM25FiltersOn(projects, 0, p, "")))
		}
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(p, kinds, label, filters,
			searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(viewer))))
	}
	if len(lists) == 0 {
		return "", false
	}
	if len(conditions) > 0 {
		ctes = append(append(ctes, searchBM25ConditionCandidates(searchParam(p.must), depths.candidates)), conditions...)
	}
	with := ""
	if len(ctes) > 0 {
		with = "with " + strings.Join(ctes, ",\n     ") + "\n"
	}
	return with + `select list, kind, id, written_at, ` + searchBM25Loose + `
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + searchBM25ReadOrder, titles && len(scans) > 0
}

const searchBM25ReadOrder = "order by list, first, second, written_at desc, kind, id"

const searchBM25Loose = `case when lists.kind in ('comment', 'ask') then exists (select from search_items loose where loose.kind = lists.kind and loose.id = lists.id and coalesce(loose.project_key, '') = '') else false end as loose`

func searchBM25Label(projects searchProjectScope) string {
	return "(" + projects.of("s.project_key") + ") is true"
}

func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(searchBM25NameIndex) && !missing.Has(searchBM25KindNameIndex("issue")) && !missing.Has(searchBM25KindNameIndex("document"))
}

//carry:part search_bm25_scans.go

//carry:part search_bm25_page.go

//carry:part search_bm25_count.go

//carry:part search_bm25_page.go

//carry:part search_engine.go

//carry:part search_bm25_read.go

//carry:part search_engine.go

//carry:part search_bm25_read.go

//carry:part search_bm25_count.go

//carry:part search_bm25_read.go

//carry:part search_engine.go

//carry:part search_items_drain.go
