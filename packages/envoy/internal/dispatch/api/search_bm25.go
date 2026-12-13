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
// partial one of every name. An unfiltered read scans searchBM25Index for candidate scores and
// scores names against searchBM25NameIndex. Each kind's ordered candidate scan reads its partial
// index, and the title list uses a Boolean scan of searchBM25NameIndex for few matching names.
// searchBM25CountIndex is the GIN index the count reads (searchBM25Totals), and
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
// present also binds the read's answer after them (top): four arrays in the read's order. A
// command-bar run's covered statement binds its author's scope (scope; 0 where the statement
// reads none, goingCoveredBM25Params).
type searchBM25Params struct {
	words, must, status, author, since, until, seen, viewer, top, scope int
}

// searchBM25ParamsFor is the numbering of a statement whose opener binds its own four from base
// (searchQOpenerIn: own_keys at base, then status, author and updated_since, and updated_to fifth
// under searchUntil), the acting credential at seen, and the viewer immediately after it. The
// words, conditions and read's four arrays follow (searchBM25StatementArguments).
func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, viewer: seen + 1, words: seen + 2, must: seen + 3, top: seen + 4}
	if window == searchUntil {
		p.until = base + 4
	}
	return p
}

// searchBM25ReadParams numbers the read's parameters: words, project, conditions, filters,
// optional window end, credential, viewer, and optionally the name query.
func searchBM25ReadParams(window searchWindow) searchBM25Params {
	p := searchBM25Params{words: 1, must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == searchUntil {
		p.until, p.seen = 7, 8
	}
	p.viewer = p.seen + 1
	return p
}

// searchBM25Filters narrows each search_items row before a scan's limit or the count.
// Access and project scope use the current owner rather than the indexed project label:
// the worker can be behind a change or deletion of the item or its owner. The date
// window reads the issue itself, whose updated_at differs from the indexed created_at.
func searchBM25Filters(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ` + searchBM25OwnerFilter(projects, searchParam(p.viewer), p.scope) + searchBM25KindFilter(kinds) + `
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
// projectless ask or comment. Missing and deleted items cannot consume a rank or count.
// Each correlated probe ends in OFFSET 0 to hold it to the item-key lookup instead
// of letting the planner turn it into a whole-table hashed scan. A nonzero scope is the
// parameter a covered statement binds its author's scope at, and keeps only the items of a
// project that scope covers (access.ScopeCoversSQL), which a projectless ask or comment is not.
func searchBM25OwnerFilter(projects searchProjectScope, viewer string, scope int) string {
	covers := func(expr string) string {
		if scope == 0 {
			return ""
		}
		return " and " + searchPlanNeutral(access.ScopeCoversSQL(expr, searchParam(scope)))
	}
	project := func(expr string) string {
		return projects.of(expr) + " and " + searchPlanNeutral(access.ProjectClause(expr, viewer)) + covers(expr)
	}
	owned := func(expr, session string) string {
		return projects.of(expr) + " and " + searchPlanNeutral(access.OwnedRowClause(expr, session, viewer)) + covers(expr)
	}
	return `(case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ` + project("i.project_key") + ` offset 0)
	  when 'document' then exists (select from artifacts a
	    join projects p on p.key = a.project_key
	    join document_search d on d.artifact_id = a.id
	    join artifact_versions v on v.artifact_id = a.id and v.number = d.number
	    where a.id = ` + store.CastableUUID("s.id") + ` and a.kind = 'doc' and ` + project("a.project_key") + ` offset 0)
	  when 'comment' then exists (select from comments c
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.id = ` + store.CastableUUID("s.id") + ` and c.deleted_at is null and ` + owned("coalesce(i.project_key, a.project_key)", "a.session_id") + ` offset 0)
	  when 'ask' then exists (select from asks k
	    left join issues i on i.key = k.issue_key
	    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	    where k.id = ` + store.CastableUUID("s.id") + ` and ` + owned("coalesce(i.project_key, a.project_key)", "a.session_id") + ` offset 0)
	  when 'message' then exists (select from messages m join issues i on i.key = m.issue_key
	    where m.id = ` + store.CastableUUID("s.id") + ` and m.deleted_at is null and ` + project("i.project_key") + ` offset 0)
	  else false end)`
}

// searchBM25PostStands keeps out the search_items row of a comment or a message a delete has
// marked, for each of the two kinds kinds asks for (kinds is the set left out): the post's own
// row, read by its primary key, must stand with no deleted_at. A delete clears the post's body and
// stamps deleted_at in its own transaction and leaves the post's search_items row to the search
// items worker, which rewrites it a tick after the delete commits, and the row stands after that
// with the cleared body's empty vector. No search of the present answers or counts a deleted post
// once its delete commits, as a search at a cut answers none (searchAsOfBoundedPosts).
// The count and newest-list probes retain the planner shape measured below; the shared
// owner filter also checks standing posts in every scan before its limit.
//
// A post whose row is gone, which the worker has not removed yet, is left out too, as the arms
// leave it out. The probe asks whether the standing row's id is there (`is not null`), not
// whether its deleted_at is missing (`is null`), for the planner's sake: Postgres has no
// statistics of a subquery's value, and takes a test of it for null to hold for a small share of
// rows and a test for not null for nearly every row. The count of the keyword and meaning
// statements stops at searchTotalCap matches, so a probe asked as `is null` has the count's scan
// estimated to keep few of its rows and so to read far before it stops. That estimate can put
// the statement's custom plan past its generic plan, which a statement pgx prepares (it keeps
// each one a connection runs) then runs from its sixth run on, and whose count reads the GIN
// index for a negation whole. Asked as `is not null`, the probe leaves the estimate as it is
// (TestTheDeletedPostProbeLeavesTheCountsEstimateAsItIs, which gives what the other form cost).
//
// The probe reads the post's row through the table's primary key. The index of deleted posts
// (comments_deleted, messages_deleted), which the read at a cut probes, holds no heap fetch, but a
// probe naming `deleted_at is not null` let the planner read that partial index whole instead of
// by the id on a database holding few deleted posts
// (TestEverySearchStatementReadsEachGrowingTableThroughAnIndex), and a read of the whole index for
// each row grows with every post ever deleted. The probe is guarded by the row's kind, so a row of
// another kind reads no post table, and it reads the post's id from the row's as a comment's and a
// message's id is written there, a uuid's canonical spelling (store.CanonicalUUID).
func searchBM25PostStands(kinds searchKinds) string {
	var stands string
	for _, post := range [...]struct {
		kind  int
		table string
	}{{searchCommentKind, "comments"}, {searchMessageKind, "messages"}} {
		if kinds&(1<<post.kind) != 0 {
			continue
		}
		stands += `
     and (s.kind <> ` + store.QuoteLiteral(searchIndexedKinds[post.kind]) + ` or (select post.id from ` + post.table + ` post
            where post.id = ` + store.CanonicalUUID("s.id") + ` and post.deleted_at is null) is not null)`
	}
	return stands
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

// searchBM25NameQuery is the optional name query after the viewer and any covered scope.
func searchBM25NameQuery(p searchBM25Params) string {
	last := p.viewer
	if p.scope != 0 {
		last = p.scope
	}
	return searchParam(last + 1)
}

// searchBM25ReadSQL is the bm25 read: the best matches of the words, after every narrowing the
// search names and the reader's visibility, in two lists, the body list and the title list, each
// in BM25 order across every kind. Its ordered scans read one partial index a kind
// (searchBM25KindIndex, searchBM25KindNameIndex), each scan one subquery of one union, so a kind
// few of a common word's matches belong to keeps its own best contracts.SearchKindDepth matches
// rather than losing every place to another kind's: a body scan for each kind the search asks
// for, and a title scan for each of those that has a name (searchBM25RankedTitleScan). Beside
// them one scan reads the few names of those kinds that hold every word, through the name index
// over every kind (searchBM25FewTitlesScan). Each kind's index scores on its own kind's
// statistics, so the read uses scores over every kind when the all-kind indexes are built.
//
// The read gets a candidate's text score from an ordered scan of searchBM25Index
// (bm25_get_current_score), or scores the text when the scan is skipped by the scoreDepth logic
// below or does not reach it. Scoring from text reads and parses the whole text, about 108 ns a
// character: it took 485 ms of a 500 ms read of `outbox latency` on the load test's seed. While
// the all-kind index is missing, each body scan supplies its own kind's score; a title-only
// candidate is scored from text if its kind's text index exists, and has no text score otherwise.
//
// The index uses float4 scores. Unspilled rows also use exact document lengths, while spilled rows
// and text rescoring use fieldnorm-rounded lengths, exact only through 40 tokens. Scores can
// therefore differ by percent, not merely float4 rounding, and an item's rank can move on spill
// without an edit. With k1=1.2, b=0.75 and an average length of 300, a 95-token document's score
// differs by about 1.3%, and a 2,500-token document's by about 6%. The list's other keys
// (written_at, kind, id) order equal scores. Names are short, so the title list still scores them
// from text (searchBM25NameIndex). The `offset 0` keeps the planner from copying the fallback into
// both lists' branches and scoring one candidate twice.
//
// The body list holds the candidates the body scans found, by their text's score. The title list
// holds every candidate whose name holds every word of the query, whichever scan found it, by its
// name's score and then its text's: such a name says what the query asks for, and an item whose
// name holds only some of the words has them in its text too, where the body list ranks them.
// Without that gate a long question's one word in a title took the title list's first place, which
// fusion weighs as the body list's first. Where many names score alike (every spec document is
// named spec), their texts order them, so the best match among them leads the title list rather
// than whichever of them a title scan answered first; the title scans add the items whose names
// match and whose texts did not reach a body scan's depth. Each candidate meets the body list's own
// condition, its vector holding a word of the query, so both lists hold only items the count counts
// (searchBM25Totals): an issue's name splits its key ("srch 1042") where its vector does not, and a
// bare number then matched the name of an issue the count did not count. A query whose words hold
// no lexeme, stop words or none, and that writes conditions ("the -ferry") reads the newest items
// of each kind that meet its conditions as its body list instead, since BM25 has no word of it to
// score by, each kind's through an index in that order (searchBM25NewestSQL). A query of neither
// reads nothing.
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
// two references to it, or held the scan inside a further subquery. The statement of the present
// that ranks the page is a chain of CTEs, so it takes this read's answer as four arrays
// (searchBM25Top). The query text is a constant in the read's text, since the read runs over pgx's
// simple protocol (searchBM25ReadArguments): bound as a parameter, the same read took 515 ms on
// each run. The scan of searchBM25Index is a subquery in its FROM too.
//
// missing is the set of search indexes that are not built. A scan naming a missing bm25 index
// fails, and a list without its index may scan the whole table (store/README.md gives the measured
// cost). The read uses only valid indexes: each kind's body scan needs its own index, so its body
// list holds no item of a kind whose index is missing; the title list needs all three name indexes,
// and the newest list needs the btree index. While the all-kind text index is missing, candidates
// are scored on their own kind's index, so scores across kinds compare less well. A read the built
// indexes answer nothing of is "", and readBM25 runs no query. names says whether read uses the
// optional name-query argument; it depends only on kinds and missing, not project scope or window,
// so all four reads and the covered read use the same flag.
func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) (read string, names bool) {
	return searchBM25ReadSQLWith(projects, kinds, searchBM25ReadParams(window), missing)
}

// searchBM25CoveredReadSQL is the bm25 read of a command-bar run's covered statement:
// searchBM25ReadSQL with its author's scope bound after the viewer and before the optional name
// query, so an item of a project the scope does not cover takes no place in either list.
func searchBM25CoveredReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) (read string, names bool) {
	p := searchBM25ReadParams(window)
	p.scope = p.viewer + 1
	return searchBM25ReadSQLWith(projects, kinds, p, missing)
}

// searchBM25ReadSQLWith is searchBM25ReadSQL over the numbering p.
func searchBM25ReadSQLWith(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) (read string, names bool) {
	titles := searchBM25ReadsTitles(missing)
	filters := searchBM25Filters(projects, kinds, p)
	anyWord := `numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	nameQuery := searchBM25NameQuery(p)
	few, ranked := searchBM25TitleTests(nameQuery)
	allKindMissing := missing.Has(searchBM25Index)
	bodyScore, titleScore, scoreArray, groupScore, unnestScore, scoreField := "", "", "", "", "", ""
	if allKindMissing {
		bodyScore, titleScore = ", bm25_get_current_score() as score", ", null::float8 as score"
		scoreArray, groupScore = ", array_agg(score) as scores", ", min(score) as score"
		unnestScore, scoreField = ", found.scores", ", score"
	}
	var scans, named, scored []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		if !missing.Has(searchBM25KindIndex(kind)) {
			if allKindMissing {
				scored = append(scored, kind)
			}
			scans = append(scans, fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body%[6]s
   from search_items s
  where s.kind = %[1]s and %[2]s%[3]s
  order by s.text <@> to_bm25query($1, %[4]s)
  limit %[5]d)`, store.QuoteLiteral(kind), anyWord, filters, store.QuoteLiteral(searchBM25KindIndex(kind)), contracts.SearchKindDepth, bodyScore))
		}
		if titles && searchBM25Named(kind) {
			named = append(named, kind)
			scans = append(scans, searchBM25RankedTitleScan(kind, anyWord, filters, nameQuery, ranked, titleScore))
		}
	}
	if len(named) > 0 {
		scans = append(scans, searchBM25FewTitlesScan(named, anyWord, searchBM25Filters(projects, 0, p), nameQuery, few, titleScore))
	}
	var lists []string
	if len(scans) > 0 {
		// When the all-kind text index is missing, kind scans supply body scores. Title scans
		// supply null, which min skips, so a hit found by both keeps its body score. A title-only
		// candidate falls back to text scoring if its kind's text index exists.
		scoreScan, score := "", ""
		if allKindMissing {
			score = "coalesce(c.score, " + searchBM25KindScore(scored) + ")"
		} else {
			// Skip the scan when kind, status, author, since or until narrows the candidates: they can
			// stand deep in the all-kinds index. Kinds and until are fixed in this read's SQL; the CASE
			// checks status, author and since. The CASE must fold to an integer constant: pg_textsearch
			// 1.5.1 attaches its top-k seed hint only to an int8 Const limit. The simple protocol writes
			// these values as literals (searchBM25ReadArguments), allowing Postgres to fold it.
			scoreDepth := "0"
			if kinds == 0 && p.until == 0 {
				narrowed := fmt.Sprintf("%s <> '' or %s <> '' or %s::timestamptz is not null",
					searchParam(p.status), searchParam(p.author), searchParam(p.since))
				scoreDepth = fmt.Sprintf("case when %s then 0 else %d end", narrowed, searchBM25ScoreDepth)
			}
			scoreScan = fmt.Sprintf(`
         cross join lateral (select array_agg(g.item) as items, array_agg(g.score) as scores
                               from (select top.item, top.score
                                       from (select s.ctid as item, bm25_get_current_score() as score
                                               from search_items s
                                              order by (s.text || '') <@> to_bm25query($1, %[1]s)
                                              limit %[2]s) top
                                      where top.item = any(found.items)
                                      limit coalesce(cardinality(found.items), 0)) g) scored`, store.QuoteLiteral(searchBM25Index), scoreDepth)
			score = `coalesce(scored.scores[array_position(scored.items, c.item)],
                       ` + searchBM25TextScore(searchBM25Index) + `)`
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
          from (select array_agg(kind) as kinds, array_agg(id) as ids, array_agg(written_at) as written,
                       array_agg(name) as names, array_agg(body) as bodies, array_agg(item) as items%[6]s
                  from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                               any_value(item) as item%[7]s
                          from (%[1]s) candidates
                         group by kind, id) grouped) found%[2]s
         cross join lateral unnest(found.kinds, found.ids, found.written, found.names, found.bodies, found.items%[8]s)
                         as c(kind, id, written_at, name, body, item%[9]s)
         cross join lateral (select %[3]s as score offset 0) cs
         cross join lateral (select %[4]s as list, cs.score as first, null::float8 as second
                              where c.body%[5]s) v`,
			strings.Join(scans, "\nunion all\n"), scoreScan, score, store.QuoteLiteral(searchListKeyword), title,
			scoreArray, groupScore, unnestScore, scoreField))
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, filters))
	}
	if len(lists) == 0 {
		return "", false
	}
	return `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 order by list, first, second, written_at desc, kind, id`, titles && len(scans) > 0
}

// searchBM25ReadsTitles requires all three name indexes for the title list: the scans read each
// kind's index, while scores and the few-name scan read the index over every name.
func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(searchBM25NameIndex) && !missing.Has(searchBM25KindNameIndex("issue")) && !missing.Has(searchBM25KindNameIndex("document"))
}

// searchBM25KindScore scores a title-only candidate on its own built kind index when the all-kind
// index is missing. If its kind's body index is absent, it has no text score, and the title list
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
	return `bm25_text_bm25query_score((select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item),
                                                 to_bm25query($1, ` + store.QuoteLiteral(index) + `))`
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
func searchBM25RankedTitleScan(kind, anyWord, filters, nameQuery, ranked, scoreColumn string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body%[8]s
   from search_items s
  where s.kind = %[1]s and %[2]s and s.name <> ''
    and %[3]s
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[4]s
  order by s.name <@> to_bm25query(%[5]s, %[6]s)
  limit %[7]d)`, store.QuoteLiteral(kind), anyWord, ranked, filters, nameQuery,
		store.QuoteLiteral(searchBM25KindNameIndex(kind)), contracts.SearchKindDepth, scoreColumn)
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
func searchBM25FewTitlesScan(named []string, anyWord, filters, nameQuery, few, scoreColumn string) string {
	kinds := ""
	if len(named) < searchBM25NamedKinds {
		quoted := make([]string, len(named))
		for i, kind := range named {
			quoted[i] = store.QuoteLiteral(kind)
		}
		kinds = "(s.kind in (" + strings.Join(quoted, ", ") + ")) is true and "
	}
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body%[7]s
   from search_items s
  where s.ctid = any(array(%[1]s))
    and %[2]s
    and %[3]s%[4]s and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[6]s)`,
		searchBM25EveryWordNames(nameQuery, "n.ctid"), few, kinds, anyWord, nameQuery, filters, scoreColumn)
}

// searchBM25ScoreDepth is how many rows of searchBM25Index the read's scan visits at most.
// searchBM25ReadSQL decides whether it runs. A rare word's candidates lead the index, and the scan
// stops early once it has them all; a common word's can stand far apart in it. Each scanned row
// costs a heap read, so reaching the deepest candidate cost more than scoring every text. On a
// copy of production's shape (701,617 items) the unbounded scan took `spec` to 2.6 s, where scoring
// text took 547 ms (unscoped, warm). Measured there for five queries, each unscoped and in one
// project, fastest of five warm runs, at 5,000, 10,000 and 20,000 rows: 10,000 kept every one at
// or under the read that scores every text but `legion -spec` in one project (440 ms against
// 411 ms), and cut `outbox latency` from 760 ms to 69 ms and `model gateway` from 347 ms to
// 162 ms; 5,000 left `outbox latency` in one project at 392 ms, and 20,000 put `spec` at 543 ms.
const searchBM25ScoreDepth = 10000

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
// a Boolean scan of the name index over every kind, which indexes `name || ”`, so the test writes
// that expression. `@@` parses a name with default_text_search_config, which
// searchBM25ReadPlanSettings sets to english, the configuration of every bm25 index.
func searchBM25EveryWordNames(nameQuery, column string) string {
	return fmt.Sprintf(`select %[1]s from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', %[2]s)
                limit %[3]d`, column, nameQuery, contracts.SearchKindDepth+1)
}

// searchBM25NewestSQL is the body list of a query of conditions alone (searchBM25ReadSQL): for
// each kind the search asks for (kinds is the set it leaves out), that kind's newest
// contracts.SearchKindDepth items that meet the conditions and every narrowing of filters, newest
// first and then by id, each kind one subquery of the read's union, none of them a post a delete
// has marked (searchBM25PostStands). Each reads search_items_kind_written_at (store's
// searchIndexes), whose order within a kind is that order, and stops at its limit, so the
// conditions and the reader's visibility are tested on the items the index answers until the
// kind's depth is met, not on every item that meets the conditions.
func searchBM25NewestSQL(kinds searchKinds, filters string) string {
	var reads []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		reads = append(reads, fmt.Sprintf(`(select %[1]s as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = %[2]s and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[3]s%[5]s
  order by s.written_at desc, s.id
  limit %[4]d)`, store.QuoteLiteral(searchListKeyword), store.QuoteLiteral(kind), filters, contracts.SearchKindDepth,
			searchBM25PostStands(searchNoKind&^(1<<index))))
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
// searchOwnKeyLead), at their place in the body list. Each arm rechecks the live
// owner's access, including the named-key arm, because the read and page are
// separate statements. A deleted or missing candidate drops out as well.
func searchBM25Legs(projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys)) and ` + projects.ofReadable("i.project_key") + `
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
   where b.kind = 'document' and a.kind = 'doc' and ` + projects.ofReadable("a.project_key")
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
   where b.kind = 'comment' and c.deleted_at is null and ` + projects.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id")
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
   where b.kind = 'ask' and ` + projects.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id")
	message := `
  select 'message' as kind, b.list, m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, b.r
    from keyword_top b
    join messages m on m.id = ` + store.CastableUUID("b.id") + `
    join issues i on i.key = m.issue_key
   where b.kind = 'message' and m.deleted_at is null and ` + projects.ofReadable("i.project_key")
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

// searchBM25Totals is the totals CTE of a search of the present (displaymodel.SearchResponse.Total): the
// matching items counted to searchTotalCap, capped past it, plus the fused hits that count omits.
// While the GIN index the count reads is missing (missing holds searchBM25CountIndex, as while it
// builds after a deploy), the count reads the fused hits alone, by key, rather than scan search_items
// for every match, so the total is the number of hits the search found.
func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	words, must := searchParam(p.words), searchParam(p.must)
	matches := `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and s.search @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and s.search @@ ` + must + `::tsquery)`
	meets := matches + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	count := `(select count(*) from (select 1 from search_items s
   where ` + matches + searchBM25Filters(projects, kinds, p) + searchBM25PostStands(kinds) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched)`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused f
    where exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + meets + `))`
	}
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
// websearch_to_tsquery ANDs the words beside an operator, so a query that writes one requires its
// other words too: `alpha "beta gamma"` asks for alpha and the phrase, and `alpha beta -gamma` for
// both words without gamma. A parser whose default is OR would leave them optional; Postgres has
// none, and this is Postgres's documented reading, not a rule of this package's.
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
// scope is the author's scope of a command-bar run's covered search, which read it through the
// covered read (searchBM25CoveredReadSQL) and whose statement binds it last; empty for every other
// search.
type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
	scope             string
}

// searchBM25ReadArguments binds the read's arguments: words and filters, then the credential,
// viewer, any covered scope, and, when names is true, the name query. Name words use
// store.SearchNameWords so SRCH-1042, node.js and words split by an em space are normalized alike
// on both sides. pgx's simple protocol writes the words into the SQL text, making the query
// constant for pg_textsearch's ranked scan, and rejects an unused argument, so the name is bound
// only when the read uses it. Its quoting requires standard_conforming_strings on. It writes
// []byte as a bytea literal, so the credential and viewer JSON are passed as strings.
func searchBM25ReadArguments(parameters searchParameters, engine searchEngine, names bool) []any {
	arguments := []any{pgx.QueryExecModeSimpleProtocol, engine.ranked, parameters.projectArgument(),
		engine.conditions, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	credential := refs.VisibilityArg(parameters.who)
	if encoded, ok := credential.([]byte); ok {
		credential = string(encoded)
	}
	arguments = append(arguments, credential, string(access.VisibilityArgument(parameters.viewer)))
	if parameters.goingScope != "" {
		arguments = append(arguments, parameters.goingScope)
	}
	if names {
		arguments = append(arguments, store.SearchNameWords(engine.ranked))
	}
	return arguments
}

// readBM25 runs the bm25 read for parameters in tx, the transaction its statement then runs in, so
// both read one snapshot's search_items. tx bounds each statement to bound (searchScanSettings), and
// once the read has answered, readBM25 bounds the rest of tx to what the read left of it, so the
// read and the statement after it together run within the one bound a search has, as a single
// statement did. A read that used all of it leaves the statement 1 ms (store.StatementTimeout),
// which Postgres ends as it ends any statement past its bound (searchStatementEnded). The caller
// applies searchBM25ReadPlanSettings when it opens the transaction. The reset and remaining
// timeout go together in one message afterward, even when no built index answers any list and the
// read runs no query (TestEmptyBM25ReadRestoresPlanSettings). A nil engine occurs when a test calls
// a runner or readBM25 directly; production reads it in searchAnswer or runSearch before opening
// this transaction.
func readBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	started := time.Now()
	statements := parameters.statements()
	statement := statements.bm25Read
	switch several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil; {
	case parameters.goingScope != "":
		// A covered search names one project or none and no end to the window
		// (runKeywordSearch), and reads the read its covered statement takes.
		statement = statements.bm25CoveredRead
	case several && until:
		statement = statements.bm25ReadSeveralUntil
	case several:
		statement = statements.bm25ReadSeveral
	case until:
		statement = statements.bm25ReadUntil
	}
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
	read := searchBM25Read{engine: engine}
	if statement != "" {
		rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine, statements.bm25ReadNames)...)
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
	read.scope = parameters.goingScope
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
// index under any other.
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
// arguments, then the ranked words and the conditions the capped count reads (the read's
// searchEngine), then the bm25 read's answer as four arrays (searchBM25ParamsFor), and last, for a
// covered statement, the author's scope its read took (searchBM25Read.scope,
// goingCoveredKeywordScopeParam and goingCoveredMeaningScopeParam). A read that found nothing binds
// four empty arrays.
func searchBM25StatementArguments(arguments []any, read searchBM25Read) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written)
	if read.scope != "" {
		arguments = append(arguments, read.scope)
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
