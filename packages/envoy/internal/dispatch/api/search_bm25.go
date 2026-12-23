package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
	words, must, status, author, since, until, seen, viewer, top, addIssue, count int
	rerank                                                                        bool
}

func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, viewer: seen + 1, words: seen + 4, must: seen + 5, top: seen + 6, addIssue: seen + 10, count: seen + 11}
	if window == searchUntil {
		p.until = base + 4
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

func searchBM25Filters(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ` + searchBM25OwnerFilter(projects, searchParam(p.viewer)) + searchBM25KindFilter(kinds) + `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ($` + strconv.Itoa(p.author) + ` = '' or s.author->>'id' = $` + strconv.Itoa(p.author) + `)
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	return filter + `
     and ($` + strconv.Itoa(p.must) + ` = '' or s.search @@ $` + strconv.Itoa(p.must) + `::tsquery)
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
}

func searchBM25OwnerFilter(projects searchProjectScope, viewer string) string {
	return `(case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)
	  when 'document' then exists (select from artifacts a
	    join projects p on p.key = a.project_key
	    join document_search d on d.artifact_id = a.id
	    where a.id = ` + store.CastableUUID("s.id") + ` and a.kind = 'doc'
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ` + projects.ofReadableBy("a.project_key", viewer) + ` offset 0)
	  when 'comment' then exists (select from comments c
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.id = ` + store.CastableUUID("s.id") + ` and c.deleted_at is null and ` + projects.ofOwnedReadableBy("coalesce(i.project_key, a.project_key)", "a.session_id", viewer) + ` offset 0)
	  when 'ask' then exists (select from asks k
	    left join issues i on i.key = k.issue_key
	    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	    where k.id = ` + store.CastableUUID("s.id") + ` and ` + projects.ofOwnedReadableBy("coalesce(i.project_key, a.project_key)", "a.session_id", viewer) + ` offset 0)
	  when 'message' then exists (select from messages m join issues i on i.key = m.issue_key
	    where m.id = ` + store.CastableUUID("s.id") + ` and m.deleted_at is null and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)
	  else false end)`
}

func searchBM25KindFilter(kinds searchKinds) string {
	if kinds == 0 {
		return ""
	}
	var asked []string
	for index, kind := range searchIndexedKinds {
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

func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchBM25Depths) (read string, names bool) {
	titles := searchBM25ReadsTitles(missing)
	p := searchBM25ReadParams(window)
	filters, unkinded := searchBM25Filters(projects, kinds, p), searchBM25Filters(projects, 0, p)
	label := searchBM25Label(projects)
	anyWord := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	nameQuery := searchBM25NameQuery(p)
	few, ranked := searchBM25TitleTests(nameQuery)
	allKindMissing := missing.Has(searchBM25Index)
	var scans, named, scored, conditions []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		if body, ok := searchBM25BodyScan(kind, anyWord, filters, path, missing, depths.rescore); ok {
			scored = append(scored, kind)
			if searchBM25ReadsKindIndex(path, missing) && !missing.Has(searchBM25CountIndex) {
				var condition string
				condition, body = searchBM25ConditionFirst(kind, anyWord, unkinded, searchParam(p.must), body, depths)
				conditions = append(conditions, condition)
			}
			scans = append(scans, body)
		}
		if titles && searchBM25Named(kind) {
			named = append(named, kind)
			scans = append(scans, searchBM25RankedTitleScan(kind, anyWord, filters, nameQuery, ranked))
		}
	}
	if len(named) > 0 {
		scans = append(scans, searchBM25FewTitlesScan(named, anyWord, unkinded, nameQuery, few))
	}
	var lists []string
	if len(scans) > 0 {
		score := "coalesce(c.score, " + searchBM25TextScore(searchBM25Index) + ")"
		if allKindMissing {
			score = "coalesce(c.score, " + searchBM25KindScore(scored) + ")"
		}
		title := ""
		if titles {
			title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), cs.score
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[2]s)`,
				store.QuoteLiteral(searchListTitle), nameQuery, store.QuoteLiteral(searchBM25NameIndex))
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
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, label, filters))
	}
	if len(lists) == 0 {
		return "", false
	}
	with := ""
	if len(conditions) > 0 {
		conditions = append([]string{searchBM25ConditionCandidates(searchParam(p.must), depths.candidates)}, conditions...)
		with = "with " + strings.Join(conditions, ",\n     ") + "\n"
	}
	return with + `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 order by list, first, second, written_at desc, kind, id`, titles && len(scans) > 0
}

func searchBM25Label(projects searchProjectScope) string {
	return "(" + projects.of("s.project_key") + ") is true"
}

func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(searchBM25NameIndex) && !missing.Has(searchBM25KindNameIndex("issue")) && !missing.Has(searchBM25KindNameIndex("document"))
}

type searchBM25Path int

const (
	searchBM25Wide searchBM25Path = iota
	searchBM25Narrow
	searchBM25Paths
)

func (p searchBM25Path) String() string {
	switch p {
	case searchBM25Wide:
		return "wide"
	case searchBM25Narrow:
		return "narrow"
	}
	return ""
}

const searchBM25WideShare = 0.08

const searchBM25ProjectShares = `select coalesce(sum(m.frequency), 0)::float8
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
  join pg_stats s on s.schemaname = n.nspname and s.tablename = c.relname and s.attname = 'project_key'
 cross join lateral unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(project, frequency)
 where c.oid = 'search_items'::regclass
   and m.project = any($1::text[])`

const searchBM25RescoreDepth = 20

const searchBM25ConditionCutoff = contracts.SearchKindDepth

const searchBM25ConditionCandidateLimit = 100000

type searchBM25Depths struct {
	rescore, cutoff, candidates int
}

var searchBM25ProductionDepths = searchBM25Depths{
	rescore:    searchBM25RescoreDepth,
	cutoff:     searchBM25ConditionCutoff,
	candidates: searchBM25ConditionCandidateLimit,
}

func searchBM25BodyScan(kind, anyWord, filters string, path searchBM25Path, missing store.SearchIndexSet, rescore int) (string, bool) {
	quoted := store.QuoteLiteral(kind)
	scan := func(index, ordered, columns, kindTest string) string {
		return fmt.Sprintf(`select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, %[6]s
   from search_items s
  where %[1]s and %[2]s%[3]s
  order by %[5]s <@> to_bm25query($1, %[4]s)
  limit %[7]d`, kindTest, anyWord, filters, store.QuoteLiteral(index), ordered, columns, contracts.SearchKindDepth)
	}
	if !searchBM25ReadsKindIndex(path, missing) {
		return searchBM25RescoredScan(scan(searchBM25Index, "(s.text || '')", "bm25_get_current_score() as score, s.text",
			"(s.kind = "+quoted+") is true"), rescore), true
	}
	index := searchBM25KindIndex(kind)
	if missing.Has(index) {
		return "", false
	}
	score := "null::float8"
	if missing.Has(searchBM25Index) {
		score = "bm25_get_current_score()"
	}
	return "(" + scan(index, "s.text", score+" as score", "s.kind = "+quoted) + ")", true
}

func searchBM25ReadsKindIndex(path searchBM25Path, missing store.SearchIndexSet) bool {
	return path == searchBM25Narrow || missing.Has(searchBM25Index)
}

func searchBM25ConditionFirst(kind, anyWord, filters, must, ordered string, depths searchBM25Depths) (condition, scan string) {
	name := "condition_" + kind
	gate := searchBM25ConditionGate(must, depths.candidates)
	condition = fmt.Sprintf(`%[1]s as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where %[2]s
     and %[3]s
     and (s.kind = %[4]s) is true and %[5]s%[6]s
   limit %[7]d)`, name, gate, searchBM25CandidatesOf(kind), store.QuoteLiteral(kind), anyWord, filters, depths.cutoff+1)
	answered := fmt.Sprintf(`%[1]s and (select count(*) from %[2]s) <= %[3]d`, gate, name, depths.cutoff)
	scan = fmt.Sprintf(`(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from %[1]s matched
  where %[2]s)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from %[3]s ordered
  where not (%[2]s))`, name, answered, ordered)
	return condition, scan
}

const searchBM25ConditionCandidatesName = "condition_candidates"

func searchBM25ConditionCandidates(must string, limit int) string {
	return fmt.Sprintf(`%[1]s as materialized (
  select w.kind, w.item from public.%[2]s(%[4]s, %[5]d, %[6]s) w
   where %[3]s)`, searchBM25ConditionCandidatesName, searchConditionWordsFunction, searchBM25ConditionBounded(must),
		searchBM25ConditionWordsQuery(must), limit+1, searchConditionWordsBudgetLiteral)
}

const searchConditionWordsBudget = 500 * time.Millisecond

var searchConditionWordsBudgetLiteral = fmt.Sprintf(`'%d milliseconds'::interval`, searchConditionWordsBudget.Milliseconds())

const searchConditionWordsFunction = "search_condition_words"

func searchBM25ConditionWordsQuery(must string) string {
	return `regexp_replace(` + must + `, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery`
}

func searchBM25CandidatesOf(kind string) string {
	return `s.ctid = any(array(select c.item from ` + searchBM25ConditionCandidatesName + ` c where c.kind = ` +
		store.QuoteLiteral(kind) + `))`
}

func searchBM25ConditionGate(must string, limit int) string {
	return fmt.Sprintf(`%[1]s and (select count(*) <= %[3]d and count(*) = count(c.kind) from %[2]s c)`,
		searchBM25ConditionBounded(must), searchBM25ConditionCandidatesName, limit)
}

func searchBM25ConditionBounded(must string) string {
	return fmt.Sprintf(`%[1]s <> '' and strpos(%[1]s, '!') = 0`, must)
}

func searchBM25RescoredScan(scan string, depth int) string {
	return fmt.Sprintf(`(select c.kind, c.id, c.written_at, c.item, c.name, c.body, c.score
   from (select b.kind, b.id, b.written_at, b.item, b.name, b.body,
                case when row_number() over (order by b.score, b.written_at desc, b.id) <= %[2]d
                     then %[3]s else b.score end as score
           from (%[1]s) b) c
  order by c.score, c.written_at desc, c.id
  limit %[4]d)`, scan, depth, searchBM25TextScoreOf("b.text", searchBM25Index), contracts.SearchKindDepth)
}

func searchBM25KindScore(scored []string) string {
	if len(scored) == 0 {
		return `null::float8`
	}
	var score strings.Builder
	score.WriteString("case c.kind")
	for _, kind := range scored {
		fmt.Fprintf(&score, " when %s then %s",
			store.QuoteLiteral(kind), searchBM25TextScore(searchBM25KindIndex(kind)))
	}
	score.WriteString(" end")
	return score.String()
}

func searchBM25TextScore(index string) string {
	return searchBM25TextScoreOf(`(select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item)`, index)
}

func searchBM25TextScoreOf(text, index string) string {
	return `bm25_text_bm25query_score(` + text + `, to_bm25query($1, ` + store.QuoteLiteral(index) + `))`
}

func searchBM25RankedTitleScan(kind, anyWord, filters, nameQuery, ranked string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.kind = %[1]s and %[2]s and s.name <> ''
    and %[3]s
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[4]s
  order by s.name <@> to_bm25query(%[5]s, %[6]s)
  limit %[7]d)`, store.QuoteLiteral(kind), anyWord, ranked, filters, nameQuery,
		store.QuoteLiteral(searchBM25KindNameIndex(kind)), contracts.SearchKindDepth)
}

func searchBM25FewTitlesScan(named []string, anyWord, filters, nameQuery, few string) string {
	kinds := ""
	if len(named) < searchBM25NamedKinds {
		quoted := make([]string, len(named))
		for i, kind := range named {
			quoted[i] = store.QuoteLiteral(kind)
		}
		kinds = "(s.kind in (" + strings.Join(quoted, ", ") + ")) is true and "
	}
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.ctid = any(array(%[1]s))
    and %[2]s
    and %[3]s%[4]s and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[6]s)`,
		searchBM25EveryWordNames(nameQuery, "n.ctid"), few, kinds, anyWord, nameQuery, filters)
}

var searchBM25NamedKinds = func() int {
	named := 0
	for _, kind := range searchIndexedKinds {
		if searchBM25Named(kind) {
			named++
		}
	}
	return named
}()

func searchBM25TitleTests(nameQuery string) (few, ranked string) {
	everyWord := `numnode(plainto_tsquery('english', ` + nameQuery + `))`
	limit := strconv.Itoa(2*searchBM25BooleanOperands - 1)
	count := `(select count(*) from (` + searchBM25EveryWordNames(nameQuery, "") + `) named)`
	few = `case when ` + everyWord + ` between 1 and ` + limit + `
         then ` + count + ` <= ` + strconv.Itoa(contracts.SearchKindDepth) + `
         else false end`
	ranked = `case when ` + everyWord + ` = 0 then false
         when ` + everyWord + ` > ` + limit + ` then true
         else ` + count + ` > ` + strconv.Itoa(contracts.SearchKindDepth) + ` end`
	return few, ranked
}

const searchBM25BooleanOperands = 64

func searchBM25EveryWordNames(nameQuery, column string) string {
	return fmt.Sprintf(`select %[1]s from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', %[2]s)
                limit %[3]d`, column, nameQuery, contracts.SearchKindDepth+1)
}

func searchBM25NewestSQL(kinds searchKinds, label, filters string) string {
	var reads []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		reads = append(reads, fmt.Sprintf(`(select %[1]s as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = %[2]s and %[5]s and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[3]s
  order by s.written_at desc, s.id
  limit %[4]d)`, store.QuoteLiteral(searchListKeyword), store.QuoteLiteral(kind), filters, contracts.SearchKindDepth, label))
	}
	return strings.Join(reads, "\nunion all\n")
}

func searchBM25Top(p searchBM25Params) string {
	// Bind the placement flag even when the requested kinds omit issue rows.
	return fmt.Sprintf(`keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($%[1]d::text[], $%[2]d::text[], $%[3]d::text[], $%[4]d::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
placement as (
  select $%[5]d::boolean as add_issue
),
`, p.top, p.top+1, p.top+2, p.top+3, p.addIssue)
}

// searchBM25Legs is the keyword arms of a search of the present over keyword_top, in
// buildSearchKeywordLegs' column shape and kinds' selection: each arm joins its candidates to the
// item's own table for the columns every arm carries, each row in its candidate's list (body or
// title), and the issue arm's second branch is the issues the query names by key, as
// buildSearchKeywordLegs' is, which lead the page whatever their score (q.own_keys,
// searchOwnKeyLead), at their place in the body list. keyword_top is bound only from readBM25, in
// the same REPEATABLE READ transaction as the page (runKeywordSearch, runMeaningSearch), and every
// row it holds passed searchBM25OwnerFilter with the same viewer: so only the named-key arm, which
// bypasses the read, needs its own access test, and the document arm needs no delete test, since
// the owner filter left out every document its delete marked (artifact_deletions).
//
// One column stands past buildSearchKeywordLegs' shape, last: issue_author, the issue's own
// created_by, read from the issues row the arm has already joined, so it costs no read of its own.
// The document arm's is what holds an issue RE9 adds above its own document to the author filter
// the search narrows by (searchBM25Fused), which no row of the issue's own is there to test. Every
// other arm carries it for the union's shape alone, and no one reads it.
func searchBM25Legs(projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r, i.created_by as issue_author
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys))
  union all
  select 'issue', ` + store.QuoteLiteral(searchListKeyword) + `, i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = ` + store.QuoteLiteral(searchListKeyword) + ` and b.kind = 'issue' and b.id = i.key), 0), i.created_by
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
	document := `
  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r, i.created_by
    from keyword_top b
    join artifacts a on a.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where b.kind = 'document' and a.kind = 'doc'`
	comment := `
  select 'comment' as kind, b.list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, b.r, i.created_by
    from keyword_top b
    join comments c on c.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where b.kind = 'comment'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the comment row this arm joined.
     and c.deleted_at is null`
	ask := `
  select 'ask' as kind, b.list, k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, b.r, i.created_by
    from keyword_top b
    join asks k on k.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where b.kind = 'ask'`
	message := `
  select 'message' as kind, b.list, m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, b.r, i.created_by
    from keyword_top b
    join messages m on m.id = ` + store.CastableUUID("b.id") + `
    join issues i on i.key = m.issue_key
   where b.kind = 'message'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the message row this arm joined.
     and m.deleted_at is null`
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message}, "issue_author")
}

// searchBM25Fused is the fused CTEs a search of the present ranks every hit by: reciprocal rank
// fusion of its lists, the body and title lists (BM25, searchBM25ReadSQL) and the meaning list
// (cosine similarity), each one list across every kind.
// A hit's place in a list is its place by that list's own score among the list's distinct hits,
// each hit at its best window, and the hit scores the sum of 1/($8 + place) over the lists that
// hold it: a hit more lists hold is above one fewer lists hold at the same places. $8 is
// searchFusionK, 60. The related-item check fuses its own two legs the same way (relatedFusedSQL).
//
// An issue the query names by key leads, and the issues it names lead in the order of q.own_keys,
// project order (searchOwnIssueKeys), whatever their places in the lists: such an issue scores
// searchOwnKeyLead + 1/(1 + its position in q.own_keys), above any sum the lists can give (3/61),
// and the list places a split key gave it in the body list cannot reorder two named issues.
//
// An issue stands above a matching document of its own (RE9, dispatch://INFRA-5540/spec#b-re9-placement).
// documents_best holds, per issue, its best matching document's score and id, with the issue's own
// title, status, author and recency as that document's leg carries them. An issue that is a hit
// scores at least a hair (searchIssueAboveItsDocument) above the best of its own documents that
// are hits, so it ranks directly above it unless it already ranks higher; a hit of any other kind
// keeps its score. An issue that is not itself a hit but whose own document is a hit is added
// here, as a row of kind issue scored the same hair above that document, keyed by issue_key
// (searchBM25LegsUnique adds its legs_unique row). Every issue carries passage_id, its best
// matching document's id, which the page reads to show that document's passage as the issue's
// snippet, and passage_score, that document's score where the lift decides the issue's place,
// which orders the issue directly above it (searchPresentPageAndTail).
//
// An added issue meets the search's own narrowing, which no row of the issue's own is there to
// test for it: the added branch tests the issue's status, author and recency, every one of them
// read from the document's leg (searchIssueAddedFilters), so it adds no read. Where the query
// writes conditions - a quoted phrase, an excluded word or OR - it adds no issue at
// all: whether the issue's own text meets those conditions can be answered only by reading the
// issue's search vector, which is a read past main's (dispatch://INFRA-4896/spec#b-r10-cost), and
// an issue that fails them may not be answered. addIssues is whether the search ranks issues: a
// search that leaves the issue kind out adds none either.
func searchBM25Fused(addIssues bool, window searchWindow) string {
	added := ""
	if addIssues {
		added = fmt.Sprintf(`
  union all
  select 'issue', b.issue_key, false, b.score + %g, b.document_id, b.score
    from documents_best b, q
   where not exists (select 1 from fused_lists f where f.kind = 'issue' and f.id = b.issue_key)`,
			searchIssueAboveItsDocument) + searchIssueAddedFilters(window)
	}
	return fmt.Sprintf(`fused_lists as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own)
              then %[1]g + 1.0 / (1 + coalesce(array_position((select own_keys from q), id), cardinality((select own_keys from q))))
              else sum(1.0 / ($8 + place)) end as score
    from (select kind, id, list, own,
                 row_number() over (partition by list order by r desc, updated_at desc, kind, id) as place
            from (select kind, id, list, bool_or(own) as own, max(r) as r, max(updated_at) as updated_at
                    from legs group by kind, id, list) per_list) placed
   group by kind, id
),
documents_best as (
  select distinct on (l.issue_key) l.issue_key, d.id as document_id, d.score,
         l.issue_title, l.issue_status, l.issue_author, l.updated_at
    from fused_lists d
    join (select distinct on (id) id, issue_key, issue_title, issue_status, issue_author, updated_at
            from legs where kind = 'document' order by id) l on l.id = d.id
   where d.kind = 'document' and l.issue_key is not null
   order by l.issue_key, d.score desc, l.id
),
fused as (
  select f.kind, f.id, f.own_lead,
         case when f.kind = 'issue'
              then greatest(f.score, coalesce(b.score + %[2]g, 0))
              else f.score end as score,
         case when f.kind = 'issue' then b.document_id end as passage_id,
         case when f.kind = 'issue' and b.score + %[2]g >= f.score then b.score end as passage_score
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id%[3]s
),
`, searchOwnKeyLead, searchIssueAboveItsDocument, added)
}

// searchIssueAddedFilters is what an issue RE9 adds above its own document must meet beyond the
// document's own match (searchBM25Fused): the status, the author and the date window the search
// narrows every leg by (searchRowFilters), read from q as every arm reads them and tested on the
// columns the document's leg carries, so no row of the issue's own is read; and, where the query
// writes conditions, nothing at all, since the added branch answers none.
func searchIssueAddedFilters(window searchWindow) string {
	return "\n     and (select add_issue from placement)" +
		searchRowFilters("b.issue_status", "b.issue_author", "b.updated_at", window)
}

const searchIssueAboveItsDocument = 1e-9

// searchBM25Totals is the totals CTE of a search of the present (displaymodel.SearchResponse.Total):
// the items whose search_items row the capped count keeps (searchBM25Counted), counted to
// searchTotalCap and capped past it, plus each fused hit with no row that matches the words and
// meets the query's conditions (meets). The count is a statement of its own (searchBM25CountSQL),
// which countBM25 runs in the same transaction before this statement and which says why, and this
// statement binds its answer (p.count). While the GIN index the count reads is missing
// (missing holds searchBM25CountIndex, as while it builds after a deploy), no count statement runs
// and the statement counts inside itself instead: the same predicate, the label first, tested on
// the fused hits alone, by key, rather than scan search_items for every match, which reads no
// bitmap.
// A keyword hit passed those filters in the read, and a named-key hit passed the same tests in its
// arm's narrowing (searchRowFilters), access test and visibility test. A meaning hit of any kind but
// an issue can meet `meets` and fail the filters: for such a kind the filters' date window tests
// search_items.written_at, the date the search items worker last wrote (store.searchItemSources: a
// comment's, an ask's and a message's coalesce(edited_at, created_at), a document's
// document_search created_at), while the kind's meaning arm tests the live column, so with a date
// window such a hit written since the worker wrote its row can fall in neither part, and the total,
// in either form of the count, leaves it out. Only an issue's window reads the live row in both.
// The statement's project parameter is named by q (searchQOpenerIn), since no arm the read feeds
// names it (searchBM25Legs), and the count that named it is a statement of its own: a statement of
// a kind with no named-key arm still binds every parameter it is sent.
//
// Both counts read fused_lists, the hits the lists found, and not fused, which holds besides them
// the issues RE9 adds above their own documents (searchBM25Fused). So total keeps its meaning,
// the items that match, and costs no read for an added issue; an added issue counts in reachable,
// the rows the pages can reach, as an issue the query names by key does.
func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	count := searchParam(p.count) + `::bigint`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused_lists f
    where exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + searchBM25Counted(projects, kinds, p) + `))`
	}
	must := searchParam(p.must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	unmatched := `(select count(*) from fused_lists f
    where not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + meets + `))`
	return `counted as (select ` + count + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(searchTotalCap) + `) + ` + unmatched + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(searchTotalCap) + ` as capped
),
`
}

func searchBM25Matches(p searchBM25Params) string {
	words, must := searchParam(p.words), searchParam(p.must)
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and s.search @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and s.search @@ ` + must + `::tsquery)`
}

func searchBM25Counted(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return searchBM25Label(projects) + ` and ` + searchBM25Matches(p) + searchBM25Filters(projects, kinds, p)
}

func searchBM25CountSQL(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return `select count(*) from (select 1 from search_items s
   where ` + searchBM25Counted(projects, kinds, p) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched`
}

func countBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, read searchBM25Read) (searchBM25Read, error) {
	statement := parameters.bm25Count()
	if statement == "" {
		return read, nil
	}
	scan := parameters.countScan()
	batch := &pgx.Batch{}
	for _, setting := range scan {
		store.QueueExec(batch, "set the capped count's settings", setting)
	}
	var matched int64
	batch.Queue(statement, searchBM25CountArguments(parameters, read.engine)...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&matched)
	})
	if len(scan) > 0 {
		store.QueueExec(batch, "set the capped count's work_mem back", searchCountWorkMemReset)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return searchBM25Read{}, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(read.deadline.Sub(parameters.boundClock().Now()))); err != nil {
		return searchBM25Read{}, err
	}
	read.matched = &matched
	return read, nil
}

// searchBM25QueryBody is a keyword statement of the present after its q: keyword_top, the bm25
// read's answer, kinds over the BM25 legs, each kind's best $7 of each list, and the fused page
// every statement of the present ends with (searchBM25FusedPage).
func searchBM25QueryBody(projects searchProjectScope, window searchWindow, kinds searchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + searchBM25FusedPage(projects, window, kinds, p, missing)
}

// searchBM25FusedPage is what every statement of the present ends with, after its legs: the hits
// fused by rank (searchBM25Fused), one row a hit (searchBM25LegsUnique: a hit the body and title
// lists both hold has a row in each, plus a row for each issue RE9 adds above its own document),
// the capped count with the search indexes missing not built (searchBM25Totals), and the page
// (searchPresentPageAndTail). A search that leaves the issue kind out adds no issue.
func searchBM25FusedPage(projects searchProjectScope, window searchWindow, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	addIssues := kinds&(1<<searchIssueKind) == 0
	return searchBM25Fused(addIssues, window) + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPresentPageAndTail(p.seen, p.rerank)
}

// searchBM25LegsUnique is one row of legs_unique for each hit, whatever lists hold it: the row
// that names a window where one list found the hit at its window, since only that row knows which
// blocks the hit covers, and otherwise the row the hit's best place gave. Every list's row of a
// hit carries the same owner and text location, read from the same item. It also adds, for each
// issue RE9 adds above its own document, a row of kind issue keyed by the issue, with its title and
// status read from the document's leg (documents_best) and no owner or text location of its own:
// its snippet is the document's passage, read on the page. Which issues those are is read from
// fused, the one place that decides it (searchBM25Fused), so the rows of the two cannot differ and
// no issue is added twice. A search that adds no issue - one that leaves the issue kind out - gets
// no row from it, since every issue fused then holds is one fused_lists holds.
const searchBM25LegsUnique = `legs_unique as (
  (select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
          issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
     from legs
    order by kind, id, (window_id is null), r desc)
  union all
  select 'issue' as kind, b.issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id,
         b.issue_key as id, null::text as block_id, null::text[] as covers,
         b.issue_title, b.issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, b.updated_at
    from documents_best b
    join fused f on f.kind = 'issue' and f.id = b.issue_key
   where not exists (select 1 from fused_lists l where l.kind = 'issue' and l.id = b.issue_key)
),
`

func searchBM25MeaningPage(projects searchProjectScope, window searchWindow, kinds, meaningKinds searchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	var arms strings.Builder
	arms.WriteString(searchBM25Legs(projects, window, kinds))
	for index, kind := range searchIndexedKinds {
		if meaningKinds&(1<<index) == 0 {
			// The meaning arms are the shape every statement's arms have, which the related-item
			// check and a search at a cut share; the present's legs carry one column past it,
			// issue_author (searchBM25Legs), so each meaning arm takes a null one here rather
			// than every shared arm growing a column no reader of theirs has. Only the document
			// arm's issue_author is read, and the present runs no document meaning arm
			// (searchMeaningUnindexedKinds); an own-window document leg carries the candidate's
			// own (searchOwnWindowLeg).
			arms.WriteString("\n  union all select *, null::jsonb as issue_author from meaning_")
			arms.WriteString(kind)
		}
	}
	must := searchParam(p.must)
	return searchBM25Top(p) + searchKindsCTE(arms.String(), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds k
   where k.list <> 'meaning' or ` + must + ` = ''
      or exists (select from search_items s
                  where s.kind = k.kind and s.id = k.id
                    and s.search @@ ` + must + `::tsquery)
),
` + searchOwnWindowLegs(kinds, p.seen, "issue_author") + searchBM25FusedPage(projects, window, kinds, p, missing)
}

const searchWebsearchText = `regexp_replace($1, '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')`

const searchEngineReadingSQL = `select case when not q.operators then $1
            when querytree(q.full)::text = 'T' then ''
            else coalesce((select string_agg(w.token, ' ' order by w.at)
                             from (select distinct on (lower(d.token)) d.token, d.at
                                     from ts_debug('english', $1) with ordinality
                                          as d(alias, description, token, dictionaries, dictionary, lexemes, at)
                                    where cardinality(d.lexemes) > 0
                                      and querytree(q.full)::tsquery @> plainto_tsquery('english', d.token)
                                    order by lower(d.token), d.at) w), '') end,
       case when q.operators then q.full::text else '' end,
       q.operators and q.full::text ~ '<(-|[0-9]+)>',
       q.operators and position(' | ' in q.full::text) > 0,
       q.operators and position('!' in q.full::text) > 0,
       numnode(q.full)
  from (select w.full, w.full <> coalesce(
                 (select string_agg('(' || p.alone::text || ')', ' & ' order by t.at)
                    from regexp_split_to_table($1, '[ \t\n\r\f\v()!&|<]+') with ordinality as t(word, at)
                    cross join lateral (select phraseto_tsquery('english', t.word) as alone) p
                   where numnode(p.alone) > 0)::tsquery, ''::tsquery)
                 or position('"' in $1) > 0 as operators
          from (select websearch_to_tsquery('english', ` + searchWebsearchText + `) as full) w) q`

type searchEngine struct {
	ranked, conditions  string
	phrase, or, exclude bool
	nodes               int
}

func (e searchEngine) broadened() (broadened searchEngine, ok bool) {
	if e.conditions == "" || e.ranked == "" {
		return e, false
	}
	e.conditions = ""
	return e, true
}

type searchQuerier interface {
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func readSearchEngine(ctx context.Context, querier searchQuerier, q string) (searchEngine, error) {
	var engine searchEngine
	if err := querier.QueryRow(ctx, searchEngineReadingSQL, q).Scan(&engine.ranked, &engine.conditions, &engine.phrase, &engine.or, &engine.exclude, &engine.nodes); err != nil {
		return searchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine, nil
}

func (e searchEngine) operators() []string {
	operators := []string{}
	if e.phrase {
		operators = append(operators, contracts.SearchOperatorPhrase)
	}
	if e.or {
		operators = append(operators, contracts.SearchOperatorOr)
	}
	if e.exclude {
		operators = append(operators, contracts.SearchOperatorExclude)
	}
	return operators
}

func searchBM25AnyWord(text string) string {
	return `replace(plainto_tsquery('english', ` + text + `)::text, ' & ', ' | ')::tsquery`
}

type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
	deadline          time.Time
	matched           *int64
	broadened         bool
	path              string
}

func searchBM25CountArguments(parameters searchParameters, engine searchEngine) []any {
	return append(searchBM25FilterArguments(parameters, engine), refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
}

func searchBM25FilterArguments(parameters searchParameters, engine searchEngine) []any {
	arguments := []any{engine.ranked, parameters.projectArgument(), engine.conditions, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	return arguments
}

func searchBM25ReadArguments(parameters searchParameters, engine searchEngine, names bool) []any {
	credential := refs.VisibilityArg(parameters.who)
	if encoded, ok := credential.([]byte); ok {
		credential = string(encoded)
	}
	arguments := append(append([]any{pgx.QueryExecModeSimpleProtocol}, searchBM25FilterArguments(parameters, engine)...),
		credential, string(access.VisibilityArgument(parameters.viewer)))
	if names {
		arguments = append(arguments, store.SearchNameWords(engine.ranked))
	}
	return arguments
}

func readBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	boundClock := parameters.boundClock()
	started := boundClock.Now()
	var engine searchEngine
	if parameters.engine != nil {
		engine = *parameters.engine
	} else {
		read, err := readSearchEngine(ctx, tx, parameters.text)
		if err != nil {
			return searchBM25Read{}, err
		}
		engine = read
	}
	read, ran, err := readBM25As(ctx, tx, parameters, engine)
	if err != nil {
		return read, err
	}
	if broadened, ok := engine.broadened(); ok && ran && len(read.ids) == 0 {
		if read, err = readBM25Broadened(ctx, tx, parameters, broadened, read, (bound-boundClock.Now().Sub(started))/2); err != nil {
			return read, err
		}
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset+"; "+store.StatementTimeoutSetting(bound-boundClock.Now().Sub(started))); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.deadline = started.Add(bound)
	return read, nil
}

const searchBM25BroadenedSavepoint = "search_broadened_read"

const searchBroadenedReadEndedLine = "dispatch search: broadened read ended at its bound"

func readBM25Broadened(ctx context.Context, tx pgx.Tx, parameters searchParameters, broadened searchEngine, first searchBM25Read, bound time.Duration) (searchBM25Read, error) {
	if _, err := tx.Exec(ctx, "savepoint "+searchBM25BroadenedSavepoint+"; "+store.StatementTimeoutSetting(bound)); err != nil {
		return searchBM25Read{path: first.path}, err
	}
	read, _, err := readBM25As(ctx, tx, parameters, broadened)
	if err != nil {
		if !searchStatementEnded(err) || ctx.Err() != nil {
			return read, err
		}
		if _, err := tx.Exec(ctx, "rollback to savepoint "+searchBM25BroadenedSavepoint+"; release savepoint "+searchBM25BroadenedSavepoint); err != nil {
			return searchBM25Read{path: first.path}, err
		}
		slog.WarnContext(ctx, searchBroadenedReadEndedLine, "search_id", searchTraceOf(ctx).recordID(),
			"timeout_ms", store.StatementTimeout(bound).Milliseconds(), "search_key", parameters.logKey)
		return first, nil
	}
	if _, err := tx.Exec(ctx, "release savepoint "+searchBM25BroadenedSavepoint); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	if len(read.ids) == 0 {
		return first, nil
	}
	read.broadened = true
	return read, nil
}

func readBM25As(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine) (read searchBM25Read, ran bool, err error) {
	path, err := searchBM25PathFor(ctx, tx, parameters, engine)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	read = searchBM25Read{engine: engine, path: path.String()}
	statement, names := parameters.bm25Read(path)
	if statement == "" {
		return read, false, nil
	}
	rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered, err := scanBM25Read(rows, engine)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered.path = read.path
	return answered, true, nil
}

func (p searchParameters) bm25Read(path searchBM25Path) (read string, names bool) {
	statements := p.statements()
	read = statements.bm25Read[path]
	switch several, until := p.projectScope() == searchSeveralProjects, p.until != nil; {
	case several && until:
		read = statements.bm25ReadSeveralUntil[path]
	case several:
		read = statements.bm25ReadSeveral[path]
	case until:
		read = statements.bm25ReadUntil[path]
	}
	return read, statements.bm25ReadNames[path]
}

func (p searchParameters) bm25Count() string {
	statements := p.statements()
	switch several, until := p.projectScope() == searchSeveralProjects, p.until != nil; {
	case several && until:
		return statements.bm25CountSeveralUntil
	case several:
		return statements.bm25CountSeveral
	case until:
		return statements.bm25CountUntil
	}
	return statements.bm25Count
}

func searchBM25PathFor(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine) (searchBM25Path, error) {
	switch {
	case parameters.missingIndexes.Has(searchBM25Index) || parameters.filtered() || engine.conditions != "":
		return searchBM25Narrow, nil
	case parameters.projectScope() == searchOneProject && parameters.project == "":
		if parameters.viewer.Restricted {
			return searchBM25Narrow, nil
		}
		return searchBM25Wide, nil
	}
	projects := parameters.readableProjects()
	if len(projects) == 0 {
		return searchBM25Narrow, nil
	}
	var share float64
	if err := tx.QueryRow(ctx, searchBM25ProjectShares, projects).Scan(&share); err != nil {
		return 0, fmt.Errorf("read the share of search_items the search's projects hold: %w", err)
	}
	if share >= searchBM25WideShare {
		return searchBM25Wide, nil
	}
	return searchBM25Narrow, nil
}

func scanBM25Read(rows pgx.Rows, engine searchEngine) (searchBM25Read, error) {
	defer rows.Close()
	read := searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		if err := rows.Scan(&list, &kind, &id, &written); err != nil {
			return searchBM25Read{}, err
		}
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, err
	}
	return read, nil
}

var searchBM25PlanSettings = []struct{ name, value string }{
	{"enable_seqscan", "off"},
	{"enable_bitmapscan", "off"},
	{"enable_sort", "off"},
	{"default_text_search_config", "'pg_catalog.english'"},
}

var searchBM25ReadPlanSettings, searchBM25ReadPlanReset = func() (string, string) {
	set, reset := make([]string, 0, len(searchBM25PlanSettings)), make([]string, 0, len(searchBM25PlanSettings))
	for _, setting := range searchBM25PlanSettings {
		set = append(set, "set local "+setting.name+" = "+setting.value)
		reset = append(reset, "set local "+setting.name+" to default")
	}
	return strings.Join(set, "; "), strings.Join(reset, "; ")
}()

func searchBM25StatementArguments(arguments []any, read searchBM25Read) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	if read.broadened {
		arguments[0] = searchBroadenedSnippetQuery(read.engine.ranked)
	}
	// A broadened read drops the conditions for matching, not for owner insertion.
	addIssue := !read.broadened && read.engine.conditions == ""
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written, addIssue)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
}

func searchBroadenedSnippetQuery(ranked string) string {
	words := strings.Fields(ranked)
	for index, word := range words {
		words[index] = `"` + word + `"`
	}
	return strings.Join(words, " OR ")
}

var searchItemsNotFilledRefusal = apicode.Refusal{Condition: apicode.SearchItemsUnfilled, Code: apicode.SearchItemsNotFilled}

func (s *server) prepareSearchOfThePresent(ctx context.Context) (store.SearchIndexSet, error) {
	if err := s.searchItemsReady(ctx); err != nil {
		return 0, err
	}
	missing, err := s.searchIndexesMissing(ctx)
	if err != nil {
		return 0, err
	}
	return missing, s.drainSearchItemsBeforeSearch(ctx)
}

func (s *server) searchIndexesMissing(ctx context.Context) (store.SearchIndexSet, error) {
	if s.searchIndexesBuilt.Load() {
		return 0, nil
	}
	missing, err := s.deps.Store.MissingSearchIndexes(ctx)
	if err != nil {
		return 0, err
	}
	if missing == 0 {
		s.searchIndexesBuilt.Store(true)
	}
	return missing, nil
}

func (s *server) searchItemsReady(ctx context.Context) error {
	if s.searchItemsFilled.Load() {
		return nil
	}
	done, err := s.deps.Store.SearchItemsFillDone(ctx)
	if errors.Is(err, store.ErrSearchItemsFillGone) {
		slog.ErrorContext(ctx, searchItemsFillGoneLine, "error", err)
		return errorf(apicode.SearchItemsNotFilled,
			"search is not ready: the search table's fill has no record of its progress, so whether the table holds every item is unknown")
	}
	if err != nil {
		return err
	}
	if !done {
		return errorf(apicode.SearchItemsNotFilled,
			"search is not ready: the search table is still filling with the items written before it existed; try again in a few minutes")
	}
	s.searchItemsFilled.Store(true)
	return nil
}

const searchItemsFillGoneLine = "dispatch: search refused: the search items fill has no record, so search cannot tell whether search_items holds every item"

func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	for {
		taken, err := s.deps.Store.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			return err
		}
		if taken < store.SearchItemsQueueBatch {
			return nil
		}
	}
}
