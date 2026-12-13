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

// searchBM25CountIndex is the GIN index the capped count reads through dispatch_bm25_matches.
// While it is missing, the count is that of the hits the search found (searchBM25Totals).
// store.searchIndexes holds its statement, and the owner renderer dispatch_bm25_sql names every
// other search index the read uses.
const searchBM25CountIndex = "search_items_search"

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

// searchBM25Params holds parameter positions for the ranked words (words, searchEngine.ranked),
// conditions (must, searchEngine.conditions), status, author, date window (since and until,
// with until 0 for no end), and acting credential (seen). A page statement also binds the bm25
// read's answer at top: list, kind, id and written-time arrays (searchBM25StatementArguments).
// The candidate read binds its name query after seen (searchBM25ReadArguments); its viewer comes
// from the transaction, not an argument.
type searchBM25Params struct {
	words, must, status, author, since, until, seen, top int
}

// searchBM25ParamsFor numbers a page statement's parameters: searchQOpenerIn binds own_keys at
// base, then status, author, updated_since and, under searchUntil, updated_to. The acting
// credential is at seen and q's viewer at seen+1. searchBM25StatementArguments appends the ranked
// words at seen+2, conditions at seen+3, and the read's four arrays at top (seen+4) through top+3.
func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, words: seen + 2, must: seen + 3, top: seen + 4}
	if window == searchUntil {
		p.until = base + 4
	}
	return p
}

// searchBM25ReadParams numbers the read's parameters: words, project, conditions, the three
// filters, the window's end where it names one, the acting credential, and the name query.
func searchBM25ReadParams(window searchWindow) searchBM25Params {
	p := searchBM25Params{words: 1, must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == searchUntil {
		p.until, p.seen = 7, 8
	}
	return p
}

// searchBM25NameQuery is the parameter of the bm25 read that binds the query as a name reads it
// (searchBM25ReadArguments, store.SearchNameWords): the one after the acting credential.
func searchBM25NameQuery(p searchBM25Params) string { return "$" + strconv.Itoa(p.seen+1) }

// searchBM25ReadSQL calls the owner-run F3 candidate step over the class-X search projection.
// It keeps each kind's best body matches, ranked or few-name title candidates, and newest
// matches for conditions alone. The shared typed SQL renderer in migration
// 20261211145959_bm25_candidates applies canonical item visibility, the graph's author
// reservation and every live-owner/filter test before each candidate or count limit.
//
// Inside that owner function, each candidate carries its CTID rather than its text. One ordered
// scan of search_items_bm25 supplies candidate scores through bm25_get_current_score, and a
// candidate the scan does not reach is scored from its text. Scoring from text reads and parses
// the whole text, about 108 ns a character: it took 485 ms of a 500 ms read of `outbox latency`
// on the load test's seed. Both lists read the one score; OFFSET 0 keeps the planner from
// copying the fallback into both lists' branches and scoring one candidate twice. While
// search_items_bm25 is missing, each body scan supplies its own kind's score, on that kind's
// statistics, so scores across kinds compare less well; a title-only candidate is scored from
// its text on its kind's text index where that index is built, and has no text score otherwise.
//
// The index uses float4 scores. Unspilled rows use exact document lengths, while spilled rows
// and text rescoring use fieldnorm-rounded lengths, exact only through 40 tokens. Scores can
// therefore differ by percent, not merely float4 rounding, and an item's rank can move on spill
// without an edit. With k1=1.2, b=0.75 and an average length of 300, a 95-token document's score
// differs by about 1.3%, and a 2,500-token document's by about 6%. The list's other keys
// (written_at, kind, id) order equal scores. Names are short, so the title list still scores
// them from text against search_items_name_bm25.
//
// The owner renderer decides the score scan's depth, writing an integer literal: pg_textsearch
// 1.5.1 attaches its top-k seed hint only to an int8 Const limit. It skips the scan for a caller
// who does not read every row and when kind, status, author, since or until narrows the read.
// Otherwise its score_depth_cap bounds the scan. A rare word's candidates lead the index, and
// the scan stops early once it has them all; a common word's can stand far apart in it. Each
// scanned row costs a heap read, so reaching the deepest candidate cost more than scoring every
// text. On a copy of production's shape (701,617 items) the unbounded scan took `spec` to 2.6 s,
// where scoring text took 547 ms (unscoped, warm). Measured there for five queries, each unscoped
// and in one project, fastest of five warm runs, at 5,000, 10,000 and 20,000 rows: 10,000 kept
// every one at or under the read that scores every text but `legion -spec` in one project
// (440 ms against 411 ms), and cut `outbox latency` from 760 ms to 69 ms and `model gateway`
// from 347 ms to 162 ms; 5,000 left `outbox latency` in one project at 392 ms, and 20,000 put
// `spec` at 543 ms.
//
// Each candidate's vector must hold a lexeme of the ranked words. The ordered index scan meets
// that by construction, and searchBM25ReadPlanSettings holds the read to that plan; the condition
// keeps the answer right on another plan, where pg_textsearch 1.5.1 answers non-matches at score
// 0. It cost the index scan 3 ms of 7.5 ms on 74,500 items; filtering on the score instead cost
// 510 ms, since selecting the score scores each row again.
//
// pg_textsearch 1.5.1 needs each ordered scan in a FROM subquery and its query as a literal,
// not in a CTE or a bound EXECUTE parameter, to keep Block-Max WAND. The same ordered, limited
// scan over 74,500 items took 5.4 ms as a statement or a FROM subquery and 512 ms in a CTE,
// whether materialized explicitly, by two references, or containing a further subquery. Bound
// as a parameter, the same read took 515 ms on each run. The internal renderer quotes typed
// inputs into those scans; no caller supplies SQL. Only keys, list/rank and the cached written_at
// leave the owner step. Original items are re-read by primary key under row security. Sorting
// by that per-list rank preserves searchBM25Top's input order.
//
// missing is the set of search indexes that are not built (server.searchIndexesMissing), which
// the read hands the renderer by name (searchBM25Inputs). A scan that names a missing bm25 index
// fails, and a list read without its index can read the whole table (store/README.md gives the
// measured cost), so the renderer names only built indexes: a kind's body scan needs that kind's
// own index, so the body list holds no item of a kind whose index is missing; the title list
// needs all three name indexes; and the newest list needs the btree index. Where the built
// indexes answer no list, the renderer's statement reads nothing and the read answers no
// candidate.
func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds, missing store.SearchIndexSet) string {
	p := searchBM25ReadParams(window)
	return `select list, kind, id, written_at from public.dispatch_bm25_candidates(` +
		searchBM25Inputs(projects, kinds, p, searchBM25NameQuery(p), missing) + `) order by list, rank desc`
}

// searchBM25Inputs binds the typed owner candidate/count interface. Authorization is the
// existing policy rule over the transaction's viewer, not a second viewer argument. The
// renderer quotes these values into the index's literal query; it accepts no statement text.
// The last input names the search indexes missing, as literals in the statement's text, so each
// set of kinds and missing indexes runs statements of its own (searchKinds.statementsAround).
func searchBM25Inputs(projects searchProjectScope, kinds searchKinds, p searchBM25Params, nameQuery string, missing store.SearchIndexSet) string {
	project := `$2::text[]`
	if projects == searchOneProject {
		project = `case when $2::text = '' then array[]::text[] else array[$2::text] end`
	}
	until := `null::timestamptz`
	if p.until != 0 {
		until = searchParam(p.until) + `::timestamptz`
	}
	var asked []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			asked = append(asked, store.QuoteLiteral(kind))
		}
	}
	absent := missing.Names()
	for i, name := range absent {
		absent[i] = store.QuoteLiteral(name)
	}
	return searchParam(p.words) + `::text, ` + project + `, ` +
		searchParam(p.must) + `::text, ` + searchParam(p.status) + `::text, ` +
		searchParam(p.author) + `::text, ` + searchParam(p.since) + `::timestamptz, ` + until + `, ` +
		searchParam(p.seen) + `::jsonb, ` + nameQuery + `::text, array[` + strings.Join(asked, ", ") + `]::text[], ` +
		strconv.Itoa(contracts.SearchKindDepth) + `::integer, ` + strconv.Itoa(searchTotalCap) + `::integer, array[` +
		strings.Join(absent, ", ") + `]::text[]`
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
// UUID casts and the ask's document address are computed behind OFFSET 0 before the reads that
// compare them, so those comparisons see plain UUID columns under row security. Each item row
// and each issue reread is a keyed lateral probe, not a join the planner can turn into a
// whole-table scan: a join leaves the planner free to fold the cast back into the join's
// condition, and under row security a condition that passes a column to a function that is not
// leakproof cannot become an index condition, so the key reaches each probe as a parameter.
func searchBM25Legs(projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r
    from keyword_top b
    join lateral (select * from issues i where i.key = b.id offset 0) i on true, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys)) and ` + projects.ofReadable("i.project_key") + `
  union all
  select 'issue', ` + store.QuoteLiteral(searchListKeyword) + `, i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = ` + store.QuoteLiteral(searchListKeyword) + ` and b.kind = 'issue' and b.id = i.key), 0)
    from q, unnest(q.own_keys) as named(key)
    join lateral (select * from issues i where i.key = named.key offset 0) i on true
   where ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
	document := `
  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r
    from keyword_top b
    cross join lateral (select ` + store.CastableUUID("b.id") + ` as id offset 0) item_key
    join lateral (select * from artifacts a where a.id = item_key.id offset 0) a on true
    left join lateral (select * from issues i where i.key = a.issue_key offset 0) i on true
    join projects p on p.key = a.project_key
   where b.kind = 'document' and a.kind = 'doc' and ` + projects.ofReadable("a.project_key")
	comment := `
  select 'comment' as kind, b.list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, b.r
    from keyword_top b
    cross join lateral (select ` + store.CastableUUID("b.id") + ` as id offset 0) item_key
    join lateral (select * from comments c where c.id = item_key.id offset 0) c on true
    left join lateral (select * from issues i where i.key = c.issue_key offset 0) i on true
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
    cross join lateral (select ` + store.CastableUUID("b.id") + ` as id offset 0) item_key
    join lateral (select * from asks k where k.id = item_key.id offset 0) k on true
    left join lateral (select * from issues i where i.key = k.issue_key offset 0) i on true
    cross join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) document_address
    left join artifacts a on a.id = document_address.id
    left join projects p on p.key = a.project_key
   where b.kind = 'ask' and ` + projects.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id")
	message := `
  select 'message' as kind, b.list, m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, b.r
    from keyword_top b
    cross join lateral (select ` + store.CastableUUID("b.id") + ` as id offset 0) item_key
    join lateral (select * from messages m where m.id = item_key.id offset 0) m on true
    join lateral (select * from issues i where i.key = m.issue_key offset 0) i on true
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
// builds after a deploy), the count reads the fused hits alone, each by its key
// (dispatch_bm25_item_matches_for_projects), rather than scan search_items for every match, so the total is
// the number of hits the search found; the renderer behind dispatch_bm25_matches reads no row
// without that index.
func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	words, must := searchParam(p.words), searchParam(p.must)
	meets := `public.dispatch_bm25_item_matches_for_projects(f.kind, f.id, ` + words + `, ` + must + `, true, (select public.dispatch_viewer_projects()))`
	count := `(select count(*) from public.dispatch_bm25_matches(` +
		searchBM25Inputs(projects, kinds, p, `''`, missing) + `))`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused f
    where exists (select from ` + meets + `))`
	}
	unmatched := `(select count(*) from fused f
    where not exists (select from ` + meets + `))`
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
// A meaning hit meets the conditions the query writes, as a keyword hit does:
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
      or exists (select from public.dispatch_bm25_item_matches_for_projects(k.kind, k.id, '', ` + must + `, false, (select public.dispatch_viewer_projects())))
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

// searchBM25Read is the bm25 read's answer: each candidate's list, kind, id and written time, in the
// read's order (searchBM25ReadSQL), which a statement of the present binds as four arrays, and the
// query's reading (readSearchEngine), whose ranked words and conditions the statement binds too.
type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
}

// searchBM25ReadArguments is the bm25 read's arguments, in searchBM25ReadParams' order, with the
// ranked words and the conditions of engine, then the ranked words as a name writes them
// (store.SearchNameWords). One normalisation in Go makes a name and its query read alike.
// The acting credential is JSON text rather than bytea under the simple protocol; the
// transaction already carries the request viewer used by the canonical policy functions.
// pgx's simple protocol refuses an argument the statement does not name, and the read's call
// names every one of them whatever indexes are missing (TestBM25ReadArgumentsMatchEveryBuildStep).
func searchBM25ReadArguments(parameters searchParameters, engine searchEngine) []any {
	arguments := []any{pgx.QueryExecModeSimpleProtocol, engine.ranked, parameters.projectArgument(),
		engine.conditions, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	credential := refs.VisibilityArg(parameters.who)
	if encoded, ok := credential.([]byte); ok {
		credential = string(encoded)
	}
	return append(arguments, credential, store.SearchNameWords(engine.ranked))
}

// readBM25 runs the bm25 read for parameters in tx, the transaction its statement then runs in, so
// both read one snapshot's search_items. tx bounds each statement to bound (searchScanSettings), and
// once the read has answered, readBM25 bounds the rest of tx to what the read left of it, so the
// read and the statement after it together run within the one bound a search has, as a single
// statement did. A read that used all of it leaves the statement 1 ms (store.StatementTimeout),
// which Postgres ends as it ends any statement past its bound (searchStatementEnded). The caller
// applies searchBM25ReadPlanSettings when it opens the transaction. The reset and remaining
// timeout go together in one message afterward, also where no built index answers any list and
// the renderer's statement reads nothing (TestEmptyBM25ReadRestoresPlanSettings). A nil engine
// occurs when a test calls a runner or readBM25 directly; production reads it in searchAnswer or
// runSearch before opening this transaction.
func readBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	started := time.Now()
	statements := parameters.statements()
	statement := statements.bm25Read
	switch several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil; {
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
	rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine)...)
	if err != nil {
		return searchBM25Read{}, err
	}
	read, err := scanBM25Read(rows, engine)
	if err != nil {
		return searchBM25Read{}, err
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset+"; "+store.StatementTimeoutSetting(bound-time.Since(started))); err != nil {
		return searchBM25Read{}, err
	}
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
// is the configuration the owner-rendered title scans' `@@` parses a name with: english,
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
// searchEngine), then the bm25 read's answer as four arrays (searchBM25ParamsFor). A read that
// found nothing binds four empty arrays.
func searchBM25StatementArguments(arguments []any, read searchBM25Read) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	return append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written)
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
// once every one is built. The search reads around them (dispatch_bm25_sql, searchBM25Totals):
// under load a background build can take over an hour. Its answer says it read around them
// (contracts.SearchDegradedIndexesBuilding, runSearch). A search at a past time reads none of
// these indexes and reads no catalog here. Nothing drops an index at run time, so the server
// reads the catalog only until it reads every index built (server.searchIndexesBuilt). This
// deployment-wide read uses the system store; the BM25 read and page still use the request store
// under their caller's viewer.
func (s *server) searchIndexesMissing(ctx context.Context) (store.SearchIndexSet, error) {
	if s.searchIndexesBuilt.Load() {
		return 0, nil
	}
	missing, err := s.deps.System.MissingSearchIndexes(ctx)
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
// the server reads the flag only until it reads it true (server.searchItemsFilled), on the system
// store as deployment bookkeeping, not as a content read. A fill whose
// record is gone (store.ErrSearchItemsFillGone) leaves whether the table holds every item unknown,
// and its loop stops for good (RunSearchItemsFill), so search refuses the same way and logs that
// the record must be restored.
func (s *server) searchItemsReady(ctx context.Context) error {
	if s.searchItemsFilled.Load() {
		return nil
	}
	done, err := s.deps.System.SearchItemsFillDone(ctx)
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
// write committed before it. The drain is the worker's deployment-wide bookkeeping, so it runs
// on the system store even when a request starts it; no item or rank is returned to that request.
func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	for {
		taken, err := s.deps.System.DrainSearchItemsQueue(ctx)
		if err != nil {
			return err
		}
		if taken < store.SearchItemsQueueBatch {
			return nil
		}
	}
}
