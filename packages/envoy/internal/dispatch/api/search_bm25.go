package api

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The keyword half of a search of the present ranks by BM25 (dispatch://INFRA-8556, the design of
// dispatch://INFRA-4896, "The keyword half"): one bm25 index over search_items, every kind's item
// in one table (migration 20261208053703_search_items_bm25), answers the query's best matches in
// score order through Block-Max WAND and stops at the depth the search reads. Before it, each
// keyword arm ranked and counted every match of the query, reading each match's tsvector for
// ts_rank_cd, and a common word's tens of thousands of matches took most searches past the
// server's 15 s bound.
//
// What matches. Any word of the query may match, and BM25 ranks the matches: an item scores higher
// for each word of the query it holds, most for a rare one, with nothing refused for missing a
// word. A quoted phrase and a -word are conditions, not words to rank by: an item must hold each
// phrase and none of the excluded words (searchMustText), which `search @@ websearch_to_tsquery(...)`
// tests on the candidates the index answers. OR needs no rule of its own, since any word already
// matches.
//
// What a hit carries. keyword_top (searchBM25Top) is the bm25 read: each candidate's kind, id,
// written time and place, after every narrowing the search names (project, kinds, status, author,
// the date window, the conditions) and the reader's visibility, so a filtered search reads the
// best matches it keeps rather than a page of others with the rest struck out. The arms
// (searchBM25Legs) join those candidates to their own tables for the columns every search arm
// carries, in buildSearchKeywordLegs' column shape, so ranked, the page and its snippet read them
// as they read any arm.

// searchBM25Index is the bm25 index of search_items' text the body list reads, and
// searchBM25NameIndex the partial one of their names the title list reads
// (20261208053703_search_items_bm25, 20261208053705_search_items_name_bm25).
const (
	searchBM25Index     = "search_items_bm25"
	searchBM25NameIndex = "search_items_name_bm25"
)

// The lists of a search of the present (model.SearchResult has no list; legs and fused read it):
// the body list ranks an item's text by BM25, the title list its name, and the meaning list its
// windows by cosine similarity. Fusion sums a hit's reciprocal place over the lists that hold it
// (searchBM25FusedSQL).
const (
	searchListKeyword = "keyword"
	searchListTitle   = "title"
)

// searchTotalCap is how many matches a search counts at most (contracts.SearchTotalCap says why).
// The answer says the count stopped there (model.SearchResponse.TotalCapped).
const searchTotalCap = contracts.SearchTotalCap

// searchBM25Params is where a statement binds what the bm25 read narrows by: the plain words it
// ranks by (words), the conditions an item must meet (must, searchMustText), q's three filters and
// the date window's end (status, author, since, until; until is 0 where the statement names no
// end), and the acting credential (seen). A statement of the present also binds the read's answer
// after them (top): three arrays, each candidate's kind, id and written time, in BM25 order.
type searchBM25Params struct {
	words, must, status, author, since, until, seen, top int
}

// searchBM25ParamsFor is the numbering of a statement whose opener binds its own four from base
// (searchQOpenerIn: own_keys at base, then status, author and updated_since, and updated_to fifth
// under searchUntil) and the acting credential at seen, with the words and the conditions after it
// and the read's four arrays after those (searchBM25StatementArguments).
func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, words: seen + 1, must: seen + 2, top: seen + 3}
	if window == searchUntil {
		p.until = base + 4
	}
	return p
}

// searchBM25ReadParams is the numbering of the bm25 read itself (searchBM25ReadSQL): the words at
// $1, the project or projects at $2, where searchProjectScope.of reads them, the conditions, the
// three filters, the date window's end where it has one, and the acting credential last
// (searchBM25ReadArguments).
func searchBM25ReadParams(window searchWindow) searchBM25Params {
	p := searchBM25Params{words: 1, must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == searchUntil {
		p.until, p.seen = 7, 8
	}
	return p
}

// searchBM25Filters is the narrowing of a search_items row s that keyword_top and the count share:
// the project, the kinds, q's three filters, the date window's end, the conditions the query
// writes (must) and the reader's visibility of the row's node. An issue's written time is its
// issue's updated_at, as the issue arm has always read it (searchRowFilters), and search_items
// holds its created_at, so the date window reads the issue itself.
func searchBM25Filters(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ` + projects.of("s.project_key") + searchBM25KindFilter(kinds) + `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ($` + strconv.Itoa(p.author) + ` = '' or s.author->>'id' = $` + strconv.Itoa(p.author) + `)
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	return filter + `
     and ($` + strconv.Itoa(p.must) + ` = '' or s.search @@ websearch_to_tsquery('english', $` + strconv.Itoa(p.must) + `))
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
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

// searchBM25AskedKinds is how many kinds a search asks for: the read takes
// contracts.SearchKindDepth candidates for each of them, the depth each kind's arm read before.
func searchBM25AskedKinds(kinds searchKinds) int {
	asked := 0
	for index := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			asked++
		}
	}
	return asked
}

// searchBM25ReadSQL is the bm25 read: the best matches of the words, in BM25 order, after every
// narrowing the search names and the reader's visibility, in two lists, each its own subquery of
// one union: the body list, contracts.SearchKindDepth deep for each asked kind, and the title list,
// as deep for each asked kind that has a name (an issue and a document). The title list holds only
// a name that holds every word of the query: such a name says what the query asks for, and an item
// whose name holds some of the words has them in its text too, where the body list ranks them.
// Without that gate a long question's one word in a title took the title list's first place, which
// fusion weighs as the body list's first. Each title list item also meets the body list's own
// condition, its vector holding a word of the query, so both lists hold only items the count counts
// (searchBM25Totals): an issue's name splits its key ("srch 1042") where its vector does not, and a
// bare number then matched the name of an issue the count did not count. A query whose words hold
// no lexeme, stop words or none, and that writes conditions ("the -ferry") reads the newest items
// that meet its conditions as its body list instead, since BM25 has no word of it to score by. A
// query of neither reads nothing.
//
// The body list holds only an item whose vector holds a lexeme of one of the words. The ordered
// index scan meets that by construction, and readBM25 holds the read to that plan
// (searchBM25ReadPlanSettings); the condition keeps the answer right on any other plan, where
// pg_textsearch 1.5.1 answers the rows that hold no word at score 0. It cost the index scan 3 ms of
// 7.5 ms on 74,500 items (2026-12-08); filtering on the score instead cost 510 ms, since selecting
// the score scores each row again.
//
// It is a statement of its own, at the top level of its query, because pg_textsearch 1.5.1, the
// version Cloud SQL offers, takes its ranked top-k path only there. The same ordered, limited scan
// over the same 74,500-item corpus took 5.4 ms as a statement or a subquery in its FROM, and 512 ms
// in a CTE, whether that CTE was materialized by its own word, by two references to it, or held the
// scan inside a further subquery; the two lists in one union took 6.4 ms (EXPLAIN ANALYZE,
// measured 2026-12-08). The statement of the present that ranks the page is a chain of CTEs, so it
// takes this read's answer as four arrays (searchBM25Top). The query text is a constant in the
// read's text, since the read runs over pgx's simple protocol (searchBM25ReadArguments): bound as
// a parameter, the same read took 515 ms on each run.
func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	p := searchBM25ReadParams(window)
	filters := searchBM25Filters(projects, kinds, p)
	body := fmt.Sprintf(`(select %[1]s as list, s.kind, s.id, s.written_at
   from search_items s
  where numnode(websearch_to_tsquery('english', $1)) > 0 and s.search @@ websearch_to_tsquery('english', regexp_replace($1, '\s+', ' or ', 'g'))%[2]s
  order by s.text <@> to_bm25query($1, %[3]s)
  limit %[4]d)
union all
(select %[1]s, s.kind, s.id, s.written_at
   from search_items s
  where numnode(websearch_to_tsquery('english', $1)) = 0 and $3 <> ''%[2]s
  order by s.written_at desc, s.kind, s.id
  limit %[4]d)`, store.QuoteLiteral(searchListKeyword), filters, store.QuoteLiteral(searchBM25Index),
		contracts.SearchKindDepth*searchBM25AskedKinds(kinds))
	named := searchBM25NamedKinds(kinds)
	if named == 0 {
		return body
	}
	return body + fmt.Sprintf(`
union all
(select %[1]s, s.kind, s.id, s.written_at
   from search_items s
  where numnode(websearch_to_tsquery('english', $1)) > 0 and s.name <> ''
    and s.search @@ websearch_to_tsquery('english', regexp_replace($1, '\s+', ' or ', 'g'))
    and to_tsvector('english', s.name) @@ websearch_to_tsquery('english', $1)%[2]s
  order by s.name <@> to_bm25query($1, %[3]s)
  limit %[4]d)`, store.QuoteLiteral(searchListTitle), filters, store.QuoteLiteral(searchBM25NameIndex),
		contracts.SearchKindDepth*named)
}

// searchBM25NamedKinds is how many of the kinds a search asks for have a name the title list
// reads: an issue and a document (store.searchItemSources; the others' names are empty).
func searchBM25NamedKinds(kinds searchKinds) int {
	named := 0
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 && (kind == "issue" || kind == "document") {
			named++
		}
	}
	return named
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
// searchOwnKeyLead), at their place in the body list. A candidate whose item is gone, which the
// search items worker has not removed yet, joins no row and drops out.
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
   where i.key = named.key and ` + projects.of("i.project_key") +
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
   where b.kind = 'document'`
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
   where b.kind = 'comment'`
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
   where b.kind = 'message'`
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message})
}

// searchBM25FusedSQL is the one score a search of the present ranks every hit by: reciprocal rank
// fusion of its lists, the body and title lists (BM25, searchBM25ReadSQL) and the meaning list
// (cosine similarity), each one list across every kind (dispatch://INFRA-4896's design, "Fusion").
// A hit's place in a list is its place by that list's own score among the list's distinct hits,
// each hit at its best window, and the hit scores the sum of 1/($8 + place) over the lists that
// hold it: a hit more lists hold is above one fewer lists hold at the same places. $8 is
// searchFusionK, 60. The related-item check fuses its own two legs the same way (relatedFusedSQL).
//
// An issue the query names by key leads, and the issues it names lead in the order of q.own_keys,
// project order (searchOwnIssueKeys), whatever their places in the lists: such an issue scores
// searchOwnKeyLead + 1/(1 + its position in q.own_keys), above any sum the lists can give (3/61),
// and the list places a split key gave it in the body list cannot reorder two named issues.
var searchBM25FusedSQL = fmt.Sprintf(`fused as (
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
`, searchOwnKeyLead)

// searchBM25Totals is the totals CTE of a search of the present: total is how many items match the
// query under the search's every narrowing, counted through search_items_search up to
// searchTotalCap + 1 (capped says the count stopped there and total is the cap), and the hits the
// page holds that match no word of it besides; reachable is how many hits the pages can return.
// An item matches a query with words where its vector holds a lexeme of one of them: the words of
// `words`, read as their OR. A query of conditions alone has no word, and an item matches it where
// it meets the conditions, which the narrowing already tests (searchBM25Filters).
//
// A hit that matches no word is an issue the query names by key whose own text holds no lexeme of
// it (the bare number 1042 names SRCH-1042, whose vector holds 'srch-1042'), and, in a meaning
// statement, a hit the meaning list alone found. Both lists hold only items that match, so these
// are the hits the count does not count.
func searchBM25Totals(projects searchProjectScope, kinds searchKinds, p searchBM25Params) string {
	words, must := searchParam(p.words), searchParam(p.must)
	matches := `(numnode(websearch_to_tsquery('english', ` + words + `)) > 0 and s.search @@ websearch_to_tsquery('english', regexp_replace(` + words + `, '\s+', ' or ', 'g'))
          or numnode(websearch_to_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and s.search @@ websearch_to_tsquery('english', ` + must + `))`
	count := `(select count(*) from (select 1 from search_items s
   where ` + matches + searchBM25Filters(projects, kinds, p) + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched)`
	// The page's hits the count did not count: those that fail the count's own predicate, its words
	// and its conditions. Every hit already meets the search's filters and the reader's visibility.
	unmatched := `(select count(*) from fused f
    where not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ` + matches + `
                        and (` + must + ` = '' or s.search @@ websearch_to_tsquery('english', ` + must + `))))`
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
// row in each), the capped count and the page.
func searchBM25QueryBody(projects searchProjectScope, window searchWindow, kinds searchKinds, exclude string, p searchBM25Params) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p) + searchPageAndTailReading("legs_unique", searchPresentTexts, "", p.seen)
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
// keyword_top, kinds over the BM25 legs and the meaning arms, each kind's best $7 of each list,
// fused by rank, one row a hit (legs_unique, the meaning hit's window where one list found it at
// its window), the capped count and the page.
//
// A meaning hit meets the conditions the query writes, as a keyword hit does (searchBM25Filters):
// it must hold each quoted phrase and none of the excluded words, tested on the item's vector in
// search_items before the hit takes a place in its list, so a hit the conditions leave out takes no
// place a hit that meets them would have had. The test reads one search_items row by its key for
// each meaning candidate, and only for a query that writes a condition.
func searchBM25MeaningPage(projects searchProjectScope, window searchWindow, kinds searchKinds, exclude string, p searchBM25Params) string {
	var arms strings.Builder
	arms.WriteString(searchBM25Legs(projects, window, kinds))
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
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
                    and s.search @@ websearch_to_tsquery('english', ` + must + `))
),
legs as (
  select * from ranked where pos <= $7
),
` + searchBM25FusedSQL + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p) + searchPageAndTailReading("legs_unique", searchPresentTexts, "", p.seen)
}

// searchPhrasePattern is a quoted phrase of a query as websearch_to_tsquery reads one: the text
// between a pair of double quotes.
var searchPhrasePattern = regexp.MustCompile(`"([^"]*)"`)

// searchMustText is the conditions a query writes, as the text websearch_to_tsquery reads them:
// each quoted phrase, quoted again, and each -word outside every phrase, and the empty text where
// the query writes none. A phrase of no word of anyone's (`""`) is no condition. A dash inside a
// phrase is the phrase's own, as websearch_to_tsquery reads it (`"red -ferry"` is the phrase red
// ferry), so the -words are read from the text with its phrases taken out, not from
// readSearchQuery's tokens, which count a dash inside quotes as an excluded word.
func searchMustText(q string) string {
	var parts []string
	for _, match := range searchPhrasePattern.FindAllStringSubmatch(q, -1) {
		if searchHasWordRune(match[1]) {
			parts = append(parts, `"`+match[1]+`"`)
		}
	}
	for _, token := range strings.Fields(searchPhrasePattern.ReplaceAllString(q, " ")) {
		if word, excluded := strings.CutPrefix(token, "-"); excluded && searchHasWordRune(word) {
			parts = append(parts, "-"+word)
		}
	}
	return strings.Join(parts, " ")
}

// searchBM25Read is the bm25 read's answer: each candidate's list, kind, id and written time, in the
// read's order (searchBM25ReadSQL), which a statement of the present binds as four arrays.
type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
}

// searchBM25ReadArguments is the bm25 read's arguments, in searchBM25ReadParams' order, sent over
// pgx's simple protocol, which writes each into the read's text as a quoted literal, so the query
// pg_textsearch ranks by is a constant there (searchBM25ReadSQL says why). The server runs with
// standard_conforming_strings on, which that quoting needs. The simple protocol writes a []byte as
// a bytea literal, and the acting credential is JSON in a []byte (refs.VisibilityArg) that the
// read reads as jsonb, so it goes as that JSON's text.
func searchBM25ReadArguments(parameters searchParameters) []any {
	reading := parameters.queryReading()
	arguments := []any{pgx.QueryExecModeSimpleProtocol, strings.Join(reading.words, " "), parameters.projectArgument(),
		searchMustText(parameters.text), parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	credential := refs.VisibilityArg(parameters.who)
	if encoded, ok := credential.([]byte); ok {
		credential = string(encoded)
	}
	return append(arguments, credential)
}

// readBM25 runs the bm25 read for parameters in tx, the transaction its statement then runs in, so
// both read one snapshot's search_items. tx bounds each statement to bound (searchScanSettings), and
// once the read has answered, readBM25 bounds the rest of tx to what the read left of it, so the
// read and the statement after it together run within the one bound a search has, as a single
// statement did. A read that used all of it leaves the statement 1 ms (store.StatementTimeout),
// which Postgres ends as it ends any statement past its bound (searchStatementEnded).
func readBM25(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	started := time.Now()
	statements := parameters.kinds.statements()
	statement := statements.bm25Read
	switch several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil; {
	case several && until:
		statement = statements.bm25ReadSeveralUntil
	case several:
		statement = statements.bm25ReadSeveral
	case until:
		statement = statements.bm25ReadUntil
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		return searchBM25Read{}, err
	}
	rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters)...)
	if err != nil {
		return searchBM25Read{}, err
	}
	var read searchBM25Read
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		if err := rows.Scan(&list, &kind, &id, &written); err != nil {
			rows.Close()
			return searchBM25Read{}, err
		}
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, err
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset+"; "+store.StatementTimeoutSetting(bound-time.Since(started))); err != nil {
		return searchBM25Read{}, err
	}
	return read, nil
}

// searchBM25ReadPlanSettings holds the bm25 read to the ordered scan of its bm25 index, the only
// plan that answers it right, and searchBM25ReadPlanReset undoes them before the statement that
// ranks the page plans. On a table small enough that the planner reads it by a bitmap or a
// sequential scan and sorts, pg_textsearch 1.5.1's planner hook sorts by bm25_get_current_score(),
// which outside the index scan answers one value for every row, so the read came back in the
// table's own order (a Dispatch test's 25 asks, 2026-12-08). With those plans and the sort off, the
// planner holds the plan that disables none of them, the ordered index scan, whatever the table's
// size (PostgreSQL 18 counts a plan's disabled nodes before its cost). The settings are made inside
// a savepoint that the reset rolls back, which undoes them; the read only reads, so the rollback
// loses nothing. Each is one round trip, the simple protocol's several statements in one message.
const (
	searchBM25ReadPlanSettings = "savepoint bm25_read; set local enable_seqscan = off; " +
		"set local enable_bitmapscan = off; set local enable_sort = off"
	searchBM25ReadPlanReset = "rollback to savepoint bm25_read; release savepoint bm25_read"
)

// searchBM25StatementArguments is a statement of the present's whole argument list: its own
// arguments, then the words and the conditions the capped count reads, then the bm25 read's answer
// as four arrays (searchBM25ParamsFor). A read that found nothing binds four empty arrays.
func searchBM25StatementArguments(arguments []any, parameters searchParameters, read searchBM25Read) []any {
	reading := parameters.queryReading()
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	return append(arguments, strings.Join(reading.words, " "), searchMustText(parameters.text), lists, kinds, ids, written)
}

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
