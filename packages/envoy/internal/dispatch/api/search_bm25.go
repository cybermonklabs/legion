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
// partial one of every name, whose corpus statistics the read scores its candidates' texts and
// names on, so the scores of two kinds compare. No list scans either: each kind's ordered
// candidate scan reads its partial index, and the few names that match a query come from the index
// of the names' words (searchNameWordsIndex, searchNamesSQL).
// searchBM25CountIndex is the GIN index the capped count reads (searchBM25CountSQL), and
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
// present also binds the read's answer after them (top): four arrays in the read's order; and
// after those the capped count's answer (count), which a statement that counts inside itself, read
// around the count's missing index, does not bind (searchBM25Totals).
type searchBM25Params struct {
	words, must, status, author, since, until, seen, viewer, top, count int
}

// searchBM25ParamsFor is the numbering of a statement whose opener binds its own four from base
// (searchQOpenerIn: own_keys at base, then status, author and updated_since, and updated_to fifth
// under searchUntil), the acting credential at seen, and the viewer immediately after it.
// The two snippet-origin parameters follow (searchOriginLateral), then the words, conditions,
// read's four arrays and the count's answer (searchBM25StatementArguments).
func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, viewer: seen + 1, words: seen + 4, must: seen + 5, top: seen + 6, count: seen + 10}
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
     and ($` + strconv.Itoa(p.must) + ` = '' or s.search @@ $` + strconv.Itoa(p.must) + `::tsquery)
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
}

// searchBM25OwnerFilter tests the live item and its owner, including the session of a
// projectless ask or comment. Missing and deleted items cannot consume a rank or count; a
// document is deleted when its delete marked it (artifact_deletions), which keeps its rows.
// Each correlated probe ends in OFFSET 0 to hold it to the item-key lookup instead
// of letting the planner turn it into a whole-table hashed scan.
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

// searchBM25KindFilter keeps the rows of the kinds a search asks for, and nothing where it asks
// for every kind. kinds is the set the search leaves out (parseSearchKinds).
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

// The optional arguments of a read (searchBM25ReadUses) follow its viewer in this order, each only
// where the read uses it, since pgx's simple protocol refuses an argument the text does not use:
// the words every candidate's score reads, wherever the read scores a candidate's text
// (searchBM25ScoreWords); the last word's completions, wherever it scans a kind's text
// (searchBM25CompletionScan); and the six name arguments, wherever it reads a title list
// (searchBM25NameParams).

// searchBM25ScoreWords is the place of the words a candidate's score reads in a read numbered p,
// the first argument after the viewer: the query's own words, and in the keystroke tier those
// words twice and the last word's completions once (searchNames.score). Every score of a
// candidate's text reads them, so two candidates' scores compare.
func searchBM25ScoreWords(p searchBM25Params) string {
	return "$" + strconv.Itoa(p.viewer+1)
}

// searchBM25NameParams are the name arguments a read binds where it reads a title list: the words
// a title scan orders names by, the tsquery a name must match, the ctids of the few rows whose
// names match it, whether more match than the title list keeps, the kinds whose name match adds its
// item to the answer whatever its text holds (searchNames.byNameKinds), and how many names of each
// kind the title list keeps (searchNames.titleDepth).
type searchBM25NameParams struct{ words, query, items, many, byNameKinds, depth string }

// searchBM25NameParamsAt is the name arguments' places from $first on.
func searchBM25NameParamsAt(first int) searchBM25NameParams {
	at := func(offset int) string { return "$" + strconv.Itoa(first+offset) }
	return searchBM25NameParams{words: at(0), query: at(1) + "::tsquery", items: at(2) + "::tid[]",
		many: at(3) + "::boolean", byNameKinds: at(4) + "::text[]", depth: at(5) + "::integer"}
}

// searchBM25ReadUses is which optional arguments a read binds (searchBM25ReadArguments).
type searchBM25ReadUses struct{ scores, completions, names bool }

// searchBM25CompletionDepth is how many items each kind's completion scan keeps: a page of the
// picker, which sends a limit of 8. The completions reach a text that holds no typed word, and
// the typed words' scans keep their own depth.
const searchBM25CompletionDepth = 8

// searchNameWordsIndex is the GIN index of every name's words (store.SearchNameVector), which the
// names statement reads the names that match a query through (searchNamesSQL).
const searchNameWordsIndex = "search_items_name_words"

// searchBM25ReadSQL is the bm25 read: the best matches of the words, after every narrowing the
// search names and the reader's visibility, in two lists, the body list and the title list, each
// in BM25 order across every kind. Its ordered scans read one partial index a kind
// (searchBM25KindIndex, searchBM25KindNameIndex), each scan one subquery of one union, so a kind
// few of a common word's matches belong to keeps its own best contracts.SearchKindDepth matches
// rather than losing every place to another kind's: a body scan for each kind the search asks
// for, and a title scan for each of those that has a name (searchBM25RankedTitleScan). Beside
// them one scan reads the few names of those kinds that hold every word, through the name index
// over every kind (searchBM25FewTitlesScan). Each kind's index scores on its own kind's
// statistics, so the read scores every candidate the scans found on the indexes over every kind
// (searchBM25Index, searchBM25NameIndex), and orders both lists on those scores.
//
// It scores a candidate's text with bm25_text_bm25query_score, the function the <@> operator
// calls, which pg_textsearch computes for a row outside an index scan from an index's statistics,
// and it reads that text by the candidate's ctid (searchBM25TextScore). Scoring a text reads and
// parses all of it, about 108 ns a character: it took 485 ms of a 500 ms read of `outbox latency`
// on the load test's seed. So the grouping of the candidates scores each one's text once,
// whichever lists hold it, and both lists read that score; the `offset 0` keeps the planner from
// copying the score into both lists' branches and scoring one candidate twice. The read scans
// neither index over every kind in score order, and an ordered scan of searchBM25Index for
// candidate scores stays out of it until new evidence shows that it answers the same rows in the
// same order as the text scores and costs less
// (dispatch://INFRA-7302/artifact/bm25-read-diagnosis-md@v2 measured such a scan on production):
// the index keeps a float4 score, computed for an unspilled row from its exact document length,
// where the text score uses a fieldnorm-rounded length, exact only through 40 tokens, so the two
// can order candidates apart. Names are short, and the title list scores them from their text on
// searchBM25NameIndex.
//
// While the all-kind index is missing, each body scan supplies its own kind's score from its
// ordered scan (bm25_get_current_score), which is such an index score; a title-only candidate is
// scored from its text on its kind's text index if that index exists, and has no text score
// otherwise. The list's other keys (written_at, kind, id) order equal scores.
//
// The body list holds the candidates the body scans and the completion scans found, by their
// text's score, which reads the query's own words, and in the keystroke tier those words twice and
// the last word's completions once (searchBM25ScoreWords). The body scans read the query's own
// words; each kind's completion scan (searchBM25CompletionScan) adds the best page of its items
// that hold a completion, so a text that holds no typed word, as a comment that holds controller
// for `contr`, reaches the list without the completions' postings being read to the body scans'
// depth. The title list
// holds every candidate whose name matches the query, whichever scan found it, by its name's score
// and then its text's: a name that holds every word of the query, each as typed or as stemmed, and
// in the keystroke tier the last as the start of a word (searchNamesSQL). Such a name says what the
// query asks for, and an item whose name holds only some of the words has them in its text too,
// where the body list ranks them. Without that gate a long question's one word in a title took the
// title list's first place, which fusion weighs as the body list's first. Where many names score
// alike (every spec document is named spec), their texts order them, so the best match among them
// leads the title list rather than whichever of them a title scan answered first; the title scans
// add the items whose names match and whose texts did not reach a body scan's depth. A candidate of
// the title list meets the body list's own condition, its vector holding a word of the query,
// unless its kind is one whose name match adds its item whatever its text holds
// (searchNames.byNameKinds): in the keystroke tier issues and documents, and in the whole search
// documents alone, for a query that writes a file name, since a document's name is in its text and
// not in its vector, while an issue's title is in its vector, and an issue's name splits its key
// ("srch 1042") where its vector does not, so a bare number matches no issue by its name alone. The
// count counts such an item among the fused hits no row of which matches the words
// (searchBM25Totals). A query whose words hold
// no lexeme, stop words or none, and that writes conditions ("the -ferry") reads the newest items
// of each kind that meet its conditions as its body list instead, since BM25 has no word of it to
// score by, each kind's through an index in that order (searchBM25NewestSQL). A query of neither
// reads nothing.
//
// Each body scan holds only an item whose vector holds a lexeme of one of the words, and each
// completion scan one whose vector holds a completion. The ordered index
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
// two references to it, or held the scan inside a further subquery. The statement of the present
// that ranks the page is a chain of CTEs, so it takes this read's answer as four arrays
// (searchBM25Top). The query text is a constant in the read's text, since the read runs over pgx's
// simple protocol (searchBM25ReadArguments): bound as a parameter, the same read took 515 ms on
// each run.
//
// missing is the set of search indexes that are not built. A scan naming a missing bm25 index
// fails, and a list without its index may scan the whole table (cmd/dispatch/README.md gives the
// measured cost in its paragraph "The search indexes are built after the boot's migrations."). The
// read uses only valid indexes: each kind's body scan needs its own index, so its body list holds
// no item of a kind whose index is missing; the title list needs all three name indexes and the
// index of the names' words, and the
// newest list needs the btree index. While the all-kind text index is missing, candidates are
// scored on their own kind's index, so scores across kinds compare less well. A read the built
// indexes answer nothing of is "", and readBM25 runs no query. uses says which optional arguments
// read binds (searchBM25ReadUses); it depends only on kinds and missing, not project scope or
// window, so all four reads bind the same.
func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) (read string, uses searchBM25ReadUses) {
	titles := searchBM25ReadsTitles(missing)
	p := searchBM25ReadParams(window)
	filters := searchBM25Filters(projects, kinds, p)
	label := searchBM25Label(projects)
	wordTest := `numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	anyWord := label + ` and ` + wordTest
	var bodies, named []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		if !missing.Has(searchBM25KindIndex(kind)) {
			bodies = append(bodies, kind)
		}
		if titles && searchBM25Named(kind) {
			named = append(named, kind)
		}
	}
	// The score reads its words wherever it scores a text: on the index over every kind, or while
	// that is missing on each kind's own index, which a read with no body scan has none of.
	allKindMissing := missing.Has(searchBM25Index)
	uses = searchBM25ReadUses{scores: len(bodies) > 0 || len(named) > 0 && !allKindMissing,
		completions: len(bodies) > 0, names: len(named) > 0}
	next, completions := p.viewer+1, ""
	if uses.scores {
		next++
	}
	if uses.completions {
		completions, next = "$"+strconv.Itoa(next), next+1
	}
	name := searchBM25NameParamsAt(next)
	titleWord := label + ` and (s.kind = any(` + name.byNameKinds + `) or ` + wordTest + `)`
	bodyScore, titleScore, groupScore := "", "", ""
	if allKindMissing {
		bodyScore, titleScore, groupScore = ", bm25_get_current_score() as score", ", null::float8 as score", ", min(score) as score"
	}
	var scans, scored []string
	for _, kind := range searchIndexedKinds {
		if slices.Contains(bodies, kind) {
			if allKindMissing {
				scored = append(scored, kind)
			}
			scans = append(scans, fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body%[6]s
   from search_items s
  where s.kind = %[1]s and %[2]s%[3]s
  order by s.text <@> to_bm25query($1, %[4]s)
  limit %[5]d)`, store.QuoteLiteral(kind), anyWord, filters, store.QuoteLiteral(searchBM25KindIndex(kind)), contracts.SearchKindDepth, bodyScore))
			scans = append(scans, searchBM25CompletionScan(kind, label, filters, completions, titleScore))
		}
		if slices.Contains(named, kind) {
			scans = append(scans, searchBM25RankedTitleScan(kind, titleWord, filters, name, titleScore))
		}
	}
	if len(named) > 0 {
		scans = append(scans, searchBM25FewTitlesScan(named, titleWord, searchBM25Filters(projects, 0, p), name, titleScore))
	}
	var lists []string
	if len(scans) > 0 {
		// When the all-kind text index is missing, kind scans supply body scores. Title scans
		// supply null, which min skips, so a hit found by both keeps its body score. A title-only
		// candidate falls back to text scoring if its kind's text index exists.
		score := searchBM25TextScore(searchBM25Index, searchBM25ScoreWords(p))
		if allKindMissing {
			score = "coalesce(c.score, " + searchBM25KindScore(scored, searchBM25ScoreWords(p)) + ")"
		}
		title := ""
		if len(named) > 0 {
			title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), cs.score
                              where c.name <> '' and %[4]s @@ %[5]s`,
				store.QuoteLiteral(searchListTitle), name.words, store.QuoteLiteral(searchBM25NameIndex),
				store.SearchNameVector("c.name"), name.query)
		}
		lists = append(lists, fmt.Sprintf(`select v.list, c.kind, c.id, c.written_at, v.first, v.second
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item%[5]s
                  from (%[1]s) candidates
                 group by kind, id) c
         cross join lateral (select %[2]s as score offset 0) cs
         cross join lateral (select %[3]s as list, cs.score as first, null::float8 as second
                              where c.body%[4]s) v`,
			strings.Join(scans, "\nunion all\n"), score, store.QuoteLiteral(searchListKeyword), title, groupScore))
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, label, filters))
	}
	if len(lists) == 0 {
		return "", searchBM25ReadUses{}
	}
	return `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 order by list, first, second, written_at desc, kind, id`, uses
}

// searchBM25CompletionScan is the completion scan of kind: in the keystroke tier, the kind's
// items whose vector holds one of the last word's completions (searchNames.completions, at
// completions) and that meet every narrowing of a body scan (filters), the best
// searchBM25CompletionDepth of them by the completions' score on the kind's index, which enter the
// body list as a body scan's candidates do and are scored by the same words (searchBM25ScoreWords).
// It reaches a text that holds no typed word, as `contr` reaches a comment that holds controller,
// at the depth of a page, so the read pays the completions' postings only that deep; the typed
// words' scans (searchBM25ReadSQL) and the count read the query's own words. In a search with no
// completions its first test is false on its literal argument, and Postgres plans it as a
// one-time filter and reads nothing. While the index over every kind's text is missing, its
// candidates take their score from the text (scoreColumn, null), so a completion alone does not
// set it.
func searchBM25CompletionScan(kind, label, filters, completions, scoreColumn string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body%[6]s
   from search_items s
  where %[1]s::text <> '' and s.kind = %[2]s and %[3]s and s.search @@ %[4]s%[5]s
  order by s.text <@> to_bm25query(%[1]s, %[7]s)
  limit %[8]d)`, completions, store.QuoteLiteral(kind), label, searchBM25AnyWord(completions), filters, scoreColumn,
		store.QuoteLiteral(searchBM25KindIndex(kind)), searchBM25CompletionDepth)
}

// searchBM25Label is the test of a row's own project label each scan of the read, and the capped
// count (searchBM25Counted), makes before its owner probes (searchBM25OwnerFilter): the projects the
// scope names, or every row where the one-project form names none. A row of another project costs
// that scan no probe, and, for one project, only one comparison: it is written `(...) is true`
// because Postgres takes a bare `project_key = 'X'` as an equivalence class and adds it back after
// a scan's other tests, behind the test of the row's vector, which reads the vector, where written
// so it stays first. The label is the owner's project when the item was written and nothing moves
// an item or its owner afterwards (TestNothingMovesASearchItemToAnotherProject), so it drops no row
// the owner tests keep (TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithout,
// TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout); the README's keyword search
// section holds why pg_textsearch 1.5.1 makes this matter for the read, and the production
// measurements of the read and of the count.
func searchBM25Label(projects searchProjectScope) string {
	return "(" + projects.of("s.project_key") + ") is true"
}

// searchBM25ReadsTitles requires all three name indexes and the index of the names' words for the
// title list: the scans read each kind's index, scores read the index over every name, and the
// names statement reads the names that match through the index of their words.
func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(searchBM25NameIndex) && !missing.Has(searchBM25KindNameIndex("issue")) &&
		!missing.Has(searchBM25KindNameIndex("document")) && !missing.Has(searchNameWordsIndex)
}

// searchBM25KindScore scores a title-only candidate on its own built kind index when the all-kind
// index is missing. If its kind's body index is absent, it has no text score, and the title list
// orders it after candidates with the same name score and a text score. Each kind's index has its
// own corpus statistics, so scores across kinds compare less well than on the all-kind index.
// words is the place of the words the score reads (searchBM25ScoreWords).
func searchBM25KindScore(scored []string, words string) string {
	if len(scored) == 0 {
		return `null::float8`
	}
	var score strings.Builder
	score.WriteString("case c.kind")
	for _, kind := range scored {
		fmt.Fprintf(&score, " when %s then %s",
			store.QuoteLiteral(kind), searchBM25TextScore(searchBM25KindIndex(kind), words))
	}
	score.WriteString(" end")
	return score.String()
}

// searchBM25TextScore computes a score from text and index statistics. It reads c.item from its
// caller and the words at words (searchBM25ScoreWords), and names the text lookup candidate_text
// for the read's plan tests.
func searchBM25TextScore(index, words string) string {
	return `bm25_text_bm25query_score((select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item),
                                                 to_bm25query(` + words + `, ` + store.QuoteLiteral(index) + `))`
}

// searchBM25RankedTitleScan is the ordered title scan of kind. The title scans of a read
// (searchBM25ReadSQL) answer, for each kind with a name the search asks for, the kind's items whose
// names match the query (name.query, searchNamesSQL) and that meet every narrowing of a body scan
// (filters), and its condition unless a name match adds its item (titleWord): the best name.depth
// of them by the kind's name index, contracts.SearchKindDepth in the whole search and a page in the
// keystroke tier (searchNames.titleDepth). Each such kind has this scan, and beside them the read
// holds one scan of the few names that match (searchBM25FewTitlesScan); it runs the one or the
// others, by how many names match, which the names statement counted (searchNames.many).
//
// This scan answers the names that hold any of the words (name.words) in score order, and the table
// holds back, row by row, each name that does not match. Where fewer of the kind's names match
// than the depth it keeps, it reads every name that holds any of the words, and so all of a common
// word's: for `write the spec for legion` on production's shape, 25,907 document names to answer
// 3, which took 11.8 s with the table out of memory and 238 ms in it. So it runs only where more
// names match than that depth, and then stops at the depth. pg_textsearch 1.5.1 refuses a scan
// that both filters by a Boolean query and orders by the score, and no bm25 index answers the
// start of a word, so the few names come from search_items_name_words instead. In the keystroke
// tier name.words holds the last word's completions, the names that hold one of which this scan
// reads; a name whose word starts with the last word but is none of its completions takes no
// place in it.
func searchBM25RankedTitleScan(kind, titleWord, filters string, name searchBM25NameParams, scoreColumn string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body%[7]s
   from search_items s
  where s.kind = %[1]s and %[2]s and s.name <> ''
    and %[3]s%[4]s
    and %[8]s @@ %[9]s
  order by s.name <@> to_bm25query(%[5]s, %[6]s)
  limit %[10]s)`, store.QuoteLiteral(kind), name.many, titleWord, filters, name.words,
		store.QuoteLiteral(searchBM25KindNameIndex(kind)), scoreColumn, store.SearchNameVector("s.name"), name.query,
		name.depth)
}

// searchBM25FewTitlesScan is the title scan of the kinds named, the kinds with a name the search
// asks for, that runs where at most the title list's depth of names of any kind match the query:
// the rows the names statement read through search_items_name_words (searchNames.items), each read
// by its ctid, which meet every narrowing of a body scan (filters) and its condition unless a name
// match adds its item (titleWord). They are the rows the ordered scans answer then: each kind's
// names that match are as few, and an ordered scan answers fewer rows than its limit only once it
// has read every name that holds a word, so it answers every one of them that meets its
// conditions. Their order is the grouping's to set, as for every scan's rows.
//
// The names statement runs before this statement's snapshot (runSearch), so a ctid names the row
// version it read: a row written since then is a version this snapshot does not read by that ctid,
// and takes no place in this list for this search, and a ctid a vacuum has since given to another
// row reads a row whose name the match tested again here keeps out unless it matches too. So the
// list holds only names that match, and leaves out a name written in the moment between the two
// statements.
//
// It reads the rows by ctid, and leaves the planner no other way to read them: a condition the
// btree indexes on kind can serve lets the planner read every item of the asked kinds through
// them, and a join to the keys took search_items_kind_written_at with the id as a filter. So
// filters holds no kinds (searchBM25Filters of no kinds), and where the search leaves out a kind
// with a name, the kinds named are tested as `(s.kind in (...)) is true`, which no index serves.
// Where it asks for every kind with a name, there is no kind to test, since only those kinds'
// items have a name (store.searchItemSources), and the read of a search that names no kind carries
// no kind filter, as every statement of such a search carries none
// (TestSearchKindFilterIsLiteralSQLThatBindsNothing).
func searchBM25FewTitlesScan(named []string, titleWord, filters string, name searchBM25NameParams, scoreColumn string) string {
	kinds := ""
	if len(named) < searchBM25NamedKinds {
		quoted := make([]string, len(named))
		for i, kind := range named {
			quoted[i] = store.QuoteLiteral(kind)
		}
		kinds = "(s.kind in (" + strings.Join(quoted, ", ") + ")) is true and "
	}
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body%[5]s
   from search_items s
  where s.ctid = any(%[1]s)
    and %[2]s%[3]s and s.name <> ''
    and %[4]s @@ %[6]s%[7]s)`,
		name.items, kinds, titleWord, store.SearchNameVector("s.name"), scoreColumn, name.query, filters)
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
// (searchBM25FusedSQL), and ranked orders each kind of each list by it.
func searchBM25Top(p searchBM25Params) string {
	return fmt.Sprintf(`keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($%[1]d::text[], $%[2]d::text[], $%[3]d::text[], $%[4]d::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
`, p.top, p.top+1, p.top+2, p.top+3)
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
func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	count := searchParam(p.count) + `::bigint`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused f
    where exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + searchBM25Counted(projects, kinds, p) + `))`
	}
	must := searchParam(p.must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	unmatched := `(select count(*) from fused f
    where not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + meets + `))`
	return `counted as (select ` + count + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(searchTotalCap) + `) + ` + unmatched + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(searchTotalCap) + ` as capped
),
`
}

// searchBM25Matches tests a search_items row s against the words a search of the present ranks by
// (p.words), or, for a query whose words hold no lexeme, against the conditions it writes (p.must).
func searchBM25Matches(p searchBM25Params) string {
	words, must := searchParam(p.words), searchParam(p.must)
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and s.search @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and s.search @@ ` + must + `::tsquery)`
}

// searchBM25Counted keeps the search_items rows s the capped count counts: the row's own project
// label first (searchBM25Label), then the words (searchBM25Matches), then searchBM25Filters. The GIN
// index answers the words, in every project, so a row of another project that holds a word still
// reaches the count, and costs it one comparison rather than the owner probes and the visibility
// test.
func searchBM25Counted(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return searchBM25Label(projects) + ` and ` + searchBM25Matches(p) + searchBM25Filters(projects, kinds, p)
}

// searchBM25CountSQL is the capped count of a search of the present, a statement of its own: the
// search_items rows searchBM25Counted keeps, counted to one past searchTotalCap, so its answer says
// whether the count stopped at the cap (searchBM25Totals). The statement texts number its
// parameters as the read numbers its own (searchBM25ReadParams, searchStatements.build), and
// countBM25 runs it, bound to the read's values (searchBM25CountArguments).
func searchBM25CountSQL(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	return `select count(*) from (select 1 from search_items s
   where ` + searchBM25Counted(projects, kinds, p) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched`
}

// countBM25 runs the capped count of a search of the present (searchBM25CountSQL) in tx, after the
// search's bm25 read (readBM25), and answers read with the count's answer on it (matched), which
// the page statement binds (searchBM25StatementArguments). The count is a statement of its own so
// that it alone reads at a work_mem of its own: for a search that names a project or several, it
// runs between searchCountWorkMem and searchCountWorkMemReset, so its bitmap of the GIN index stays
// exact and nothing after it in the transaction runs at that size. A search of every project
// counts at the server's default. The three go in one batch, one round trip.
//
// The count runs under what the read left of the search's bound, and countBM25 then sets what the
// count left of it (read.deadline) for the page statement, so the read, the count and the page
// statement together run within the one bound. That setting waits on the count's own time, so it
// cannot go in the batch, and costs one round trip more. The count reads the snapshot the read and
// the page statement read (beginSearchScan).
//
// While the count's GIN index is missing the page statement counts inside itself
// (searchBM25Totals): countBM25 runs nothing and answers read as it came.
func countBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, read searchBM25Read) (searchBM25Read, error) {
	_, statement := parameters.statements().bm25For(parameters)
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
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(time.Until(read.deadline))); err != nil {
		return searchBM25Read{}, err
	}
	read.matched = &matched
	return read, nil
}

// searchBM25QueryBody is a keyword statement of the present after its q: keyword_top, the bm25
// read's answer, kinds over the BM25 legs, each kind's best $7 of each list, fused by rank
// (searchBM25FusedSQL), one row a hit (legs_unique: a hit the body and title lists both hold has a
// row in each), the capped count and the page, with the search indexes missing not built
// (searchBM25Totals).
func searchBM25QueryBody(projects searchProjectScope, window searchWindow, kinds searchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPageAndTailReading("legs_unique", searchPresentTexts, "", p.seen)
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
                    and s.search @@ ` + must + `::tsquery)
),
` + searchOwnWindowLegs(kinds, p.seen) + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPageAndTailReading("legs_unique", searchPresentTexts, "", p.seen)
}

// searchEngineReadingSQL is Postgres's own reading of a query ($1), the one reading search takes of
// its operators (searchReading reads none): websearch_to_tsquery's tsquery, and whether the query
// writes an operator. It does where it writes a double quote, websearch_to_tsquery's phrase mark,
// and where its tsquery differs from the AND of each of its words read alone as phraseto_tsquery
// reads it, as an exclusion and an OR make it differ. A word is a run between ASCII white space,
// the only space websearch_to_tsquery splits at (a full-width or an em space is inside a word to
// it). A word alone that Postgres reads as a phrase of its parts - a hyphenated word, an issue key,
// a date, a snake_case or dotted name - is the same in both, so `search_items fill` and
// `INFRA-8556 bm25` are plain words, which match any of their words, and only the quote tells
// `"search_items"`, the phrase search items, from `search_items`. Its columns are searchEngine's:
// the text BM25 ranks by, the conditions, the operator forms the tsquery holds, and the tsquery's
// nodes (numnode), which runSearch reads for a query of no lexeme rather than parse the query in a
// statement of its own.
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
                    from regexp_split_to_table($1, '[ \t\n\r\f\v]+') with ordinality as t(word, at)
                    cross join lateral (select phraseto_tsquery('english', t.word) as alone) p
                   where numnode(p.alone) > 0)::tsquery, ''::tsquery)
                 or position('"' in $1) > 0 as operators
          from (select websearch_to_tsquery('english', $1) as full) w) q`

// searchEngine is a query as Postgres reads it (searchEngineReadingSQL). A query that writes no
// operator matches an item that holds any of its analysed words, ranked by BM25 over its own text
// (ranked is the query). A query that writes one matches the items its websearch_to_tsquery
// matches (conditions), ranked by BM25 over its own tokens whose lexemes are its positive part's
// (ranked), so an excluded word ranks nothing; one with no positive part (`the -ferry`) ranks by
// nothing, and its body list is the newest items that meet the conditions. phrase, or and exclude
// are the operator forms the tsquery holds, which the answer names (query.operators). nodes is
// numnode of the query's websearch_to_tsquery: 0 where the query holds no lexeme, which a search
// of the present answers with no hit (runSearch).
//
// websearch_to_tsquery joins the words and phrases written side by side with AND and those on
// either side of an OR with OR, so `alpha "beta gamma"` asks for alpha and the phrase, `alpha beta
// -gamma` for both words without gamma, and `alpha or beta gamma` for alpha, or beta and gamma
// together. This is Postgres's documented reading, not a rule of this package's.
type searchEngine struct {
	ranked, conditions  string
	phrase, or, exclude bool
	nodes               int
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
// read's order (searchBM25ReadSQL), which a statement of the present binds as four arrays, and the
// query's reading (readSearchEngine), whose ranked words and conditions the statement binds too.
// deadline is when the search's bound ends, the read's start and the bound (readBM25), and matched
// is the capped count's answer (countBM25), which the statement binds after the arrays; it is nil
// where no count statement ran.
type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
	deadline          time.Time
	matched           *int64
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

// searchBM25ReadArguments binds the read's arguments: the count's (searchBM25CountArguments), whose
// words are the query's own, which the typed words' scans, the any-word test and the count read;
// then each optional argument the read uses (searchBM25ReadUses), in their order: the words the
// candidates' scores read, the last word's completions, and the six name arguments
// (searchBM25NameParams), all from the names statement (searchNames), which writes the query's
// words as store.SearchNameWords writes a name, so SRCH-1042, node.js and words split by an em
// space are normalized alike on both sides.
// pgx's simple protocol writes the words into the SQL text, making the query constant for
// pg_textsearch's ranked scan, and rejects an unused argument, so the optional arguments are bound
// only when the read uses them. Its quoting requires standard_conforming_strings on. It writes
// []byte as a bytea literal, so the credential and the viewer JSON are passed as strings.
func searchBM25ReadArguments(parameters searchParameters, engine searchEngine, found searchNames, uses searchBM25ReadUses) []any {
	credential := refs.VisibilityArg(parameters.who)
	if encoded, ok := credential.([]byte); ok {
		credential = string(encoded)
	}
	arguments := append(append([]any{pgx.QueryExecModeSimpleProtocol}, searchBM25FilterArguments(parameters, engine)...),
		credential, string(access.VisibilityArgument(parameters.viewer)))
	if uses.scores {
		arguments = append(arguments, found.score)
	}
	if uses.completions {
		arguments = append(arguments, found.completions)
	}
	if uses.names {
		arguments = append(arguments, found.name, found.query, found.items, found.many, found.byNameKinds, found.titleDepth)
	}
	return arguments
}

// readBM25 runs the bm25 read for parameters in tx, the transaction its statement then runs in, so
// both read one snapshot's search_items. tx bounds each statement to bound (searchScanSettings), and
// once the read has answered, readBM25 bounds the rest of tx to what the read left of it, so the
// read and the statements after it together run within the one bound a search has, as a single
// statement did: the capped count (countBM25) runs under it, and bounds the page statement to what
// it leaves of the bound itself, which ends at the answer's deadline. A read that used all of it
// leaves the next statement 1 ms (store.StatementTimeout), which Postgres ends as it ends any
// statement past its bound (searchStatementEnded). The caller applies searchBM25ReadPlanSettings
// when it opens the transaction. The reset and remaining timeout go together in one message
// afterward, even when no built index answers any list and the read runs no query
// (TestEmptyBM25ReadRestoresPlanSettings). A nil engine occurs when a test calls a runner or
// readBM25 directly; production reads it in searchAnswer or runSearch before opening this
// transaction, and so with the names statement's answer (readSearchNames), which a direct call
// reads here with the plan settings set back for it.
func readBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	started := time.Now()
	statements := parameters.statements()
	statement, _ := statements.bm25For(parameters)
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
	var found searchNames
	if parameters.names != nil {
		found = *parameters.names
	} else {
		if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
			return searchBM25Read{}, err
		}
		read, err := readSearchNames(ctx, tx, parameters, engine, statements.bm25ReadUses.names)
		if err != nil {
			return searchBM25Read{}, err
		}
		if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
			return searchBM25Read{}, err
		}
		found = read
	}
	read := searchBM25Read{engine: engine}
	if statement != "" {
		rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine, found, statements.bm25ReadUses)...)
		if err != nil {
			return searchBM25Read{}, err
		}
		if read, err = scanBM25Read(rows, engine); err != nil {
			return searchBM25Read{}, err
		}
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset+"; "+store.StatementTimeoutSetting(bound-time.Since(started))); err != nil {
		return searchBM25Read{}, err
	}
	read.deadline = started.Add(bound)
	return read, nil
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
}

// searchBM25ReadPlanSettings holds the bm25 read to the ordered scan of its bm25 index, the only
// plan that answers it right, and searchBM25ReadPlanReset undoes them before the statement that
// ranks the page plans. On a table small enough that the planner reads it by a bitmap or a
// sequential scan and sorts, pg_textsearch 1.5.1's planner hook sorts by bm25_get_current_score(),
// which outside the index scan answers one value for every row, so the read came back in the
// table's own order on a test's 25 asks. With those plans and the sort off, the
// planner holds the plan that disables none of them, the ordered index scan, whatever the table's
// size (PostgreSQL 18 counts a plan's disabled nodes before its cost).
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
// then the bm25 read's answer as four arrays, and then the capped count's answer where a count
// statement gave one (countBM25; searchBM25ParamsFor). A read that found nothing binds four empty
// arrays.
func searchBM25StatementArguments(arguments []any, read searchBM25Read) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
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
// at a past time reads none of these indexes and reads no catalog here. Nothing drops an index at
// run time, so the server reads the catalog only until it reads every index built
// (server.searchIndexesBuilt).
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

// drainSearchItemsBeforeSearch drains search_items_queue, a batch at a time until a batch comes
// back short, where the server's process runs no search items worker
// (Deps.SearchItemsWorkerRuns false, every server a test builds), so that search reads every
// write committed before it.
func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	for {
		taken, err := s.deps.Store.DrainSearchItemsQueue(ctx)
		if err != nil {
			return err
		}
		if taken < store.SearchItemsQueueBatch {
			return nil
		}
	}
}
