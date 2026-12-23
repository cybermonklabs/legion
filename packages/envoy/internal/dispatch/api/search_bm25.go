package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The keyword half of a search of the present ranks by BM25: bm25 indexes over search_items, every
// kind's item in one table, answer the query's best matches in score order through Block-Max WAND
// and stop at the depth the search reads, reading compressed postings rather than each match's
// tsvector, so a common word's tens of thousands of matches cost the search no more than a rare
// word's.
//
// What matches. A query that writes no operator matches an item that holds any of its words, and
// BM25 ranks the matches: an item scores higher for each word of the query it holds, most for a
// rare one, with nothing refused for missing a word. A query that writes an operator, a quoted
// phrase, an exclusion or an OR, matches what its own websearch_to_tsquery matches, which
// `search @@` tests on the candidates the index answers (searchEngine says how Postgres reads it).
//
// What a hit carries. keyword_top (searchBM25Top) is the bm25 read: each candidate's kind, id,
// written time and place, after every narrowing the search names (project, kinds, status, author,
// the date window, the conditions) and the reader's visibility, so a filtered search reads the
// best matches it keeps rather than a page of others with the rest struck out. The arms
// (searchBM25Legs) join those candidates to their own tables for the columns every search arm
// carries, in buildSearchKeywordLegs' column shape, so ranked, the page and its snippet read them
// as they read any arm.

// searchBM25Index is the bm25 index of every search_items row's text, and searchBM25NameIndex the
// partial one of every name, whose corpus statistics every candidate's score is on, so the scores
// of two kinds compare. The wide read (searchBM25Wide) scans searchBM25Index in score order, one
// scan a kind filtered to its kind, and takes each candidate's score from that scan
// (searchBM25BodyScan rescores the first searchBM25RescoreDepth); the narrow read
// (searchBM25Narrow) scans each kind's partial index and scores each candidate's text on
// searchBM25Index. The title list reads searchBM25NameIndex only by the Boolean scan of the few
// names that hold every word (searchBM25EveryWordNames).
// searchBM25CountIndex is the GIN index the capped count reads (searchBM25CountSQL) and the narrow
// read reads a condition's matches through first (searchBM25ConditionFirst), and
// searchBM25NewestIndex the btree index read by the body list of conditions alone
// (searchBM25NewestSQL). store.searchIndexes holds the statements; store.BuildSearchIndexes builds
// them after the migrations, before serving or in the background.
const (
	searchBM25Index       = "search_items_bm25"
	searchBM25NameIndex   = "search_items_name_bm25"
	searchBM25CountIndex  = "search_items_search"
	searchBM25NewestIndex = "search_items_kind_written_at"
)

// searchBM25KindIndex is the partial bm25 index of the text of one kind's items, which the body list
// reads for that kind, and searchBM25KindNameIndex the one of its names, which the title list reads
// (store's searchIndexes, search_items_bm25_<kind> and search_items_name_bm25_<kind>).
func searchBM25KindIndex(kind string) string     { return "search_items_bm25_" + kind }
func searchBM25KindNameIndex(kind string) string { return "search_items_name_bm25_" + kind }

// searchBM25Named is whether the title list reads a kind: an issue and a document have a name, and
// the other kinds' names are empty (store.searchItemSources).
func searchBM25Named(kind string) bool { return kind == "issue" || kind == "document" }

// The lists of a search of the present (displaymodel.SearchResult has no list; legs and fused read it):
// the body list ranks an item's text by BM25, the title list its name, and the meaning list its
// windows by cosine similarity. Fusion sums a hit's reciprocal place over the lists that hold it
// (searchBM25FusedSQL).
const (
	searchListKeyword = "keyword"
	searchListTitle   = "title"
)

// searchTotalCap is how many matches a search counts at most (contracts.SearchTotalCap says why).
// The answer says the count stopped there (displaymodel.SearchResponse.TotalCapped).
const searchTotalCap = contracts.SearchTotalCap

// searchBM25Params is where a statement binds what the bm25 read narrows by: the words it ranks by
// (words, searchEngine.ranked), the conditions an item must meet (must, searchEngine.conditions),
// q's three filters and the date window's end (status, author, since, until; until is 0 where the
// statement names no end), the acting credential (seen), and its viewer. A statement of the
// present also binds the read's answer after them (top): four arrays in the read's order, then
// whether the read is complete and whether it is the exact read (searchBM25Read); and after those
// the capped count's answer (count), which a statement that counts inside itself, read around the
// count's missing index, does not bind (searchBM25MatchCount).
type searchBM25Params struct {
	words, must, status, author, since, until, seen, viewer, top, count int
}

// searchBM25ParamsFor is the numbering of a statement whose opener binds its own four from base
// (searchQOpenerIn: own_keys at base, then status, author and updated_since, and updated_to fifth
// under searchUntil), the acting credential at seen, and the viewer immediately after it.
// The two snippet-origin parameters follow (searchOriginLateral), then the words, conditions,
// read's four arrays, whether it is complete and exact, and the count's answer
// (searchBM25StatementArguments).
func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, viewer: seen + 1, words: seen + 4, must: seen + 5, top: seen + 6, count: seen + 12}
	if window == searchUntil {
		p.until = base + 4
	}
	return p
}

// searchBM25ReadParams numbers the read's parameters: words, project, conditions, filters,
// optional window end, credential, viewer, and optionally the name query. The capped count's
// statement numbers its own as the read does, with no name query (searchBM25CountSQL).
func searchBM25ReadParams(window searchWindow) searchBM25Params {
	p := searchBM25Params{words: 1, must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == searchUntil {
		p.until, p.seen = 7, 8
	}
	p.viewer = p.seen + 1
	return p
}

// searchBM25Filters narrows each search_items row before a scan's limit or the count.
// Access and project scope are decided by the current owner (searchBM25OwnerFilter), whose
// access and deletion the worker can lag behind. The read's scans and the count test the row's own
// project label before these (searchBM25Label).
// The date window reads the issue itself, whose updated_at differs from the indexed created_at.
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
     and ($` + strconv.Itoa(p.must) + ` = '' or ` + store.SearchItemVector("s") + ` @@ $` + strconv.Itoa(p.must) + `::tsquery)
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
}

// searchBM25OwnerFilter tests the live item and its owner, including the session of a
// projectless ask or comment. Missing and deleted items cannot consume a rank or count; a
// document is deleted when its delete marked it (artifact_deletions), which keeps its rows.
// Each correlated probe ends in OFFSET 0 to hold it to the item-key lookup instead
// of letting the planner turn it into a whole-table hashed scan. A document the reading rule
// reads (document_search_current) is one with a chunk state or a document_search row, each
// probed by its key here: through the view's arms the planner may read every document's state.
//
// EXPLAIN (ANALYZE, BUFFERS) of the read and of the count, on a 701,617-row production-shaped copy
// of which 301,928 rows match "spec", on PostgreSQL 18.6 with compression off and JIT off as the
// pool sets it, compared this filter with an indexed project-label filter as the baseline (the
// label cannot replace the live-owner check). The ranges below are five warm runs, fastest first,
// in milliseconds, owner filter / label filter:
//
//	                      one project                 two projects
//	read "spec"           637.975–694.929 / 613.782–690.653   567.712–716.308 / 571.803–1057.018
//	read "dispatch"       734.427–861.799 / 646.902–684.691   696.862–1154.921 / 641.233–663.952
//	count "spec"           42.217–56.344 / 39.510–101.759      39.090–45.774 / 35.333–35.895
//	count "dispatch"       46.446–60.451 / 40.713–45.197       44.295–47.635 / 38.312–46.331
//
// The count was run as its standalone capped subquery. These compare plans, not isolated probe
// time; the read answered the same number of rows under each plan.
//
// The read measured scored every candidate from its text, as the read does now. Since then the
// document branch of this filter has gained its delete test (artifact_deletions), one probe by key
// for each document candidate, which was not measured.
func searchBM25OwnerFilter(projects searchProjectScope, viewer string) string {
	return `(case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)
	  when 'document' then exists (select from artifacts a
	    join projects p on p.key = a.project_key
	    where a.id = ` + store.CastableUUID("s.id") + ` and a.kind = 'doc'
	      and (exists (select from search_chunk_state st where st.kind = 'document' and st.id = s.id)
	        or exists (select from document_search d where d.artifact_id = a.id))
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

// searchBM25KindFilter keeps the rows of the kinds a search asks for, and nothing where it asks
// for every kind. kinds is the set the search leaves out (parseSearchKinds).
func searchBM25KindFilter(kinds searchKinds) string {
	if test := searchBM25KindTest(kinds); test != "" {
		return "\n     and " + test
	}
	return ""
}

// searchBM25KindTest is the test of a row's kind searchBM25KindFilter makes: none where the search
// asks for every kind, false where it asks for none.
func searchBM25KindTest(kinds searchKinds) string {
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
		return "false"
	}
	return "s.kind in (" + strings.Join(asked, ", ") + ")"
}

// searchBM25NameQuery is the optional name query after the viewer.
func searchBM25NameQuery(p searchBM25Params) string { return "$" + strconv.Itoa(p.viewer+1) }

// searchBM25ReadSQL is the bm25 read on path (searchBM25Path): the best matches of the words, after
// every narrowing the search names and the reader's visibility, in two lists, the body list and the
// title list, each in BM25 order across every kind. Each of its ordered scans is one subquery of
// one union, so a kind few of a common word's matches belong to keeps its own best
// contracts.SearchKindDepth matches rather than losing every place to another kind's: a body scan
// for each kind the search asks for (searchBM25BodyScan), which on the wide path reads the index
// over every kind filtered to the kind and on the narrow path the kind's own partial index
// (searchBM25KindIndex), and a title scan of its own name index for each of those that has a name
// (searchBM25KindNameIndex, searchBM25RankedTitleScan). Beside them one scan reads the few names of
// those kinds that hold every word, through the name index over every kind
// (searchBM25FewTitlesScan). Every candidate is scored on the indexes over every kind
// (searchBM25Index, searchBM25NameIndex), so the scores of two kinds compare, and both lists order
// on those scores. A kind's scan of its own index reads first the rows a query's condition meets,
// through the GIN index, and where they are at most cutoff they are the kind's body candidates in
// place of that scan's (searchBM25ConditionFirst).
//
// A candidate a wide body scan found carries that scan's score (bm25_get_current_score), which the
// index answers from its postings without reading the candidate's text (searchBM25BodyScan rescores
// the first searchBM25RescoreDepth). A narrow body scan's score is on its kind's own statistics, so
// the read scores each candidate it found, and each title-only candidate on either path, from its
// text with bm25_text_bm25query_score, the function the <@> operator calls, which pg_textsearch
// computes for a row outside an index scan from an index's statistics, reading that text by the
// candidate's ctid (searchBM25TextScore). Scoring a text reads and parses all of it, about 108 ns a
// character: it took 485 ms of a 500 ms read of `outbox latency` on the load test's seed. So the
// grouping of the candidates scores each one once, whichever lists hold it, and both lists read that
// score; the `offset 0` keeps the planner from copying the score into both lists' branches and
// scoring one candidate twice. The two scores of one candidate can differ: the index keeps a float4
// score, computed for an unspilled row from its exact document length, where the text score uses a
// fieldnorm-rounded length, exact only through 40 tokens (TestBM25FreshAndSpilledDocumentLengths).
// Names are short, and the title list scores them from their text on searchBM25NameIndex.
//
// While the all-kind index is missing, each body scan reads its kind's own index on either path and
// supplies that scan's score (bm25_get_current_score), on its own kind's statistics; a title-only
// candidate, and a kind's condition-first row (searchBM25ConditionFirst), is scored from its text on
// its kind's text index if that index exists, and has no text score otherwise. The list's other
// keys (written_at, kind, id) order equal scores.
//
// The body list holds the candidates the body scans found, by the score the read gives each
// (above). The title list holds every candidate whose name holds every word of the query, whichever
// scan found it, by its name's score and then its body score: such a name says what the query asks
// for, and an item whose name holds only some of the words has them in its text too, where the body
// list ranks them. Without that gate a long question's one word in a title took the title list's
// first place, which fusion weighs as the body list's first. Where many names score alike (every
// spec document is named spec), their body scores order them, so the best match among them leads
// the title list rather than whichever of them a title scan answered first; the title scans add the
// items whose names match and whose texts did not reach a body scan's depth. Each candidate meets
// the body list's own condition, its vector holding a word of the query, so both lists hold only
// items the count counts (searchBM25Totals): an issue's name splits its key ("srch 1042") where its
// vector does not, and a bare number then matched the name of an issue the count did not count. A
// query whose words hold no lexeme, stop words or none, and that writes conditions ("the -ferry")
// reads the newest items of each kind that meet its conditions as its body list instead, since BM25
// has no word of it to score by, each kind's through an index in that order (searchBM25NewestSQL). A
// query of neither reads nothing.
//
// Each scan holds only an item whose vector holds a lexeme of one of the words. The ordered index
// scan meets that by construction, and readBM25 holds the read to that plan
// (searchBM25ReadPlanSettings); the condition keeps the answer right on any other plan, where
// pg_textsearch 1.5.1 answers the rows that hold no word at score 0. It cost the index scan 3 ms of
// 7.5 ms on 74,500 items; filtering on the score instead cost 510 ms, since selecting the score
// scores each row again.
//
// It is a statement of its own, at the top level of its query, because pg_textsearch 1.5.1, the
// version Cloud SQL offers, takes its ranked top-k path only there or in a subquery of its FROM.
// The same ordered, limited scan over the same 74,500-item corpus took 5.4 ms as a statement or a
// subquery in its FROM, and 512 ms in a CTE, whether that CTE was materialized by its own word, by
// two references to it, or held the scan inside a further subquery. The read's CTEs hold the rows a
// query's condition meets (searchBM25ConditionCandidates, searchBM25ConditionFirst), which no ordered
// scan reads. The statement of the present that ranks the page is a chain of CTEs, so it takes this
// read's answer as four arrays (searchBM25Top). The query text is a constant in the read's text,
// since the read runs over pgx's simple protocol (searchBM25ReadArguments): bound as a parameter,
// the same read took 515 ms on each run.
//
// missing is the set of search indexes that are not built. A scan naming a missing bm25 index
// fails, and a list without its index may scan the whole table (the Search page,
// docs/site/src/content/docs/dispatch/server/search.md, gives the measured cost). The read uses
// only valid indexes: each kind's body scan needs the index it reads (searchBM25BodyScan), so its
// body list holds no item of a kind whose index that is missing; the title list needs all three
// name indexes, and the newest list needs the btree index. While the all-kind text index is
// missing, candidates are scored on their own kind's index, so scores across kinds compare less
// well, and while the GIN index is missing, no kind's scan reads the rows a condition meets first,
// and each kind's ordered scan answers alone, as it did before them
// (TestAConditionWithMoreMatchesThanTheCutoffReadsTheOrderedScan reads that read). A read the built
// indexes answer nothing of is "", and readBM25 runs no query. names says whether read binds the
// optional name-query argument, which the grouping's title select names wherever any scan runs. It
// depends on kinds, missing and path, and not on the project scope or the window, so the four forms
// of one path share it, and the two paths can differ: with a kind's own index missing, the wide read
// still scans that kind through the index over every kind and the narrow read does not, so a search
// of that kind alone has a scan on the wide path only (searchStatements.bm25ReadNames,
// TestTheWideReadAnswersAKindWhoseOwnIndexIsMissing).
//
// depths are the read's three depths, by name (searchBM25Depths): production passes
// searchBM25ProductionDepths, and a test copies it and changes the one it measures. The read's
// WITH holds the reads of the condition's rows, its only CTEs.
func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchBM25Depths) (read string, names bool) {
	read, names, _ = searchBM25Reads(projects, window, kinds, missing, path, depths, false)
	return read, names
}

// searchBM25CappedReadSQL is the bm25 read in its capped form, which a search by keywords runs
// where the exact read (searchBM25ReadSQL) ran past its bound (runKeywordSearch, readBM25). It
// differs only in its ordered scans: each body and title scan reads its kind's own index in score
// order to the slice the read binds, unfiltered, and only then tests those rows, keeping the first
// searchBM25CappedDepth (searchBM25CappedTitleDepth for a title scan) that pass
// (searchBM25CappedBodyScan, searchBM25CappedTitleScan). So what a scan reads is bounded by the
// slice, where the exact scan reads on until its depth passes its filters: through every match of
// the index for a reader few of them pass, and through every match of each word for a condition
// whose rows it did not read first (searchBM25ConditionFirst). Its body scans read as the narrow
// read's do, so it scores its candidates as that read does, and names says what it says of that
// read. sliced says the read binds the slice, after the viewer and the name query: it does wherever
// it holds an ordered scan.
func searchBM25CappedReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) (read string, names, sliced bool) {
	return searchBM25Reads(projects, window, kinds, missing, searchBM25Narrow, searchBM25Depths{}, true)
}

// searchBM25Reads writes the bm25 read on path in its exact form or, where capped, in its capped
// form, which reads each kind's own index on either path and reads no condition's rows first
// (searchBM25ReadSQL, searchBM25CappedReadSQL).
func searchBM25Reads(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchBM25Depths,
	capped bool) (read string, names, sliced bool) {
	titles := searchBM25ReadsTitles(missing)
	p := searchBM25ReadParams(window)
	filters, unkinded := searchBM25Filters(projects, kinds, p), searchBM25Filters(projects, 0, p)
	label := searchBM25Label(projects)
	numnode := `numnode(plainto_tsquery('english', $1)) > 0`
	anyWord := label + ` and ` + numnode + ` and ` + store.SearchItemVector("s") + ` @@ ` + searchBM25AnyWord("$1")
	nameQuery := searchBM25NameQuery(p)
	slice := searchParam(p.viewer + 1)
	if titles {
		slice = searchParam(p.viewer + 2)
	}
	cappedLabel := searchBM25CappedLabel(projects, p)
	few, ranked := searchBM25TitleTests(nameQuery)
	allKindMissing := missing.Has(searchBM25Index)
	var scans, named, scored, conditions []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		if capped {
			if !missing.Has(searchBM25KindIndex(kind)) {
				scored = append(scored, kind)
				scans = append(scans, searchBM25CappedBodyScan(kind, numnode, cappedLabel+filters, slice, allKindMissing))
			}
		} else if body, ok := searchBM25BodyScan(kind, anyWord, filters, path, missing, depths.rescore); ok {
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
			if capped {
				scans = append(scans, searchBM25CappedTitleScan(kind, anyWord, cappedLabel, filters, nameQuery, ranked, slice))
			} else {
				scans = append(scans, searchBM25RankedTitleScan(kind, anyWord, filters, nameQuery, ranked))
			}
		}
	}
	if len(named) > 0 {
		scans = append(scans, searchBM25FewTitlesScan(named, anyWord, unkinded, nameQuery, few))
	}
	var lists []string
	if len(scans) > 0 {
		// A candidate a body scan found carries the score that scan gives it
		// (searchBM25BodyScan). A title-only candidate, and a kind's condition-first row
		// (searchBM25ConditionFirst), is scored from its text on the index over every kind, or,
		// while that index is missing, on its kind's own index if that exists.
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
		return "", false, false
	}
	with := ""
	if len(conditions) > 0 {
		conditions = append([]string{searchBM25ConditionCandidates(searchParam(p.must), depths.candidates)}, conditions...)
		with = "with " + strings.Join(conditions, ",\n     ") + "\n"
	}
	return with + `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 order by list, first, second, written_at desc, kind, id`, titles && len(scans) > 0, capped && len(scans) > 0
}

// searchBM25Label is the test of a row's own project label each scan of the read, and the capped
// count (searchBM25Counted), makes before its owner probes (searchBM25OwnerFilter): the projects the
// scope names, or every row where the one-project form names none. A row of another project costs
// that scan no probe, and, for one project, only one comparison of its label (on the wide path,
// after the one of its kind, searchBM25BodyScan): it is written `(...) is true` because Postgres
// takes a bare `project_key = 'X'` as an equivalence class and adds it back after a scan's other
// tests, behind the test of the row's vector, which reads the vector, where written so it stays
// where it is. The label is the owner's project when the item was written and nothing moves an item
// or its owner afterwards (the code-rule analyzer searchlabel holds the Go code to that, and
// TestNoMigrationOrScriptMovesASearchItemToAnotherProject the migrations and scripts), so it drops
// no row the owner tests keep (TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithout,
// TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout);
// docs/site/src/content/docs/dispatch/server/search.md holds why pg_textsearch 1.5.1 makes this
// matter for the read, and the production measurements of the read and of the count.
func searchBM25Label(projects searchProjectScope) string {
	return "(" + projects.of("s.project_key") + ") is true"
}

// searchBM25ReadsTitles requires all three name indexes for the title list: the scans read each
// kind's index, while scores and the few-name scan read the index over every name.
func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(searchBM25NameIndex) && !missing.Has(searchBM25KindNameIndex("issue")) && !missing.Has(searchBM25KindNameIndex("document"))
}

// searchBM25Path is how the read finds each kind's body candidates and scores them, chosen for a
// search by what narrows it: the items its projects hold, its filters, its query's conditions and
// its viewer (searchBM25PathFor). pg_textsearch 1.5.1 tests every narrowing of a search on the rows
// an index scan hands back, after the scan, and a scan re-drives deeper until enough rows pass: so
// its cost follows the postings of the query's words it walks, not the rows a search keeps. On
// production on 2026-12-17
// (dispatch://INFRA-8556/artifact/bm25-read-label-first-v40-3-0-production-txt) the paths read:
//
//	                                   before     wide      narrow    project items
//	'Spec Legion' in INFRA             2,770 ms   653 ms    2,915 ms  467,337
//	'stack request' in AHXV6           5,335 ms   16,352    2,468     44,546
//	'stack request' in JASON           15,189 ms  22,921    3,798     537
//
// where before is the read with no label test, each kind on its own index. These are single reads
// of one run; searchBM25WideShare's ranges come from another run of more searches.
type searchBM25Path int

const (
	// searchBM25Wide reads each kind's best matches through the index over every kind, filtered
	// to the kind, and takes each candidate's score from that scan (bm25_get_current_score;
	// searchBM25BodyScan rescores the first searchBM25RescoreDepth): the scores of every kind are
	// on one corpus's statistics, so they compare, and each kind's candidates are its best on the
	// scan's score. A search whose one strong narrowing is its projects, and whose projects are
	// every project or hold at least searchBM25WideShare of search_items, reads this way
	// (searchBM25PathFor): its narrowing passes most rows the scan hands back.
	searchBM25Wide searchBM25Path = iota
	// searchBM25Narrow reads each kind's best matches through the kind's own index, whose scan
	// walks only that kind's postings, and scores each candidate from its text on the index over
	// every kind, or, while that index is missing, takes the scan's score on its kind's own
	// statistics (searchBM25BodyScan). A search of projects holding less than searchBM25WideShare,
	// every search narrowed by more than its projects, and every search while the index over every
	// kind is missing reads this way.
	searchBM25Narrow
	// searchBM25Paths is how many paths there are.
	searchBM25Paths
)

// String is the path's name as a search's record names it (searchStep.Path): wide or narrow.
func (p searchBM25Path) String() string {
	switch p {
	case searchBM25Wide:
		return "wide"
	case searchBM25Narrow:
		return "narrow"
	}
	return ""
}

// searchBM25WideShare is the least share of search_items a search's projects must hold for the
// wide path. On production the wide read was faster than the narrow one, and as exact, for
// projects of 9.2% of the items and more, and several times slower for one of 4.4%; no project
// between was measured, and 8% keeps a margin above 4.4%.
// docs/site/src/content/docs/dispatch/server/search.md holds the measurement.
const searchBM25WideShare = 0.08

// searchBM25ProjectShares is the share of search_items each of the projects $1 names holds, read
// from the statistics Postgres keeps of search_items.project_key (pg_stats' most common values and
// their frequencies), which ANALYZE and autovacuum refresh: one read of the catalog, with no scan
// of search_items. They are the statistics of the table 'search_items'::regclass names, the one the
// read's own `from search_items` resolves to, whatever schema current_schema() is
// (TestTheProjectShareIsReadForTheSearchItemsTheReadNames). A project too small to be among those
// values, or a table with no statistics yet, reads as no share.
const searchBM25ProjectShares = `select coalesce(sum(m.frequency), 0)::float8
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
  join pg_stats s on s.schemaname = n.nspname and s.tablename = c.relname and s.attname = 'project_key'
 cross join lateral unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(project, frequency)
 where c.oid = 'search_items'::regclass
   and m.project = any($1::text[])`

// searchBM25RescoreDepth is how many of each kind's first candidates a wide body scan scores again
// from their text (searchBM25BodyScan): pg_textsearch 1.5.1 can drop a term from the index's score
// of a query of several words after a segment merge, and the score of the text reads every term.
// 20 is the decision of dispatch://INFRA-8556/comment/9ba0feaa-9b9d-450e-bab9-ff3890b18977;
// docs/site/src/content/docs/dispatch/server/search.md holds the measurement and what a repack of
// search_items changes.
const searchBM25RescoreDepth = 20

// searchBM25ConditionCutoff is the most rows of a kind a query's condition may meet for the read to
// answer those rows in place of the kind's ordered scan (searchBM25ConditionFirst): at most that
// many, and the read scores each from its text; more, and the ordered scan answers, as before. It
// was chosen from per-query times of two reads measured apart on production on 2026-12-17, over the
// 94 operator queries real callers wrote from 14:00 to 15:00Z
// (dispatch://INFRA-8556/artifact/infra8556-cond-part1-production-txt, the first of six parts;
// second runs): each query taken at the ordered scans' time past a cut-off and at an unlimited
// condition-first read's below it, cut-offs from 100 to 200 gave the same projection, 60 a worse
// 90th percentile, and reading every match whatever its count took a median of 75 s for the four
// queries a kind of which 1,000 rows or more met. The read as it ships is measured at
// searchBM25ConditionCandidateLimit. It is contracts.SearchKindDepth, the most rows a kind's
// ordered scan answers, so a kind whose matches are within it answers the rows its ordered scan
// answers once it has read them all.
const searchBM25ConditionCutoff = contracts.SearchKindDepth

// searchBM25ConditionCandidateLimit is the most rows a query's condition's words may meet for the
// read's kinds to read their condition-first rows (searchBM25ConditionGate); more, and each kind
// reads its ordered scan, as before. Reading a condition's rows costs about what its candidates
// cost, and the ordered scans do not, while counting them through the words function costs little
// (searchConditionWordsFunction). On production on 2026-12-18, over the 11 searches whose words more
// than 5,000 rows held (second runs; the words at 16 MB of
// dispatch://INFRA-8556/artifact/infra8556-words2-production-txt beside the rest of the read of
// dispatch://INFRA-8556/artifact/infra8556-func-production-txt), at 100,000 the nine of 5,217 to
// 77,737 candidates read 0.15 to 7.26 s faster than the ordered scans, and the two whose words
// about 200,000 rows held, which still read the ordered scans, 0.23 and 0.24 s slower; at 50,000
// the one of 77,737 read 0.18 s slower and none faster.
const searchBM25ConditionCandidateLimit = 100000

// searchBM25Depths are the bm25 read's three depths (searchBM25ReadSQL), named so that no caller
// passes one in another's place: rescore, the rows of each wide body scan scored from their text
// (searchBM25BodyScan); cutoff, the most rows of a kind a query's condition may meet for the read to
// answer them in place of the kind's ordered scan (searchBM25ConditionFirst); and candidates, the most
// rows the condition's words may meet for any kind to read its rows that way
// (searchBM25ConditionCandidates). TestTheReadsTheServerBuildsHoldEachDepthWhereItBelongs holds the
// server's reads to them.
type searchBM25Depths struct {
	rescore, cutoff, candidates int
}

// searchBM25ProductionDepths are the depths every read the server runs takes.
var searchBM25ProductionDepths = searchBM25Depths{
	rescore:    searchBM25RescoreDepth,
	cutoff:     searchBM25ConditionCutoff,
	candidates: searchBM25ConditionCandidateLimit,
}

// searchBM25BodyScan is kind's body scan on path, and whether one runs. On the wide path, with the
// index over every kind built, it is the ordered scan of that index, rescored to the depth rescore
// (searchBM25RescoredScan). Otherwise it is the ordered scan of the kind's own index: on the narrow
// path its candidates are scored later from their text, and while the index over every kind is
// missing, on either path, they take that scan's score, on the kind's own statistics. A scan whose
// index is missing does not run, and its kind has no body candidates. A scan of the index over every
// kind tests the row's kind first, written `(s.kind = 'X') is true` for the reason searchBM25Label
// is written so, and a row of another kind, most of what a rare kind's scan reads, costs it one
// comparison (TestTheWideReadTestsEachRowsKindFirst); a scan of a kind's own index writes the bare
// `s.kind = 'X'`, the partial index's predicate, which the planner must find in the query to read
// that index (searchBM25ReadSQL says why each scan stays a subquery of a FROM).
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

// searchBM25ReadsKindIndex is whether a body scan on path reads its kind's own bm25 index
// (searchBM25BodyScan): on the narrow path, and on either while the index over every kind is
// missing.
func searchBM25ReadsKindIndex(path searchBM25Path, missing store.SearchIndexSet) bool {
	return path == searchBM25Narrow || missing.Has(searchBM25Index)
}

// searchBM25ConditionFirst is kind's ordered scan of its own bm25 index, ordered
// (searchBM25BodyScan), read condition-first: condition is the definition of the CTE
// condition_<kind>, which the read's WITH holds, and scan the two branches of the read's union that
// take ordered's place. pg_textsearch 1.5.1 tests a query's condition on the rows a scan hands back,
// after the scan, and drives the scan deeper until enough pass, so a condition few rows meet made a
// kind's ordered scan walk most of the kind's postings of the query's words (the Search page,
// docs/site/src/content/docs/dispatch/server/search.md, holds the measurement).
//
// The CTE is kind's rows that pass every test ordered makes of a row, the any-word test with the
// project label (anyWord) and filters (searchBM25Filters: the owner and access tests, the status,
// author and date filters, the query's conditions, bound at must, and the visibility test), to one
// past depths.cutoff, so a row its reader may not read neither takes a place nor counts. It reads
// them by ctid from the condition's candidates, which every kind shares
// (searchBM25ConditionCandidates), and reads nothing where the query writes no condition or its
// candidates are more than depths.candidates (searchBM25ConditionGate). It tests its kind written
// `(s.kind = 'X') is true`, and filters holds none of the kinds the search asks for
// (searchBM25Filters of no kinds), so no btree index of the kind competes with the read by ctid.
//
// The first branch answers those rows where the gate passes and they are at most depths.cutoff, each
// scored later from its text (its score is null): on the index over every kind, as the narrow read
// scores every candidate, or, while that index is missing, on its kind's own index
// (searchBM25KindScore), where an ordered scan's row keeps that index's score. The second answers
// ordered, as it ran before, otherwise. Each branch's test reads counts and no
// column, so Postgres runs it once, before its branch, and runs the branch only where it passes;
// ordered stays a subquery whose Limit is directly over its index scan, the node pg_textsearch
// reads its top-k from (its planner hook's tp_attach_seed_hints). A query that writes no condition
// reads ordered alone: its conditions are a literal in the read's text (searchBM25ReadArguments), so
// where Postgres plans the read each test of them is a constant, which leaves the CTEs reading
// nothing and drops the first branch and the second's test
// (TestASearchWithNoConditionRunsTheReadBefore).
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

// searchBM25ConditionCandidatesName is the CTE of a read's condition candidates
// (searchBM25ConditionCandidates).
const searchBM25ConditionCandidatesName = "condition_candidates"

// searchBM25ConditionCandidates is the definition of the CTE of a read's condition candidates: the
// kind and ctid of every row of search_items that holds the words of the query's condition, bound
// at must, as the condition joins them, a phrase's words joined by AND
// (searchBM25ConditionWordsQuery), to one past limit, of every kind, project and reader. Every
// kind's condition-first rows read theirs from it by ctid (searchBM25CandidatesOf), so the condition
// is read through the GIN index once (TestTheKindsReadTheConditionOnce); a first form whose kinds
// each read it ran a phrase's heap recheck once a kind (the Search page holds that form's
// measurement).
//
// Its count is the read's cost gate (searchBM25ConditionGate). The words' candidates bound every
// kind's rows the condition meets, and AND, unlike a phrase, needs no heap recheck of a row the GIN
// index holds exactly, so the candidates cost one GIN read and one heap fetch each, and stop at one
// past limit however many rows hold the words; the Search page holds the gate's time on
// production. A condition that negates (`!`) has no such bound (searchBM25ConditionBounded), and
// for it the function is never called.
//
// The candidates are of every project and reader, so the gate counts rows its reader may not read,
// as INFRA-6722 spec v17's R5 lets the keyword statistics do; they feed the gate and never the
// answer (TestAnUnreadableMatchCountsTowardTheGateAndIsNeverAnswered).
//
// The words are read by searchConditionWordsFunction over the arms of every row's form
// (searchItemsWordsArms), whose own settings make each GIN read a bitmap scan with an exact bitmap
// however many rows hold them (TestTheConditionWordsAreReadThroughTheGINIndexHoweverManyRowsHoldThem),
// and whose budget, searchConditionWordsBudget, bounds the count's time.
func searchBM25ConditionCandidates(must string, limit int) string {
	return fmt.Sprintf(`%[1]s as materialized (
  select w.kind, w.item from public.%[2]s(%[7]s, %[4]s, %[5]d, %[6]s) w
   where %[3]s)`, searchBM25ConditionCandidatesName, searchConditionWordsFunction, searchBM25ConditionBounded(must),
		searchBM25ConditionWordsQuery(must), limit+1, searchConditionWordsBudgetLiteral, store.QuoteLiteral(searchItemsWordsArms))
}

// searchConditionWordsBudget is how long the words function counts a condition's words before it
// stops and marks the count incomplete, so that the read takes its ordered scans
// (searchBM25ConditionGate). The count reads one heap page for each page that holds a matching row.
// Warm, the 11 searches of the words read (dispatch://INFRA-8556/artifact/infra8556-words2-production-txt)
// took 9 to 148 ms to count to 100,001 rows; cold, at the 0.687 ms a read of storage that
// LINUX-2878 measured for production, their 4,862 to 53,570 pages would take 3.3 to 36.8 s, past
// the keyword half's 4.5 s. So a cold count adds at most the budget, and a little more for the 256
// rows between two checks, before the ordered scans the read took before the count; a warm count
// stays well inside it, so the budget changes no warm answer
// (TestAWordsCountPastItsBudgetReadsTheOrderedScans).
const searchConditionWordsBudget = 500 * time.Millisecond

// searchConditionWordsBudgetLiteral is searchConditionWordsBudget as the read's text holds it.
var searchConditionWordsBudgetLiteral = searchConditionWordsBudgetOf(searchConditionWordsBudget)

// searchConditionWordsBudgetOf is budget as the read's text writes a words count's budget.
func searchConditionWordsBudgetOf(budget time.Duration) string {
	return fmt.Sprintf(`'%d milliseconds'::interval`, budget.Milliseconds())
}

// searchConditionWordsFunction is the function that reads a condition's words: the kind and ctid
// of the first rows of search_items whose vector meets a tsquery, to a count, by the statement of
// the arms it is given (migration 20261223061500_search_items_vector, which reads the arms of every
// row's form, where 20261218151056_search_condition_words, which the release before calls, reads
// search_items_search alone). PostgreSQL never inlines a function that sets a setting, so it plans
// the function's statement on its own, under the function's settings, and restores them when it
// returns (TestTheWordsFunctionsSettingsHoldForItsStatementAlone). Those settings turn sequential
// scans off and bitmap scans on, against the read's, so each arm reads its GIN index; under the
// read's, a sequential scan and a bitmap scan each count one disabled node, and the planner chose
// the sequential scan where many rows hold the words, which tests each row's stored vector: 0.80 s
// to count 50,001 rows of a search on production on 2026-12-18. And they hold work_mem at 16 MB,
// which keeps the bitmap exact: at the server's 4 MB the bitmap of such a search went lossy, and
// its recheck tested the stored vectors anyway (0.72 s for the same count), where at 16 MB the
// count took 86-109 ms. PostgreSQL 18 keeps a bitmap exact while its estimate of 64 bytes a heap
// page fits work_mem, so 16 MB keeps about 262,000 pages exact; search_items had 155,902
// (dispatch://INFRA-8556/artifact/infra8556-words2-production-txt). The bitmap itself takes about 12
// MiB at that size and about 36 MiB at most, and the function's result about 4.7 MB at 100,001 rows
// (the Search page).
const searchConditionWordsFunction = "search_items_words"

// searchBM25ConditionWordsQuery is the tsquery of the words of the query's condition, bound at
// must, with each phrase's words joined by AND: `'a' <-> 'b'` and `'a' <2> 'b'` read as
// `'a' & 'b'`. A row that meets the condition holds its words, so it meets this query.
func searchBM25ConditionWordsQuery(must string) string {
	return `regexp_replace(` + must + `, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery`
}

// searchBM25CandidatesOf is the test that reads a row of kind from the condition's candidates by
// its ctid (searchBM25ConditionCandidates).
func searchBM25CandidatesOf(kind string) string {
	return `s.ctid = any(array(select c.item from ` + searchBM25ConditionCandidatesName + ` c where c.kind = ` +
		store.QuoteLiteral(kind) + `))`
}

// searchBM25ConditionGate is the test that lets the read's kinds read their condition-first rows:
// the query's condition, bound at must, is one its words bound (searchBM25ConditionBounded), and its
// candidates are at most limit and complete (searchBM25ConditionCandidates): a count the words
// function stopped at its budget ends in a row with no kind, which count(kind) leaves out.
func searchBM25ConditionGate(must string, limit int) string {
	return fmt.Sprintf(`%[1]s and (select count(*) <= %[3]d and count(*) = count(c.kind) from %[2]s c)`,
		searchBM25ConditionBounded(must), searchBM25ConditionCandidatesName, limit)
}

// searchBM25ConditionBounded is the test that the query writes a condition, bound at must, whose
// words bound the rows it meets: one that negates nothing (`!`), since a negated word need not be in
// a row the condition meets. The words scan reads nothing (searchBM25ConditionCandidates) and the
// gate fails (searchBM25ConditionGate) where it does not hold; both take it from here, since were
// the gate to let through a condition the words scan refused, it would count no candidates, pass and
// answer each kind's empty condition-first rows (TestAConditionThatNegatesReadsTheOrderedScans). It
// tests must, a literal in the read's text, first, so Postgres folds it where it plans the read.
func searchBM25ConditionBounded(must string) string {
	return fmt.Sprintf(`%[1]s <> '' and strpos(%[1]s, '!') = 0`, must)
}

// searchBM25RescoredScan is scan, a wide body scan that selects each row's text after its score,
// with its first depth rows in the scan's order, ties ordered as the list orders them (written_at
// desc, id), scored from the text the scan's own row holds on searchBM25Index (the text score the
// read gives a narrow scan's candidates), every other row keeping the scan's score, and the rows
// ordered by those scores: the form measured on production (searchBM25RescoreDepth).
func searchBM25RescoredScan(scan string, depth int) string {
	return fmt.Sprintf(`(select c.kind, c.id, c.written_at, c.item, c.name, c.body, c.score
   from (select b.kind, b.id, b.written_at, b.item, b.name, b.body,
                case when row_number() over (order by b.score, b.written_at desc, b.id) <= %[2]d
                     then %[3]s else b.score end as score
           from (%[1]s) b) c
  order by c.score, c.written_at desc, c.id
  limit %[4]d)`, scan, depth, searchBM25TextScoreOf("b.text", searchBM25Index), contracts.SearchKindDepth)
}

// searchBM25KindScore scores a title-only candidate, and a kind's condition-first row
// (searchBM25ConditionFirst), on its own built kind index when the all-kind index is missing. If
// its kind's body index is absent, it has no text score, and the title list
// orders it after candidates with the same name score and a text score. Each kind's index has its
// own corpus statistics, so scores across kinds compare less well than on the all-kind index.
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

// searchBM25TextScore computes a score from text and index statistics. It reads c.item and $1
// from its caller, and names the text lookup candidate_text for the read's plan tests.
func searchBM25TextScore(index string) string {
	return searchBM25TextScoreOf(`(select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item)`, index)
}

// searchBM25TextScoreOf is the score of text, an SQL expression, on index's statistics for the
// read's query ($1).
func searchBM25TextScoreOf(text, index string) string {
	return `bm25_text_bm25query_score(` + text + `, to_bm25query($1, ` + store.QuoteLiteral(index) + `))`
}

// searchBM25RankedTitleScan is the ordered title scan of kind. The title scans of a read
// (searchBM25ReadSQL) answer, for each kind with a name the search asks for, the kind's items whose
// names hold every word of the query (nameQuery, as a name writes it) and that meet every condition
// of a body scan (anyWord, filters): the best contracts.SearchKindDepth of them by the kind's name
// index. Each such kind has this scan, and beside them the read holds one scan of the few names
// that hold every word (searchBM25FewTitlesScan); it runs the one or the others, by how many names
// hold every word (searchBM25TitleTests, whose ranked test this scan is gated on).
//
// This scan answers the names that hold any of the words in score order, and the table holds back,
// row by row, each name that lacks one, reading the row and its vector first. Where fewer of the
// kind's names hold every word than the depth it keeps, it reads every name that holds any of them,
// and so all of a common word's: for `write the spec for legion` on production's shape, 25,907
// document names to answer 3, which took 11.8 s with the table out of memory and 238 ms in it. So
// it runs only where more names hold every word than that depth, and then stops at the depth, or
// where the query's name holds more lexemes than a Boolean scan answers.
// pg_textsearch 1.5.1 refuses a scan that both filters by a Boolean query and orders by the score,
// and so the few names come from a Boolean scan of their own.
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

// The capped read's scans (searchBM25CappedReadSQL): each reads searchBM25CappedSlice rows of its
// kind's index in score order, and more where a search by keywords deepens it (deepenBM25Read), and
// keeps the first searchBM25CappedDepth that pass its tests, or searchBM25CappedTitleDepth for a
// title scan. Measured on the recipe's sealed fixture as the read and the page statement after it
// with every cache emptied, a slice of 100 and a depth of 20 kept every one of 70 searches, by five
// readers and of every kind of query, within 3.62 s, where a slice of 150 took a phrase of two
// common words to 4.57 s and a depth of 50 the agent's common words to 4.5-4.8 s: the slice sets the
// cost of a reader few rows pass, and the depth that of a reader most rows pass, in whose read the
// depth ends each scan first. They cost ranking for that reader: its page kept on average 0.76 of
// the exact read's first ten, and of a common word's as few as 1.
const (
	searchBM25CappedSlice      = 100
	searchBM25CappedDepth      = 20
	searchBM25CappedTitleDepth = 20
)

// searchBM25CappedBodyScan is kind's body scan in the capped read: the slice it binds of the kind's
// index, in score order and unfiltered, as an ordered, limited subquery of its FROM, which takes
// pg_textsearch's ranked top-k path as the exact scan does (searchBM25ReadSQL); then tests, which
// the read writes as the project label (searchBM25CappedLabel) before the filters, on those rows
// alone, keeping the first searchBM25CappedDepth that pass. It holds no test of any word on the
// item's vector: each row the index answers holds a word of the query in its text, and the test
// read each row's vector, most of them out of line, for 1,981 of the 7,325 pages a common word's
// read took cold on the fixture. So a row whose text holds a word its vector lacks takes a place,
// as one item did in the title list of `vyon` there. kindScore carries each row's score on the
// kind's own index, which a read whose index over every kind is missing scores candidates by; any
// other capped read scores its candidates from their text, as the narrow read does.
func searchBM25CappedBodyScan(kind, numnode, tests, slice string, kindScore bool) string {
	inner, score := "", "null::float8"
	if kindScore {
		inner, score = ", bm25_get_current_score() as slice_score", "s.slice_score"
	}
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.slice_item as item, s.name, true as body, %[6]s as score
   from (select s.*, s.ctid as slice_item%[5]s
           from search_items s
          where s.kind = %[1]s and %[2]s
          order by s.text <@> to_bm25query($1, %[3]s)
          limit %[4]s) s
  where %[7]s
  limit %[8]d)`, store.QuoteLiteral(kind), numnode, store.QuoteLiteral(searchBM25KindIndex(kind)), slice, inner, score, tests,
		searchBM25CappedDepth)
}

// searchBM25CappedTitleScan is kind's ranked title scan (searchBM25RankedTitleScan) in the capped
// read: the slice of the kind's name index in score order, unfiltered, then the scan's tests, the
// project label (searchBM25CappedLabel) before the filters, keeping the first
// searchBM25CappedTitleDepth. It keeps the test of a word on the item's vector, which a title scan
// needs: without it the title lists grew by names whose vectors hold none of the words ('boeb'
// from 84 titles to 138 on the recipe's fixture).
func searchBM25CappedTitleScan(kind, anyWord, label, filters, nameQuery, ranked, slice string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.slice_item as item, s.name, false as body, null::float8 as score
   from (select s.*, s.ctid as slice_item
           from search_items s
          where s.kind = %[1]s and s.name <> ''
            and %[3]s
          order by s.name <@> to_bm25query(%[5]s, %[6]s)
          limit %[7]s) s
  where %[2]s and %[8]s%[4]s
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)
  limit %[9]d)`, store.QuoteLiteral(kind), anyWord, ranked, filters, nameQuery,
		store.QuoteLiteral(searchBM25KindNameIndex(kind)), slice, label, searchBM25CappedTitleDepth)
}

// searchBM25CappedLabel is the test of a capped scan's row by its indexed project label
// (search_items.project_key): the exact read's test of it (searchBM25Label), then that the label is
// of no project, whose rows the owner test decides, or of a project the reader may read. It reads
// the row the scan holds, so a row it refuses costs no read of its owner; the owner test after it
// still decides every row it passes, since access and deletion are the owner's (searchBM25Filters).
// It cut the cold read of a common word by a reader of two projects 3 to 4 times on the recipe's
// fixture.
func searchBM25CappedLabel(projects searchProjectScope, p searchBM25Params) string {
	return searchBM25Label(projects) + " and " +
		searchPlanNeutral(`(s.project_key is null or `+access.ProjectClause("s.project_key", searchParam(p.viewer))+`)`)
}

// searchBM25FewTitlesScan is the title scan of the kinds named, the kinds with a name the search
// asks for, that runs where at most contracts.SearchKindDepth names of any kind hold every word of
// the query (searchBM25TitleTests, whose few test this scan is gated on). It reads them through a
// Boolean scan of the name index over every kind (searchBM25NameIndex, pg_textsearch's `@@`),
// which reads its postings and nothing of a name that lacks a word, and then each of those rows by
// its ctid. They are the rows the ordered scans answer then: each kind's names that hold every word
// are as few, and an ordered scan answers fewer rows than its limit only once it has read every
// name that holds a word, so it answers every one of them that meets its conditions. Their order is
// the grouping's to set, as for every scan's rows.
//
// It reads the rows by ctid, and leaves the planner no other way to read them: a condition the
// btree indexes on kind can serve lets the planner read every item of the asked kinds through
// them, as it did on a test's few thousand items, and a scan of a kind's own name index competes
// with such a read too. So filters holds no kinds (searchBM25Filters of no kinds), and where the
// search leaves out a kind with a name, the kinds named are tested as `(s.kind in (...)) is true`,
// which no index serves. Where it asks for every kind with a name, there is no kind to test, since
// only those kinds' items have a name (store.searchItemSources), and the read of a search that
// names no kind carries no kind filter, as every statement of such a search carries none
// (TestSearchKindFilterIsLiteralSQLThatBindsNothing).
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

// searchBM25NamedKinds is how many of searchIndexedKinds have a name (searchBM25Named).
var searchBM25NamedKinds = func() int {
	named := 0
	for _, kind := range searchIndexedKinds {
		if searchBM25Named(kind) {
			named++
		}
	}
	return named
}()

// searchBM25TitleTests are the two tests that choose the title scans: few gates the scan of the
// few names (searchBM25FewTitlesScan) and ranked the ordered scans (searchBM25RankedTitleScan), on
// whether the names of any kind that hold every word of the query, counted to one past
// contracts.SearchKindDepth (searchBM25EveryWordNames), are at most that depth (few), or more
// (ranked). The count holds no narrowing of the search, so it is at least the number of rows any
// title scan can answer; a search narrowed to fewer such names than the depth may still take the
// ordered scans, and answers as they do. A query whose name holds no lexeme passes neither test,
// and its title list is empty, as the name test of every scan leaves it. One whose name holds more
// lexemes than a Boolean scan answers takes the ordered scans (searchBM25BooleanOperands). The
// case keeps the count from running in either: it would read every name to find that none holds
// an empty query, and every row of the table where the Boolean scan cannot answer.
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

// searchBM25BooleanOperands is how many term operands a Boolean scan of a bm25 index answers in
// pg_textsearch 1.5.1 (TP_BOOLEAN_MAX_EXACT_OPERANDS): its planner prices a scan of more as
// infinite, and the scan refuses them. A name's query is an AND of its lexemes
// (plainto_tsquery), of 2n - 1 nodes for n of them, so the test reads its number from numnode.
const searchBM25BooleanOperands = 64

// searchBM25EveryWordNames selects column (nothing where it is empty) of the names of any kind
// that hold every word of the query, as a name writes it, to one past contracts.SearchKindDepth:
// a Boolean scan of the name index over every kind, which indexes the name concatenated with the
// empty string, so the test writes that expression. `@@` parses a name with
// default_text_search_config, which searchBM25ReadPlanSettings sets to english, the configuration
// of every bm25 index.
func searchBM25EveryWordNames(nameQuery, column string) string {
	return fmt.Sprintf(`select %[1]s from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', %[2]s)
                limit %[3]d`, column, nameQuery, contracts.SearchKindDepth+1)
}

// searchBM25NewestSQL is the body list of a query of conditions alone (searchBM25ReadSQL): for
// each kind the search asks for (kinds is the set it leaves out), that kind's newest
// contracts.SearchKindDepth items that meet the conditions and every narrowing of filters, newest
// first and then by id, each kind one subquery of the read's union, none of them a post a delete
// has marked (searchBM25OwnerFilter). Each reads search_items_kind_written_at (store's
// searchIndexes), whose order within a kind is that order, and stops at its limit, so the
// conditions and the reader's visibility are tested on the items the index answers until the
// kind's depth is met, not on every item that meets the conditions. Each tests the row's project
// label (label, searchBM25Label) first, as every scan of the read does.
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

// searchBM25Top is the keyword_top CTE of a statement of the present: the bm25 read's answer
// (searchBM25ReadSQL), bound as four arrays in its order, each candidate's list, kind, id and
// written time. r is each candidate's place in its own list, negated, so that a higher r is a better
// match, as every arm's r reads: the place is all that fusion reads of a keyword list
// (searchBM25FusedSQL), and ranked orders each kind of each list by it. keyword_read says whether
// the read holds every match and whether it is the exact read (searchBM25Read), which the keyword
// statement's count reads (searchBM25KeywordTotals); a meaning statement binds both and reads
// neither.
func searchBM25Top(p searchBM25Params) string {
	return fmt.Sprintf(`keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($%[1]d::text[], $%[2]d::text[], $%[3]d::text[], $%[4]d::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
keyword_read as (select $%[5]d::boolean as complete, $%[6]d::boolean as exact),
`, p.top, p.top+1, p.top+2, p.top+3, p.top+4, p.top+5)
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
func searchBM25Legs(projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys))
  union all
  select 'issue', ` + store.QuoteLiteral(searchListKeyword) + `, i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = ` + store.QuoteLiteral(searchListKeyword) + ` and b.kind = 'issue' and b.id = i.key), 0)
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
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
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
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
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message})
}

// searchBM25FusedSQL is the one score a search of the present ranks every hit by: reciprocal rank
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
// An issue stands above a matching document of its own: the
// issue's text holds its spec's (store.searchItemSources), so the two match the same words, and
// BM25 weighs the longer issue text below its document. An issue that is a hit scores at least a
// hair (searchIssueAboveItsDocument) above the best of its own documents that are hits; a hit of
// any other kind keeps its score.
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
`, searchOwnKeyLead, searchIssueAboveItsDocument)

// searchIssueAboveItsDocument is how far an issue's score stands above the best of its own
// matching documents: smaller than any difference two places in one list make (1/60 - 1/61 is
// about 2.7e-4 at the top, 1/(60+600) - 1/(60+601) about 2.3e-6 at the deepest place a list
// reaches), so the lift orders the issue and its documents and reorders no other hit.
const searchIssueAboveItsDocument = 1e-9

// searchBM25Totals is the totals CTE of a meaning statement of the present
// (displaymodel.SearchResponse.Total; the keyword statement counts by searchBM25KeywordTotals):
// the items whose search_items row the capped count keeps (searchBM25Counted), counted to
// searchTotalCap and capped past it, plus each fused hit with no row that matches the words and
// meets the query's conditions (searchBM25Unmatched). The count is a statement of its own
// (searchBM25CountSQL), which countBM25 runs in the same transaction before this statement and
// which says why, and this statement binds its answer (searchBM25MatchCount). While the GIN index
// the count reads is missing (missing holds searchBM25CountIndex, as while it builds after a
// deploy), no count statement runs and the statement counts inside itself instead: the same
// predicate, the label first, tested on the fused hits alone, by key, rather than scan
// search_items for every match, which reads no bitmap.
// A keyword hit passed those filters in the read, and a named-key hit passed the same tests in its
// arm's narrowing (searchRowFilters), access test and visibility test. A meaning hit of any kind but
// an issue can meet the conditions and fail the filters: for such a kind the filters' date window
// tests search_items.written_at, the date the search items worker last wrote
// (store.searchItemSources: a comment's, an ask's and a message's coalesce(edited_at, created_at), a
// document's document_search created_at), while the kind's meaning arm tests the live column, so
// with a date window such a hit written since the worker wrote its row can fall in neither part, and
// the total, in either form of the count, leaves it out. Only an issue's window reads the live row
// in both.
// The statement's project parameter is named by q (searchQOpenerIn), since no arm the read feeds
// names it (searchBM25Legs), and the count that named it is a statement of its own: a statement of
// a kind with no named-key arm still binds every parameter it is sent.
func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	return `counted as (select ` + searchBM25MatchCount(projects, kinds, p, missing) + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(searchTotalCap) + `) + ` + searchBM25Unmatched(p) + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(searchTotalCap) + ` as capped
),
`
}

// searchBM25MatchCount is the count of the matches searchBM25Totals describes, to one past
// searchTotalCap: the capped count's answer, which the statement binds (p.count, countBM25), or,
// while the count's GIN index is missing, the fused hits' rows that searchBM25Counted keeps, by key.
func searchBM25MatchCount(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	if missing.Has(searchBM25CountIndex) {
		return `(select count(*) from fused f
    where exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + searchBM25Counted(projects, kinds, p) + `))`
	}
	return searchParam(p.count) + `::bigint`
}

// searchBM25CountOf counts the rows of rows, a from item named s, that pass filtered, to one past
// searchTotalCap.
func searchBM25CountOf(rows, filtered string) string {
	return `(select count(*) from (select 1 from ` + rows + `
   where ` + filtered + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched)`
}

// searchBM25Unmatched counts the fused hits a count of the matches leaves out (searchBM25Totals,
// searchBM25KeywordTotals): each with no search_items row that matches the words and meets the
// query's conditions. A hit a row of the bm25 read holds (a keyword or title row of legs that no
// named key put there, searchBM25Legs) has a row that meets: each candidate of the read matched the
// words and met the conditions on this transaction's snapshot (searchBM25ReadSQL), so only the
// other hits read their row. The first `offset 0` keeps the planner from probing search_items
// first: with both tests in one WHERE it read the row of every fused hit, 998 of them and 4,145
// pages on the recipe's fixture cold, where with the fence the count reads 1,229. The second keeps
// each remaining hit's test a probe of search_items by its key: without it, the generic plan
// flattens the test into an anti join over every row that matches the words, a cost that grows
// with the matches rather than with the hits.
func searchBM25Unmatched(p searchBM25Params) string {
	must := searchParam(p.must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or ` + store.SearchItemVector("s") + ` @@ ` + must + `::tsquery)`
	return `(select count(*) from (select f.kind, f.id from fused f
    where not exists (select from legs l where l.kind = f.kind and l.id = f.id and not l.own
                        and l.list in (` + store.QuoteLiteral(searchListKeyword) + `, ` + store.QuoteLiteral(searchListTitle) + `))
   offset 0) f
  where not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + meets + `
                    offset 0))`
}

// searchBM25KeywordTotals is the totals CTE of the keyword statement of the present
// (searchBM25QueryBody), which a search by keywords alone answers by, and every search whose meaning
// half did not run or ran out falls back to (displaymodel.SearchResponse.Total). Its count counts
// only rows that searchBM25Counted keeps, the row's own project label first, read in the
// transaction's one snapshot: so it holds no item hidden from the reader, whom a count of such items
// would tell they exist, and every write the page shows. What it counts depends on the read
// (countBM25, searchBM25KeywordCount):
//
//   - After an exact read that is not complete, the matches' count (searchBM25CountSQL), exact to
//     searchTotalCap and marked past it. A count its bound ends falls back to the capped read
//     (runKeywordSearch).
//   - After a complete read, which holds every match, the rows of its own candidates
//     (searchBM25OwnCountSQL), exact.
//   - After the capped read, which a search reads only where the exact one ran out, the rows of
//     its own candidates too, always marked as a lower bound, since that read stops at its slice
//     and leaves the matches past it.
//
// A lower bound is marked as a count past searchTotalCap is (capped: total_capped), so the answer
// says more may match. The hits a count of the matches leaves out are added as searchBM25Totals adds
// them (searchBM25Unmatched).
func searchBM25KeywordTotals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	limit := strconv.Itoa(searchTotalCap)
	return `counted as (select ` + searchBM25KeywordCount(projects, kinds, p, missing) + ` as matched),
totals as (
  select least((select matched from counted), ` + limit + `) + ` + searchBM25Unmatched(p) + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + limit + ` or not (select r.exact from keyword_read r) as capped
),
`
}

// searchBM25KeywordCount is the keyword statement's count (searchBM25KeywordTotals): the answer of
// the count statement countBM25 ran after the read, which the statement binds (p.count), the
// matches' count after an exact read that is not complete and the count of the read's own
// candidates after any other. While the count's GIN index is missing no count statement runs, and
// the statement counts inside itself, in one count that tests each row once: the rows, by key, of
// the fused hits after an exact read that is not complete (keyword_read), as searchBM25MatchCount
// counts them, and of the read's own candidates after any other, that searchBM25Counted keeps. The
// test of keyword_read is a constant of the statement, so the arm the read does not choose reads no
// row.
func searchBM25KeywordCount(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	if !missing.Has(searchBM25CountIndex) {
		return searchParam(p.count) + `::bigint`
	}
	const everyMatch = `(select r.exact and not r.complete from keyword_read r)`
	keys := `(s.kind, s.id) in (select f.kind, f.id from fused f where ` + everyMatch + `
                       union all
                       select t.kind, t.id from keyword_top t where not ` + everyMatch + `)`
	return searchBM25CountOf("search_items s", keys+` and `+searchBM25Counted(projects, kinds, p))
}

// searchBM25MatchQuery is the tsquery a search of the present counts its matches by: any of the
// words it ranks by (p.words), or, for a query whose words hold no lexeme, the conditions it writes
// (p.must); null, which matches nothing, for a query of neither. It reads no column, so an index of
// a vector reads it as one value.
func searchBM25MatchQuery(p searchBM25Params) string {
	words, must := searchParam(p.words), searchParam(p.must)
	return `(case when numnode(plainto_tsquery('english', ` + words + `)) > 0 then ` + searchBM25AnyWord(words) + `
          else nullif(` + must + `, '')::tsquery end)`
}

// searchBM25Matches tests a search_items row s, read by its key, against searchBM25MatchQuery, on
// the vector its row is read by (store.SearchItemVector).
func searchBM25Matches(p searchBM25Params) string {
	return store.SearchItemVector("s") + ` @@ ` + searchBM25MatchQuery(p)
}

// searchBM25Counted keeps the search_items rows s, read by their keys, that every count of a
// statement of the present counts: searchBM25CountedBy with the match by key (searchBM25Matches).
func searchBM25Counted(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return searchBM25CountedBy(projects, kinds, p, searchBM25Matches(p))
}

// searchBM25CountedBy keeps the search_items rows s that match by matched: the row's own project
// label first (searchBM25Label), then matched, then searchBM25Filters. The count's GIN arms answer
// the words in every project, so a row of another project that holds a word still reaches the
// count, and costs it one comparison rather than the owner probes and the visibility test.
//
// The kinds are tested `(...) is true`, as the label is, so Postgres proves from them no partial
// index's predicate: a count of some kinds reads the GIN arms the count of every kind reads
// (searchItemArms), beside the table's key for the kinds.
func searchBM25CountedBy(projects searchProjectScope, kinds searchKinds, p searchBM25Params, matched string) string {
	return searchBM25Label(projects) + ` and ` + matched + searchBM25CountedAfter(projects, kinds, p)
}

// searchBM25CountedAfter is what searchBM25CountedBy tests of a row after its match: the filters,
// then the kinds.
func searchBM25CountedAfter(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	after := searchBM25Filters(projects, 0, p)
	if test := searchBM25KindTest(kinds); test != "" {
		after += "\n     and (" + test + ") is true"
	}
	return after
}

// searchBM25CountSQL is the capped count of a search of the present, a statement of its own: the
// search_items rows whose vector matches searchBM25MatchQuery by the arms that read it through an
// index (searchItemArms), each kept as searchBM25CountedBy keeps it with its arm's match, counted
// to one past searchTotalCap across the arms, so its answer says whether the count stopped at the
// cap (searchBM25MatchCount). The statement texts number its parameters as the read numbers its
// own (searchBM25ReadParams, searchStatements.build), and countBM25 runs it, bound to the read's
// values (searchBM25CountArguments).
func searchBM25CountSQL(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return `select count(*) from (` + searchItemArms("1", searchBM25MatchQuery(p), searchBM25Label(projects)+` and `,
		searchBM25CountedAfter(projects, kinds, p)) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched`
}

// searchBM25OwnCountSQL is the count of the bm25 read's own candidates, a statement of its own: the
// search_items rows of the candidates' keys that searchBM25Counted keeps, counted to one past
// searchTotalCap. It numbers its parameters as the count statement does (searchBM25ReadParams), and
// binds the read's candidate kinds and ids after the viewer, in the read's order, as two arrays
// (countBM25). It reads each candidate's row by the table's key, so it reads no other match's row,
// and tests each as the matches' count does.
func searchBM25OwnCountSQL(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return `select count(*) from (select 1 from search_items s
   where (s.kind, s.id) in (select * from unnest(` + searchParam(p.viewer+1) + `::text[], ` + searchParam(p.viewer+2) + `::text[]))
     and ` + searchBM25Counted(projects, kinds, p) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched`
}

// countBM25 runs the count a statement of the present binds in tx, after the search's bm25 read, and
// answers read with the count's answer on it (matched), which the page statement binds
// (searchBM25StatementArguments). Where the statement after it counts every match (everyMatch: a
// meaning statement, and a keyword statement after an exact read that is not complete), it is the
// capped count of the matches (searchBM25CountSQL); after any other read, which only a keyword
// statement follows, it is the count of the read's own candidates (searchBM25OwnCountSQL). The
// count is a statement of its own so that the capped count alone reads at a work_mem of its own:
// for a search that names a project or several, it runs between searchCountWorkMem and
// searchCountWorkMemReset, so its bitmap of the GIN index stays exact and nothing after it in the
// transaction runs at that size. A search of every project counts at the server's default, and the
// count of the read's own candidates, which reads by key, at the default too. The settings and the
// count go in one batch, one round trip.
//
// The count runs to the end of the search's bound, as every long statement of the transaction does:
// the batch opens with searchStatementLeft, so no round trip falls between that setting and the
// count, and the page statement after it sets its own (queryWithin). The count reads the snapshot
// the read and the page statement read (beginSearchScan).
//
// While the count's GIN index is missing the page statement counts inside itself and binds no count:
// countBM25 runs nothing and answers read as it came.
func countBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, read searchBM25Read, everyMatch bool) (searchBM25Read, error) {
	statement := parameters.bm25Count()
	if statement == "" {
		return read, nil
	}
	arguments := searchBM25CountArguments(parameters, read.engine)
	var scan []string
	if everyMatch {
		scan = parameters.countScan()
	} else {
		statement = parameters.bm25Own()
		arguments = append(arguments, read.kinds, read.ids)
	}
	batch := &pgx.Batch{}
	store.QueueExec(batch, "bound the capped count to what is left of its transaction's bound", searchStatementLeft)
	for _, setting := range scan {
		store.QueueExec(batch, "set the capped count's settings", setting)
	}
	var matched int64
	batch.Queue(statement, arguments...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&matched)
	})
	if len(scan) > 0 {
		store.QueueExec(batch, "set the capped count's work_mem back", searchCountWorkMemReset)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return searchBM25Read{}, err
	}
	read.matched = &matched
	return read, nil
}

// searchBM25QueryBody is a keyword statement of the present after its q: keyword_top, the bm25
// read's answer, kinds over the BM25 legs, each kind's best $7 of each list, fused by rank
// (searchBM25FusedSQL), one row a hit (legs_unique: a hit the body and title lists both hold has a
// row in each), the count (searchBM25KeywordTotals) and the page.
func searchBM25QueryBody(projects searchProjectScope, window searchWindow, kinds searchKinds, exclude string, p searchBM25Params,
	missing store.SearchIndexSet) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25KeywordTotals(projects, kinds, p, missing) +
		searchPageAndTailReading("legs_unique", searchPresentTexts, "", p.seen)
}

// searchBM25LegsUnique is one row of legs for each hit, whatever lists hold it: the row that names
// a window where one list found the hit at its window, since only that row knows which blocks the
// hit covers, and otherwise the row the hit's best place gave. Every list's row of a hit carries the
// same owner and text location, read from the same item.
const searchBM25LegsUnique = `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
`

// searchBM25MeaningPage is a meaning statement of the present after its meaning arms' CTEs:
// keyword_top, kinds over the BM25 legs and the meaning arms, each kind's best $7 of each list
// with the own-window rows of its keyword candidates of the kinds the present leaves out of its
// meaning arms (searchOwnWindowLegs), fused by rank, one row a hit (legs_unique, the meaning
// hit's window where one list found it at its window), the capped count and the page, with the
// search indexes missing not built (searchBM25Totals).
//
// A meaning hit meets the conditions the query writes, as a keyword hit does (searchBM25Filters):
// its item matches the query's own websearch_to_tsquery (searchEngine.conditions), tested on the
// item's vector in search_items before the hit takes a place in its list, so a hit the conditions
// leave out takes no place a hit that meets them would have had. The test reads one search_items
// row by its key for each meaning candidate, and only for a query that writes an operator.
func searchBM25MeaningPage(projects searchProjectScope, window searchWindow, kinds, meaningKinds searchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	var arms strings.Builder
	arms.WriteString(searchBM25Legs(projects, window, kinds))
	for index, kind := range searchIndexedKinds {
		if meaningKinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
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
                    and ` + store.SearchItemVector("s") + ` @@ ` + must + `::tsquery)
),
` + searchOwnWindowLegs(kinds, p.seen) + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPageAndTailReading("legs_unique", searchPresentTexts, "", p.seen)
}

// searchWebsearchText is the query ($1) as search gives it to websearch_to_tsquery: each word
// outside the person's double quotes that is an or not written OR, in capitals, is put in double
// quotes of its own, so it is a word. websearch_to_tsquery reads an or in any case as its OR
// operator where it stands after a word, a closing quote or one of its operator marks ( ) ! & | <,
// and before something that is not part of a word (a letter, a digit, a dash or an underscore), so
// a sentence such as `a layer on top of it or something` or `in a day or two` asked for either half
// of it rather than for its words. In quotes a lone or is a phrase of a stop word, which the english
// configuration drops, so the query reads as it would without it; OR keeps its meaning, as in a web
// search.
//
// A word that begins with or and goes on past such a mark - an address, a host or a path such as
// `or@theorem.dev`, `or.example.com` or `or/x` - is quoted whole, up to the white space, quote or
// operator mark where websearch_to_tsquery ends a word, so it reads as Postgres reads it unquoted,
// one word. Quoting the or alone would make it `"or".example.com`, which asks for example.com. An or
// stands outside the person's quotes where an even number of double quotes stands before it, since
// websearch_to_tsquery opens and closes a phrase at each; the or inside `"x or y"` is the phrase's
// own and stays. It is one regexp_replace, which is immutable as websearch_to_tsquery is, so a plan
// made for the bound query still folds the tsquery to a constant.
const searchWebsearchText = `regexp_replace($1, '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')`

// searchEngineReadingSQL is Postgres's own reading of a query ($1), the one reading search takes of
// its operators (searchReading reads none): websearch_to_tsquery's tsquery of the query as
// searchWebsearchText gives it, and whether the query writes an operator. It does where the person
// writes a double quote, websearch_to_tsquery's phrase mark, which it reads in $1, so the quotes
// searchWebsearchText adds write none, and where its tsquery differs from the AND of each of its
// words read alone as phraseto_tsquery reads it, as an exclusion and an OR make it differ. A word is
// a run between ASCII white space, the only space websearch_to_tsquery splits at (a full-width or
// an em space is inside a word to it), and between its operator marks ( ) ! & | <, where it splits
// a word into words side by side that phraseto_tsquery would read as a phrase: `v72(b)` and `f(x)`
// are plain words, as they are to Postgres, and `f(-x)` still excludes x. websearch_to_tsquery
// splits a word at a colon too (`foo:bar` is 'foo' & 'bar'), which this check does not follow, so a
// colon word, a URL with its scheme among them, still reads as an operator, as it did before: a
// split at the colon must come with a rewrite that quotes a URL as one word on both sides of this
// comparison, or it would turn a URL into a phrase operator in place of plain words. A word alone
// that Postgres reads as a phrase of its parts - a hyphenated word, an issue key, a date, a
// snake_case or dotted name - is the same in both, so `search_items fill` and `INFRA-8556 bm25`
// are plain words, which match any of their words, and only the quote tells `"search_items"`, the
// phrase search items, from `search_items`. Its columns are searchEngine's: the text BM25 ranks by,
// the conditions, the operator forms the tsquery holds, and the tsquery's nodes (numnode), which
// runSearch reads for a query of no lexeme rather than parse the query in a statement of its own.
//
// The text BM25 ranks a query of operators by is the query's own tokens, as Postgres's English
// parser splits them (ts_debug), each once, in the query's order, that its positive part holds:
// querytree, the tsquery without its negated parts, contains the token's own plainto_tsquery
// (tsquery's @>, which compares lexemes and nothing of the tsquery's text, so the 3 of a phrase
// distance `<3>` is no lexeme of it), and querytree answers T where nothing but negated parts is
// left (`the -ferry`). The tokens go rather than the lexemes because the English stemmer is not
// idempotent (agreed is agre, and agre is agr; university is univers, and univers is univ), and
// both to_bm25query and plainto_tsquery stem what they are given; and they are the parser's tokens,
// not a split of the text, so a token it keeps whole (node.js, 1.5.1, search.go, an address) keeps
// the lexeme the query's tsquery holds.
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

// searchEngine is a query as Postgres reads it (searchEngineReadingSQL). A query that writes no
// operator matches an item that holds any of its analysed words, ranked by BM25 over its own text
// (ranked is the query). A query that writes one matches the items its websearch_to_tsquery
// matches (conditions), ranked by BM25 over its own tokens whose lexemes are its positive part's
// (ranked), so an excluded word ranks nothing; one with no positive part (`the -ferry`) ranks by
// nothing, and its body list is the newest items that meet the conditions. phrase, or and exclude
// are the operator forms the tsquery holds, which the answer names (query.operators). nodes is
// numnode of the query's websearch_to_tsquery: 0 where the query holds no lexeme, which a search
// of the present answers with no hit (runSearch). A query of operators whose conditions no item
// meets is read again as its words alone (searchEngine.broadened, readBM25).
//
// websearch_to_tsquery joins the words and phrases written side by side with AND and those on
// either side of an OR with OR, so `alpha "beta gamma"` asks for alpha and the phrase, `alpha beta
// -gamma` for both words without gamma, and `alpha OR beta gamma` for alpha, or beta and gamma
// together. This is Postgres's documented reading, not a rule of this package's, but for the one
// rule searchWebsearchText adds: only OR in capitals is the operator, and an or is a word.
type searchEngine struct {
	ranked, conditions  string
	phrase, or, exclude bool
	nodes               int
}

// broadened is e with its conditions left out: the words it ranks by, its positive part's, read as
// a query of plain words reads them, so an item that holds any of them matches, and no phrase, OR
// or exclusion holds any item back. An excluded word is no word it ranks by. ok is false where e
// writes no condition, since it would read the same again, and where it ranks by no word (`the
// -ferry`), since it would then read nothing.
func (e searchEngine) broadened() (broadened searchEngine, ok bool) {
	if e.conditions == "" || e.ranked == "" {
		return e, false
	}
	e.conditions = ""
	return e, true
}

// searchQuerier reads the query on the pool for searchAnswer or runSearch, or on a test
// transaction when a test calls readBM25 or a runner directly.
type searchQuerier interface {
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

// readSearchEngine answers Postgres's reading of q (searchEngineReadingSQL).
func readSearchEngine(ctx context.Context, querier searchQuerier, q string) (searchEngine, error) {
	var engine searchEngine
	if err := querier.QueryRow(ctx, searchEngineReadingSQL, q).Scan(&engine.ranked, &engine.conditions, &engine.phrase, &engine.or, &engine.exclude, &engine.nodes); err != nil {
		return searchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine, nil
}

// operators names the operator forms the query was read as using, in the order the bar shows them,
// each the contract's own word for it so the string Dispatch writes and the string the bar compares
// against cannot drift apart.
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

// searchBM25AnyWord is the tsquery of an item that holds any analysed word of text: plainto_tsquery
// ANDs the words it reads and writes only &, so its text with each & an | is their OR.
func searchBM25AnyWord(text string) string {
	return `replace(plainto_tsquery('english', ` + text + `)::text, ' & ', ' | ')::tsquery`
}

// searchBM25Read is the bm25 read's answer: each candidate's list, kind, id and written time, in the
// read's order (searchBM25ReadSQL), which a statement of the present binds as four arrays, the
// query's reading (readSearchEngine), whose ranked words and conditions the statement binds too,
// and the path the read took. matched is the capped count's answer (countBM25), which the statement
// binds after the arrays and the read's two marks; it is nil where the statement counts inside
// itself. broadened is whether the candidates are the broadened read's (readBM25), whose engine is
// then the query's reading broadened (searchEngine.broadened), so the count and the page statement
// read the query as the candidates were read, and whose path is then the second read's.
type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
	// complete says the read holds every item that matches, so that a count of its own items is
	// the search's total (runExactBM25Read, searchBM25KeywordTotals), and exact that it is the
	// exact read, after which the keyword statement counts the matches' rows where its own
	// candidates do not count them exactly; after any other read the count is a lower bound.
	complete, exact, broadened bool
	matched                    *int64
	// path is the name of the path the exact read took (searchBM25Path.String), which the search's
	// record names on its bm25_read step (searchStepClock.finishBM25), and "" where the read failed
	// before it chose one or is the capped read, which takes no path.
	path string
}

// reachesDepth reports whether some kind's body list holds depth rows, so that its scan may have
// stopped short of matches past them.
func (r searchBM25Read) reachesDepth(depth int) bool {
	var rows [len(searchIndexedKinds)]int
	for i, list := range r.lists {
		if list != searchListKeyword {
			continue
		}
		if kind := slices.Index(searchIndexedKinds[:], r.kinds[i]); kind >= 0 {
			if rows[kind]++; rows[kind] >= depth {
				return true
			}
		}
	}
	return false
}

// hits is how many items the read holds, each once whatever lists hold it.
func (r searchBM25Read) hits() int {
	items := make(map[[2]string]struct{}, len(r.ids))
	for i, id := range r.ids {
		items[[2]string{r.kinds[i], id}] = struct{}{}
	}
	return len(items)
}

// searchBM25CountArguments binds the capped count's arguments (searchBM25CountSQL), which the count
// numbers as the read numbers its own (searchBM25ReadParams): the words, the project, the
// conditions, q's three filters, the date window's end where the search names one, the credential
// and the viewer.
func searchBM25CountArguments(parameters searchParameters, engine searchEngine) []any {
	return append(searchBM25FilterArguments(parameters, engine), refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
}

// searchBM25FilterArguments are the arguments the read and the count bind before the credential and
// the viewer: the ranked words, the project, the conditions, the status, the author and the window.
func searchBM25FilterArguments(parameters searchParameters, engine searchEngine) []any {
	arguments := []any{engine.ranked, parameters.projectArgument(), engine.conditions, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	return arguments
}

// searchBM25ReadArguments binds the read's arguments: the count's (searchBM25CountArguments), and,
// when names is true, the name query. Name words use store.SearchNameWords so SRCH-1042, node.js
// and words split by an em space are normalized alike on both sides.
// pgx's simple protocol writes the words into the SQL text, making the query constant for
// pg_textsearch's ranked scan, and rejects an unused argument, so the name is bound only when the
// read uses it. Its quoting requires standard_conforming_strings on. It writes []byte as a bytea
// literal, so the credential and the viewer JSON are passed as strings.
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

// searchBM25CappedReadArguments is searchBM25ReadArguments for the capped read, with the slice its
// scans read after the name query, where sliced says its text binds one (searchBM25CappedReadSQL).
func searchBM25CappedReadArguments(parameters searchParameters, engine searchEngine, names, sliced bool, slice int) []any {
	arguments := searchBM25ReadArguments(parameters, engine, names)
	if sliced {
		arguments = append(arguments, slice)
	}
	return arguments
}

// readBM25 runs the exact bm25 read for parameters in tx, the transaction its statement then runs
// in, so both read one snapshot's search_items, on the path searchBM25PathFor chooses once it has
// the query's reading (searchBM25ReadSQL). It answers the read's path beside its candidates
// (searchBM25Read.path), also where the read fails after it chose the path, so a search's record
// names the path of a read that failed. The read runs to the end of the transaction's bound, or
// of the keyword half's where its opener's bound is longer (searchReadScan, searchReadLeft), so
// the read and the statements after it together run within the one bound a search has, as a single
// statement did, and end inside the transaction's own bound (searchTransactionMargin); each of
// those statements sets what is left of it before it runs (queryWithin). A read that used all of
// it leaves the statement 1 ms (searchStatementLeft), which Postgres ends as it ends any statement
// past its bound (searchStatementEnded). The caller applies searchBM25ReadPlanSettings when it
// opens the transaction.
//
// A read of a query that writes conditions (a phrase, an OR, an exclusion) that answers no
// candidate of any kind is run once more, as the query's words read alone (searchEngine.broadened,
// readBM25Broadened), and where that second read finds candidates its answer says so
// (searchBM25Read.broadened): websearch_to_tsquery requires every word written beside an operator,
// so a paragraph that quotes a phrase no item holds, or that holds one word no item holds beside a
// dash's exclusion, otherwise answers nothing at all. It drops the exclusions too, since pasted
// text writes dashes that are no exclusion (a list's bullets, a command's flags), and an excluded
// word is no word it ranks by. A query that writes no condition, and one whose conditions any
// candidate meets, runs the one read; a query that ranks by no word (`the -ferry`) is not run
// again, since its words would read nothing, and neither is a read that ran no statement. The
// second read takes half of what the first left of the bound, deadline, so the statements after it
// keep the other half however it ends.
func readBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, deadline time.Time) (searchBM25Read, error) {
	engine, err := searchEngineOf(ctx, tx, parameters)
	if err != nil {
		return searchBM25Read{}, err
	}
	read, ran, err := runExactBM25Read(ctx, tx, parameters, engine, searchReadLeft)
	if err != nil {
		return searchBM25Read{path: read.path}, err
	}
	if broadened, ok := engine.broadened(); ok && ran && len(read.ids) == 0 {
		if read, err = readBM25Broadened(ctx, tx, parameters, broadened, read, time.Until(deadline)/2); err != nil {
			return read, err
		}
	}
	return read, endBM25Read(ctx, tx)
}

// readCappedBM25 is readBM25 in the capped form, whatever the query writes, deepened where its
// hits fill less than the page (deepenBM25Read): the read of a search by keywords whose exact read
// ran past its bound (runKeywordSearch).
func readCappedBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, deadline time.Time) (searchBM25Read, error) {
	engine, err := searchEngineOf(ctx, tx, parameters)
	if err != nil {
		return searchBM25Read{}, err
	}
	read, err := runCappedBM25Read(ctx, tx, parameters, engine, searchBM25CappedSlice)
	if err == nil {
		read, err = deepenBM25Read(ctx, tx, parameters, engine, read, deadline)
	}
	if err != nil {
		return searchBM25Read{}, err
	}
	return read, endBM25Read(ctx, tx)
}

// searchEngineOf is the reading of parameters' query that it carries, or where it carries none, as
// when a test calls a runner or readBM25 directly, the reading read in tx: production reads it in
// searchAnswer or runSearch before opening the transaction.
func searchEngineOf(ctx context.Context, tx pgx.Tx, parameters searchParameters) (searchEngine, error) {
	if parameters.engine != nil {
		return *parameters.engine, nil
	}
	return readSearchEngine(ctx, tx, parameters.text)
}

// endBM25Read undoes the read's plan settings, even where no built index answers any list and the
// read ran no query (TestEmptyBM25ReadRestoresPlanSettings), and in the same message bounds what
// runs next to what is left of the transaction's bound (searchStatementLeft): the description of
// a count its connection has not described (countBM25, queryWithin).
func endBM25Read(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, searchBM25ReadPlanReset+"; "+searchStatementLeft)
	return err
}

// searchBM25BroadenedSavepoint is the savepoint readBM25Broadened opens around the second read and
// releases on both paths it answers by, so the search's transaction holds no subtransaction then.
const searchBM25BroadenedSavepoint = "search_broadened_read"

// searchBroadenedReadEndedLine is the warning readBM25Broadened writes where Postgres ended the
// second read at its bound and the search answered the first read's answer: the search's record
// shows that answer as an ordinary empty read, so this line is what counts how often the half the
// second read is given is too little. It names the record, the search's key and the timeout the
// read had, never the query's words.
const searchBroadenedReadEndedLine = "dispatch search: broadened read ended at its bound"

// readBM25Broadened runs the second read of readBM25: the exact read of parameters in tx with the
// query read as broadened reads it, on the path searchBM25PathFor chooses for that reading (it
// writes no condition, so it may read wide), under bound, inside a savepoint. It answers the second
// read's candidates, broadened and naming its path, where it found any, and first, the first read's
// empty answer, where it found none, so an operator query whose words no item holds answers as it
// did with no second read. A second read that Postgres ends at bound, while the search's own
// context still runs, would abort the transaction and with it the answer the first read gave: the
// read rolls back to the savepoint instead, writes searchBroadenedReadEndedLine and answers first,
// so the search answers what it would have with no second read rather than 503 SEARCH_TIMEOUT. The
// savepoint is released on both paths; any other failure is the search's, whose transaction its
// caller rolls back. The statement timeout set inside the savepoint goes with it on the rollback,
// and readBM25 bounds what runs after the read in either case (endBM25Read).
func readBM25Broadened(ctx context.Context, tx pgx.Tx, parameters searchParameters, broadened searchEngine, first searchBM25Read, bound time.Duration) (searchBM25Read, error) {
	if _, err := tx.Exec(ctx, "savepoint "+searchBM25BroadenedSavepoint); err != nil {
		return searchBM25Read{path: first.path}, err
	}
	read, _, err := runExactBM25Read(ctx, tx, parameters, broadened, store.StatementTimeoutSetting(bound))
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

// runExactBM25Read runs parameters' form of the exact read (searchBM25ReadSQL) on the path
// searchBM25PathFor chooses, under left (searchReadLeft, or the broadened read's own bound), which
// it names on its answer, and on the empty answer of a read that failed after the choice, and
// answers whether a statement ran: a path the built indexes answer nothing of runs none. Its
// answer is complete where every search index is built and no kind's body list reached the depth
// its scan stops at, so each scan read every match of its index that passed its filters.
func runExactBM25Read(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine, left string) (searchBM25Read, bool, error) {
	path, err := searchBM25PathFor(ctx, tx, parameters, engine)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	statement, names := parameters.bm25Read(path)
	if statement == "" {
		return searchBM25Read{engine: engine, path: path.String()}, false, nil
	}
	var read searchBM25Read
	if err := queryWithin(ctx, tx, left, func(rows pgx.Rows) (err error) {
		read, err = scanBM25Read(rows, engine)
		return err
	}, statement, searchBM25ReadArguments(parameters, engine, names)...); err != nil {
		return searchBM25Read{path: path.String()}, true, err
	}
	read.path = path.String()
	read.complete = !read.reachesDepth(contracts.SearchKindDepth) && !searchBM25ReadsAround(parameters.kinds.candidateKinds(), parameters.missingIndexes)
	read.exact = true
	return read, true, nil
}

// searchBM25ReadsAround reports whether a search index the bm25 read of kinds lists its candidates
// from is missing (missing): a text index of a kind it asks for, a name index, or the index the
// newest list reads. The count's own GIN index is none of them, nor is the index over every kind's
// text, which scores the candidates and finds none.
func searchBM25ReadsAround(kinds searchKinds, missing store.SearchIndexSet) bool {
	if missing.Has(searchBM25NewestIndex) || !searchBM25ReadsTitles(missing) {
		return true
	}
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 && missing.Has(searchBM25KindIndex(kind)) {
			return true
		}
	}
	return false
}

// runCappedBM25Read runs parameters' form of the capped read (searchBM25CappedReadSQL) over slice
// rows of each kind's index. Its answer is never complete: a scan that read its whole slice may
// leave matches past it.
func runCappedBM25Read(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine, slice int) (searchBM25Read, error) {
	statements := parameters.statements()
	statement := statements.bm25Capped
	switch several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil; {
	case several && until:
		statement = statements.bm25CappedSeveralUntil
	case several:
		statement = statements.bm25CappedSeveral
	case until:
		statement = statements.bm25CappedUntil
	}
	if statement == "" {
		return searchBM25Read{engine: engine}, nil
	}
	var read searchBM25Read
	err := queryWithin(ctx, tx, searchReadLeft, func(rows pgx.Rows) (err error) {
		read, err = scanBM25Read(rows, engine)
		return err
	}, statement, searchBM25CappedReadArguments(parameters, engine, statements.bm25CappedNames, statements.bm25CappedSliced, slice)...)
	return read, err
}

// deepenBM25Read reads the capped read again, each time over twice the slice of each kind's index,
// while its hits fill less than the page the search asks for, as they do for a reader few rows of a
// slice pass: a search of a small project, a reader of few projects, a phrase. Each read reads as
// many rows of each index as every read before it did, and the first that adds no hit ends it, as
// does the rest of the bound, of which the page statement after it keeps searchBM25PageReserve.
// Each read runs under that rest in a savepoint of its own, so a read its bound ends leaves tx
// whole and the read before it stands.
func deepenBM25Read(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine, read searchBM25Read,
	deadline time.Time) (searchBM25Read, error) {
	page := parameters.offset + parameters.limit
	for slice, hits := 2*searchBM25CappedSlice, read.hits(); hits < page; slice *= 2 {
		bound := time.Until(deadline) - searchBM25PageReserve
		if bound < time.Millisecond {
			break
		}
		deeper, err := runSavedBM25Read(ctx, tx, parameters, engine, slice, bound)
		if searchStatementEnded(err) && ctx.Err() == nil {
			break
		}
		if err != nil {
			return searchBM25Read{}, err
		}
		more := deeper.hits()
		if more <= hits {
			break
		}
		read, hits = deeper, more
	}
	return read, nil
}

// runSavedBM25Read runs the capped read over slice under bound, in a savepoint of tx that it rolls
// back where the read fails, the setting of its bound with it.
func runSavedBM25Read(ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine, slice int,
	bound time.Duration) (searchBM25Read, error) {
	saved, err := tx.Begin(ctx)
	if err != nil {
		return searchBM25Read{}, err
	}
	read, err := func() (searchBM25Read, error) {
		if _, err := saved.Exec(ctx, store.StatementTimeoutSetting(bound)); err != nil {
			return searchBM25Read{}, err
		}
		return runCappedBM25Read(ctx, saved, parameters, engine, slice)
	}()
	if err != nil {
		if rollback := saved.Rollback(ctx); rollback != nil {
			return searchBM25Read{}, rollback
		}
		return searchBM25Read{}, err
	}
	return read, saved.Commit(ctx)
}

// searchBM25PageReserve is the part of a capped read's bound that deepening it leaves to the page
// statement after it (deepenBM25Read). Over two runs of 70 searches of the recipe's fixture, by
// five readers and of every kind of query, that statement took at most 315 ms after a capped read
// with every cache emptied, its block reads charged at 0.687 ms each, and at most 572 ms with the
// rest of its time 4.1 times as long, the most the sweep's slower nodes took against its faster
// ones.
const searchBM25PageReserve = 600 * time.Millisecond

// searchBM25ReadBound is the setting that bounds a search of the present's statements on s up to
// and including its bm25 read to the keyword half's bound (keywordBound), where the
// transaction's own bound is longer (searchReadScan).
func (s *server) searchBM25ReadBound() string {
	return store.StatementTimeoutSetting(s.keywordBound())
}

// bm25Read is the text of the bm25 read a search of p runs on path, the form of its set's reads for
// p's project scope and window (searchStatements.bm25Read and its forms), and whether that text
// binds the name query (searchStatements.bm25ReadNames). A search whose server sets a budget of
// its own for the count of its condition's words (wordsBudget) reads that budget in its place.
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
	if p.wordsBudget != 0 {
		read = strings.Replace(read, searchConditionWordsBudgetLiteral, searchConditionWordsBudgetOf(p.wordsBudget), 1)
	}
	return read, statements.bm25ReadNames[path]
}

// bm25Count is the capped count a search of p runs after its read (countBM25), the form of its
// set's counts for p's project scope and window (searchStatements.bm25Count and its forms), and ""
// where the count's GIN index is missing. The count is the same on either path of the read.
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

// bm25Own is the count of the read's own candidates a search of p runs after a read that is
// complete or capped (countBM25), the form of its set's counts for p's project scope and window
// (searchStatements.bm25Own and its forms), and "" where the count's GIN index is missing.
func (p searchParameters) bm25Own() string {
	statements := p.statements()
	switch several, until := p.projectScope() == searchSeveralProjects, p.until != nil; {
	case several && until:
		return statements.bm25OwnSeveralUntil
	case several:
		return statements.bm25OwnSeveral
	case until:
		return statements.bm25OwnUntil
	}
	return statements.bm25Own
}

// searchBM25PathFor is the path the read of parameters takes (searchBM25Path), engine being its
// query's reading: wide where the search's projects are its one strong narrowing and they are every
// project or, counting only those its caller can read (searchParameters.readableProjects), hold
// searchBM25WideShare of search_items or more (searchBM25ProjectShares, read in tx), and narrow
// otherwise. The wide scan of a kind walks every kind's postings of the query's words,
// and pg_textsearch 1.5.1 tests each narrowing on the rows the scan hands back, so its cost follows
// how many of them every narrowing passes, of which the share reads only the projects'. So these
// read narrow whatever the share:
//   - a search that names an author, an issue status or a date window (searchParameters.filtered):
//     the filter keeps few of the rows the scan hands back;
//   - a search whose query writes a condition (engine.conditions, an operator query's): the same;
//   - a restricted member's search of every project: its label names every project while the owner
//     tests keep only the few that member sees (searchBM25OwnerFilter);
//   - a search of projects the caller can read none of (searchParameters.readableProjects): no row
//     passes the access tests, so every kind's wide scan would walk its words' postings to the end;
//   - every search while the index over every kind is missing: each kind's scan then reads its own
//     index on either path (searchBM25BodyScan), and the path the read names (searchStep.Path) is
//     the one it took.
//
// docs/site/src/content/docs/dispatch/server/search.md holds the measurement the share rests on; a
// narrowing other than the project, which no measurement took apart, holds back the rows the scan
// hands back as that project's test does.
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

// scanBM25Read is the bm25 read's answer in rows, a run of its statement: each candidate's list,
// kind, id and written time, in the read's order, beside engine, the query's reading. It closes
// rows. readBM25 reads its read through it, and so does a test that runs another text of the read.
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

// searchBM25PlanSettings is the list of settings made for the BM25 read.
var searchBM25PlanSettings = []struct{ name, value string }{
	{"enable_seqscan", "off"},
	{"enable_bitmapscan", "off"},
	{"enable_sort", "off"},
	{"default_text_search_config", "'pg_catalog.english'"},
}

// searchBM25ReadPlanSettings holds the bm25 read to the ordered scan of its bm25 index, the only
// plan that answers it right, and searchBM25ReadPlanReset undoes them before the statement that
// ranks the page plans. On a table small enough that the planner reads it by a bitmap or a
// sequential scan and sorts, pg_textsearch 1.5.1's planner hook sorts by bm25_get_current_score(),
// which outside the index scan answers one value for every row, so the read came back in the
// table's own order on a test's 25 asks. With those plans and the sort off, the
// planner holds the plan that disables none of them, the ordered index scan, whatever the table's
// size (PostgreSQL 18 counts a plan's disabled nodes before its cost). default_text_search_config
// is the configuration the title scans' `@@` parses a name with (searchBM25EveryWordNames): english,
// as every bm25 index and search column is built, and pg_textsearch refuses a Boolean scan of an
// index under any other. The read of the words a query's condition holds, through the GIN index, is
// the one statement that plans under other settings: the words function's own, which turn bitmap
// scans on and sequential scans off for its statement alone (searchConditionWordsFunction).
//
// The reset sets each back to its session default. This is the previous value because Dispatch
// does not set these options at session level. The settings go with the transaction's opening
// settings, and the reset goes with the remaining statement timeout after the read.
var searchBM25ReadPlanSettings, searchBM25ReadPlanReset = func() (string, string) {
	set, reset := make([]string, 0, len(searchBM25PlanSettings)), make([]string, 0, len(searchBM25PlanSettings))
	for _, setting := range searchBM25PlanSettings {
		set = append(set, "set local "+setting.name+" = "+setting.value)
		reset = append(reset, "set local "+setting.name+" to default")
	}
	return strings.Join(set, "; "), strings.Join(reset, "; ")
}()

// searchBM25StatementArguments is a statement of the present's whole argument list: its own
// arguments, then the ranked words and the conditions its totals read (the read's searchEngine),
// then the bm25 read's answer as four arrays and whether it is complete and exact, and then the
// capped count's answer where the statement binds one (countBM25; searchBM25ParamsFor). A read that
// found nothing binds four empty arrays. A broadened read's statement binds its own reading of the
// words in place of the query ($1, searchBroadenedSnippetQuery).
func searchBM25StatementArguments(arguments []any, read searchBM25Read) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	if read.broadened {
		arguments[0] = searchBroadenedSnippetQuery(read.engine.ranked)
	}
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written, read.complete, read.exact)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
}

// searchBroadenedSnippetQuery is the query ($1) the statement of a broadened answer binds in place
// of the person's: each word the answer ranks by (searchEngine.ranked, tokens split at white space),
// quoted, joined by OR, which websearch_to_tsquery reads as any of them. $1 is the query a hit's
// snippet is cut by and its block chosen by (q.tsq), and read as written it would mark an excluded
// word as a match and the words of a phrase no item holds only where they stand as the phrase does.
// No statement of the present reads $1 for anything else: its matches come from the bm25 read.
func searchBroadenedSnippetQuery(ranked string) string {
	words := strings.Fields(ranked)
	for index, word := range words {
		words[index] = `"` + word + `"`
	}
	return strings.Join(words, " OR ")
}

// searchItemsNotFilledRefusal is the refusal of a search of the present asked while the fill of
// search_items has not finished (searchItemsReady).
var searchItemsNotFilledRefusal = apicode.Refusal{Condition: apicode.SearchItemsUnfilled, Code: apicode.SearchItemsNotFilled}

// prepareSearchOfThePresent makes search_items ready for a search of the present to read: it
// refuses the search until the table's fill has finished (searchItemsReady), drains
// search_items_queue where no search items worker runs (drainSearchItemsBeforeSearch), and answers
// which of the search indexes are not built (searchIndexesMissing), which the search reads around.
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

// searchIndexesMissing answers which of the indexes a search of the present reads on search_items
// are missing or not yet valid (store.MissingSearchIndexes), as while a deploy that adds or changes
// one builds them in the background (cmd/dispatch's startup_search_indexes.go), and the zero set
// once every one is built. The search reads around them (searchBM25ReadSQL): under load a
// background build can take over an hour. Its answer says it read around them
// (contracts.SearchDegradedIndexesBuilding, runSearch). A search
// at a past time reads none of these indexes and reads no catalog here. Nothing drops at run time an
// index a search of the present reads: the restore of search_items drops search_items_search only
// once the small items' partial GIN serves in its place (store.StepSearchItemsRestore). So the
// server reads the catalog only until it reads every index built (server.searchIndexesBuilt).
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

// searchItemsReady refuses a search of the present while the fill of search_items has not
// finished (store.SearchItemsFillDone). On a database whose items were written before the table
// existed, the fill writes their rows in the background (store.FillSearchItems), and a search that
// read the table before the fill finished would answer, and count, the part filled so far as the
// whole. The refusal is 503 SEARCH_ITEMS_NOT_FILLED, and the fill goes on meanwhile. A new
// database holds a finished fill from its first migration, and a finished fill stays finished, so
// the server reads the flag only until it reads it true (server.searchItemsFilled). A fill whose
// record is gone (store.ErrSearchItemsFillGone) leaves whether the table holds every item unknown,
// and its loop stops for good (RunSearchItemsFill), so search refuses the same way and logs that
// the record must be restored.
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

// searchItemsFillGoneLine is the line a search refused for a fill with no record writes: the row
// 20261201082431 creates in search_items_fill, which the fill reads its place from, is gone, and
// a row reinserted with done false makes the next boot's fill write every item's row again.
const searchItemsFillGoneLine = "dispatch: search refused: the search items fill has no record, so search cannot tell whether search_items holds every item"

// drainSearchItemsBeforeSearch drains search_items_queue, a batch at a time until a batch leaves
// no rows for another at once, where the server's process runs no search items worker
// (Deps.SearchItemsWorkerRuns false, every server a test builds), so that search reads every
// write committed before it.
func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	for {
		_, more, err := s.deps.Store.DrainSearchItemsQueue(ctx)
		if err != nil || !more {
			return err
		}
	}
}
