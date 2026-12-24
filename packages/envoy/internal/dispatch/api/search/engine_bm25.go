package search

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	SearchBM25Index       = "search_items_bm25"
	SearchBM25NameIndex   = "search_items_name_bm25"
	SearchBM25CountIndex  = "search_items_search"
	SearchBM25NewestIndex = "search_items_kind_written_at"
)

func SearchBM25KindIndex(kind string) string { return "search_items_bm25_" + kind }

func SearchBM25KindNameIndex(kind string) string { return "search_items_name_bm25_" + kind }

func SearchBM25Named(kind string) bool { return kind == "issue" || kind == "document" }

const (
	SearchListKeyword = "keyword"
	SearchListTitle   = "title"
)

const SearchTotalCap = contracts.SearchTotalCap

type SearchBM25Params struct {
	words, Must, status, author, since, until, seen, Viewer, top, Count int
}

func SearchBM25ParamsFor(base, seen int, window SearchWindow) SearchBM25Params {
	p := SearchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, Viewer: seen + 1, words: seen + 4, Must: seen + 5, top: seen + 6, Count: seen + 10}
	if window == SearchUntil {
		p.until = base + 4
	}
	return p
}

func SearchBM25ReadParams(window SearchWindow) SearchBM25Params {
	p := SearchBM25Params{words: 1, Must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == SearchUntil {
		p.until, p.seen = 7, 8
	}
	p.Viewer = p.seen + 1
	return p
}

func SearchBM25Filters(projects SearchProjectScope, kinds SearchKinds, p SearchBM25Params) string {
	return searchBM25FiltersOn(projects, kinds, p, "s.search")
}

func searchBM25FiltersOn(projects SearchProjectScope, kinds SearchKinds, p SearchBM25Params, vector string) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ` + SearchBM25OwnerFilter(projects, SearchParam(p.Viewer)) + searchBM25KindFilter(kinds) + `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ($` + strconv.Itoa(p.author) + ` = '' or s.author->>'id' = $` + strconv.Itoa(p.author) + `)
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	if vector != "" {
		must := SearchParam(p.Must)
		filter += "\n     and (" + must + " = '' or " + vector + " @@ " + must + "::tsquery)"
	}
	return filter + "\n     and " + refs.VisibleEnd(SearchRowKinds, "s.node_kind", "s.node_id", true, SearchParam(p.seen))
}

func SearchBM25OwnerFilter(projects SearchProjectScope, viewer string) string {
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

func SearchBM25NameQuery(p SearchBM25Params) string { return "$" + strconv.Itoa(p.Viewer+1) }

func SearchBM25ReadSQL(projects SearchProjectScope, window SearchWindow, kinds SearchKinds, missing store.SearchIndexSet, path SearchBM25Path, depths SearchBM25Depths) (read string, names bool) {
	titles := searchBM25ReadsTitles(missing)
	p := SearchBM25ReadParams(window)
	viewer := SearchParam(p.Viewer)
	rawComment := " and not " + searchBM25StatusComment(viewer)
	filters, unkinded := SearchBM25Filters(projects, kinds, p), SearchBM25Filters(projects, 0, p)
	label := SearchBM25Label(projects)
	anyWord := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + SearchBM25AnyWord("$1")
	nameQuery := SearchBM25NameQuery(p)
	few, ranked := SearchBM25TitleTests(nameQuery)
	allKindMissing := missing.Has(SearchBM25Index)
	var scans, named, scored, conditions []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		bodyFilters, conditionFilters := filters, unkinded
		if kind == "comment" {
			bodyFilters += rawComment
			conditionFilters += rawComment
		}
		if body, ok := searchBM25BodyScan(kind, anyWord, bodyFilters, path, missing, depths.Rescore); ok {
			scored = append(scored, kind)
			if searchBM25ReadsKindIndex(path, missing) && !missing.Has(SearchBM25CountIndex) {
				var condition string
				condition, body = searchBM25ConditionFirst(kind, anyWord, conditionFilters, SearchParam(p.Must), body, depths)
				conditions = append(conditions, condition)
			}
			scans = append(scans, body)
		}
		if titles && SearchBM25Named(kind) {
			named = append(named, kind)
			scans = append(scans, searchBM25RankedTitleScan(kind, anyWord, filters, nameQuery, ranked))
		}
	}
	if len(named) > 0 {
		scans = append(scans, searchBM25FewTitlesScan(named, anyWord, unkinded, nameQuery, few))
	}
	var lists, ctes []string
	if len(scans) > 0 {
		score := "coalesce(c.score, " + SearchBM25TermsScore("c.kind", "c.id") + ", " + SearchBM25TextScore(SearchBM25Index) + ")"
		if allKindMissing {
			score = "coalesce(c.score, " + searchBM25KindScore(scored) + ")"
		} else {
			ctes = append(ctes, SearchBM25Probe())
		}
		title := ""
		if titles {
			title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), cs.score
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[2]s)`,
				store.QuoteLiteral(SearchListTitle), nameQuery, store.QuoteLiteral(SearchBM25NameIndex))
		}
		lists = append(lists, fmt.Sprintf(`select v.list, c.kind, c.id, c.written_at, v.first, v.second
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item, min(score) as score
                  from (%[1]s) candidates
                 group by kind, id) c
         cross join lateral (select %[2]s as score offset 0) cs
         cross join lateral (select %[3]s as list, cs.score as first, null::float8 as second
                              where c.body%[4]s) v`,
			strings.Join(scans, "\nunion all\n"), score, store.QuoteLiteral(SearchListKeyword), title))
	}
	if kinds&(1<<SearchCommentKind) == 0 {
		index := SearchBM25Index
		if allKindMissing {
			index = SearchBM25KindIndex("comment")
		}
		if !missing.Has(index) {
			lists = append(lists, searchBM25RankProjectedComments(projects, p, index))
		}
	}
	if !missing.Has(SearchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, label, filters,
			searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(viewer))))
	}
	if len(lists) == 0 {
		return "", false
	}
	if len(conditions) > 0 {
		ctes = append(append(ctes, searchBM25ConditionCandidates(SearchParam(p.Must), depths.Candidates)), conditions...)
	}
	with := ""
	if len(ctes) > 0 {
		with = "with " + strings.Join(ctes, ",\n     ") + "\n"
	}
	return with + `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + SearchBM25ReadOrder, titles && len(scans) > 0
}

const SearchBM25ReadOrder = "order by list, first, second, written_at desc, kind, id"

func SearchBM25Label(projects SearchProjectScope) string {
	return "(" + projects.Of("s.project_key") + ") is true"
}

func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(SearchBM25NameIndex) && !missing.Has(SearchBM25KindNameIndex("issue")) && !missing.Has(SearchBM25KindNameIndex("document"))
}

type SearchBM25Path int

const (
	SearchBM25Wide SearchBM25Path = iota
	SearchBM25Narrow
	SearchBM25Paths
)

func (p SearchBM25Path) String() string {
	switch p {
	case SearchBM25Wide:
		return "wide"
	case SearchBM25Narrow:
		return "narrow"
	}
	return ""
}

const searchBM25ConditionCutoff = contracts.SearchKindDepth

const searchBM25ConditionCandidateLimit = 100000

type SearchBM25Depths struct {
	Rescore, Cutoff, Candidates int
}

var SearchBM25ProductionDepths = SearchBM25Depths{
	Rescore:    BM25RescoreDepth,
	Cutoff:     searchBM25ConditionCutoff,
	Candidates: searchBM25ConditionCandidateLimit,
}

func searchBM25BodyScan(kind, anyWord, filters string, path SearchBM25Path, missing store.SearchIndexSet, rescore int) (string, bool) {
	quoted := store.QuoteLiteral(kind)
	scan := func(index, ordered, columns, kindTest string) string {
		return fmt.Sprintf(`select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, %[6]s
   from search_items s
  where %[1]s and %[2]s%[3]s
  order by %[5]s <@> to_bm25query($1, %[4]s)
  limit %[7]d`, kindTest, anyWord, filters, store.QuoteLiteral(index), ordered, columns, contracts.SearchKindDepth)
	}
	if !searchBM25ReadsKindIndex(path, missing) {
		return searchBM25RescoredScan(scan(SearchBM25Index, "(s.text || '')", "bm25_get_current_score() as score, s.text",
			"(s.kind = "+quoted+") is true"), rescore), true
	}
	index := SearchBM25KindIndex(kind)
	if missing.Has(index) {
		return "", false
	}
	score := "null::float8"
	if missing.Has(SearchBM25Index) {
		score = "bm25_get_current_score()"
	}
	return "(" + scan(index, "s.text", score+" as score", "s.kind = "+quoted) + ")", true
}

func searchBM25ReadsKindIndex(path SearchBM25Path, missing store.SearchIndexSet) bool {
	return path == SearchBM25Narrow || missing.Has(SearchBM25Index)
}

func searchBM25ConditionFirst(kind, anyWord, filters, must, ordered string, depths SearchBM25Depths) (condition, scan string) {
	name := "condition_" + kind
	gate := searchBM25ConditionGate(must, depths.Candidates)
	condition = fmt.Sprintf(`%[1]s as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where %[2]s
     and %[3]s
     and (s.kind = %[4]s) is true and %[5]s%[6]s
   limit %[7]d)`, name, gate, SearchBM25CandidatesOf(kind), store.QuoteLiteral(kind), anyWord, filters, depths.Cutoff+1)
	answered := fmt.Sprintf(`%[1]s and (select count(*) from %[2]s) <= %[3]d`, gate, name, depths.Cutoff)
	scan = fmt.Sprintf(`(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from %[1]s matched
  where %[2]s)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from %[3]s ordered
  where not (%[2]s))`, name, answered, ordered)
	return condition, scan
}

const SearchBM25ConditionCandidatesName = "condition_candidates"

func searchBM25ConditionCandidates(must string, limit int) string {
	return fmt.Sprintf(`%[1]s as materialized (
  select w.kind, w.item from public.%[2]s(%[4]s, %[5]d, %[6]s) w
   where %[3]s)`, SearchBM25ConditionCandidatesName, SearchConditionWordsFunction, SearchBM25ConditionBounded(must),
		SearchBM25ConditionWordsQuery(must), limit+1, SearchConditionWordsBudgetLiteral)
}

const searchConditionWordsBudget = 500 * time.Millisecond

var SearchConditionWordsBudgetLiteral = fmt.Sprintf(`'%d milliseconds'::interval`, searchConditionWordsBudget.Milliseconds())

const SearchConditionWordsFunction = "search_condition_words"

func SearchBM25ConditionWordsQuery(must string) string {
	return `regexp_replace(` + must + `, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery`
}

func SearchBM25CandidatesOf(kind string) string {
	return `s.ctid = any(array(select c.item from ` + SearchBM25ConditionCandidatesName + ` c where c.kind = ` +
		store.QuoteLiteral(kind) + `))`
}

func searchBM25ConditionGate(must string, limit int) string {
	return fmt.Sprintf(`%[1]s and (select count(*) <= %[3]d and count(*) = count(c.kind) from %[2]s c)`,
		SearchBM25ConditionBounded(must), SearchBM25ConditionCandidatesName, limit)
}

func SearchBM25ConditionBounded(must string) string {
	return fmt.Sprintf(`%[1]s <> '' and strpos(%[1]s, '!') = 0`, must)
}

func searchBM25RescoredScan(scan string, depth int) string {
	return fmt.Sprintf(`(select c.kind, c.id, c.written_at, c.item, c.name, c.body, c.score
   from (select b.kind, b.id, b.written_at, b.item, b.name, b.body,
                case when row_number() over (order by b.score, b.written_at desc, b.id) <= %[2]d
                     then coalesce(%[3]s, %[4]s) else b.score end as score
           from (%[1]s) b) c
  order by c.score, c.written_at desc, c.id
  limit %[5]d)`, scan, depth, SearchBM25TermsScore("b.kind", "b.id"), searchBM25TextScoreOf("b.text", SearchBM25Index), contracts.SearchKindDepth)
}

func searchBM25KindScore(scored []string) string {
	if len(scored) == 0 {
		return `null::float8`
	}
	var score strings.Builder
	score.WriteString("case c.kind")
	for _, kind := range scored {
		fmt.Fprintf(&score, " when %s then %s",
			store.QuoteLiteral(kind), SearchBM25TextScore(SearchBM25KindIndex(kind)))
	}
	score.WriteString(" end")
	return score.String()
}

func SearchBM25TextScore(index string) string {
	return searchBM25TextScoreOf(`(select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item)`, index)
}

func searchBM25TextScoreOf(text, index string) string {
	return `bm25_text_bm25query_score(` + text + `, to_bm25query($1, ` + store.QuoteLiteral(index) + `))`
}

const searchBM25ProbeName = "bm25_probe"

func SearchBM25Probe() string {
	index := store.QuoteLiteral(SearchBM25Index)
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
		store.QuoteLiteral("public."+SearchBM25Index))
}

func SearchBM25TermsScore(kind, id string) string {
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
		store.QuoteLiteral(SearchBM25KindNameIndex(kind)), contracts.SearchKindDepth)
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
	for _, kind := range SearchIndexedKinds {
		if SearchBM25Named(kind) {
			named++
		}
	}
	return named
}()

func SearchBM25TitleTests(nameQuery string) (few, ranked string) {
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

func searchBM25NewestSQL(kinds SearchKinds, label, filters, commentFilters string) string {
	var reads []string
	for index, kind := range SearchIndexedKinds {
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
  limit %[4]d)`, store.QuoteLiteral(SearchListKeyword), store.QuoteLiteral(kind), kindFilters, contracts.SearchKindDepth, label))
	}
	return strings.Join(reads, "\nunion all\n")
}

func searchBM25Top(p SearchBM25Params) string {
	return fmt.Sprintf(`keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($%[1]d::text[], $%[2]d::text[], $%[3]d::text[], $%[4]d::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
`, p.top, p.top+1, p.top+2, p.top+3)
}

func searchBM25Legs(projects SearchProjectScope, window SearchWindow, kinds SearchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys))
  union all
  select 'issue', ` + store.QuoteLiteral(SearchListKeyword) + `, i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = ` + store.QuoteLiteral(SearchListKeyword) + ` and b.kind = 'issue' and b.id = i.key), 0)
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.OfReadable("i.project_key") +
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
     and ` + searchNamedKeyMeets(searchNamedKeyProbe)
	document := `
  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r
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
         false, b.r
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
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + AskBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, b.r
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
         false, b.r
    from keyword_top b
    join messages m on m.id = ` + store.CastableUUID("b.id") + `
    join issues i on i.key = m.issue_key
   where b.kind = 'message'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the message row this arm joined.
     and m.deleted_at is null`
	return JoinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message})
}

const searchNamedKeyProbe = `exists (select from search_items s where s.kind = 'issue' and s.id = i.key and s.search @@ q.tsq)`

func searchNamedKeyMeets(matches string) string {
	return `(not (position('"' in $1) > 0 or position('!' in q.tsq::text) > 0 or position(' | ' in q.tsq::text) > 0)
          or ` + matches + `)`
}

var searchBM25FusedSQL = fmt.Sprintf(`fused_lists as (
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
  select l.issue_key, max(d.score) as score
    from fused_lists d
    join (select distinct id, issue_key from legs where kind = 'document') l on l.id = d.id
   where d.kind = 'document'
   group by l.issue_key
),
fused as (
  select f.kind, f.id, f.own_lead,
         case when f.kind = 'issue'
              then greatest(f.score, coalesce(b.score + %[2]g, 0))
              else f.score end as score
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id
),
`, SearchOwnKeyLead, searchIssueAboveItsDocument)

const searchIssueAboveItsDocument = 1e-9

func searchBM25Totals(projects SearchProjectScope, kinds SearchKinds, p SearchBM25Params, missing store.SearchIndexSet) string {
	count := SearchParam(p.Count) + `::bigint`
	if missing.Has(SearchBM25CountIndex) {
		count = `(select count(*) from fused f
    where f.kind = 'comment' or exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + searchBM25Counted(projects, kinds, p) + `))`
	}
	must := SearchParam(p.Must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	unmatched := `(select count(*) from fused f
    where f.kind <> 'comment'
      and not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + meets + `))`
	return `counted as (select ` + count + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(SearchTotalCap) + `) + ` + unmatched + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(SearchTotalCap) + ` as capped
),
`
}

func searchBM25Matches(p SearchBM25Params) string {
	return searchBM25MatchesOn(p, "s.search")
}

func searchBM25MatchesOn(p SearchBM25Params, vector string) string {
	words, must := SearchParam(p.words), SearchParam(p.Must)
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + vector + ` @@ ` + SearchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and ` + vector + ` @@ ` + must + `::tsquery)`
}

func searchBM25Counted(projects SearchProjectScope, kinds SearchKinds, p SearchBM25Params) string {
	return SearchBM25Label(projects) + ` and ` + searchBM25Matches(p) + SearchBM25Filters(projects, kinds, p)
}

func SearchBM25CountSQL(projects SearchProjectScope, kinds SearchKinds, p SearchBM25Params) string {
	matches := `select 1 from search_items s where ` + searchBM25Counted(projects, kinds, p)
	if kinds&(1<<SearchCommentKind) == 0 {
		matches += ` and not (s.kind = 'comment' and ` + searchBM25StatusComment(SearchParam(p.Viewer)) + `)
  union all
  select 1 ` + searchBM25ProjectedComments(projects, p, "true") + `
   where ` + searchBM25MatchesOn(p, "projected.search") + searchBM25ProjectedCondition(p)
	}
	return `select count(*) from (` + matches + `
   limit ` + strconv.Itoa(SearchTotalCap+1) + `) matched`
}

func searchBM25QueryBody(projects SearchProjectScope, window SearchWindow, kinds SearchKinds, exclude string, p SearchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPageAndTailReading("legs_unique", SearchPresentTexts, "", p.seen)
}

const searchBM25LegsUnique = `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
`

func searchBM25MeaningPage(projects SearchProjectScope, window SearchWindow, kinds, meaningKinds SearchKinds, exclude string, p SearchBM25Params, missing store.SearchIndexSet) string {
	var arms strings.Builder
	arms.WriteString(searchBM25Legs(projects, window, kinds))
	for index, kind := range SearchIndexedKinds {
		if meaningKinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
			arms.WriteString(kind)
		}
	}
	must := SearchParam(p.Must)
	return searchBM25Top(p) + searchKindsCTE(arms.String(), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds k
   where k.list <> 'meaning' or ` + must + ` = ''
      or exists (select from search_items s
                  where s.kind = k.kind and s.id = k.id
                    and s.search @@ ` + must + `::tsquery)
),
` + SearchOwnWindowLegs(kinds, p.seen) + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPageAndTailReading("legs_unique", SearchPresentTexts, "", p.seen)
}

const searchFlagWordsText = `regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g')`

const searchColonWordsText = `regexp_replace(` + searchFlagWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g')`

const SearchWebsearchText = `regexp_replace(` + searchColonWordsText + `, '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')`

type SearchEngine struct {
	Ranked, Conditions  string
	Phrase, Or, Exclude bool
	Nodes               int
}

func (e SearchEngine) Broadened() (broadened SearchEngine, ok bool) {
	if e.Conditions == "" || e.Ranked == "" {
		return e, false
	}
	e.Conditions = ""
	return e, true
}

func (e SearchEngine) Operators() []string {
	operators := []string{}
	if e.Phrase {
		operators = append(operators, contracts.SearchOperatorPhrase)
	}
	if e.Or {
		operators = append(operators, contracts.SearchOperatorOr)
	}
	if e.Exclude {
		operators = append(operators, contracts.SearchOperatorExclude)
	}
	return operators
}

func SearchBM25AnyWord(text string) string {
	return `replace(plainto_tsquery('english', ` + text + `)::text, ' & ', ' | ')::tsquery`
}

func (p SearchParameters) Bm25Read(path SearchBM25Path) (read string, names bool) {
	statements := p.Statements()
	read = statements.Bm25Read[path]
	switch several, until := p.ProjectScope() == SearchSeveralProjects, p.Until != nil; {
	case several && until:
		read = statements.Bm25ReadSeveralUntil[path]
	case several:
		read = statements.Bm25ReadSeveral[path]
	case until:
		read = statements.Bm25ReadUntil[path]
	}
	return read, statements.Bm25ReadNames[path]
}

func (p SearchParameters) Bm25Count() string {
	statements := p.Statements()
	switch several, until := p.ProjectScope() == SearchSeveralProjects, p.Until != nil; {
	case several && until:
		return statements.Bm25CountSeveralUntil
	case several:
		return statements.Bm25CountSeveral
	case until:
		return statements.Bm25CountUntil
	}
	return statements.Bm25Count
}

var SearchBM25PlanSettings = []struct{ Name, Value string }{
	{"enable_seqscan", "off"},
	{"enable_bitmapscan", "off"},
	{"enable_sort", "off"},
	{"default_text_search_config", "'pg_catalog.english'"},
}

var SearchBM25ReadPlanSettings, SearchBM25ReadPlanReset = func() (string, string) {
	set, reset := make([]string, 0, len(SearchBM25PlanSettings)), make([]string, 0, len(SearchBM25PlanSettings))
	for _, setting := range SearchBM25PlanSettings {
		set = append(set, "set local "+setting.Name+" = "+setting.Value)
		reset = append(reset, "set local "+setting.Name+" to default")
	}
	return strings.Join(set, "; "), strings.Join(reset, "; ")
}()
