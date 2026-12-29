package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	return searchBM25FiltersOn(projects, kinds, p, "s.search")
}

func searchBM25FiltersOn(projects searchProjectScope, kinds searchKinds, p searchBM25Params, vector string) string {
	return searchBM25FiltersWith(searchBM25OwnerFilter(projects, searchParam(p.viewer)), kinds, p, vector)
}

// searchBM25FiltersWith is searchBM25FiltersOn with owner as the test that the reader may read
// the row's own record: a read of issues alone passes searchBM25IssueOwner, whose plan is the
// smaller.
func searchBM25FiltersWith(owner string, kinds searchKinds, p searchBM25Params, vector string) string {
	filter := "\n     and " + owner + searchBM25KindFilter(kinds) + searchBM25FieldFilters(p)
	if vector != "" {
		must := searchParam(p.must)
		filter += "\n     and (" + must + " = '' or " + vector + " @@ " + must + "::tsquery)"
	}
	return filter + "\n     and " + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
}

// searchBM25FieldFilters tests a row's status, author and time against the search's.
func searchBM25FieldFilters(p searchBM25Params) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ($` + strconv.Itoa(p.author) + ` = '' or s.author->>'id' = $` + strconv.Itoa(p.author) + `)
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	return filter
}

func searchBM25OwnerFilter(projects searchProjectScope, viewer string) string {
	return `(case s.kind
	  when 'issue' then ` + searchBM25IssueOwner(projects, viewer) + `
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

func searchBM25IssueOwner(projects searchProjectScope, viewer string) string {
	return `exists (select from issues i where i.key = s.id and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)`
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
	viewer := searchParam(p.viewer)
	rawComment := " and not " + searchBM25StatusComment(viewer)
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
	var lists, ctes []string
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
	if kinds&(1<<searchCommentKind) == 0 {
		index := searchBM25Index
		if allKindMissing {
			index = searchBM25KindIndex("comment")
		}
		if !missing.Has(index) {
			lists = append(lists, searchBM25RankProjectedComments(projects, p, index))
		}
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, label, filters,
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
	return with + `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + searchBM25ReadOrder, titles && len(scans) > 0
}

const searchBM25ReadOrder = "order by list, first, second, written_at desc, kind, id"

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
	return searchBM25ConditionPositive(must) + `::tsquery`
}

func searchBM25ConditionPositive(must string) string {
	return `querytree(regexp_replace(` + must + `, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery)`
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
	return fmt.Sprintf(`%[1]s <> '' and %[2]s <> 'T'`, must, searchBM25ConditionPositive(must))
}

func searchBM25RescoredScan(scan string, depth int) string {
	return fmt.Sprintf(`(select c.kind, c.id, c.written_at, c.item, c.name, c.body, c.score
   from (select b.kind, b.id, b.written_at, b.item, b.name, b.body,
                case when row_number() over (order by b.score, b.written_at desc, b.id) <= %[2]d
                     then coalesce(%[3]s, %[4]s) else b.score end as score
           from (%[1]s) b) c
  order by c.score, c.written_at desc, c.id
  limit %[5]d)`, scan, depth, searchBM25TermsScore("b.kind", "b.id"), searchBM25TextScoreOf("b.text", searchBM25Index), contracts.SearchKindDepth)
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

const searchBM25ProbeName = "bm25_probe"

func searchBM25Probe() string {
	index := store.QuoteLiteral(searchBM25Index)
	score := func(text, query string) string {
		return `abs(bm25_text_bm25query_score(` + text + `, to_bm25query(` + query + `, ` + index + `)))`
	}
	factor := func(tf, length string) string { return searchBM25TermWeight(tf, length, "probe_avgdl.avgdl") }
	return fmt.Sprintf(`%[1]s as materialized (
  with probe_config as (select search_items_bm25_config() as config),
       probe_indexed as (select probe_option.option_value::regconfig as config
                           from pg_catalog.pg_class probe_class
                          cross join lateral pg_catalog.pg_options_to_table(probe_class.reloptions) probe_option
                          where probe_class.oid = pg_catalog.to_regclass(%[7]s) and probe_option.option_name = 'text_config'),
       probe_words as (select probe_word.lexeme, coalesce(array_length(probe_word.positions, 1), 1) as qf
                         from probe_config cross join lateral unnest(to_tsvector(probe_config.config, $1)) probe_word),
       probe_tokens as (select distinct on (probe_debug.lexemes[1]) probe_debug.lexemes[1] as lexeme, probe_debug.token,
                               probe_parts.parts, probe_parts.length, %[2]s as s
                          from probe_config cross join lateral ts_debug(probe_config.config, $1) probe_debug
                         cross join lateral (select array_agg(probe_part.lexeme) as parts,
                                                    sum(coalesce(array_length(probe_part.positions, 1), 1)) as length
                                               from unnest(to_tsvector(probe_config.config, probe_debug.token)) probe_part) probe_parts
                         where array_length(probe_debug.lexemes, 1) = 1 and probe_debug.lexemes[1] in (select lexeme from probe_words)
                         order by probe_debug.lexemes[1], length(probe_debug.token)),
       probe_average as (select 0.9 * (40 / nullif(probe_pair.s1, 0) - 1 / nullif(probe_pair.s2, 0))
                                / nullif(1.3 * (1 / nullif(probe_pair.s2, 0) - 1 / nullif(probe_pair.s1, 0)), 0) as avgdl
                           from (select probe_token.s as s1, %[3]s as s2
                                   from probe_tokens probe_token
                                  where probe_token.parts = array[probe_token.lexeme] and probe_token.s > 0
                                  order by probe_token.s desc limit 1) probe_pair),
       probe_avgdl as (select (select avgdl from probe_average) as avgdl),
       probe_single as (select probe_token.lexeme, probe_token.s / %[4]s as idf
                          from probe_tokens probe_token cross join probe_avgdl
                         where probe_token.parts = array[probe_token.lexeme]),
       probe_solved as (select probe_token.lexeme,
                               coalesce(probe_known.idf,
                                        (probe_token.s - (select coalesce(sum(probe_other.idf * %[5]s * probe_piece.n), 0)
                                                            from (select probe_vector.lexeme, coalesce(array_length(probe_vector.positions, 1), 1) as n
                                                                    from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector) probe_piece
                                                            join probe_single probe_other on probe_other.lexeme = probe_piece.lexeme
                                                           where probe_piece.lexeme <> probe_token.lexeme))
                                        / nullif(%[6]s * probe_own.n, 0)) as idf
                          from probe_tokens probe_token cross join probe_avgdl
                          left join probe_single probe_known on probe_known.lexeme = probe_token.lexeme
                         cross join lateral (select coalesce(array_length(probe_vector.positions, 1), 1) as n
                                               from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector
                                              where probe_vector.lexeme = probe_token.lexeme) probe_own)
  select probe_query.lexeme, probe_query.qf, probe_solved.idf, probe_avgdl.avgdl,
         (select case when (select probe_index.config from probe_indexed probe_index) = probe_config.config then search_items_bm25_fingerprint(probe_config.config) end
            from probe_config) as stamp
    from probe_words probe_query cross join probe_avgdl left join probe_solved on probe_solved.lexeme = probe_query.lexeme)`,
		searchBM25ProbeName, score("probe_debug.token", "probe_debug.token"),
		score("probe_token.token || repeat(' zzqxzz', 39)", "probe_token.token"),
		factor("1", "1"), factor("probe_piece.n", "probe_token.length"), factor("probe_own.n", "probe_token.length"),
		store.QuoteLiteral("public."+searchBM25Index))
}

func searchBM25TermsScore(kind, id string) string {
	return fmt.Sprintf(`(select -coalesce((select sum(probe_stat.idf * %[4]s * probe_stat.qf)
                             from %[3]s probe_stat
                            cross join lateral (select stored_terms.counts[array_position(stored_terms.lexemes, probe_stat.lexeme)] as n) stored_count
                            where stored_count.n is not null), 0)
   from search_items_bm25_terms stored_terms
  where stored_terms.kind = %[1]s and stored_terms.id = %[2]s
    and stored_terms.stamp = (select probe_stamp.stamp from %[3]s probe_stamp limit 1)
    and (select bool_and(probe_solved_all.idf is not null and probe_solved_all.avgdl is not null) from %[3]s probe_solved_all))`,
		kind, id, searchBM25ProbeName, searchBM25TermWeight("stored_count.n", "stored_terms.length", "probe_stat.avgdl"))
}

func searchBM25TermWeight(tf, dl, avgdl string) string {
	return `(` + tf + ` * 2.2 / (` + tf + ` + 1.2 * (0.25 + 0.75 * (` + dl + `) / ` + avgdl + `)))`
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

func searchBM25NewestSQL(kinds searchKinds, label, filters, commentFilters string) string {
	var reads []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		kindFilters := filters
		if kind == "comment" {
			kindFilters = commentFilters
		}
		reads = append(reads, fmt.Sprintf(`(select %[1]s as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = %[2]s and %[5]s and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[3]s
  order by s.written_at desc, s.id
  limit %[4]d)`, store.QuoteLiteral(searchListKeyword), store.QuoteLiteral(kind), kindFilters, contracts.SearchKindDepth, label))
	}
	return strings.Join(reads, "\nunion all\n")
}

func searchBM25Top(p searchBM25Params) string {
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
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
     and ` + searchNamedKeyMeets(`i.search @@ q.tsq`)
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

func searchNamedKeyMeets(matches string) string {
	return `(not (position('"' in $1) > 0 or position('!' in q.tsq::text) > 0 or position(' | ' in q.tsq::text) > 0)
          or ` + matches + `)`
}

func searchBM25Fused(addIssues bool, window searchWindow) string {
	added := ""
	if addIssues {
		added = fmt.Sprintf(`
  union all
  select 'issue', b.issue_key, false, b.score + %g, b.document_id, b.score, null
    from documents_best b, q
   where not exists (select 1 from fused_lists f where f.kind = 'issue' and f.id = b.issue_key)`,
			searchIssueAboveItsDocument) + searchIssueAddedFilters(window)
	}
	return fmt.Sprintf(`fused_lists as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own)
              then %[1]s
              else sum(1.0 / ($8 + place)) end as score
    from (select kind, id, list, own,
                 row_number() over (partition by list order by r desc, updated_at desc, kind, id) as place
            from (select kind, id, list, bool_or(own) as own, max(r) as r, max(updated_at) as updated_at
                    from legs group by kind, id, list) per_list) placed
   group by kind, id
),
query_words as (
  select tsvector_to_array(to_tsvector('english', regexp_replace(
           regexp_replace($1::text, '(^|\s)-(?!-)("[^"]*"|\S+)', ' ', 'g'), '[^[:alnum:]]+', ' ', 'g'))) as words
   where not exists (select 1 from legs where own)
),
issue_leads as (
  select id, row_number() over (order by score desc, updated_at desc, id) as place
    from (select id, any_value(title) as title, sum(1.0 / ($8 + place)) * max(lift) as score, max(updated_at) as updated_at
            from (select id, title, updated_at, lift, row_number() over (partition by list order by r desc, updated_at desc, id) as place
                    from (select id, list, any_value(issue_title) as title, max(r) as r, max(updated_at) as updated_at,
                                 case when any_value(issue_status) in ('done', 'icebox') then 1 else %[4]g end as lift
                            from legs where kind = 'issue' group by id, list) per_list) placed
           group by id) scored, query_words
   where cardinality(words) > 0
     and %[6]g * cardinality(words) <= (select count(*) from (
           select unnest(words)
           intersect
           select unnest(tsvector_to_array(to_tsvector('english', regexp_replace(title, '[^[:alnum:]]+', ' ', 'g'))))) held)
   order by score desc, updated_at desc, id
   limit %[5]d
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
         case when f.kind = 'issue' and b.score + %[2]g >= f.score then b.score end as passage_score,
         i.place as lead_place
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id
    left join issue_leads i on f.kind = 'issue' and i.id = f.id%[3]s
),
`, searchOwnKeyScoreSQL, searchIssueAboveItsDocument, added, searchOpenIssueLift, searchIssueLeads, searchIssueLeadTitleShare)
}

func searchIssueAddedFilters(window searchWindow) string {
	return "\n     and (select add_issue from placement)" +
		searchRowFilters("b.issue_status", "b.issue_author", "b.updated_at", window)
}

const searchIssueAboveItsDocument = 1e-9

const (
	searchIssueLeads          = 3
	searchIssueLeadTitleShare = 0.66
	searchOpenIssueLift       = 1.15
)

func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	count := searchParam(p.count) + `::bigint`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused_lists f
    where f.kind = 'comment' or exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + searchBM25Counted(projects, kinds, p) + `))`
	}
	must := searchParam(p.must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	unmatched := `(select count(*) from fused_lists f
    where f.kind <> 'comment'
      and not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + meets + `))`
	return `counted as (select ` + count + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(searchTotalCap) + `) + ` + unmatched + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(searchTotalCap) + ` as capped
),
`
}

func searchBM25Matches(p searchBM25Params) string {
	return searchBM25MatchesOn(p, "s.search")
}

func searchBM25MatchesOn(p searchBM25Params, vector string) string {
	words, must := searchParam(p.words), searchParam(p.must)
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + vector + ` @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and ` + vector + ` @@ ` + must + `::tsquery)`
}

func searchBM25Counted(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return searchBM25Label(projects) + ` and ` + searchBM25Matches(p) + searchBM25Filters(projects, kinds, p)
}

func searchBM25CountSQL(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	matches := `select 1 from search_items s where ` + searchBM25Counted(projects, kinds, p)
	if kinds&(1<<searchCommentKind) == 0 {
		matches += ` and not (s.kind = 'comment' and ` + searchBM25StatusComment(searchParam(p.viewer)) + `)
  union all
  select 1 ` + searchBM25ProjectedComments(projects, p, "true") + `
   where ` + searchBM25MatchesOn(p, "projected.search") + searchBM25ProjectedCondition(p)
	}
	return `select count(*) from (` + matches + `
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

func searchBM25FusedPage(projects searchProjectScope, window searchWindow, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	addIssues := kinds&(1<<searchIssueKind) == 0
	return searchBM25Fused(addIssues, window) + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPresentPageAndTail(p.seen)
}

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

const searchFlagWordsText = `regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g')`

const searchColonWordsText = `regexp_replace(` + searchFlagWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g')`

const searchWebsearchText = `regexp_replace(` + searchColonWordsText + `, '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')`

const searchEngineReadingSQL = `select case when not q.operators then regexp_replace(` + searchColonWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*):', ' ', 'g')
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
       q.operators and position('!' in regexp_replace(q.full::text, '''(?:[^'']|'''')*''', '', 'g')) > 0,
       numnode(q.full)
  from (select w.full, w.full <> coalesce(
                 (select string_agg('(' || p.alone::text || ')', ' & ' order by t.at)
                    from regexp_matches(w.text, '"[^"]*"|[^ \t\n\r\f\v()!&|<":]+', 'g') with ordinality as t(word, at)
                    cross join lateral (select phraseto_tsquery('english', t.word[1]) as alone) p
                   where numnode(p.alone) > 0)::tsquery, ''::tsquery)
                 or position('"' in $1) > 0 as operators
          from (select websearch_to_tsquery('english', r.text) as full, r.text
                  from (select ` + searchWebsearchText + ` as text) r) w) q`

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
	if read, err = readBM25Prefix(ctx, tx, parameters, read); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.deadline = started.Add(bound)
	return read, nil
}

// readBM25Prefix adds to a search the issues whose titles start its last word
// (searchBM25PrefixSQL), as hits of the title list. It reads nothing for a query with an
// operator, for a last word of fewer than three characters or with a character that is not a
// letter or a digit, when a title holds every word already, or when an item the reader can search
// holds the last word. The read's own hits answer that last test where they can: each hit of a
// one-word query holds its word, and one short statement asks whether a hit holds the last word
// of a longer query and whether any item of a project the reader may read does. Only where such
// an item does and no hit of the read does is the whole test made, in the read of the titles.
func readBM25Prefix(ctx context.Context, tx pgx.Tx, parameters searchParameters, read searchBM25Read) (searchBM25Read, error) {
	window, words := searchSince, parameters.queryReading().words
	if parameters.until != nil {
		window = searchUntil
	}
	prefix := parameters.statements().bm25Prefix[parameters.projectScope()][window]
	if prefix.read == "" || read.engine.conditions != "" || read.broadened ||
		len(words) == 0 || slices.Contains(read.lists, searchListTitle) || !searchPrefixWord(words[len(words)-1]) {
		return read, nil
	}
	last := words[len(words)-1]
	if len(words) == 1 && len(read.ids) > 0 {
		return read, nil
	}
	var held, maybe bool
	arguments := []any{pgx.QueryExecModeSimpleProtocol, last, parameters.projectArgument(), string(access.VisibilityArgument(parameters.viewer)),
		read.kinds, read.ids, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	if err := tx.QueryRow(ctx, prefix.decide, arguments...).Scan(&held, &maybe); err != nil || held {
		return read, err
	}
	statement := prefix.read
	if maybe {
		statement = prefix.checked
	}
	rows, err := tx.Query(ctx, statement, append(searchBM25ReadArguments(parameters, read.engine, false),
		strings.Join(words[:len(words)-1], " "), last)...)
	if err != nil {
		return read, err
	}
	titles, err := scanBM25Read(rows, read.engine)
	if err != nil {
		return read, err
	}
	read.lists, read.kinds, read.ids = append(read.lists, titles.lists...), append(read.kinds, titles.kinds...), append(read.ids, titles.ids...)
	read.written = append(read.written, titles.written...)
	return read, nil
}

func searchPrefixWord(word string) bool {
	return utf8.RuneCountInString(word) >= 3 && !strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// searchBM25PrefixStatements are readBM25Prefix's statements. decide answers whether a hit of
// the read holds the last word, and whether an item might that is in a project the reader may
// read and meets the search's kinds, status, author and times: one lookup in the GIN index
// search_items_search, which the item's own record and its visibility do not narrow, or a word of
// the text that hides an issue in a status comment (searchStatusProjectedBodySQL). Whatever the
// first says, the second is true of every item the whole test admits. read reads the titles;
// checked reads them only when no item the reader can search holds the last word, every filter of
// the search applied. decide's project test only saves time: without it, an item of a project the
// reader may not read makes decide answer that an item might hold the word, and checked, which
// tests the reader's access in full, still reads the titles; with it, read, the cheaper
// statement, reads them.
type searchBM25PrefixStatements struct {
	decide, read, checked string
}

// searchBM25PrefixSQL reads up to contracts.SearchKindDepth issues whose titles hold every word
// before the last one, common words aside, and a word that starts with the last word's stem or
// its lower-case form: the shortest such word first, then the shortest title, then the newest.
// The issue rows of search_items lead the primary key, so the read scans no row of another kind.
// decide's arguments are the last word, the project argument, the viewer, the read's kinds and
// ids, then the status, the author and the times; the reads' are the read's, then the earlier
// words and the last word.
func searchBM25PrefixSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) searchBM25PrefixStatements {
	if kinds&(1<<searchIssueKind) != 0 || missing.Has(searchBM25CountIndex) {
		return searchBM25PrefixStatements{}
	}
	p := searchBM25ReadParams(window)
	earlier, last := searchParam(p.viewer+1), searchParam(p.viewer+2)
	word, label := `plainto_tsquery('english', `+last+`)`, searchBM25Label(projects)
	held := `select 1 from search_items s where ` + label + ` and s.search @@ ` + word + searchBM25Filters(projects, kinds, p) +
		` and not (s.kind = 'comment' and ` + searchBM25StatusComment(searchParam(p.viewer)) + `)`
	if kinds&(1<<searchCommentKind) == 0 {
		held += "\n  union all\n  select 1 " + searchBM25ProjectedComments(projects, p, "true") + "\n  where projected.search @@ " + word
	}
	hidden := strings.Join([]string{contracts.DispatchStatusCommentHiddenRepair, contracts.DispatchStatusCommentHiddenMove,
		contracts.DispatchStatusCommentHiddenUnlink, contracts.DispatchStatusCommentHiddenBullet}, " ")
	fields := searchBM25Params{status: 6, author: 7, since: 8}
	if window == searchUntil {
		fields.until = 9
	}
	decide := `select exists (select 1 from unnest($4::text[], $5::text[]) as hit(kind, id)
                 join search_items s on s.kind = hit.kind and s.id = hit.id
                where s.search @@ plainto_tsquery('english', $1) and not ` + searchStatusCommentAuthorSQL("s.author") + `),
       exists (select 1 from search_items s
                where s.search @@ plainto_tsquery('english', $1) and ` + label + searchBM25KindFilter(kinds) + searchBM25FieldFilters(fields) + `
                  and (s.project_key is null or ` + searchPlanNeutral(access.ProjectClause("s.project_key", "$3")) + `))
       or to_tsvector('english', ` + store.QuoteLiteral(hidden) + `) @@ plainto_tsquery('english', $1)`
	stem := `(select x.lexeme from unnest(to_tsvector('english', ` + last + `)) x limit 1)`
	read := func(check string) string {
		return fmt.Sprintf(`select %[1]s as list, s.kind, s.id, s.written_at
  from search_items s
 cross join lateral (select i.title from issues i where i.key = s.id offset 0) i
 cross join lateral (select min(length(w.word)) as length
                       from regexp_split_to_table(lower(i.title), '[^[:alnum:]]+') as w(word)
                      where starts_with(w.word, lower(%[2]s)) or starts_with(w.word, %[3]s)) fit
 where s.kind = 'issue' and (strpos(s.name, lower(%[2]s)) > 0 or strpos(s.name, %[3]s) > 0) and fit.length is not null
   and (numnode(plainto_tsquery('english', %[4]s)) = 0 or to_tsvector('english', i.title) @@ plainto_tsquery('english', %[4]s))
   and numnode(plainto_tsquery('english', $1)) > 0%[5]s
   and %[6]s%[7]s
 order by fit.length, length(i.title), s.written_at desc, s.id
 limit %[8]d`, store.QuoteLiteral(searchListTitle), last, stem, earlier, check, label,
			searchBM25FiltersWith(searchBM25IssueOwner(projects, searchParam(p.viewer)), kinds, p, "s.search"), contracts.SearchKindDepth)
	}
	return searchBM25PrefixStatements{decide: decide, read: read(""), checked: read(" and not exists (" + held + ")")}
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
	path, statement, names, err := parameters.candidateRead(ctx, tx, engine)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	read = searchBM25Read{engine: engine, path: path}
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

func (p searchParameters) candidateRead(ctx context.Context, tx pgx.Tx, engine searchEngine) (path, read string, names bool, err error) {
	if p.builtin {
		read, names = p.builtinRead()
		return searchBuiltinPath, read, names, nil
	}
	ranked, err := searchBM25PathFor(ctx, tx, p, engine)
	if err != nil {
		return "", "", false, err
	}
	read, names = p.bm25Read(ranked)
	return ranked.String(), read, names, nil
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

func searchBM25StatementArguments(arguments []any, read searchBM25Read, addedIssues bool) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	if read.broadened {
		arguments[0] = searchBroadenedSnippetQuery(read.engine.ranked)
	}
	addIssue := addedIssues && !read.broadened && read.engine.conditions == ""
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

func (s *server) prepareSearchOfThePresent(ctx context.Context) (store.SearchRead, error) {
	read, err := s.searchRead(ctx)
	if err != nil {
		return store.SearchRead{}, err
	}
	return read, s.drainSearchItemsBeforeSearch(ctx)
}

func (s *server) searchRead(ctx context.Context) (store.SearchRead, error) {
	if settled := s.searchReadSettled.Load(); settled != nil {
		return *settled, nil
	}
	read, err := s.deps.Store.SearchRead(ctx, s.deps.Store.Pool)
	if err != nil {
		return store.SearchRead{}, err
	}
	if read.Missing == 0 {
		s.searchReadSettled.Store(&read)
	}
	return read, nil
}

func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	_, err := s.deps.Store.DrainSearchItemsQueue(ctx, versions.HeadForm)
	return err
}
