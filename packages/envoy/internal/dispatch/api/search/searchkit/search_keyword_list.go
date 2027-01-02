package searchkit

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchKeywordListScan   = searchTotalCap + 1
	searchKeywordListShort  = SearchKeywordListRows + 50
	searchKeywordListUnsure = 1000

	searchKeywordListFirstBatch      = `set local pg_textsearch.default_limit = 16000`
	searchKeywordListLargeFirstBatch = `set local pg_textsearch.default_limit = 100000`
	searchKeywordListFirstBatchReset = `set local pg_textsearch.default_limit to default`
)

var searchKeywordListProductionDepths = SearchKeywordListDepths{
	Rows:     SearchKeywordListRows,
	Scan:     searchKeywordListScan,
	KindRows: contracts.SearchKindDepth,
	Looked:   searchConditionListed,
	KindScan: contracts.SearchKindDepth,
}

var searchKeywordListCountedDepths = SearchKeywordListDepths{
	Rows:    SearchKeywordListRows,
	Scan:    searchKeywordListShort,
	Counted: true,
}

func (p SearchParameters) keywordListDepths() SearchKeywordListDepths {
	if p.listDepths != nil {
		return *p.listDepths
	}
	return searchKeywordListProductionDepths
}

func searchKeywordListKindIndex(kind string, path searchBM25Path, missing store.SearchIndexSet) (index string, own bool) {
	own = path != searchBM25Wide && !missing.Has(searchBM25KindIndex(kind))
	if own {
		return searchBM25KindIndex(kind), own
	}
	return searchBM25Index, own
}

func searchKeywordListScoreOf(probe, held, byText string) string {
	return fmt.Sprintf(`coalesce(case when (select bool_and(probe_known.idf is not null and (probe_known.idf = 0 or probe_known.avgdl is not null) and probe_known.stamp is not null and probe_known.lexeme <> '`+SearchBM25ProbePadding+`') from %[1]s probe_known) then
   (select -coalesce(sum(probe_stat.idf * %[2]s * probe_stat.qf), 0)
      from (with held_row as materialized (%[3]s) select * from held_row) held
     cross join %[1]s probe_stat
     cross join lateral (select held.counts[array_position(held.lexemes, probe_stat.lexeme)] as n offset 0) held_count
     where held_count.n is not null) end, %[4]s)`,
		probe, searchBM25TermWeight("held_count.n", "held.length", "probe_stat.avgdl"), held, byText)
}

func searchKeywordListScore() string {
	return searchKeywordListScoreBy(searchBM25ProbeName, searchBM25TextScore(searchBM25Index))
}

func searchKeywordListScoreBy(probe, byText string) string {
	return searchKeywordListScoreOf(probe, `select stored_terms.lexemes || '{}'::text[] as lexemes, stored_terms.counts || '{}'::int[] as counts, stored_terms.length
      from search_items_bm25_terms stored_terms
     where stored_terms.kind = c.kind and stored_terms.id = c.id and stored_terms.stamp = (select probe_stamp.stamp from `+probe+` probe_stamp limit 1)
    union all
    `+SearchKeywordListCounted(SearchKeywordListItemText)+`
    limit 1`, byText)
}

func searchKeywordListOwnProbes(kinds []string) string {
	probes := make([]string, len(kinds))
	for at, kind := range kinds {
		probes[at] = "select " + store.QuoteLiteral(kind) + " as kind, own_probe.* from (\n" + searchBM25ProbeOf(searchBM25KindIndex(kind)) + ") own_probe"
	}
	return SearchKeywordListOwnProbe + " as materialized (\n  " + strings.Join(probes, "\n  union all\n  ") + ")"
}

func searchKeywordListOwnTextScore() string {
	return SearchBM25TextScoreIn(SearchBM25CandidateText, store.QuoteLiteral(searchBM25KindIndex(""))+" || c.kind")
}

var searchKeywordListMiscounted = fmt.Sprintf(`case when octet_length(s.text) >= %[1]d and (select count(*) from %[2]s) = 1
                             then coalesce((select stored_terms.length from search_items_bm25_terms stored_terms where stored_terms.kind = s.kind and stored_terms.id = s.id), %[1]d) >= search_items_bm25_fieldnorm(%[1]d)
                             else false end`, SearchKeywordListLongText, searchBM25ProbeName)

type searchKeywordListIndexScan struct {
	index, text, tests string
	rows               int
	unseen             string
}

func (s searchKeywordListIndexScan) limited() string {
	return fmt.Sprintf(`(select read.*, case when count(*) over () = %[4]d then max(read.index_score) over () end as unread
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length(s.text) as bytes, `+searchKeywordListMiscounted+` as miscounted, `+SearchKeywordListNoted+` as noted, bm25_get_current_score() as index_score
           from search_items s
          where %[3]s
          order by %[2]s <@> to_bm25query($1, %[1]s)
          limit %[4]d) read)`, store.QuoteLiteral(s.index), s.text, s.tests, s.rows)
}

func (s searchKeywordListIndexScan) settled() string {
	apart := fmt.Sprintf("(select coalesce(2 * abs(%s) * (1.3 + 0.9 * sum(probe_word.qf)) * ((sum(probe_word.qf) + 10)::float8 / 4194304 + %s), 0) from %s probe_word)",
		searchBM25TextScoreOf("$1", s.index), s.unseen, searchBM25ProbeName)
	return fmt.Sprintf(`(select read.kind, read.id, read.written_at, read.item, read.name, read.bytes, read.miscounted, read.noted, read.index_score,
        nth_value(case when not (read.miscounted or read.noted) then read.index_score end, %[4]d) over (order by read.miscounted or read.noted, read.index_score rows between unbounded preceding and unbounded following) + %[5]s as unread
   from (select ordered.*, count(*) filter (where not (ordered.miscounted or ordered.noted)) over (order by ordered.index_score range between unbounded preceding and %[5]s preceding) as better
           from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length(s.text) as bytes, `+searchKeywordListMiscounted+` as miscounted, `+SearchKeywordListNoted+` as noted, %[2]s <@> to_bm25query($1, %[1]s) as index_score
                   from search_items s
                  where %[3]s
                  order by %[2]s <@> to_bm25query($1 || '', %[1]s)) ordered) read
  where read.better < %[4]d)`, store.QuoteLiteral(s.index), s.text, s.tests, s.rows, apart)
}

func searchKeywordListHeld(kinds ...string) string {
	held := `s.search @@ ` + searchBM25AnyWord("$1")
	var oneText []string
	for _, kind := range kinds {
		if slices.Contains(SearchKeywordListOneText, kind) {
			oneText = append(oneText, store.QuoteLiteral(kind))
		}
	}
	if len(oneText) == 0 {
		return held
	}
	return fmt.Sprintf(`(s.kind in (%s) and octet_length(s.text) < %d or %s)`, strings.Join(oneText, ", "), SearchKeywordListUncutText, held)
}

func searchKeywordListCandidates(from SearchKeywordListSources) string {
	uncounted := ""
	if !from.OfKind && !from.Counted {
		uncounted = fmt.Sprintf("w.scanned <= %d or ", searchTotalCap)
	}
	candidates := fmt.Sprintf(`select w.*, case when w.known is null and w.alike > 1 then `+searchKeywordListWords()+` end as words,
                w.unread is not null and (%[8]scoalesce(w.unread * (1 + w.unseen) <= w.cut, true)) as open
           from (select w.*, count(*) over (partition by w.low, w.high) as alike
           from (select c.*, nth_value(c.high, %[4]d) over (%[5]sorder by c.high rows between unbounded preceding and unbounded following) as cut,
                        nth_value(c.low, %[4]d) over (%[5]sorder by c.low rows between unbounded preceding and unbounded following) as inside
                   from (select c.*, c.value * (1 + c.margin) as low, c.value * (1 - c.margin) as high
                           from (select c.*, coalesce(c.known, c.guess) as value,
                                        case when c.known is not null then 0 else c.unseen end as margin,
                                        count(*) filter (where c.from_scan) over (%[5]s) as scanned, max(c.scan_unread) over (%[5]s) as unread
                                   from (select c.*, c.rounding + %[6]s as unseen
                                   from (select c.*, ((select sum(probe_word.qf) from %[7]s probe_word) + 10)::float8 / 4194304 as rounding
                                           from (select c.kind, c.id, c.written_at, c.item, c.name, c.bytes, true as from_scan, c.unread as scan_unread,
                                                        case when not c.noted then c.index_score end as guess,
                                                        case when not c.noted and (c.again or c.miscounted) then %[3]s end as known
                                                   from (select distinct on (e.item) e.*, count(*) over (partition by e.item) > 1 as again
                                                           from (%[1]s) e
                                                          order by e.item, e.index_score desc) c
                                                 union all
                                                 select c.kind, c.id, c.written_at, c.item, c.name, null::int, false, null::float8, null::float8, case when c.many then %[3]s else 0 end
                                                   from (%[2]s) c) c) c) c) c) c) w
          where w.value is not null and (w.cut is null or w.low <= w.cut)) w
         offset 0`,
		strings.Join(from.Scans, "\nunion all\n"), from.Scored, from.Exact, from.Rows, from.Among("c"), from.Unseen, searchBM25ProbeName, uncounted)
	if from.Guesses {
		return `(select c.kind, c.id, c.written_at, c.item, c.name, true as body, c.known, c.low, c.high, c.words, c.open, case when row_number() over (` + from.Among("c") + `) = 1 then c.scanned end as matched
   from (` + candidates + `) c)`
	}
	return fmt.Sprintf(`(select best.kind, best.id, best.written_at, best.item, best.name, true as body, null::float8 as known, best.low, best.words, best.open, case when best.place = 1 then best.scanned end as matched
   from (select c.*, row_number() over (%sorder by c.score, c.written_at desc, c.id) as place from (%s) c) best
  where best.place <= %d)`, from.Among("c"), SearchKeywordListSettled(candidates, from.Exact, "coalesce(c.high >= c.inside, false) and ", from.OfKind), from.Rows)
}

func searchKeywordListWords() string {
	const oneWord = "(select count(*) from " + searchBM25ProbeName + ") = 1"
	counts := func(vector string) string {
		return `(select array_agg(ts_rank('{1,1,1,1}', ` + vector + `, asked.word))
                                                       from unnest((select array_agg(array_to_tsvector(array[probe_word.lexeme])::text::tsquery) from ` + searchBM25ProbeName + ` probe_word)) asked(word))`
	}
	return `(case when w.bytes > search_items_bm25_min_bytes()
                                              then (select array[stored_terms.length::float4] from search_items_bm25_terms stored_terms
                                                     where ` + oneWord + ` and stored_terms.kind = w.kind and stored_terms.id = w.id)
                                              else (select case when held.kind <> 'document' then ` + counts("held.search") + `
                                                                when title.words is not null then ` + counts("held.search") + ` || ` + counts("title.words") + ` end
                                                      from search_items held
                                                     cross join lateral (select case when held.kind = 'document' then to_tsvector('english', ` + store.SearchDocumentHeadIn("held.text", "held.node_id") + `) end as words offset 0) title
                                                     where held.ctid = w.item) end)`
}

func searchKeywordListScored(rows string) string {
	const same = "over (partition by c.kind, c.low, c.words, case when c.words is null then c.id end)"
	return `select c.*, coalesce(c.known, max(c.found) ` + same + `) as score
           from (select c.*, case when c.known is null and c.first = 1 then ` + searchKeywordListScore() + ` end as found
                   from (select c.*, row_number() ` + same + ` as first from (` + rows + `) c) c
                 offset 0) c`
}

func searchKeywordListCounts(kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path) bool {
	return path == searchBM25Wide && kinds == 0 && !missing.Has(searchBM25CountIndex) && !missing.Has(searchBM25NewestIndex)
}

func searchKeywordListReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths SearchKeywordListDepths, parts SearchQueryParts, liveMean bool, without int) (read string, names bool) {
	p := searchBM25ReadParams(window)
	p.without = without
	viewer := searchParam(p.viewer)
	label := searchBM25Label(projects)
	asksWords := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and `
	anyWord := asksWords + `s.search @@ ` + searchBM25AnyWord("$1")
	filters := searchBM25Filters(projects, kinds, p)
	if !parts.Words {
		if missing.Has(searchBM25NewestIndex) {
			return "", false
		}
		read = `select list, kind, id, written_at, false as open, null::bigint as matched, ` + searchBM25Loose + `
  from (` + searchBM25NewestSQL(p, kinds, label, filters, searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(viewer))) + `) lists
 ` + SearchKeywordListReadOrder
		if kinds == 0 {
			read += "\n limit " + strconv.Itoa(depths.Rows)
		}
		return read, false
	}
	everyRow := anyWord + filters + " and not " + searchBM25StatusItem(p)
	readsTitles := searchBM25ReadsTitles(missing)
	ctes := []string{searchBM25Probe(), SearchKeywordListLengthSteps(), SearchKeywordListUnwritten + ` as materialized (
  select noted.*
    from search_items_unwritten u
   cross join lateral (select s.kind, s.id, s.written_at, s.ctid as item, s.name
                         from search_items s
                        where s.kind = u.kind and s.id = u.id and ` + everyRow + `
                       offset 0) noted)`}
	from := SearchKeywordListSources{OfKind: true, Rows: depths.KindRows, Guesses: path == searchBM25Wide, Counted: depths.Counted}
	if from.Guesses && kinds == 0 {
		from.OfKind, from.Rows = false, depths.Rows
		scan := searchKeywordListIndexScan{index: searchBM25Index, text: "(s.text || '')", rows: depths.Scan, unseen: SearchKeywordListUnseen(searchBM25ProbeName),
			tests: asksWords + searchKeywordListHeld(SearchIndexedKinds[:]...) + filters + " and not " + searchBM25StatusItem(p)}
		from.Scans = []string{scan.limited()}
		if depths.Again {
			from.Scans = []string{scan.settled()}
		}
	}
	var complete searchKeywordListComplete
	conditions := searchReadsConditionRows(parts, path, missing)
	if conditions {
		complete.gates = append(complete.gates, SearchKeywordListGate{Source: "condition", Holds: searchConditionRowsListed("held.kind", depths.Looked)})
		after := p.viewer
		if readsTitles && kinds&searchNamedKinds != searchNamedKinds {
			after += 2
		}
		ctes = append(ctes, searchConditionRowsCTE(after))
	}
	author := searchParam(p.author)
	if path == searchBM25Author {
		complete.gates = append(complete.gates, SearchKeywordListGate{Source: "author", Holds: author + " <> '' and held.matches <= " + strconv.Itoa(SearchKeywordListMatches)})
	}
	var ownKinds, titles []string
	for at, kind := range SearchIndexedKinds {
		if kinds&(1<<at) != 0 {
			continue
		}
		kindFilters := searchBM25FiltersOf(projects, p, "s.search", kind)
		if from.OfKind {
			if kind == "comment" {
				kindFilters += " and not " + searchBM25StatusComment(viewer)
			}
			index, own := searchKeywordListKindIndex(kind, path, missing)
			text, kindTest, unseen := "(s.text || '')", "(s.kind = "+store.QuoteLiteral(kind)+") is true", SearchKeywordListUnseen(searchBM25ProbeName)
			if own {
				text, kindTest, unseen = "s.text", "s.kind = "+store.QuoteLiteral(kind), SearchKeywordListUnseen(SearchKeywordListOwnProbeOf(store.QuoteLiteral(kind)))
				ownKinds = append(ownKinds, kind)
			}
			tests := asksWords + searchKeywordListHeld(kind) + kindFilters
			if conditions {
				ctes, tests = append(ctes, searchConditionRowsMatches(kind, depths.Looked, searchBM25Without(p))), searchConditionRowsTests(kind, tests)+searchBM25Without(p)
			}
			if path == searchBM25Author {
				ctes = append(ctes, searchBM25AuthorMatches(kind, anyWord, kindFilters, author, searchParam(p.must), SearchKeywordListMatches+1))
			}
			complete.kinds = append(complete.kinds, kind)
			scan := searchKeywordListIndexScan{index: index, text: text, tests: kindTest + " and " + tests, rows: depths.KindScan, unseen: unseen}
			from.Scans = append(from.Scans, complete.unanswered(kind, scan.settled()))
		}
		if readsTitles && searchBM25Named(kind) {
			titleFilters := func(vector string) string { return searchBM25FiltersOf(projects, p, vector, kind) }
			titles = append(titles, searchBM25TitleScans(kind, label, p, titleFilters, titleFilters)...)
		}
	}
	if len(from.Scans) == 0 {
		return "", false
	}
	if len(complete.gates) > 0 {
		ctes = append(ctes, complete.answered())
	}
	from.Scored = complete.scored(from.Rows)
	if len(ownKinds) > 0 {
		ctes = append(ctes, searchKeywordListOwnProbes(ownKinds))
	}
	from.Exact, from.Unseen = searchKeywordListExact(ownKinds)
	among, rows := "", depths.Rows
	if kinds != 0 {
		among, rows = "partition by r.kind ", depths.KindRows
	}
	counts, projected, projectedCount := searchKeywordListCounts(kinds, missing, path) && !depths.Counted, "", ""
	projectedLive := "null::float8"
	if liveMean {
		ctes = append(ctes, searchKeywordListLiveWords())
		projectedLive = searchKeywordListScoreOf(searchKeywordListLiveProbe, SearchKeywordListCounted("select normalized.text"), searchBM25TextScoreOf("normalized.text", searchBM25Index))
	}
	if kinds&(1<<SearchCommentKind) == 0 {
		projected = "status_comments"
		limit := rows
		if counts {
			limit = searchTotalCap + 1
		}
		projectedCount = " + (select count(*) from " + projected + ")"
		ctes = append(ctes, projected+" as materialized "+searchBM25RankProjectedComments(projects, p, searchKeywordListScoreOf(searchBM25ProbeName, SearchKeywordListCounted("select normalized.text"), searchBM25TextScoreOf("normalized.text", searchBM25Index)), projectedLive, limit, searchBM25FiltersOf(projects, p, "", "comment")))
	}
	live := ""
	if liveMean {
		live = searchKeywordListLiveScore(projected)
	}
	matched := "null::bigint"
	if counts {
		matched = fmt.Sprintf("least(coalesce(max(matched) over (), 0)%s, %d)::bigint", projectedCount, searchTotalCap+1)
	}
	return "with " + strings.Join(ctes, ",\n     ") + `
select list, kind, id, written_at, open, ` + matched + ` as matched, ` + searchBM25Loose + `
  from (` + searchKeywordListRanked(searchKeywordListBest(searchKeywordListCandidates(from), projected, among, rows, depths.KindRows, from.Guesses), titles, searchBM25TitleNameOfRow(p), live, from.Guesses) + `) lists
 ` + SearchKeywordListReadOrder, len(titles) > 0
}

type searchKeywordListComplete struct {
	gates []SearchKeywordListGate
	kinds []string
}

func (c searchKeywordListComplete) answered() string {
	var held, gates []string
	for _, gate := range c.gates {
		gates = append(gates, "(held.source <> "+store.QuoteLiteral(gate.Source)+" or "+gate.Holds+")")
		for _, kind := range c.kinds {
			held = append(held, fmt.Sprintf("select %s as kind, %s as source, (select count(*) from %s_%s) as matches", store.QuoteLiteral(kind), store.QuoteLiteral(gate.Source), gate.Source, kind))
		}
	}
	return fmt.Sprintf(`%s as materialized (
  select distinct on (held.kind) held.kind, held.source, held.matches
    from (%s) held
   where %s
   order by held.kind, held.source)`, SearchKeywordListAnswered, strings.Join(held, "\n          union all "), strings.Join(gates, "\n     and "))
}

func (c searchKeywordListComplete) unanswered(kind, scan string) string {
	if len(c.gates) == 0 {
		return "(" + scan + ")"
	}
	return fmt.Sprintf(`(select ordered.* from (%s) ordered
  where (select count(*) from %s held where held.kind = %s) = 0)`, scan, SearchKeywordListAnswered, store.QuoteLiteral(kind))
}

func (c searchKeywordListComplete) scored(rows int) string {
	const noted = "select noted.*, true as many from " + SearchKeywordListUnwritten + " noted"
	if len(c.gates) == 0 {
		return noted
	}
	var matches []string
	for _, gate := range c.gates {
		for _, kind := range c.kinds {
			matches = append(matches, fmt.Sprintf(`select c.kind, c.id, c.written_at, c.item, c.name from %[1]s_%[2]s c
  where (select count(*) from %[3]s held where held.kind = %[4]s and held.source = %[5]s) = 1`, gate.Source, kind, SearchKeywordListAnswered, store.QuoteLiteral(kind), store.QuoteLiteral(gate.Source)))
		}
	}
	return fmt.Sprintf(`%s where noted.kind <> all (array(select held.kind from %s held))
union all
select c.*, count(*) over (partition by c.kind) > %d as many from (%s) c`, noted, SearchKeywordListAnswered, rows, strings.Join(matches, "\nunion all\n"))
}

func searchKeywordListExact(ownKinds []string) (exact, unseen string) {
	exact, unseen = searchKeywordListScore(), SearchKeywordListUnseen(searchBM25ProbeName)
	if len(ownKinds) == 0 {
		return exact, unseen
	}
	probe := SearchKeywordListOwnProbeOf("c.kind")
	own, ownUnseen := searchKeywordListScoreBy(probe, searchKeywordListOwnTextScore()), SearchKeywordListUnseen(probe)
	if len(ownKinds) == len(SearchIndexedKinds) {
		return own, ownUnseen
	}
	isOwn := "c.kind in (" + store.QuoteLiterals(ownKinds) + ")"
	return "case when " + isOwn + " then " + own + " else " + exact + " end", "case when " + isOwn + " then " + ownUnseen + " else " + unseen + " end"
}

func searchKeywordListLiveWords() string {
	return searchRankedWords("select shared.*, coalesce(" + store.SearchItemMeanLength("''") + ", shared.avgdl) as live_avgdl from " + searchBM25ProbeName + " shared")
}

const searchKeywordListLiveProbe = "(select live.lexeme, live.qf, live.idf, live.live_avgdl as avgdl, live.stamp from " + searchRankedWordsName + " live)"

func searchKeywordListLiveScore(projected string) string {
	score := "coalesce(" + searchRankedScore("live_avgdl") + ", " + searchKeywordListScoreBy(searchKeywordListLiveProbe, searchBM25TextScore(searchBM25Index)) + ")"
	if projected == "" {
		return score
	}
	return "case when c.item is null then (select status.second from " + projected + " status where status.id = c.id) else " + score + " end"
}

func searchKeywordListBest(candidates, projected, among string, rows, kindRows int, guesses bool) string {
	rough := ""
	if projected != "" {
		known := "p.first, p.first"
		if guesses {
			known += ", p.first"
		}
		candidates += `
         union all
         select p.kind, p.id, p.written_at, null::tid, '', true, ` + known + ", null, false, null from " + projected + " p"
	}
	if guesses {
		candidates, rough = SearchKeywordListSettled(candidates, searchKeywordListScore(), "", false), ", listed.rough"
	} else {
		candidates = searchKeywordListScored(candidates)
	}
	first, kept := "", ""
	if projected != "" && among == "" && !guesses {
		candidates = "select k.*, row_number() over (partition by k.kind order by k.score, k.written_at desc, k.id) as of_kind\n           from (" + candidates + ") k"
		first, kept = fmt.Sprintf("r.of_kind > %d, ", kindRows), fmt.Sprintf(" and listed.of_kind <= %d", kindRows)
	}
	return fmt.Sprintf(`(select listed.kind, listed.id, listed.written_at, listed.item, listed.name, listed.body, listed.score, listed.any_open as open, listed.all_matched as matched%[4]s
   from (select r.*, bool_or(r.open) over () as any_open, sum(r.matched) over () as all_matched,
                row_number() over (%[2]sorder by %[5]sr.score, r.written_at desc, r.id) as place
           from (%[1]s) r) listed
  where listed.place <= %[3]d%[6]s)`, candidates, among, rows, rough, first, kept)
}

func searchKeywordListRanked(best string, titles []string, titleName, live string, guesses bool) string {
	title, exact, score, rough, sure := "", "coalesce(c.score, "+searchKeywordListScore()+")", "cs.score", "", ""
	if guesses {
		score, rough, sure = "case when c.rough then "+searchKeywordListScore()+" else cs.score end", ", bool_or(rough) as rough", ", false as rough"
	}
	if live != "" {
		exact, score = live, "cs.score"
	}
	if len(titles) > 0 {
		best += `
union all
select titled.*, false as open, null as matched` + sure + ` from (` + strings.Join(titles, "\nunion all\n") + `) titled`
		title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), %[4]s
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[2]s)`,
			store.QuoteLiteral(searchListTitle), titleName, store.QuoteLiteral(searchBM25NameIndex), score)
	}
	return fmt.Sprintf(`select v.list, c.kind, c.id, c.written_at, v.first, v.second, c.open, c.matched
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item, min(score) as score, bool_or(open) as open, max(matched) as matched%[5]s
                  from (%[1]s) candidates
                 group by kind, id) c
         cross join lateral (select %[2]s as score offset 0) cs
         cross join lateral (select %[3]s as list, cs.score as first, null::float8 as second
                              where c.body%[4]s) v`,
		best, exact, store.QuoteLiteral(searchListKeyword), title, rough)
}

func (p SearchParameters) keywordListPath(ctx context.Context, tx pgx.Tx, projects []string, deadline time.Time) (searchBM25Path, error) {
	limit := cmp.Or(p.wideRows, SearchKeywordListWideRows)
	var wide, recounted bool
	kept := tx.QueryRow(ctx, SearchKeywordListRowsKept, projects, limit)
	if err := p.scanThenSetBound(ctx, tx, kept, deadline, "read the number of search_items rows of the search's projects", &wide, &recounted); err != nil {
		return 0, err
	}
	if recounted {
		reached := tx.QueryRow(ctx, SearchKeywordListRowsReached, projects, limit)
		if err := p.scanThenSetBound(ctx, tx, reached, deadline, "count the search_items rows of the search's projects", &wide); err != nil {
			return 0, err
		}
	}
	if wide {
		return searchBM25Wide, nil
	}
	return searchBM25Narrow, nil
}

func searchTotalFilledSQL(projects searchProjectScope, seesEveryRow bool) string {
	const viewer = "$3"
	readable := func(column string) string {
		return projects.of(column) + " and " + access.ProjectClause(column, viewer)
	}
	unsure := `select from search_items_queue
            union all
           select from artifact_deletions removed where removed.deleted_at is not null`
	if !seesEveryRow {
		unsure = `select from (select waiting.kind, waiting.item_id as id from search_items_queue waiting
                           union all
                          select 'document', removed.artifact_id::text from artifact_deletions removed where removed.deleted_at is not null
                           union all
                          select 'comment', c.id::text from public.comments c where ` + refs.ViewerHidesProjectsSQL(viewer) + ` and ` + refs.StatusCommentAuthorSQL("c.author") + `) named
             join search_items s on s.kind = named.kind and s.id = named.id
            where ` + readable("s.project_key")
	}
	return fmt.Sprintf(`with unsure as materialized (select count(*) as rows from (`+unsure+` limit %[1]d + 1) read)
select coalesce(max(held.items), 0) > %[2]d + (select unsure.rows from unsure) and (select unsure.rows <= %[1]d from unsure)
  from (select sum(kept.items) as items
          from search_word_counts kept
         where kept.word = any(tsvector_to_array(to_tsvector('english', $1)))
           and `+readable("kept.project_key")+`
         group by kept.word) held`, searchKeywordListUnsure, searchTotalCap)
}

var searchTotalFilled = func() (statements [searchSeveralProjects + 1][2]string) {
	for projects := range statements {
		statements[projects] = [2]string{searchTotalFilledSQL(searchProjectScope(projects), false), searchTotalFilledSQL(searchProjectScope(projects), true)}
	}
	return statements
}()

func (p SearchParameters) keywordListCounted(ctx context.Context, tx pgx.Tx, engine searchEngine, path searchBM25Path, until time.Time) (statement string, err error) {
	if p.lists != SearchOneKeywordList || p.listDepths != nil || engine.parts() != SearchWordsAlone || !searchKeywordListCounts(p.Kinds.candidateKinds(), p.missingIndexes, path) {
		return "", nil
	}
	statements := searchTotalFilled[p.projectScope()]
	read := statements[0]
	if access.SeesEveryRow(p.Viewer) {
		read = statements[1]
	}
	var filled bool
	asked := tx.QueryRow(ctx, read, engine.ranked, p.projectArgument(), access.VisibilityArgument(p.Viewer))
	if err := p.scanThenSetBound(ctx, tx, asked, until, "read whether a word of the search fills its total", &filled); err != nil {
		return "", err
	}
	if !filled {
		return "", nil
	}
	if p.liveMean {
		statement, _ = p.keywordListRead(path, searchKeywordListCountedDepths, engine.parts(), 0)
		return statement, nil
	}
	return p.statements().keywordListCounted[p.projectScope()], nil
}

type SearchKeywordLists uint8

const (
	SearchKindLists SearchKeywordLists = iota
	SearchKindListsByOwnRows
	SearchOneKeywordList
)

func (s *Server) searchKeywordLists(ctx context.Context, read store.SearchRead) SearchKeywordLists {
	switch {
	case !s.Deps.SearchOneKeywordList || read.Builtin || read.Missing.Has(searchBM25Index):
		return SearchKindLists
	case !s.searchKeywordListReady(ctx):
		return SearchKindListsByOwnRows
	}
	return SearchOneKeywordList
}

func (s *Server) searchReaderIn(ctx context.Context, tx pgx.Tx, parameters SearchParameters) (context.Context, SearchParameters, error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return ctx, parameters, err
	}
	parameters.Viewer = viewer
	if parameters.everyProjectOfARestrictedMember() && !s.Deps.SearchOneListRestricted {
		parameters.lists = SearchKindLists
	}
	return ctx, parameters, nil
}

func (s *Server) searchKeywordListReady(ctx context.Context) bool {
	return s.KeywordListReady.State(asof.WithoutCut(ctx), s.Clock(), s.Deps.Store.KeywordListReady, SearchKeywordListReadyFailedLine) == core.FillDone
}

func (p SearchParameters) readPathName(path searchBM25Path) string {
	switch {
	case p.builtin:
		return searchBuiltinPath
	case p.lists == SearchOneKeywordList:
		return SearchKeywordListPathPrefix + path.String()
	}
	return path.String()
}

func (p SearchParameters) keywordListFirstBatch() string {
	switch withoutComments := p.Kinds.candidateKinds()&(1<<SearchCommentKind) != 0; {
	case p.lists != SearchOneKeywordList:
		return ""
	case p.filtered() && withoutComments:
		return searchKeywordListLargeFirstBatch
	case p.filtered() || withoutComments:
		return searchKeywordListFirstBatch
	}
	return ""
}

func keywordListArguments(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, path searchBM25Path, names bool, authored *int64, until time.Time) (arguments []any, matched *int64, err error) {
	arguments = searchBM25ReadArguments(parameters, engine, names)
	if !searchReadsConditionRows(engine.parts(), path, parameters.missingIndexes) {
		return arguments, authored, nil
	}
	found, err := parameters.conditionRows(ctx, tx, engine, path, authored, until)
	return append(arguments, found.kinds, found.items), cmp.Or(authored, found.matched), err
}

func readKeywordList(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, path searchBM25Path, statement string, names bool, until time.Time) (searchBM25Read, searchPick, error) {
	arguments, matched, err := keywordListArguments(ctx, tx, parameters, read.engine, path, names, read.matched, until)
	if err != nil {
		return searchBM25Read{path: read.path}, nil, err
	}
	read.matched = matched
	depths := parameters.keywordListDepths()
	counts := searchKeywordListCounts(parameters.Kinds.candidateKinds(), parameters.missingIndexes, path)
	counted, err := parameters.keywordListCounted(ctx, tx, read.engine, path, until)
	if err != nil {
		return searchBM25Read{path: read.path}, nil, err
	}
	if counted != "" {
		statement, depths = counted, searchKeywordListCountedDepths
		read.matched = new(int64(searchTotalCap + 1))
	}
	pick := func(ctx context.Context, tx pgx.Tx, statement string, arguments []any, without int) (searchBM25Read, error) {
		deeper := depths
		for {
			rows, err := tx.Query(ctx, statement, arguments...)
			if err != nil {
				return searchBM25Read{path: read.path}, err
			}
			answered, open, err := scanKeywordList(rows, read.engine)
			if err != nil {
				return searchBM25Read{path: read.path}, err
			}
			answered.path = read.path
			switch {
			case read.matched != nil:
				answered.matched = read.matched
			case counts && len(answered.ids) == 0:
				answered.matched = new(int64)
			}
			if !open {
				return answered, nil
			}
			if err := setSearchRemainingBound(ctx, tx, parameters, until, 0); err != nil {
				return searchBM25Read{path: read.path}, err
			}
			deeper = deeper.Deeper()
			statement, _ = parameters.keywordListRead(path, deeper, read.engine.parts(), without)
		}
	}
	again := func(ctx context.Context, tx pgx.Tx, dropped searchDropped) (searchBM25Read, error) {
		without := len(arguments)
		first, _ := parameters.keywordListRead(path, depths, read.engine.parts(), without)
		if counted != "" && !parameters.liveMean {
			first, _ = searchKeywordListReadSQL(parameters.projectScope(), searchSince, parameters.Kinds.candidateKinds(), parameters.missingIndexes, searchBM25Wide, depths, SearchWordsAlone, false, without)
		}
		return pick(ctx, tx, first, dropped.after(arguments), without)
	}
	answered, err := pick(ctx, tx, statement, arguments, 0)
	return answered, again, err
}

func scanKeywordList(rows pgx.Rows, engine searchEngine) (read searchBM25Read, open bool, err error) {
	defer rows.Close()
	read = searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		var deeper, loose bool
		if err := rows.Scan(&list, &kind, &id, &written, &deeper, &read.matched, &loose); err != nil {
			return searchBM25Read{}, false, err
		}
		open = open || deeper
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written, read.loose = append(read.written, written), append(read.loose, loose)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, false, err
	}
	return read, open, nil
}

func (p SearchParameters) keywordListRead(path searchBM25Path, depths SearchKeywordListDepths, parts SearchQueryParts, without int) (read string, names bool) {
	window := searchSince
	if p.Until != nil {
		window = searchUntil
	}
	depths.Looked = cmp.Or(p.lookedRows, depths.Looked)
	return searchKeywordListReadSQL(p.projectScope(), window, p.Kinds.candidateKinds(), p.missingIndexes, path, depths, parts, p.liveMean, without)
}

func searchPageCut(lists SearchKeywordLists) string {
	if lists == SearchOneKeywordList {
		return "pos <= $7 or list = " + store.QuoteLiteral(searchListKeyword)
	}
	return "pos <= $7"
}
