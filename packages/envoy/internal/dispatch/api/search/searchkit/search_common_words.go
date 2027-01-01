package searchkit

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// SearchCommonWordsRead is the default of DISPATCH_SEARCH_COMMON_WORDS: a search finds its rows by
	// each of its words.
	SearchCommonWordsRead = "read"
	// SearchCommonWordsSkip has a search of the one keyword list find its rows by its rarer words,
	// where the others weigh little, and score them by all.
	SearchCommonWordsSkip = "skip"

	searchRareWordsPath    = "one-wide-rare"
	searchRareWordsScan    = 501
	searchRareWordsShare   = 1.0 / 8
	searchRankedRepeats    = 100
	searchRankedWords      = "word_queries"
	searchRankedAnyWord    = "every_query"
	searchRankedRepeatStep = "rank_steps"
)

func searchWordRowsSQL(projects searchProjectScope) string {
	const viewer = "$3"
	return fmt.Sprintf(`with asked_projects as materialized (
  select kept.project_key, kept.items, kept.listed
    from search_word_projects kept
   where `+projects.of("kept.project_key")+` and `+access.ProjectClause("kept.project_key", viewer)+`),
     unsure as materialized (
  select s.search || '' as search
    from (select waiting.kind, waiting.item_id as id from search_items_queue waiting
           union
          select 'document', removed.artifact_id::text from artifact_deletions removed where removed.deleted_at is not null
           union
          select 'comment', c.id::text from public.comments c where `+refs.ViewerHidesProjectsSQL(viewer)+` and `+refs.StatusCommentAuthorSQL("c.author")+`) named
    join search_items s on s.kind = named.kind and s.id = named.id
   where s.project_key in (select asked_projects.project_key from asked_projects)
   limit %[1]d + 1),
     asked as materialized (
  select asked_word.lexeme as word, coalesce(array_length(asked_word.positions, 1), 1) as times
    from unnest(to_tsvector('english', $1)) asked_word),
     tokens as materialized (
  select distinct on (named.lexemes[1]) named.lexemes[1] as word, named.token, tsvector_to_array(to_tsvector('english', named.token)) as brings
    from ts_debug('english', $1) named
   where array_length(named.lexemes, 1) = 1
   order by named.lexemes[1], length(named.token), named.token)
select asked.word, asked.times, coalesce(tokens.token, '') as token, coalesce(tokens.brings, '{}') as brings,
       (select coalesce(sum(kept.items), 0)
          from asked_projects
          join search_word_counts kept on kept.project_key = asked_projects.project_key and kept.word = asked.word)::bigint
         - (select count(*) from unsure where unsure.search @@ array_to_tsvector(array[asked.word])::text::tsquery) as rows,
       (select coalesce(sum(asked_projects.items), 0) from asked_projects)::bigint - (select count(*) from unsure) as every,
       (select coalesce(bool_or(asked_projects.listed), false) from asked_projects) or (select count(*) from unsure) > %[1]d as unknown
  from asked
  left join tokens on tokens.word = asked.word`, searchKeywordListUnsure)
}

var searchWordRowsRead = [searchSeveralProjects + 1]string{searchWordRowsSQL(searchOneProject), searchWordRowsSQL(searchSeveralProjects)}

type searchWordRows struct {
	Word    string
	Times   int
	Token   string
	Brings  []string
	Rows    int64
	Every   int64
	Unknown bool
}

func (w searchWordRows) weight() float64 {
	rows, every := float64(max(w.Rows, 0)), float64(max(w.Every, w.Rows, 0))
	return float64(w.Times) * math.Log(1+(every-rows+0.5)/(rows+0.5))
}

func readSearchWordRows(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine) ([]searchWordRows, error) {
	rows, err := tx.Query(ctx, searchWordRowsRead[parameters.projectScope()], engine.ranked, parameters.projectArgument(), access.VisibilityArgument(parameters.Viewer))
	if err != nil {
		return nil, fmt.Errorf("count the readable rows of each word of the search: %w", err)
	}
	words, err := pgx.CollectRows(rows, pgx.RowToStructByPos[searchWordRows])
	if err != nil {
		return nil, fmt.Errorf("count the readable rows of each word of the search: %w", err)
	}
	return words, nil
}

func searchRareWords(words []searchWordRows) string {
	if slices.ContainsFunc(words, func(word searchWordRows) bool { return word.Unknown }) {
		return ""
	}
	sorted := slices.SortedFunc(slices.Values(words), func(a, b searchWordRows) int {
		return cmp.Or(cmp.Compare(a.Rows, b.Rows), cmp.Compare(a.Word, b.Word))
	})
	left, kept := 0.0, 0.0
	for _, word := range sorted {
		left += word.weight()
	}
	for at := 1; at < len(sorted); at++ {
		weight := sorted[at-1].weight()
		left, kept = left-weight, kept+weight
		if sorted[at].Rows > searchTotalCap && sorted[at-1].Rows >= core.SearchKeywordListRows && left <= searchRareWordsShare*kept {
			return searchRareWordsText(sorted[:at], len(sorted))
		}
	}
	return ""
}

func searchRareWordsText(rare []searchWordRows, words int) string {
	var tokens []string
	brought := map[string]bool{}
	for _, word := range slices.SortedStableFunc(slices.Values(rare), func(a, b searchWordRows) int { return cmp.Compare(len(b.Brings), len(a.Brings)) }) {
		if brought[word.Word] {
			continue
		}
		if !slices.Contains(word.Brings, word.Word) {
			return ""
		}
		for range word.Times {
			tokens = append(tokens, word.Token)
		}
		for _, lexeme := range word.Brings {
			brought[lexeme] = true
		}
	}
	if len(brought) >= words {
		return ""
	}
	return strings.Join(tokens, " ")
}

func searchRankedCounts() string {
	steps, sum := make([]string, searchRankedRepeats), 0.0
	for at := range steps {
		term := 1 / float64((at+1)*(at+1))
		steps[at] = strconv.FormatFloat((sum+term/2)/1.64493406685, 'g', 17, 64)
		sum += term
	}
	return fmt.Sprintf(`%[1]s as materialized (
  select probe.lexeme, probe.idf, probe.avgdl, probe.qf, array_to_tsvector(array[probe.lexeme])::text::tsquery as query from %[4]s probe),
     %[2]s as materialized (select string_agg(%[1]s.query::text, ' | ')::tsquery as query from %[1]s),
     %[3]s as materialized (select '{%[5]s}'::float8[] as steps)`,
		searchRankedWords, searchRankedAnyWord, searchRankedRepeatStep, searchBM25ProbeName, strings.Join(steps, ","))
}

func searchRankedScore() string {
	const anyWord = "(select " + searchRankedAnyWord + ".query from " + searchRankedAnyWord + ")"
	length := "round(ts_rank('{1,1,1,1}', held.search, " + anyWord + ")::float8 / nullif(ts_rank('{1,1,1,1}', held.search, " + anyWord + ", 2), 0))::int"
	return fmt.Sprintf(`case when c.kind in (%[1]s) and c.bytes < %[2]d
        and (select bool_and(probe_known.idf is not null and (probe_known.idf = 0 or probe_known.avgdl is not null) and probe_known.stamp is not null and probe_known.lexeme <> '`+core.SearchBM25ProbePadding+`') from %[3]s probe_known) then
     (select case when max(counted.n) < %[4]d then -coalesce(sum(counted.idf * %[5]s * counted.qf), 0) end
        from (select asked.idf, asked.avgdl, asked.qf, text_length.words as length,
                     width_bucket(ts_rank('{1,1,1,1}', text_length.search, asked.query)::float8, (select %[7]s.steps from %[7]s)) as n
                from (select held.search, %[6]s as words from search_items held where held.ctid = c.item offset 0) text_length
               cross join %[8]s asked
              offset 0) counted) end`,
		store.QuoteLiterals(core.SearchKeywordListOneText), core.SearchKeywordListUncutText, searchBM25ProbeName, searchRankedRepeats,
		searchBM25TermWeight("counted.n", "counted.length", "counted.avgdl"), core.SearchKeywordListLengthOf(length), searchRankedRepeatStep, searchRankedWords)
}

func searchRareWordsReadSQL(projects searchProjectScope, missing store.SearchIndexSet, again bool) string {
	p := searchBM25ReadParams(searchSince)
	readsTitles := searchBM25ReadsTitles(missing)
	rare := searchParam(p.viewer+1) + "::text"
	if readsTitles {
		rare = searchParam(p.viewer+3) + "::text"
	}
	label := searchBM25Label(projects)
	filters := searchBM25Filters(projects, 0, p) + " and not " + searchBM25StatusItem(p)
	const projected = "status_comments"
	ctes := []string{searchBM25Probe(), core.SearchKeywordListLengthSteps(), searchRankedCounts(), core.SearchKeywordListUnwritten + ` as materialized (
  select noted.*
    from search_items_unwritten u
   cross join lateral (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length(s.text) as bytes
                         from search_items s
                        where s.kind = u.kind and s.id = u.id and ` + label + ` and s.search @@ ` + searchBM25AnyWord(rare) + filters + `
                       offset 0) noted)`,
		projected + " as materialized " + searchBM25RankProjectedComments(projects, p, rare,
			searchKeywordListScoreOf(searchBM25ProbeName, core.SearchKeywordListCounted("select normalized.text"), searchBM25TextScoreOf("normalized.text", searchBM25Index)),
			core.SearchKeywordListRows, searchBM25FiltersOf(projects, p, "", "comment"))}
	scan := searchKeywordListIndexScan{index: searchBM25Index, text: "(s.text || '')", query: rare, rows: searchRareWordsScan, unseen: core.SearchKeywordListUnseen(searchBM25ProbeName),
		tests: label + " and " + searchKeywordListHeld(rare, SearchIndexedKinds[:]...) + filters}
	margin := "((select sum(probe_word.qf) from " + searchBM25ProbeName + " probe_word) + 10)::float8 / 4194304 + " + scan.unseen
	settled := "(read.unread is null or read.index_score < read.unread * (1 + " + margin + "))"
	rows, open := scan.limited(), "read.unread is not null and count(*) filter (where "+settled+") over () < "+strconv.Itoa(core.SearchKeywordListRows)
	if again {
		rows, open, settled = "("+scan.settled()+")", "false", "true"
	}
	candidates := `(select c.kind, c.id, c.written_at, c.item, c.name, true as body, coalesce(` + searchRankedScore() + `, ` + searchKeywordListScore() + `) as known,
          null::float8 as low, null::float4[] as words, c.open, null::bigint as matched
   from (select kept.kind, kept.id, kept.written_at, kept.item, kept.name, kept.bytes, kept.open
           from (select read.*, ` + settled + ` as settled, ` + open + ` as open
                   from (select distinct on (e.item) e.* from ` + rows + ` e order by e.item, e.index_score) read
                  where not read.noted) kept
          where kept.settled or kept.open
          union all
         select noted.kind, noted.id, noted.written_at, noted.item, noted.name, noted.bytes, false from ` + core.SearchKeywordListUnwritten + ` noted
         offset 0) c)`
	var titles []string
	if readsTitles {
		for _, kind := range SearchIndexedKinds {
			if searchBM25Named(kind) {
				titleFilters := func(vector string) string { return searchBM25FiltersOf(projects, p, vector, kind) }
				titles = append(titles, searchBM25TitleScans(kind, label, p, titleFilters, titleFilters)...)
			}
		}
	}
	return "with " + strings.Join(ctes, ",\n     ") + `
select list, kind, id, written_at, open, null::bigint as matched
  from (` + searchKeywordListRanked(searchKeywordListBest(candidates, projected, "", core.SearchKeywordListRows, false), titles, searchBM25TitleNameOfRow(p), false) + `) lists
 ` + core.SearchKeywordListReadOrder
}

func readKeywordListByRareWords(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, rare string, arguments []any, until time.Time) (searchBM25Read, error) {
	read.path, read.matched = searchRareWordsPath, new(int64(searchTotalCap+1))
	arguments = append(slices.Clone(arguments), rare)
	for again, statement := range parameters.statements().rareWords[parameters.projectScope()] {
		if again > 0 {
			if err := setSearchRemainingBound(ctx, tx, parameters, until, 0); err != nil {
				return searchBM25Read{path: read.path}, err
			}
		}
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		answered, open, err := scanKeywordList(rows, read.engine)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		answered.path, answered.matched = read.path, read.matched
		if !open {
			return answered, nil
		}
	}
	return searchBM25Read{path: read.path}, fmt.Errorf("the scan that reads to the end of a score ended inside it")
}
