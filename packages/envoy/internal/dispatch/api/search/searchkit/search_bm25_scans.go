package searchkit

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchBM25Path int

const (
	searchBM25Wide searchBM25Path = iota
	searchBM25Narrow
	searchBM25Author
	searchBM25Paths
)

func (p searchBM25Path) String() string {
	switch p {
	case searchBM25Wide:
		return "wide"
	case searchBM25Narrow:
		return "narrow"
	case searchBM25Author:
		return "author"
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

const SearchBM25RescoreDepth = 20

const searchBM25ConditionCutoff = contracts.SearchKindDepth

const searchBM25ConditionCandidateLimit = 100000

type searchBM25Depths struct {
	rescore, cutoff, candidates int
}

var searchBM25ProductionDepths = searchBM25Depths{
	rescore:    SearchBM25RescoreDepth,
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
	return path != searchBM25Wide || missing.Has(searchBM25Index)
}

func searchBM25ConditionFirst(kind, anyWord, filters, must, ordered string, depths searchBM25Depths) (condition, scan string) {
	return searchBM25ConditionMatches(kind, anyWord, filters, must, depths.candidates, strconv.Itoa(depths.cutoff+1)),
		SearchBM25MatchesOrScan("condition_"+kind, searchBM25ConditionGate(must, depths.candidates), ordered, depths.cutoff)
}

func searchBM25ConditionMatches(kind, anyWord, filters, must string, candidates int, limit string) string {
	return SearchBM25Matching("condition_"+kind, searchBM25ConditionGate(must, candidates)+"\n     and "+searchBM25CandidatesOf(kind), kind, anyWord, filters, limit)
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
	return searchBM25TextScoreOf(SearchBM25CandidateText, index)
}

func searchBM25TextScoreOf(text, index string) string {
	return SearchBM25TextScoreIn(text, store.QuoteLiteral(index))
}

const (
	searchBM25ProbeName = "bm25_probe"
)

func searchBM25Probe() string {
	return searchBM25ProbeName + " as materialized (\n" + searchBM25ProbeOf(searchBM25Index) + ")"
}

func searchBM25ProbeOf(indexName string) string {
	index := store.QuoteLiteral(indexName)
	score := func(text, query string) string {
		return `abs(bm25_text_bm25query_score(` + text + `, to_bm25query(` + query + `, ` + index + `)))`
	}
	factor := func(tf, length string) string { return searchBM25TermWeight(tf, length, "probe_avgdl.avgdl") }
	const joinedText = "'" + SearchBM25ProbePadding + "-' || probe_token.token"
	return fmt.Sprintf(`  with probe_config as (select search_items_bm25_config() as config),
       probe_indexed as (select probe_option.option_value::regconfig as config
                           from pg_catalog.pg_class probe_class
                          cross join lateral pg_catalog.pg_options_to_table(probe_class.reloptions) probe_option
                          where probe_class.oid = pg_catalog.to_regclass(%[6]s) and probe_option.option_name = 'text_config'),
       probe_words as (select probe_word.lexeme, coalesce(array_length(probe_word.positions, 1), 1) as qf
                         from probe_config cross join lateral unnest(to_tsvector(probe_config.config, $1)) probe_word),
       probe_tokens as (select distinct on (probe_debug.lexemes[1]) probe_debug.lexemes[1] as lexeme, probe_debug.token,
                               probe_parts.parts, probe_parts.length, %[1]s as s
                          from probe_config cross join lateral ts_debug(probe_config.config, $1) probe_debug
                         cross join lateral (select array_agg(probe_part.lexeme) as parts,
                                                    sum(coalesce(array_length(probe_part.positions, 1), 1)) as length
                                               from unnest(to_tsvector(probe_config.config, probe_debug.token)) probe_part) probe_parts
                         where array_length(probe_debug.lexemes, 1) = 1 and probe_debug.lexemes[1] in (select lexeme from probe_words)
                         order by probe_debug.lexemes[1], length(probe_debug.token)),
       probe_average as (select 0.9 * (40 / nullif(probe_pair.s1, 0) - 1 / nullif(probe_pair.s2, 0))
                                / nullif(1.3 * (1 / nullif(probe_pair.s2, 0) - 1 / nullif(probe_pair.s1, 0)), 0) as avgdl
                           from (select probe_token.s as s1, %[2]s as s2
                                   from probe_tokens probe_token
                                  where probe_token.parts = array[probe_token.lexeme] and probe_token.s > 0
                                  order by probe_token.s desc limit 1) probe_pair),
       probe_avgdl as (select (select avgdl from probe_average) as avgdl),
       probe_joined as (select probe_token.lexeme, case when probe_pair.s > 0 then probe_pair.s / %[7]s when probe_pair.s = 0 then 0 end as idf
                          from probe_tokens probe_token cross join probe_avgdl cross join probe_config
                         cross join lateral (select %[8]s as s) probe_pair
                         where (probe_token.lexeme = any(probe_token.parts)) is not true
                           and (select count(*) = 3 and bool_or(probe_part.lexeme = probe_token.lexeme)
                                  from unnest(to_tsvector(probe_config.config, %[9]s)) probe_part)),
       probe_single as (select probe_token.lexeme, probe_token.s / %[3]s as idf
                          from probe_tokens probe_token cross join probe_avgdl
                         where probe_token.parts = array[probe_token.lexeme]
                        union all select probe_join.lexeme, probe_join.idf from probe_joined probe_join),
       probe_solved as (select probe_token.lexeme,
                               case when probe_token.s = 0 then 0 else coalesce(probe_known.idf,
                                        (probe_token.s - (select coalesce(sum(probe_other.idf * %[4]s * probe_piece.n), 0)
                                                            from (select probe_vector.lexeme, coalesce(array_length(probe_vector.positions, 1), 1) as n
                                                                    from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector) probe_piece
                                                            join probe_single probe_other on probe_other.lexeme = probe_piece.lexeme
                                                           where probe_piece.lexeme <> probe_token.lexeme))
                                        / nullif(%[5]s * probe_own.n, 0)) end as idf
                          from probe_tokens probe_token cross join probe_avgdl
                          left join probe_single probe_known on probe_known.lexeme = probe_token.lexeme
                         cross join lateral (select coalesce(array_length(probe_vector.positions, 1), 1) as n
                                               from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector
                                              where probe_vector.lexeme = probe_token.lexeme) probe_own
                        union all select probe_join.lexeme, probe_join.idf from probe_joined probe_join)
  select probe_query.lexeme, probe_query.qf, probe_solved.idf, probe_avgdl.avgdl,
         (select case when (select probe_index.config from probe_indexed probe_index) = probe_config.config then search_items_bm25_fingerprint(probe_config.config) end
            from probe_config) as stamp
    from probe_words probe_query cross join probe_avgdl left join probe_solved on probe_solved.lexeme = probe_query.lexeme`,
		score("probe_debug.token", "probe_debug.token"),
		score("probe_token.token || repeat(' "+SearchBM25ProbePadding+"', 39)", "probe_token.token"),
		factor("1", "1"), factor("probe_piece.n", "probe_token.length"), factor("probe_own.n", "probe_token.length"),
		store.QuoteLiteral("public."+indexName),
		factor("1", "3"), score(joinedText, "'"+searchBM25ProbeJoint+"-' || probe_token.token"), joinedText)
}

func searchBM25TermsScore(kind, id string) string {
	return fmt.Sprintf(`(select -coalesce((select sum(probe_stat.idf * %[4]s * probe_stat.qf)
                             from %[3]s probe_stat
                            cross join lateral (select stored_terms.counts[array_position(stored_terms.lexemes, probe_stat.lexeme)] as n) stored_count
                            where stored_count.n is not null), 0)
   from search_items_bm25_terms stored_terms
  where stored_terms.kind = %[1]s and stored_terms.id = %[2]s
    and stored_terms.stamp = (select probe_stamp.stamp from %[3]s probe_stamp limit 1)
    and (select bool_and(probe_solved_all.idf is not null and (probe_solved_all.idf = 0 or probe_solved_all.avgdl is not null)) from %[3]s probe_solved_all))`,
		kind, id, searchBM25ProbeName, searchBM25TermWeight("stored_count.n", "stored_terms.length", "probe_stat.avgdl"))
}

func searchBM25TermWeight(tf, dl, avgdl string) string {
	return `(` + tf + ` * 2.2 / (` + tf + ` + 1.2 * (0.25 + 0.75 * (` + dl + `) / ` + avgdl + `)))`
}

func searchBM25TitleNameOfRow(p searchBM25Params) string {
	return "(case when c.kind = 'document' then " + searchBM25DocumentNameQuery(p) + " else " + searchBM25NameQuery(p) + " end)"
}

func searchBM25TitleScans(kind, label string, p searchBM25Params, rankedFilters, fewFilters func(vector string) string) []string {
	name := searchBM25TitleName(p, kind)
	few, ranked := searchBM25TitleTests(name)
	if kind == "document" {
		vector := searchBM25DocumentVector()
		return []string{
			SearchBM25ConditionAfter(searchBM25RankedTitleScan(kind, label, rankedFilters(""), name, ranked), searchBM25Condition(p, vector)),
			searchBM25FewTitlesScan(kind, label, fewFilters(vector), name, few),
		}
	}
	return []string{
		searchBM25RankedTitleScan(kind, label, rankedFilters("s.search"), name, ranked),
		searchBM25FewTitlesScan(kind, label, fewFilters("s.search"), name, few),
	}
}

func searchBM25RankedTitleScan(kind, label, filters, nameQuery, ranked string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.kind = %[1]s and %[2]s and s.name <> ''
    and %[3]s
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[4]s
  order by s.name <@> to_bm25query(%[5]s, %[6]s)
  limit %[7]d)`, store.QuoteLiteral(kind), label, ranked, filters, nameQuery,
		store.QuoteLiteral(searchBM25KindNameIndex(kind)), contracts.SearchKindDepth)
}

func searchBM25FewTitlesScan(kind, label, filters, nameQuery, few string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.ctid = any(array(%[1]s))
    and %[2]s
    and (s.kind = %[3]s) is true and %[4]s and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[6]s)`,
		searchBM25EveryWordNames(nameQuery, "n.ctid"), few, store.QuoteLiteral(kind), label, nameQuery, filters)
}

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
