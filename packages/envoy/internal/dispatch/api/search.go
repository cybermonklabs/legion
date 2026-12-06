package api

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	searchDefaultLimit = 20
	searchMaxLimit     = 50
	// searchFusionK is the fusion constant of the two fused CTEs this release keeps as main ran
	// them. Main's weighted sum (searchFusedSQL), which a search at a cut still runs, has a row's
	// legs contribute their own weighted scores and divides their sum by searchFusionK + 1 - the
	// score reciprocal rank fusion gave the first row of a list, 1/61 - so the keyword leg's rank
	// and the meaning leg's cosine, each on a scale of its own and weighted below, are softened
	// onto that one scale, the scale every result's rank has been published on since LEGION-386:
	// a row one leg found at full strength still scores about 1/61, as the best row of a list
	// did. The related-item check's reciprocal rank fusion (relatedFusedSQL) ranks by it as
	// well. 60 is the value of the paper that introduced the method (Cormack, Clarke and
	// Buettcher, 2009) and Elasticsearch's and OpenSearch's default; nothing tunes it. A search
	// of the present fuses with searchRankFusionK instead.
	searchFusionK = 60
	// searchRankFusionK, searchRankFusionKeywordWeight and searchRankFusionMeaningWeight are a
	// search of the present's reciprocal rank fusion (searchRankFusedSQL, RB4 of
	// dispatch://INFRA-5537/spec): an item scores searchRankFusionKeywordWeight /
	// (searchRankFusionK + its place on the keyword list) plus searchRankFusionMeaningWeight /
	// (searchRankFusionK + its place on the meaning list), a list that does not hold it adding
	// nothing. The three are placeholders - k 60 and both weights 1, which score the first item
	// of either list 1/61, the scale rank has been published on since LEGION-386 - that the fit
	// on the tuning half of the search quality set replaces (spec RB4). The weight of an item's
	// name field, the fit's fourth number, is declared with the list of names that reads it.
	searchRankFusionK             = 60
	searchRankFusionKeywordWeight = 1.0
	searchRankFusionMeaningWeight = 1.0
	// searchKeywordWeight is what a keyword hit's own rank is worth in main's weighted sum
	// (searchFusedSQL), which a search at a cut runs, and the unit searchMeaningWeight is written
	// in: 1, so a keyword-only search at a cut ranks by the row's length-normalised ts_rank_cd
	// (searchKeywordLegsSQL) and nothing else.
	searchKeywordWeight = 1.0
	// searchMeaningWeight is what a meaning hit's cosine similarity is worth beside it in that
	// sum. The two legs score on different scales, and 0.4 is what lines them up on the corpus
	// searchMeaningFloor was derived from: ts_rank_cd with length normalisation scores a title
	// hit 0.5, an issue matched by its spec alone 0.167 and a one-word comment or message body
	// 0.091 (measured on this corpus's own lexeme weights, A 1.0, C 0.2, D 0.1), while a meaning
	// hit's cosine runs 0.45-0.50 for a true paraphrase and 0.9 for a near-copy. At 0.4 a
	// near-copy (0.36) still sits below a title hit, a true paraphrase (0.20) above an issue
	// found by its spec alone, and a hit at the floor (0.10) beside the weakest keyword hit
	// there is, so meaning fills what the words miss without displacing an exact match.
	searchMeaningWeight = 0.4
	// searchOwnKeyLead is what naming an issue by key (q.own_keys) is worth in main's weighted sum
	// (searchFusedSQL), which a search at a cut runs: every issue the query names leads that page,
	// since ts_rank_cd scores its own key no higher than the title of another issue citing it
	// (TestSearchListsAnIssueFirstForItsOwnKey). 1 is above every score the two legs can reach
	// together there, (searchKeywordWeight + searchMeaningWeight) / (searchFusionK + 1), about
	// 0.023, so the lead is absolute rather than one more term to be outweighed, and among
	// themselves the named issues stand by key (searchPageAndTailSQL). A search of the present adds
	// nothing to a named issue's score: its placement puts the issues the query names first, in the
	// order the query names them, so the rank such an issue answers is its fused score
	// (searchPlacement).
	searchOwnKeyLead = 1.0
	// searchBroadenWords is how many of a query's own words the fallback searches for when the
	// query as typed answers nothing at all (searchRarestWords): its rarest words, and no more of
	// them. It is no longer a length threshold - a query of any length is answered by
	// websearch_to_tsquery's AND of its words for as long as that AND matches anything (runSearch)
	// - but the bound survives on the fallback, for the reason the number was chosen: a person
	// naming a thing writes two to five words ("astrolabe", "search ranking fusion"), so the five
	// rarest words of a sentence are the thing it is about, and the words past them are what a row
	// holding nothing of its subject still matches. ORing all of one ask's own thirty words
	// matched 3,424 asks, 36,059 comments and 3,710 issues of a corpus of 79,555 items where the
	// AND of them matched the one ask asked for, and no leg being read deeper than
	// contracts.SearchKindDepth, the right row never reached the page at all.
	searchBroadenWords = 5
	// searchBroadenCountCap caps each word's match count in searchRarestWordsIn: a `limit` inside
	// each word's subquery over search_items stops the scan once it has found 100 readable matches.
	// It bounds each word's count to at most that many index entries and visibility reads, and a
	// word with that many readable matches is already too common to be one of the five the
	// broadening keeps while rarer words remain. Below the cap the order is exact; at the cap,
	// ties go to the word's place in the query; a word with no readable match goes last.
	searchBroadenCountCap = 100
	// searchAuthorMax bounds the author filter's value, in UTF-16 units as every other cap on
	// this route counts: 320 is the longest address RFC 5321 allows, and an author is a person's
	// login (an address) or a session's id, which is shorter.
	searchAuthorMax = 320
	// searchEmbedTimeout bounds the one model-service call search makes (the query's own embedding).
	// Past it, or any other embedder failure, search answers keyword-only and says so (LEGION-549)
	// rather than making every search wait indefinitely on a degraded embedder.
	searchEmbedTimeout = 3 * time.Second
	// searchMeaningFloor is the lowest cosine similarity a meaning-leg row may score to reach legs
	// at all: below it, a row is noise, not a weak match, and letting it through would put a row
	// the query means nothing to on the page, where every row is read as an answer, and give it
	// a place on the meaning list and that place's share of a score besides. Chosen from embed-v4
	// pairs on this corpus: true paraphrase matches scored 0.45-0.50, same-domain-different-issue
	// near-misses 0.34-0.40, and unrelated content topped out at 0.18 (one query, eight unrelated
	// documents) - 0.25 sits with a wide margin on both sides of that gap. It is not re-derived
	// per request or per corpus; a corpus whose true matches cluster lower would need a new floor
	// chosen the same way.
	searchMeaningFloor = 0.25
	markStart          = "\uE000" // private-use sentinels: ts_headline writes them, markSnippet turns them into <mark>
	markEnd            = "\uE001"
	headlineOptions    = "StartSel=" + markStart + ", StopSel=" + markEnd + ", MaxWords=24, MinWords=12, MaxFragments=1"
	// searchWindowCandidates is how many nearest windows one window arm takes before its
	// `distinct on (id)` keeps the nearest window of each item. Every arm is held to
	// contracts.SearchKindDepth items afterwards (ranked), but a window is not an item: one
	// long document holds hundreds of them, and at a candidate depth of SearchKindDepth its
	// windows alone fill the arm, which then yields that one document and every other document
	// the query matches is lost. Ten times the depth leaves room for a thousand windows, which
	// is the one document's hundreds and the rest of the page's items beside them, and the arm
	// still reads them through embeddings_cosine, nearest first.
	searchWindowCandidates = 10 * contracts.SearchKindDepth
)

// searchKeywordLegs is present search's one keyword list over the search table (search_items,
// 20261201082431), in the row shape of the five kinds - issue, document, comment, ask, message -
// shared by searchQueryBody's "kinds" CTE and searchQueryMeaningBody's "kinds" CTE, where
// it is unioned with the five meaning_* CTEs below it - this, the fused CTE (searchRankFusedSQL, or
// at a cut searchFusedSQL), the placement (searchPlacement) and the page (searchPageSelect) are the
// whole of the duplication between the two queries. It is the measurement list of
// dispatch://INFRA-7302's S1 (branch legion/INFRA-7302-ranking, never merged into the issue's
// branch): each ranking option measured on it changes rank and nothing else. rank scores a row by
// its vector, searchColumn (searchVectorRank). Search's own statements rank the list by
// searchKeywordBM25 instead (option O3, searchScoredLegs), which scores a row of search_items by
// pg_textsearch's BM25 in its project's partition of the O3 projection (search_items_bm25),
// through what the list writes ahead of its matches for a statement that binds its acting
// credential (searchKeywordBM25Query). Every arm carries 'keyword' as its own
// list column, which the shared fused CTE reads to tell this list's rows from the meaning list's;
// in the keyword-only query it is the only value the column ever takes. Every arm carries q's
// three filters (searchRowFilters); the diagnostic BM25 candidates are post-filtered, so those
// filters can leave fewer results than the keyword depth.
//
// The list opens with search_matches: every row of the table whose vector matches q.tsq, of the
// kinds the statement ranks and of the projects it names (searchProjectScope over the row's own
// project_key, which is the item's project: no route moves an item between projects,
// project_scope.go). It retains every match for counts; only the index's top-k candidates and
// O3's existing fallback rows have a rank. It is materialized so a row's rank is computed once.
// Each kind's arm then takes
// that kind's rows and joins the item and its owner live, by primary key, for everything the row
// does not hold: the issue's title, status and updated_at, the owning document's project, slug and
// name, an ask's document and block, and the author and the written time q's filters read. So a
// status change, a retitle and a rename reach the answer with no write to the search table, as
// they reach the related-item check's (relatedKeywordLegs). A comment and a message are matched
// only while they are not deleted: a delete clears the post's body, and its row here holds the old
// body's vector until the worker takes the delete. The reader's visibility and projects are bound
// over the arms' rows by the kinds CTE (searchKindsCTE), before anything ranks, counts or pages
// them.
//
// The issue arm is two arms, not one: the issues search_matches holds, and the issues the query
// names by key (q.own_keys, searchOwnIssueKeys), read by key from issues and ranked by their row
// of the search table, 0 where the worker has written none yet. A key is indexed with its project
// ('infra' <-> '-1042'), so the number alone, or a space where the hyphen is, matches no vector,
// and the issue a person asked for would be absent from the answer rather than first in it. The
// two arms are disjoint, so the union is `union all` and no issue is listed twice: the match arm
// leaves out every issue the key arm answers (`not (i.key = any(q.own_keys))`), and an issue
// matched both ways comes from the key arm alone. own is therefore a constant per arm - false on
// the match arm, true on the key arm - rather than a test. The key arm reads no match, so it
// carries the project narrowing itself beside q's three filters (searchIssueFilters).
//
// Neither arm reads q.own_keys as anything but an array: it is never null (searchOwnIssueKeys
// answers '{}', relatedQOpener binds '{}'), which `not (... = any(...))` and unnest both need.
//
// Column shape after kind, list: issue_key, owner_artifact_id, artifact_id, id, block_id,
// window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name,
// updated_at, own, r. block_id is an ask's typed block only while it is a node of the reference
// graph (askBlockNodeSQL). window_id and covers are the embeddings window a meaning arm matched
// and the blocks its vector covers; a keyword arm matched no window and carries null for both,
// as it carries 'keyword' as list, so the two unions have one column shape. The ask arm's anchor
// cast is store.CastableUUID's, which answers the document every spelling of an artifact_id
// Postgres casts names.
//
// Every match is of the one project $2 names, or of every project where $2 is empty, and every
// arm keeps a date window of its start alone, and the list writes nothing ahead of its matches,
// for a rank that reads nothing there. buildSearchKeywordLegs also supports multiple projects, an
// end to the date window, an explicit kind set, and what the O3 score of a statement that binds an
// acting credential reads.
func searchKeywordLegs(rank func(searchColumn string) string) string {
	return buildSearchKeywordLegs(searchVectorRank(rank), searchOneProject, searchSince, 0, 0)
}

// searchVectorRank is rank, a rank of a row by its search vector, as buildSearchKeywordLegs takes
// a rank: of the row of search_items whose alias it is passed, by that row's search column.
func searchVectorRank(rank func(searchColumn string) string) func(row string) string {
	return func(row string) string { return rank(row + ".search") }
}

// searchProjectScope is how a statement narrows its rows to the projects a search names: to the
// one project $2 names, or to every project where $2 is empty (searchOneProject); or to
// each project of the list $2 names (searchSeveralProjects), two or more
// (R1.3 of dispatch://INFRA-4071/spec). They are forms of each
// statement rather than one list predicate, so the statements a search of one project or of
// every project runs keep the text, and so the plans, their measurements were taken of.
type searchProjectScope int

const (
	searchOneProject searchProjectScope = iota
	searchSeveralProjects
)

// of is the predicate that keeps a row whose project column holds a project the scope names.
func (scope searchProjectScope) of(column string) string {
	if scope == searchSeveralProjects {
		return column + " = any($2::text[])"
	}
	return "($2 = '' or " + column + " = $2)"
}

// searchWindow is the date window a statement's legs keep: from its start alone (searchSince); or
// from its start to its end (searchUntil).
// searchQOpenerIn binds the end, and searchRowFilters reads it, in that form alone.
type searchWindow int

const (
	searchSince searchWindow = iota
	searchUntil
)

// buildSearchKeywordLegs emits search_matches (searchKeywordLegs) and the arms admitted by kinds,
// for the given project and date scope. rank is the rank of a row of search_items by the alias
// the builder passes it: s, a match, and n, the row of an issue the query names by key, whose
// columns are null where the worker has written none (searchVectorRank makes one of a rank of the
// row's search vector alone). The kinds the arms leave out are left out of search_matches too, so
// a search of one kind materializes none of another kind's matches. Where seen is a statement's
// parameter of the acting credential, it emits before search_matches what searchKeywordBM25 reads
// to score a row in its project's partition of the O3 projection (searchKeywordBM25Query: the
// query's words, read from the opener's parameters before seen, and each partition's bm25 index);
// where seen is 0, it emits none, for a rank that reads none.
func buildSearchKeywordLegs(rank func(row string) string, projects searchProjectScope, window searchWindow, kinds searchKinds, seen int) string {
	kindFilter := ""
	if names := kinds.ranked(); len(names) > 0 {
		kindFilter = " and s.kind in ('" + strings.Join(names, "', '") + "')"
	}
	scoring := ""
	matchRank, matchJoins := rank("s"), ""
	if seen > 0 {
		scoring = searchKeywordBM25Query(searchOpenerBase(seen, window), projects, kinds) + ",\n"
		matchRank = `case when b.id is null then ` + searchKeywordSaturation("s.search") + ` else c.r end`
		matchJoins = `
    left join public.search_items_bm25 b
      on b.kind = s.kind and b.id = s.id and b.project_key = s.project_key and b.counted
    left join search_bm25_candidates c
      on c.kind = s.kind and c.id = s.id and c.project_key = s.project_key`
	}
	matches := `with ` + scoring + `search_matches as materialized (
  select s.kind, s.id, s.written_at, ` + matchRank + ` as r
    from search_items s` + matchJoins + `, q
   where s.search @@ q.tsq and ` + projects.of("s.project_key") + kindFilter + `
)
`
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, s.r
    from search_matches s
    join issues i on i.key = s.id, q
   where s.kind = 'issue' and not (i.key = any(q.own_keys))` +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce(` + rank("n") + `, 0)
    from q, unnest(q.own_keys) as named(key), issues i
    left join search_items n on n.kind = 'issue' and n.id = i.key
   where i.key = named.key and ` + searchIssueFilters(projects, window)
	document := `
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, s.written_at),
         false, s.r
    from search_matches s
    join artifacts a on a.id = ` + searchMatchItem + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where s.kind = 'document' and a.kind = 'doc'` +
		searchRowFilters("i.status", "a.created_by", "s.written_at", window)
	comment := `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, s.r
    from search_matches s
    join comments c on c.id = ` + searchMatchItem + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where s.kind = 'comment' and c.deleted_at is null` +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
	ask := `
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, s.r
    from search_matches s
    join asks k on k.id = ` + searchMatchItem + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where s.kind = 'ask'` +
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window)
	message := `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, s.r
    from search_matches s
    join messages m on m.id = ` + searchMatchItem + `
    join issues i on i.key = m.issue_key, q
   where s.kind = 'message' and m.deleted_at is null` +
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window)
	return matches + joinKeywordSearchArms(kinds, [...]string{issue, document, comment, ask, message})
}

// searchMatchItem is the uuid a row of search_matches names, for the four kinds whose id is one
// (a document's artifact, a comment, an ask, a message), so each arm joins its item by primary
// key. The cast is guarded (store.CanonicalUUID): the table keys an issue by its key, which is no
// uuid, and a guarded cast answers null for it wherever the planner evaluates the join.
var searchMatchItem = store.CanonicalUUID(`s.id`)

// Only the first issue select names every column. Supply the same names for a subset that
// starts with a different kind, so ranking, text reads, and visibility use the same shape.
func joinKeywordSearchArms(kinds searchKinds, arms [len(searchIndexedKinds)]string) string {
	selected := make([]string, 0, len(arms))
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			selected = append(selected, arm)
		}
	}
	sql := strings.Join(selected, "\n  union all")
	if kinds&1 == 0 {
		return sql
	}
	return `select * from (` + sql + `
) keyword_arms(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
                issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)`
}

// searchRowFilters is the status, author and date filter every leg of every search narrows by,
// read from q (searchQOpener) rather than bound into each arm, so the related-item check's own q
// names them once as no filter at all. Each is a no-op while its own value is empty.
//
// status is the issue status the row belongs to: a row whose kind has no issue - a project
// document, and a comment or ask on one - matches no status at all, since the filter asks for
// the rows of the issues in that status and such a row belongs to none. author is the jsonb
// actor that wrote the item the row names, matched on its id, which is a person's login or a
// session's id; every kind has one, an issue and a document their creator. written is when the
// item's text was last written: a comment, an ask and a message each record an edit of their own
// (comments.edited_at, asks.edited_at, messages.edited_at), and an edit rewrites the row's search
// vector, so each of those arms passes coalesce(edited_at, created_at) and a search that finds an
// edit's text does not drop the row for the date the text it replaced was written. The arms whose
// table records no edit pass the one time they have: an issue's updated_at, and a document
// version's created_at, the moment that version's text was written. The date filter reads that in
// place of the recency the row is ordered by: an issue's updated_at moves whenever anything on it
// moves, and a comment written last year on an issue touched today is not a comment from today.
// The date filter is a window, [updated_since, updated_to): /api/v1 names its start alone
// (updated_since), and /api/v2 its start and its end (from, to); the end is read under
// searchUntil alone, so a statement that binds none is the text it was measured as.
func searchRowFilters(status, author, written string, window searchWindow) string {
	filters := `
     and (q.status_filter = '' or ` + status + ` = q.status_filter)
     and (q.author_filter = '' or ` + author + `->>'id' = q.author_filter)
     and (q.updated_since is null or ` + written + ` >= q.updated_since)`
	if window == searchUntil {
		filters += `
     and (q.updated_to is null or ` + written + ` < q.updated_to)`
	}
	return filters
}

// searchIssueFilters is the project narrowing and the three filters an issue row passes: the key
// arm's (buildSearchKeywordLegs), and the placement's for an issue it adds to the list
// (searchPlacement), so an added issue passes exactly what an issue the arms find passes: the
// match arm's project narrowing is search_matches', over the issue's own project. Its status is
// its own, its author its creator and its time its updated_at.
func searchIssueFilters(projects searchProjectScope, window searchWindow) string {
	return projects.of("i.project_key") + searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
}

// searchDocumentKeywordLeg is the keyword list of the document kind alone: searchKeywordLegs with
// every other kind left out, its search_matches holding documents alone. It is a statement of its
// own, opening with that CTE, so a caller running the arm by itself wraps it as a CTE or a
// subquery (statement_timing_test's documentLegStatement).
func searchDocumentKeywordLeg(rank func(searchColumn string) string) string {
	return buildSearchKeywordLegs(searchVectorRank(rank), searchOneProject, searchSince, searchNoKind&^(1<<searchDocumentKind), 0)
}

// searchKeywordLegsSQL is searchQuery's keyword list, each match ranked by BM25 in its project's
// partition of the O3 projection (searchKeywordBM25) for the query's words, which it reads from
// searchQuery's opener ahead of its acting credential (searchSeenParam),
// searchKeywordLegsSeveralSQL the same list narrowed to several projects, and the Until forms each
// of them with the date window's end (searchWindow), binding the credential at
// searchSeenParamUntil. A statement that binds its credential elsewhere, as the meaning statements
// do, writes its own (searchScoredLegs): the words are read from its own opener's values, which
// come before its credential (searchOpenerBase).
var (
	searchKeywordLegsSQL             = searchScoredLegs(searchOneProject, searchSince, 0, searchSeenParam)
	searchKeywordLegsSeveralSQL      = searchScoredLegs(searchSeveralProjects, searchSince, 0, searchSeenParam)
	searchKeywordLegsUntilSQL        = searchScoredLegs(searchOneProject, searchUntil, 0, searchSeenParamUntil)
	searchKeywordLegsSeveralUntilSQL = searchScoredLegs(searchSeveralProjects, searchUntil, 0, searchSeenParamUntil)
)

// searchScoredLegs is present search's keyword list of kinds narrowed by projects and window and
// ranked by BM25 (searchKeywordBM25), for a statement that binds the acting credential at seen,
// right after its opener's own values.
func searchScoredLegs(projects searchProjectScope, window searchWindow, kinds searchKinds, seen int) string {
	return buildSearchKeywordLegs(searchKeywordBM25, projects, window, kinds, seen)
}

// searchOpenerBase is the first parameter of searchQOpener's own values (searchQOpenerIn's base) in
// a statement of search that binds the acting credential at seen over window: the credential comes
// right after the opener's own six values, or seven under searchUntil, as searchQueryArguments and
// searchMeaningQueryArguments append them (searchSeenParam is 9 + 6, searchMeaningSeenParam 12 + 6,
// and each Until form one more).
func searchOpenerBase(seen int, window searchWindow) int {
	if window == searchUntil {
		return seen - 7
	}
	return seen - 6
}

// searchBM25Index is the bm25 index of the O3 projection (search_items_bm25, migration
// 20261205191306) on its partitioned parent, partial where counted: the partition of each project
// holds a child of it, whose statistics are that partition's counted rows' alone.
const searchBM25Index = "public.search_items_bm25_content"

// searchKeywordBM25Query is what present search's keyword score reads (searchKeywordBM25) in
// option O3 of dispatch://INFRA-7302's S1, written ahead of the list's matches of a statement whose
// opener binds its own values from base (searchQOpenerIn). The CTEs:
//
//   - search_bm25_query (words), one row: the text tsq is read from, the query as typed ($1), or
//     the fallback's rarest words where it binds them at $base, as searchQOpenerIn chooses.
//     pg_textsearch reads it through the index's configuration, 'english', the one tsq is read with
//     and the projection's content is read with, so a word of the query is the lexeme a row's
//     content holds of it. A word the query negates is among the words, and adds nothing to a row
//     the list matches, which never holds it; a word of a negated phrase can stand in such a row
//     apart from its phrase, and adds its BM25 there;
//   - search_bm25_indexes (partition, index_name, project_key), the requested projects' child
//     indexes, found through pg_inherits and the partition names search_items_bm25_partition
//     assigns (migration 20261205191306);
//   - search_bm25_candidates, for each requested project's partition and each kind the
//     statement ranks, that kind's own top $7 by the partition's child index, where $7 is
//     contracts.SearchKindDepth, the per-kind cut the list already makes (searchKeywordList).
//     Each top-k select names its kind before its limit, and its project_key equality permits
//     runtime partition pruning. Scores of the selected partitions merge as O3 merges them, each
//     on its own partition's scale. Only a native plan shows whether Postgres serves each select
//     from the child bm25 index, and whether the kind predicate applies before pg_textsearch's
//     own limit or after it.
//
// The reader's filters are post-filters, applied above each limit: the exact tsquery (every
// word it requires, its phrases and its exclusions), q's status, author and date filters, the
// arms' item joins and deleted-post checks, and the reader's visibility and project access.
// README v1.3.1 ("Filtering with WHERE Clauses") prefers top-k to scoring a large pre-filtered
// set, and warns that a post-filter returns fewer rows than the limit asked for. So a kind can
// reach legs with fewer than $7 rows, or none, while the reader may read more of its matches:
// BM25 scores a row for each query word it holds, a word the query negates included, so rows
// holding only some of the words can fill a kind's top-k and then fail the tsquery or the
// filters. search_matches still holds every tsquery match, so the totals count them all; a
// match no top-k selected has a null rank and never enters legs. A row outside the counted
// projection (reserved for its author, of no project, or not projected yet) keeps O3's O2
// score and takes part in the per-kind cut with no top-k, as O3 ranks it. A partition whose
// project is no row of projects takes no candidates.
func searchKeywordBM25Query(base int, projects searchProjectScope, kinds searchKinds) string {
	order := `b.content <@> to_bm25query((select w.words from search_bm25_query w), x.index_name)`
	topK := make([]string, 0, len(searchIndexedKinds))
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		topK = append(topK, `(select b.kind, b.id, b.project_key, -(`+order+`)::float8 as r
         from public.search_items_bm25 b
        where b.project_key = x.project_key and b.counted and b.kind = '`+kind+`'
        order by `+order+`
        limit $7)`)
	}
	return fmt.Sprintf(`search_bm25_query as materialized (
  select case when $%[1]d::text = '' then $1::text else $%[1]d::text end as words
),
search_bm25_indexes as materialized (
  select i.indrelid as partition, i.indexrelid::regclass::text as index_name, p.key as project_key
    from pg_catalog.pg_inherits h
    join pg_catalog.pg_index i on i.indexrelid = h.inhrelid
    join pg_catalog.pg_class t on t.oid = i.indrelid
    join projects p on t.relname = 'search_items_bm25_' || md5(p.key)
   where h.inhparent = '%[2]s'::regclass and %[3]s
),
search_bm25_candidates as materialized (
  select c.*
    from search_bm25_indexes x
    cross join lateral (
      %[4]s
    ) c
)`, base, searchBM25Index, projects.of("p.key"), strings.Join(topK, "\n      union all\n      "))
}

// searchSaturationK1, searchSaturationB and searchSaturationLength are the three constants of
// option O2's keyword score (searchKeywordSaturation), which option O3 scores every row by that
// its projection does not count: BM25's k1 and b at their usual values, 1.2 and 0.75 (Robertson
// and Zaragoza, 2009, and pg_textsearch's and Lucene's defaults), and L0, the length at which the
// length norm is 1.
//
// A row's length is the number of distinct lexemes its vector holds (length(tsvector)), which the
// vector's header stores, so reading it costs no pass over the vector. The count of positions is
// no better a token count: a vector keeps at most 255 positions of a lexeme and none past 16,383.
//
// L0 is 100 distinct lexemes, about what a comment of two hundred words holds once its stop words
// are dropped and its repeats counted once: a comment is the kind the corpus holds most of (at
// least 36,059 of the 79,555 items of the corpus searchBroadenWords' measurement read), so a
// comment's length norm is about 1, a shorter post gains, and an issue's spec or a document of
// thousands of words loses, as b intends. It is a constant because O2 reads no statistics. No
// row's score depends on another row.
const (
	searchSaturationK1     = 1.2
	searchSaturationB      = 0.75
	searchSaturationLength = 100
)

// searchQueryLexemes is q.tsq's lexemes, each once and each as a tsquery of its own: the quoted
// lexemes of querytree(q.tsq), which leaves out every lexeme the query negates (`-word`), so a
// lexeme the query excludes scores nothing. A quoted lexeme of a tsquery's text is itself a
// tsquery's text, doubled quotes and backslashes included, so the cast reads back the lexeme the
// query holds. It reads q alone, so Postgres evaluates it once for the statement (an InitPlan),
// not once for each row.
const searchQueryLexemes = `(select array(select distinct m[1]::tsquery from regexp_matches(querytree(q.tsq), '''(?:[^'']|'''')*''', 'g') m) from q)`

// searchKeywordSaturation is option O2's score of a keyword row by its vector, searchColumn:
// BM25's term saturation with idf 1 and a fixed length norm, the sum over the query's lexemes
// (searchQueryLexemes) of
//
//	tf * (k1 + 1) / (tf + k1 * (1 - b + b * len / L0))
//
// with k1, b and L0 the constants above, len the row's distinct lexemes (length(tsvector)) and tf
// the positions of the lexeme in the row's vector. tf is ts_rank_cd of the lexeme alone with every
// weight 1 and no normalisation: each position of a one-lexeme query is a cover of its own, worth
// its weight, so the rank is the count of the lexeme's positions, read through ts_rank_cd's binary
// search of the sorted vector rather than an unnest of the whole vector, which costs a document's
// whole length (as relatedCoordinationRank says). A lexeme the row does not hold adds 0, and a row
// of no vector scores 0. The norm is computed once per row (`offset 0` keeps Postgres from folding
// it back into each lexeme's term).
func searchKeywordSaturation(searchColumn string) string {
	return fmt.Sprintf(`(select coalesce(sum(t.tf * (%[2]g + 1) / (t.tf + d.norm)), 0)
    from (select %[2]g * (1 - %[3]g + %[3]g * length(%[1]s)::float8 / %[4]d) as norm offset 0) d,
         (select ts_rank_cd('{1,1,1,1}', %[1]s, l.lexeme, 0)::float8 as tf from unnest(%[5]s) l(lexeme)) t)`,
		searchColumn, searchSaturationK1, searchSaturationB, searchSaturationLength, searchQueryLexemes)
}

// searchKeywordBM25 is present search's score of a keyword row, option O3 of
// dispatch://INFRA-7302's S1. row is the alias of the row of search_items that
// buildSearchKeywordLegs passes its rank (s for a match, n for an issue the query names by key),
// and the score reads the row's kind, id, project_key and search column through it.
//
// Where the O3 projection counts the row (search_items_bm25, the row of the same kind and id in its
// project's partition, counted), the score is pg_textsearch's BM25 of the row's content for the
// query's words (search_bm25_query) over the statistics of that partition's own bm25 index
// (search_bm25_indexes, the child index of the row's tableoid), negated, since `<@>` answers it as
// a distance, the nearest lowest. So the statistics a row is scored by are those of its project's
// partition alone, where no row of another project counts and no row the worker wrote while its
// node was reserved for its author. A counted row whose node is reserved later, and the version a
// rewrite or a delete of a counted row leaves behind, stay in the partition's corpus statistics
// until a vacuum of the partition (measured on pg_textsearch 1.3.1 for dispatch://INFRA-7302): the
// defect of this option that the hidden-rows test measures, which nothing here hides. Every other
// row is scored by O2's term saturation of its vector (searchKeywordSaturation), which reads no
// statistics: a row reserved for its author, which the list gives its author alone, a row of no
// project, which the projection does not hold, and a row the worker has not projected yet. The
// two scores are on scales of their own, as are two projects' BM25, which R3's gate measures. It
// reads none of the search table's term statistics and no subtraction of them (option O4's).
//
// The partition and its row are found from the row's own project_key, so the subquery reads one
// partition, by its primary key. A statement that ranks by it binds an acting credential
// (buildSearchKeywordLegs' seen), which writes the two CTEs it reads (searchKeywordBM25Query).
func searchKeywordBM25(row string) string {
	return `coalesce((select -(b.content <@> to_bm25query(w.words, x.index_name))::float8
       from public.search_items_bm25 b
       join search_bm25_indexes x on x.partition = b.tableoid
       cross join search_bm25_query w
      where b.kind = ` + row + `.kind and b.id = ` + row + `.id and b.project_key = ` + row + `.project_key and b.counted),
    ` + searchKeywordSaturation(row+".search") + `)`
}

// searchKeywordRank is the rank of a keyword arm's row of a search at a past time by its search
// vector, searchColumn (search_as_of.go); present search ranks its list by
// searchKeywordBM25. 32 is ts_rank_cd's "divide the rank by itself plus one" normalisation
// flag: the raw rank grows with every further matching lexeme a text holds, and dividing it by
// itself plus one maps it onto [0, 1), so a long document no longer scores above a short issue
// merely by holding more of the query's lexemes; at a cut, main's weighted sum (searchFusedSQL)
// weighs it against a cosine similarity. The related-item check's own rank already passes it
// (relatedCoordinationRank).
func searchKeywordRank(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
}

// askBlockNodeSQL is the block id of ask k's typed block while that block is a node of the
// reference graph (a document_blocks row of the document holding it), and null otherwise: an id
// past text.MaxBlockIDBytes is stored but never a node, and a later edit can remove the block.
// searchHref links an ask's block only when this is set, since a reader of the `#b-` link reads
// the block's node, and links the ask itself (`?ask=`) when it is not. Search's two ask arms -
// the keyword one above and meaning_ask_candidates - and the related-item check's cross-project
// leg (relatedOtherProjectsSQL) all select it.
const askBlockNodeSQL = `case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end`

// searchRankFusedSQL is the score every match of a search of the present is ranked by, which
// searchQuery and searchQueryMeaning, and each of their forms (searchKinds.statements), pass
// their body as its "fused" CTE: reciprocal rank fusion of two lists, the keyword list and the
// meaning list, each one list across every kind (RB4 of dispatch://INFRA-5537/spec). place is an
// item's 1-based place on its list, ranked by the list's own score - the keyword rows'
// length-normalised ts_rank_cd (searchKeywordLegsSQL), the meaning rows' cosine similarity -
// and an item scores searchRankFusionKeywordWeight / ($8 + its keyword place) plus
// searchRankFusionMeaningWeight / ($8 + its meaning place), where $8 is searchRankFusionK
// (searchQueryBase) and a list that does not hold the item adds nothing. An item both lists found
// therefore scores above what either list alone gives it, the two lists' scales never meet, and
// no kind is ranked ahead of another here or in the placement, which orders by this score, then
// recency, then id, but for the issues it moves (searchPlacement). What a row's place in its own
// kind still decides is depth, how many of a kind's rows reach legs at all ($7,
// contracts.SearchKindDepth).
//
// An item with more than one row on one list takes its best one (distinct on), so it holds one
// place there. Places are numbered by the list's score, then recency, then id: the order the
// placement keeps rows of one score in, so a keyword-only search, whose body has one list, orders
// its rows as main's weighted sum (searchFusedSQL) ordered them. own is no score and takes no
// place: an issue the query names by key stands on the keyword list where its rank puts it, so
// naming an issue moves no other item's place, and its score is the fusion's alone. own_lead says
// beside the score that the query names the issue, and the placement puts such issues first, in
// their order in q.own_keys (searchPlacement).
//
// It takes relatedFusedSQL's form, with places across every kind where that one numbers each
// kind's rows apart (pos). k is read from $8, the parameter every statement of search already
// binds for its fusion: Postgres cannot type a parameter no part of a statement reads, so a k
// written into the text would leave $8 unread and the statement unprepared. The weights are
// written into the text, as searchFusedSQL's are. The first item of either list scores 1/61 at
// the placeholder constants, the scale rank has been published on since LEGION-386.
var searchRankFusedSQL = fmt.Sprintf(`fused as (
  select kind, id, bool_or(own) as own_lead,
         sum((case list when 'keyword' then %[1]g else %[2]g end)::float8 / ($8 + place)) as score
    from (
      select kind, id, list, own,
             row_number() over (partition by list order by r desc, updated_at desc, id) as place
        from (
          select distinct on (kind, id, list) kind, id, list, own, r, updated_at
            from legs
           order by kind, id, list, r desc
        ) best
    ) places
   group by kind, id
),
`, searchRankFusionKeywordWeight, searchRankFusionMeaningWeight)

// searchFusedSQL is main's weighted sum, the "fused" CTE search's statements at a cut keep
// (searchAsOfQuery, searchAsOfMeaningQuery): one scored list across every kind, rather than five
// lists of their own merged by the position a row holds in its kind. Each leg contributes its own
// score - the keyword leg's length-normalised ts_rank_cd (searchKeywordLegsSQL), the meaning
// leg's cosine similarity - weighted onto the one scale the two can be added on
// (searchKeywordWeight, searchMeaningWeight), the sum divided by searchFusionK + 1, which
// searchQueryBase binds at $8 for a search at a cut. Grouping by (kind, id) is what makes a row
// both legs found one row scoring the sum of both, which is strictly above what either leg alone
// gives it, since every leg's own term is positive (a matched tsquery ranks above zero, and a
// meaning row below searchMeaningFloor never reaches legs). No kind is ranked ahead of another
// here or in the page, which orders by this score alone, then recency, then id
// (searchPageAndTailSQL); what position still decides is depth, how many of a leg's rows reach
// legs at all ($7, contracts.SearchKindDepth), and nothing else. An issue the query names by key
// leads the page by searchOwnKeyLead, read from the own column the issue arm carries
// (q.own_keys), and own_lead carries that fact out of the score so the page can order such
// issues among themselves, at a cut by their key (searchPageAndTailSQL).
//
// The keyword-only body has one list, so its 'meaning' arm never fires there; the one text is
// passed to both bodies rather than kept as two near-identical copies, as the keyword legs
// themselves are. The related-item check passes a fused CTE of its own (relatedFusedSQL) in
// place of this one; its comment says why this weighted sum cannot rank that check's two legs.
var searchFusedSQL = fmt.Sprintf(`fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then %[1]g * r else %[2]g * r end) / ($8 + 1)
           + case when bool_or(own) then %[3]g else 0 end as score
    from legs group by kind, id
),
`, searchKeywordWeight, searchMeaningWeight, searchOwnKeyLead)

// searchPlacement is RB5's placement (dispatch://INFRA-5537/spec#b-rb5-issue-leads): the one step
// between a search of the present's fused list and its page, in each of search's own statements of
// the present (searchPlacedQueryBody, searchPlacedQueryMeaningBody). It orders the whole list
// before the page is cut from it, so consecutive offsets walk each row once and no row stands on
// two pages. The related-item check's statements and every statement at a cut have no such step,
// and page the fused list in main's order (searchPageAndTailSQL).
//
// The order it gives the list (sql):
//
//   - The issues the query names by key first (own_lead), in the order searchOwnIssueKeys answers
//     them, the order the query names them in. Such an issue is on the list only where the key arm
//     put it there, which applies the project, the three filters and the reader's visibility, and
//     its rank is its fused score: the lead is a place, not a score.
//   - Every other row in the fused list's order, by the score, then recency, then id (at), but
//     for an issue whose own documents are on the list - documents of that issue, which a
//     project's are not - and which ranks below the best of them or is not on the list at all: it
//     stands directly above that document. Its row then carries that document's rank as its score,
//     and that document's latest version as the text its snippet is cut from (passage,
//     searchPlacedTexts), so it shows the passage the document matched; the document keeps its own
//     row. An issue that ranks above its best own document stays where it ranks, and so does an
//     issue the query names, which stands above every document already. A comment, an ask and a
//     message keep their rows and move no issue.
//   - An issue that is not on the list is added only where adds holds, which is where the search
//     ranks issues at all (searchKinds.placement); where the reader may see it, by the predicate
//     meaning_issue_candidates binds (refs.VisibleKind), and may read its project, by the
//     reader's projects the statement binds (access.ProjectClause, searchSees); where it passes
//     the project and the three filters as an issue the issue arms find passes them
//     (searchIssueFilters); and where its own vector holds none of the words and phrases the
//     query excludes (RB1: a -word appears in no match), read from the parameter the statement
//     binds them at (excluded, searchExcludedParam) as websearch_to_tsquery reads them, `-beta`
//     as !'beta'. An issue on the list already passed that test, since it matched the query. An
//     added issue is then one more row reachable, and one more match in total unless the query
//     matches it (unmatched): an issue the keyword list matched below the depth it is read to
//     ($7) is a match already, which kinds holds and total counts.
//
// listed numbers the fused list in its order (at); own_documents is each issue's best own document
// on it; placed is the list after the placement, numbered in its order (place), which the page is
// cut from and lists rows in (searchPlacedPageAndTail). An issue the placement moves or adds takes
// its document's at and stands before it (lifted), so place is total: at numbers the list without
// a tie, and a document lifts at most one issue, its own.
//
// projects and window are the statement's own, which its legs narrow by (searchProjectScope,
// searchWindow).
type searchPlacement struct {
	projects searchProjectScope
	window   searchWindow
	adds     bool
}

// sql is the placement's CTEs over legsSource, the CTE that holds one row of each item fused
// scores (the keyword body's legs, the meaning body's legs_unique), for a statement that binds the
// words and phrases its query excludes at excluded, the acting credential at seen and the reader's
// projects after it (searchSees).
func (p searchPlacement) sql(legsSource string, excluded, seen int) string {
	added := ""
	if p.adds {
		added = `
      union all
      select 'issue', i.key, null::uuid, null::uuid, i.key, null::text, null::text[],
             i.title, i.status, null::text, null::text, null::text, i.updated_at,
             d.score, false, d.artifact_id, d.at, true, not (i.search @@ q.tsq or i.key = any(q.own_keys))
        from own_documents d join issues i on i.key = d.issue_key, q
       where not exists (select 1 from listed l where l.kind = 'issue' and l.id = d.issue_key)
         and ` + refs.VisibleKind("issue", "i.key", searchParam(seen)) + ` and ` + access.ProjectClause("i.project_key", searchSees(seen)) + `
         and ` + searchIssueFilters(p.projects, p.window) + `
         and (` + searchParam(excluded) + ` = '' or i.search @@ websearch_to_tsquery('english', ` + searchParam(excluded) + `))`
	}
	return `listed as (
  select l.kind, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id, l.covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
         f.score, f.own_lead, row_number() over (order by f.score desc, l.updated_at desc, l.id) as at
    from ` + legsSource + ` l join fused f using (kind, id)
),
own_documents as (
  select distinct on (issue_key) issue_key, artifact_id, score, at
    from listed
   where kind = 'document' and issue_key is not null
   order by issue_key, at
),
placed as (
  select p.*, row_number() over (order by case when p.own_lead then array_position((select own_keys from q), p.id) end,
                                          p.at, p.lifted desc) as place
    from (
      select l.kind, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id, l.covers,
             l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
             coalesce(d.score, l.score) as score, l.own_lead, d.artifact_id as passage,
             coalesce(d.at, l.at) as at, d.at is not null as lifted, false as unmatched
        from listed l
        left join own_documents d on l.kind = 'issue' and not l.own_lead and d.issue_key = l.id and d.at < l.at` + added + `
    ) p
),
`
}

// searchPlacedTotals is a placed statement's totals: total, matched - the body's own count of
// what the query matches - and each issue the placement added that the query does not match; and
// reachable, every row of the placed list.
func searchPlacedTotals(matched string) string {
	return searchTotals(matched+` + (select count(*) from placed where unmatched)`, `(select count(*) from placed)`)
}

// searchPlacedPageAndTail is a placed statement's page and the select that lists it: the page is
// cut from placed in the placement's order (place) and lists its rows in that order, each hit's
// snippet cut from searchPlacedTexts.
func searchPlacedPageAndTail(seen int) string {
	return searchPageSelect(`page as (
  select * from placed
   order by place
   limit $3 offset $6
)`, searchPlacedTexts, "r.place", seen)
}

// windowOwnerUUID and windowItemUUID read the item a window belongs to out of the window's own
// id, "<owner key>#<the first block it covers>": the owner key is the id up to the first #, and
// it is the artifact id for a document's window and "<kind>/<uuid>" for a comment's, a message's
// or an ask's (refs.ItemKind.WindowOwnerKey). Each meaning arm joins its item on that item's
// primary key through one of these, so the planner reaches the row through the key rather than
// reading the whole table to compare a text it computes per row. The cast is guarded
// (store.CanonicalUUID) so a window id in any other shape resolves to no item instead of
// answering SQLSTATE 22P02 for the whole search.
var (
	windowOwnerUUID = store.CanonicalUUID(`split_part(e.id, '#', 1)`)
	windowItemUUID  = store.CanonicalUUID(`split_part(split_part(e.id, '#', 1), '/', 2)`)
)

// searchPageAndTailSQL is the "page the fused ranking, then stitch back the snippet" tail of
// main's statements, which the related-item check's two bodies (searchQueryBody,
// searchQueryMeaningBody) and search's statements at a cut keep - the other half of the LEGION-549
// round-5 dedup above: identical but for legsSource, the name of the CTE each body's own
// ranked/fused machinery hands it - the keyword body's single-list legs, or the meaning body's
// legs_unique (one representative row per (kind, id) after scoring the keyword and the meaning
// list together). legsSource is always one of those two Go identifiers below, never caller input,
// so there is no SQL injection surface in formatting it directly into the query text. Search's own
// statements of the present page the list their placement orders instead (searchPlacement,
// searchPlacedPageAndTail), through the same select (searchPageSelect).
//
// The page orders by the fused score, then by the key of an issue the query names by key
// (own_lead), then by recency, then by id, and no kind is named in it: a kind leads only by
// scoring highest. id breaks what is left, so the order is total and consecutive offsets walk the
// reachable rows once while the corpus holds still, and the select that lists the page orders by
// the same terms, so the rows a page holds are the rows it lists, in that order. A named issue
// leads such a page at a cut by its score (searchOwnKeyLead, searchFusedSQL), and among the named
// issues by id: a search at a cut names more than one issue only as a number alone
// (searchOwnIssueKeys), and their ids are their keys, so ordering them by id is ordering them by
// project key. The related-item check names no issue (relatedQOpener binds own_keys empty), so
// own_lead orders nothing there.
//
// The page also names the block a meaning hit matched (hit.block_id, INFRA-370). A meaning leg
// matched one window of an owner's blocks, and that window covers a run of them (r.covers); the
// block named is the covered block whose own text ranks highest for the query by ts_rank_cd over
// the configuration the keyword legs are built with ('english' over search_text), ties broken by
// the block's place in the window, and so the window's first block when no covered block shares a
// term with the query. A search for the text of a one-line ask option therefore names the option,
// not the question that gives the option its context and stands in the same window. The rank runs
// in the page's own lateral join, over the rows of one page and the few blocks each window covers,
// never over every candidate; a keyword row and an issue carry no covers, so the join answers
// nothing for them.
//
// A covered block is named only where the acting person may see it, by the registry's own
// predicate over the block's node (refs.VisibleEnd, bound at seen, the parameter the acting
// credential is bound at): the hit is the best covered block the reader may see, and a window
// whose every block is hidden from them names none. A row's own predicate is its item's or its
// document's, so a visible document's window can cover a block its author keeps to themselves,
// and naming that block would answer its id and its link to a reader who may not see it. The
// block's node kind is its owner's block kind - `block` for a document's, `<kind>_block` for a
// comment's, an ask's or a message's (refs.ItemKind.BlockKind) - and its id is the address the
// store keys it by: `<ref_key>#<block>` for a document's block, `<kind>/<uuid>#<block>` for an
// item's (refs.ParseItemBlockNode).
func searchPageAndTailSQL(legsSource string, seen int) string {
	return searchPageAndTailReading(legsSource, searchPresentTexts, "", seen)
}

// searchPresentTexts is the page's lateral join that gives each hit the text its snippet is cut
// from (txt.text): the item's present text. It is a var, not a const, because askSearchTextOf
// builds its read of the ask's node from graphstore.CurrentTupleRead.
var searchPresentTexts = `  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched,
  -- with the answer read from the ask's node (askSearchTextOf, which says why the vector is the
  -- row's).
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
` + searchPresentItemTexts + `    end as text
  ) txt on true
`

// searchPresentItemTexts is the arms of searchPresentTexts and searchPlacedTexts that read each
// kind but an issue: a document's latest version, and a comment's, an ask's and a message's
// present text.
var searchPresentItemTexts = `      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select ` + askSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
`

// searchPlacedTexts is searchPresentTexts for the page a placement ordered (searchPlacement): an
// issue that stands above one of its own documents (passage) is cut from that document's latest
// version, the text the document's own hit is cut from, so the two show one passage; every other
// hit's text is as searchPresentTexts reads it.
var searchPlacedTexts = `  -- searchPresentTexts, but an issue the placement stood above one of its own documents
  -- (r.passage) reads that document's latest version, as the document's own row does, and shows
  -- the passage the document matched.
  left join lateral (
    select case r.kind
      when 'issue' then case when r.passage is null then r.issue_title
                             else (select v.markdown from artifact_versions v where v.artifact_id = r.passage order by v.number desc limit 1) end
` + searchPresentItemTexts + `    end as text
  ) txt on true
`

// searchPageAndTailReading is searchPageAndTailSQL with texts, the lateral join that gives each
// hit of the page the text its snippet is cut from (txt.text): searchPresentTexts, or at a cut
// searchAsOfTexts. texts, like legsSource, is always this package's own text, never a request's.
//
// shown is empty for the related-item check's statements, and the page is the CTE `page`. At a
// cut it is searchAsOfShown: the ranked page is then searchAsOfRankedPage, and shown, which this
// text follows with nothing but the select, defines `page` over it, with the columns a hit only
// shows read for the page's own rows. The order is main's either way, so the text at a cut is the
// text main's statements at a cut ran, byte for byte (searchPageAndTailSQL).
func searchPageAndTailReading(legsSource, texts, shown string, seen int) string {
	page := "page"
	if shown != "" {
		page = searchAsOfRankedPage
	}
	return searchPageSelect(fmt.Sprintf(`%[2]s as (
  select l.*, f.score, f.own_lead
    from %[1]s l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)%[3]s`, legsSource, page, shown), texts, "r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id", seen)
}

// searchPageSelect is a statement's page and the select that lists it: page, the CTE text that
// cuts the page into `page`, then the select, which lists each row of the page in order, the
// page's own order - the totals, each hit's columns and owner, its snippet cut from texts, and the
// block a meaning hit matched, as searchPageAndTailSQL describes them. seen is the parameter the
// acting credential is bound at.
func searchPageSelect(page, texts, order string, seen int) string {
	visibleBlock := refs.VisibleEnd(`case r.kind when 'document' then 'block' else r.kind || '_block' end`,
		`case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`,
		true, searchParam(seen))
	return fmt.Sprintf(`%[1]s
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ts_headline('english', src.text, q.tsq, $5) as headline, src.text
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
%[2]s  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where %[3]s
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by %[4]s
`, page, texts, visibleBlock, order)
}

// searchQuery scores every kind of content on one list, so a page holds the query's best matches
// whatever kind they are: kinds unions the five kinds' matches (searchKeywordLegsSQL) with no
// per-kind limit or order of its own; one window over it, partitioned by kind, orders each
// kind's matches by own, then ts_rank_cd, then recency, then id, and numbers them (pos), and the
// same partition's count(*), taken before any cut, is that kind's every match (matches).
// Filtering to pos <= $7 (contracts.SearchKindDepth) then keeps each kind's best $7 as legs,
// which is how deep a kind is read and no longer where it is ranked: fused (searchRankFusedSQL)
// places what survives of every kind on the one keyword list by each row's own rank and scores it
// by that place, and the placement (searchPlacement) orders that whole list before the page is cut
// from it: the issues the query names by key first, in the order the query names them, then every
// row by that score, then recency, then id, which makes the order total, with an issue that ranks
// below the best of its own documents, or that the list does not hold, moved or added directly
// above that document. Consecutive offsets therefore cover the reachable rows once while the
// corpus holds still. A kind's one weak match no longer outranks the second of fifty strong ones
// in another kind, and no kind leads a tie by being named first. An issue the query names by key
// leads by its place and not by its score, since ts_rank_cd scores its own key no higher than the
// title of another issue citing it. legs and fused carry no row's text, so the union, the window
// and the fused score cost nothing per kind's full body; only the page's own rows pay for one
// lateral fetch of their text and, after that, a snippet. totals is joined outside the page, so a
// page past the end still answers how many rows the query matches. This is the keyword-only
// fallback (LEGION-549 degraded mode); the related-item check runs main's keyword body
// (searchQueryBody), with its keyword arms ranked by relatedCoordinationRank, over its own q and
// with the owners it leaves out filtered out of kinds (searchKindsCTE), scored by its own fused CTE
// (relatedFusedSQL) and paged with no placement (searchPageAndTailSQL).
//
// Parameters: $1 q, $2 project (empty for every project), $3 limit, $4 firstTerm,
// $5 headlineOptions, $6 offset, $7 contracts.SearchKindDepth, $8 searchRankFusionK, then
// searchQOpener's own six from $9: $9 the fallback's rarest words, $10 the words it excludes,
// $11 the issues the query names by key, $12 status, $13 author, $14 updated_since
// (searchQueryArguments), $15 the acting credential (refs.VisibilityArg) and $16 the reader's
// projects (searchSees). searchQuerySeveral is the same statement over several projects, $2 their
// list (searchProjectScope), and the Until forms each of them with the date window's end at $15,
// updated_to (searchWindow), the acting credential at $16 and the reader's projects at $17.
var (
	searchQuery = searchQOpener(9) +
		searchPlacedQueryBody(searchKeywordLegsSQL, "", searchKinds(0).placement(searchOneProject, searchSince), searchSeenParam)
	searchQuerySeveral = searchQOpener(9) +
		searchPlacedQueryBody(searchKeywordLegsSeveralSQL, "", searchKinds(0).placement(searchSeveralProjects, searchSince), searchSeenParam)
	searchQueryUntil = searchQOpenerIn(9, searchUntil) +
		searchPlacedQueryBody(searchKeywordLegsUntilSQL, "", searchKinds(0).placement(searchOneProject, searchUntil), searchSeenParamUntil)
	searchQuerySeveralUntil = searchQOpenerIn(9, searchUntil) +
		searchPlacedQueryBody(searchKeywordLegsSeveralUntilSQL, "", searchKinds(0).placement(searchSeveralProjects, searchUntil), searchSeenParamUntil)
)

// searchSeenParam and searchMeaningSeenParam are where each of search's own two queries binds
// the acting credential: after every parameter the query already had, the opener's own six
// included, so neither query's numbering moved. An Until form's opener binds a seventh, the date
// window's end, and the credential comes after it (searchSeenParamUntil,
// searchMeaningSeenParamUntil), as searchQueryArguments appends it. The reader's projects come
// last, at the parameter after the credential (searchSees). The related-item check numbers its
// own (related_statements.go). searchExcludedParam and searchMeaningExcludedParam are where
// they bind the words and phrases the query excludes: the second of the opener's own six, from $9
// and from $12 (searchQOpener), which the placement reads too (searchPlacement).
const (
	searchSeenParam             = 15
	searchSeenParamUntil        = searchSeenParam + 1
	searchMeaningSeenParam      = 18
	searchMeaningSeenParamUntil = searchMeaningSeenParam + 1
	searchExcludedParam         = 10
	searchMeaningExcludedParam  = 13
)

// searchQOpener opens searchQuery and searchQueryMeaning: their q, the query text read as
// websearch_to_tsquery, its first term ($4) for the snippet window, the issues the query names by
// key (own_keys, searchOwnIssueKeys) and the three filters every leg narrows by
// (searchRowFilters). base is the first parameter index of the six values the opener itself
// binds, which differs between the two statements because the keyword body's own parameters end
// at $8 and the meaning body's at $11. The related-item check prefixes the same two bodies with
// its own q (relatedQOpener), which names the same columns with no key and no filter, their
// keyword legs ranked by its idf-weighted coordination rank (relatedCoordinationRank); the rest
// of each body, the fused score and the page, is search's own.
//
// tsq is websearch_to_tsquery's own reading of the text - the phrase, OR and -word forms a person
// already has - and that is what every search runs, whatever its length. The fallback runs this
// same statement a second time, and only for a query whose first run matched nothing at all
// (runSearch), with the query's rarest words bound at $base (searchRarestWords): tsq is then the
// OR of those words alone, never OR-ed onto the AND that has just matched nothing, since the
// AND's own lexemes would otherwise be counted a second time by ts_rank_cd and rank the
// fallback's rows by the words it dropped. The words the query excludes are ANDed onto that OR
// ($base+1), since ORing the words back in without them would return the rows a -word left out;
// a query that excludes nothing binds the empty string and takes the shorter form. A search of
// the present binds the words it excludes for the query as typed too, where tsq reads $1 alone
// and so reads none of them, because the placement holds an issue it adds to them
// (searchPlacement); a search at a cut binds them empty, as main's did.
func searchQOpener(base int) string {
	return searchQOpenerIn(base, searchSince)
}

// searchQOpenerIn is searchQOpener for window: under searchUntil it binds a seventh value, the
// date window's end, as updated_to.
func searchQOpenerIn(base int, window searchWindow) string {
	until := ""
	if window == searchUntil {
		until = fmt.Sprintf(",\n         $%d::timestamptz as updated_to", base+6)
	}
	return fmt.Sprintf(`
with q as (select
         case when $%[1]d = '' then websearch_to_tsquery('english', $1)
              when $%[2]d = '' then websearch_to_tsquery('english', $%[1]d)
              else websearch_to_tsquery('english', $%[1]d) && websearch_to_tsquery('english', $%[2]d)
         end as tsq,
         $4::text as term, $%[3]d::text[] as own_keys,
         $%[4]d::text as status_filter, $%[5]d::text as author_filter, $%[6]d::timestamptz as updated_since%[7]s),
`, base, base+1, base+2, base+3, base+4, base+5, until)
}

// searchKindsCTE is the kinds CTE both bodies open with: the arms whose rows the query ranks,
// with every row exclude names dropped before anything ranks, counts or pages them, and every
// row the acting person may not see dropped with them. exclude is an SQL predicate over the
// arms' own columns, true of a row the caller leaves out, and empty for a query that leaves
// nothing out. Search leaves out the kinds the request did not name (searchKinds.exclusion), so
// ranked, legs, total and reachable are the asked-for kinds' rows and not only their page; the
// related-item check passes relatedExcludedOwners, because the page it takes is ten rows deep
// (suggestionSearchDepth) and rows dropped after that page took places in it and hid the matches
// the check exists to find.
//
// seen is the parameter the acting credential is bound at, and the reader's projects are bound
// at the one after it (searchSees). This is the one choke point both bodies pass through, and the
// related-item check's two shapes of each with them, so binding the registry's predicate here
// (refs.VisibleEnd, over the arms' own kind and id) and the rule of project access
// (searchItemAccess, over the arms' own kind, id, issue and project) reaches every keyword arm at
// once; a meaning arm binds its own besides (searchMeaningCandidateAccess), because its candidate
// CTE cuts to its limit before this filter ever sees a row. A search row's kind is the reader's
// word for it, and `document` is the node kind `artifact`.
//
// The arms are a union whose first select names every column, so the derived table the filter
// reads carries those names on to ranked below unchanged.
func searchKindsCTE(arms, exclude string, seen int) string {
	visible := refs.VisibleEnd(`case arms.kind when 'document' then 'artifact' else arms.kind end`, `arms.id::text`, false, searchParam(seen)) +
		` and ` + searchItemAccess(`arms.kind`, `arms.id`, `arms.issue_key`, `arms.owner_project`, searchSees(seen))
	if exclude != "" {
		visible = `not (` + exclude + `) and ` + visible
	}
	return `kinds as (select * from (` + arms + `
) arms where ` + visible + `
),
`
}

// searchSees is where a statement whose acting credential is bound at seen binds the reader's
// projects: the visibility argument of the viewer the request resolved (access.Resolve,
// access.VisibilityArgument), at the parameter after the credential. Every statement of search
// and of the related-item check binds it last (searchQueryArguments, relatedSearch), and each
// clause of package access reads it there.
func searchSees(seen int) string {
	return searchParam(seen + 1)
}

// searchItemAccess is the rule of project access (package access) over one item a statement
// reads, for the viewer bound at viewerParam (access.VisibilityArgument): true where the viewer
// may read the project the item is in, or, for an item of no project, the conversation it is
// part of, and false, never null, otherwise, as every clause of package access answers. kind and
// id are the item as search names it (searchIndexedKinds: an issue by its key, every other kind
// by its uuid as text); issueKey is the issue the statement holds the item under, and project the
// project it holds the item in, each SQL null where it holds none.
//
// It reads no more than the rule needs. An item held under an issue is in that issue's project
// (access.IssueProjectClause), the issue an ask's or a comment's owner rule reads first
// (access.ItemOwnerClause); an item held in a project is in it (access.ProjectClause), which
// reads the bound viewer alone; and only an item held in neither - a post on a conversation's
// file, or a row that carries its kind and its id alone - is read again by its id, its own row
// judged by the access package's rule of what it is (searchItemRowAccess).
func searchItemAccess(kind, id, issueKey, project, viewerParam string) string {
	item := store.CanonicalUUID(id)
	return `(case when ` + issueKey + ` is not null then ` + access.IssueProjectClause(issueKey, viewerParam) + `
      when ` + project + ` is not null then ` + access.ProjectClause(project, viewerParam) + `
      else case ` + kind + `
        when 'issue' then ` + searchItemRowAccess(searchIssueKind, id, viewerParam) + `
        when 'document' then ` + searchItemRowAccess(searchDocumentKind, item, viewerParam) + `
        when 'comment' then ` + searchItemRowAccess(searchCommentKind, item, viewerParam) + `
        when 'ask' then ` + searchItemRowAccess(searchAskKind, item, viewerParam) + `
        when 'message' then ` + searchItemRowAccess(searchMessageKind, item, viewerParam) + `
        else false end
    end)`
}

// searchItemRowAccess is the rule of project access over the item of kind (one of
// searchIndexedKinds' indexes) whose row item names - an issue's key, or the uuid of a document,
// a comment, an ask or a message - for the viewer bound at viewerParam: the access package's
// rule of that item over its own row, read by its primary key. A document is read as
// access.DocumentClause reads it, a comment and an ask by their owner (searchOwnerAccess, an ask's
// document its own or its typed block's, as search's ask arms read it) and a message as
// access.MessageClause reads it. An item no row holds passes nobody. Each read ends in `offset 0`,
// as the access package's own reads do, so that a statement that binds it where its where clause
// tests it directly probes the primary key once per row rather than joining the whole table.
func searchItemRowAccess(kind int, item, viewerParam string) string {
	read := func(table, rule string) string {
		return `exists (select 1 from ` + table + ` access_item where access_item.id = ` + item + ` and ` + rule + ` offset 0)`
	}
	switch kind {
	case searchIssueKind:
		return access.IssueProjectClause(item, viewerParam)
	case searchDocumentKind:
		return read("artifacts", access.DocumentClause("access_item", viewerParam))
	case searchCommentKind:
		return read("comments", searchOwnerAccess("access_item.issue_key", "access_item.artifact_id", viewerParam))
	case searchAskKind:
		return read("asks", searchOwnerAccess("access_item.issue_key",
			"coalesce(access_item.artifact_id, access_item.block_artifact_id)", viewerParam))
	case searchMessageKind:
		return read("messages", access.MessageClause("access_item", viewerParam))
	}
	return "false"
}

// searchOwnerAccess is access.ItemOwnerClause's rule over an ask or a comment whose issue
// issueKey names and whose document document names: the issue's project where it has an issue
// (access.IssueProjectClause), and otherwise its document as access.DocumentClause reads that
// document's row - its project, or, for a file of an agent's conversation, the conversation. It
// reads the document by its primary key, where ItemOwnerClause reads a file's session through
// the partial index of files, which a statement planned for every row cannot hold to an index
// condition. An item on neither passes nobody.
func searchOwnerAccess(issueKey, document, viewerParam string) string {
	return `(case when ` + issueKey + ` is not null then ` + access.IssueProjectClause(issueKey, viewerParam) + `
      else exists (select 1 from artifacts access_document where access_document.id = ` + document + `
                     and ` + access.DocumentClause("access_document", viewerParam) + ` offset 0) end)`
}

// searchHeldAccess is the rule of project access over an item whose project the statement holds
// (project, SQL null for an item of no project): access.ProjectClause over that project, and,
// for an item of none, owner, the access package's rule of the item's owner, which reads the
// conversation it is part of.
func searchHeldAccess(project, owner, viewerParam string) string {
	return `(case when ` + project + ` is not null then ` + access.ProjectClause(project, viewerParam) + ` else ` + owner + ` end)`
}

// searchMeaningCandidateAccess is the rule of project access each meaning arm binds inside its
// candidate CTE, beside its kind's visibility predicate and before its limit, over the rows that
// CTE joins under the aliases every meaning arm gives them, of the present and at a cut alike: an
// issue i, a document a in its project p, an ask k, a comment c and a message m, each with its
// issue i and its document a. A candidate the reader may not read would otherwise take a place
// in the cut and hide one the reader may, as a node the reader may not see would
// (searchMeaningArms). An ask or a comment held in no project is held by its document's row a,
// a file of an agent's conversation (access.DocumentClause), and one on no document passes
// nobody. The comment arm that joins its comment above its limit binds this over the joined
// comment above that limit, and only the window's own project inside it
// (searchMeaningCommentArm).
func searchMeaningCandidateAccess(kind int, viewerParam string) string {
	conversation := `(a.id is not null and ` + access.DocumentClause("a", viewerParam) + `)`
	switch kind {
	case searchIssueKind:
		return access.ProjectClause("i.project_key", viewerParam)
	case searchDocumentKind:
		return access.DocumentClause("a", viewerParam)
	case searchCommentKind:
		return searchHeldAccess(searchMeaningCommentProject, conversation, viewerParam)
	case searchAskKind:
		return searchHeldAccess("coalesce(i.project_key, p.key)", conversation, viewerParam)
	case searchMessageKind:
		return access.ProjectClause("i.project_key", viewerParam)
	}
	return "false"
}

const (
	searchIssueKind = iota
	searchDocumentKind
	searchCommentKind
	searchAskKind
	searchMessageKind
)

// searchIndexedKinds are the five kinds the search index holds, spelled as every keyword arm and
// every meaning_* CTE spells its own kind column: the whole vocabulary of the route's kind
// parameter. A party, a component or any other node of the reference graph is read from its own
// route and is in no index here, so naming one is a refusal and not an empty page.
var searchIndexedKinds = [...]string{
	searchIssueKind:    "issue",
	searchDocumentKind: "document",
	searchCommentKind:  "comment",
	searchAskKind:      "ask",
	searchMessageKind:  "message",
}

// searchKinds is which kinds one search leaves out: a bit per kind of searchIndexedKinds, set
// when that kind is not ranked, counted or paged. It names the kinds left out rather than the
// kinds asked for so that its zero value is every kind - what a searchParameters built without
// one searches, which is the query this route ran before it took the parameter and what every
// other caller of the run functions means. searchNoKind, every bit set, is the whole vocabulary
// a parsed set is taken out of and the largest set searchStatementsByKinds holds a pair for; no
// request names it, since a request naming a kind at all takes that kind's bit back out.
type searchKinds uint8

const searchNoKind = searchKinds(1<<len(searchIndexedKinds) - 1)

// parseSearchKinds reads the route's repeated kind parameter as the handler hands it over,
// r.URL.Query()["kind"]: no value at all leaves out nothing, a value outside searchIndexedKinds
// is refused (the handler's 400 INVALID_QUERY), and a kind named twice leaves out what a kind
// named once does. The values are read here rather than through parseQueryInt, whose rule for a
// repeated parameter is a refusal.
func parseSearchKinds(values []string) (searchKinds, bool) {
	if len(values) == 0 {
		return 0, true
	}
	var asked searchKinds
	for _, value := range values {
		index := slices.Index(searchIndexedKinds[:], value)
		if index < 0 {
			return 0, false
		}
		asked |= 1 << index
	}
	return searchNoKind &^ asked, true
}

// exclusion is the exclude predicate searchKindsCTE takes for this set: the kinds it leaves out,
// named positively, so the CTE's `where not (…)` keeps the asked-for kinds' rows alone, before
// ranked numbers them and before total and reachable count them. Leaving nothing out is the
// empty predicate, the arms as they stand.
//
// The names are searchIndexedKinds' own literals and never a caller's text, and they are written
// into the statement rather than bound, as searchWindowLimit is: both bodies are reused by the
// related-item check, whose derived statements number their own parameters on from search's
// (related_statements.go), and four tests pin those numbers.
//
// Live statements omit unused candidate arms. This predicate also protects totals and ranking
// when a caller supplies a shared SQL source.
func (k searchKinds) exclusion() string {
	return k.exclusionOn("kind")
}

// exclusionOn qualifies the predicate with a SQL column literal supplied by the caller.
func (k searchKinds) exclusionOn(column string) string {
	if k == 0 {
		return ""
	}
	left := make([]string, 0, len(searchIndexedKinds))
	for index, kind := range searchIndexedKinds {
		if k&(1<<index) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return column + " in (" + strings.Join(left, ", ") + ")"
}

// candidateKinds keeps typed source arms when the predicate excludes every kind.
func (k searchKinds) candidateKinds() searchKinds {
	if k == searchNoKind {
		return 0
	}
	return k
}

// ranks reports whether the set ranks kind, one of searchIndexedKinds: whether it leaves the
// kind's bit clear.
func (k searchKinds) ranks(kind string) bool {
	return k&(1<<slices.Index(searchIndexedKinds[:], kind)) == 0
}

// placement is the placement (searchPlacement) of a statement over this set whose legs narrow by
// projects and window: it adds an issue no list found only where the set ranks issues, since an
// issue row of a search for documents alone would be a row of a kind the search left out.
func (k searchKinds) placement(projects searchProjectScope, window searchWindow) searchPlacement {
	return searchPlacement{projects: projects, window: window, adds: k.ranks("issue")}
}

// ranked is the names of the kinds this set ranks, in searchIndexedKinds' order, and nil for the
// zero set: it leaves out nothing, which is what a search that named no kind means, so it names
// none (a search's record leaves its kinds filter out).
func (k searchKinds) ranked() []string {
	if k == 0 {
		return nil
	}
	var kinds []string
	for index, kind := range searchIndexedKinds {
		if k&(1<<index) == 0 {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// searchStatements is one set's statements: searchQuery's text and each of the three
// searchQueryMeaning texts, every one of them over that set's kinds alone, and beside them the
// forms /api/v2's search runs over the same kinds: over several projects (searchQuerySeveral and
// the meaning shapes of several projects) and naming the date window's end (the Until forms,
// searchWindow). A set is one of 32, a closed vocabulary, so each is built once - on the first
// search that asks for it - and kept for the life of the process, rather than built again for
// every request a reader's typing makes. The three meanings are the three project scopes
// `meaningStatementFor` chooses between, built here so the choice of scope and the choice of
// kinds compose rather than one overriding the other.
type searchStatements struct {
	once                      sync.Once
	keyword                   string
	keywordSeveral            string
	keywordUntil              string
	keywordSeveralUntil       string
	meaningEvery              string
	meaningScoped             string
	meaningJoined             string
	meaningSeveral            string
	meaningSeveralJoined      string
	meaningJoinedUntil        string
	meaningSeveralJoinedUntil string
}

var searchStatementsByKinds [int(searchNoKind) + 1]searchStatements

// statements answers the texts this set runs, building them on the first ask. The set that
// leaves nothing out builds searchQuery, the three searchQueryMeaning texts and their several and
// Until forms themselves: its exclusion is empty, and searchKindsCTE writes the arms as they
// stand for an empty one, so the bytes the pool prepares for a search naming no kind are the
// bytes the tests read by name. Each binds the acting credential where its search binds it
// (searchSeenParam, searchMeaningSeenParam, and their Until forms), each fuses its lists by
// rank (searchRankFusedSQL), and each places the set's issues on the fused list before its page
// (searchKinds.placement), over the projects and the window its legs narrow by.
func (k searchKinds) statements() *searchStatements {
	pair := &searchStatementsByKinds[k]
	pair.once.Do(func() {
		exclude := k.exclusion()
		// The arms every statement of the set writes: the kinds it ranks, or all five where it
		// leaves out every kind (searchKinds.candidateKinds), whose exclusion then keeps no row.
		arms := k.candidateKinds()
		// Each statement writes its own list, since the list's O3 score reads the query's words
		// from the opener's values, which come right before the statement's own credential
		// (searchScoredLegs, searchOpenerBase).
		legs := func(projects searchProjectScope, window searchWindow, seen int) string {
			return searchScoredLegs(projects, window, arms, seen)
		}
		one := legs(searchOneProject, searchSince, searchSeenParam)
		several := legs(searchSeveralProjects, searchSince, searchSeenParam)
		oneUntil := legs(searchOneProject, searchUntil, searchSeenParamUntil)
		severalUntil := legs(searchSeveralProjects, searchUntil, searchSeenParamUntil)
		pair.keyword = searchQOpener(9) +
			searchPlacedQueryBody(one, exclude, k.placement(searchOneProject, searchSince), searchSeenParam)
		pair.keywordSeveral = searchQOpener(9) +
			searchPlacedQueryBody(several, exclude, k.placement(searchSeveralProjects, searchSince), searchSeenParam)
		pair.keywordUntil = searchQOpenerIn(9, searchUntil) +
			searchPlacedQueryBody(oneUntil, exclude, k.placement(searchOneProject, searchUntil), searchSeenParamUntil)
		pair.keywordSeveralUntil = searchQOpenerIn(9, searchUntil) +
			searchPlacedQueryBody(severalUntil, exclude, k.placement(searchSeveralProjects, searchUntil), searchSeenParamUntil)
		meaning := func(projects searchProjectScope, scope meaningProjectScope) string {
			return searchQOpener(12) + searchPlacedQueryMeaningBody(legs(projects, searchSince, searchMeaningSeenParam),
				exclude, k.placement(projects, searchSince), searchMeaningSeenParam, scope, arms)
		}
		meaningUntil := func(projects searchProjectScope, scope meaningProjectScope) string {
			return searchQOpenerIn(12, searchUntil) + searchPlacedQueryMeaningBody(legs(projects, searchUntil, searchMeaningSeenParamUntil),
				exclude, k.placement(projects, searchUntil), searchMeaningSeenParamUntil, scope, arms)
		}
		pair.meaningEvery = meaning(searchOneProject, meaningEveryProject)
		pair.meaningScoped = meaning(searchOneProject, meaningOneProject)
		pair.meaningJoined = meaning(searchOneProject, meaningOneProjectJoined)
		pair.meaningSeveral = meaning(searchSeveralProjects, meaningSeveralProjects)
		pair.meaningSeveralJoined = meaning(searchSeveralProjects, meaningSeveralProjectsJoined)
		pair.meaningJoinedUntil = meaningUntil(searchOneProject, meaningOneProjectJoined)
		pair.meaningSeveralJoinedUntil = meaningUntil(searchSeveralProjects, meaningSeveralProjectsJoined)
	})
	return pair
}

// searchParam is the placeholder of a numbered parameter, as the query bodies name theirs.
func searchParam(number int) string {
	return "$" + strconv.Itoa(number)
}

// searchQueryBody is main's keyword body after its q, which the related-item check runs: over
// keywordLegs (searchKeywordLegs), fused (the "fused" CTE scoring what the legs matched,
// relatedFusedSQL, or main's weighted sum searchFusedSQL) and without or with an exclusion
// (searchKindsCTE), every CTE it reads q from and main's page (searchPageAndTailSQL). seen is the
// parameter the acting credential is bound at, which every caller numbers after its own.
func searchQueryBody(keywordLegs, fused, exclude string, seen int) string {
	return searchQueryBodyReading(keywordLegs, fused, exclude, searchPresentTexts, "", seen)
}

// searchQueryBodyReading is searchQueryBody with the page's texts and shown
// (searchPageAndTailReading).
func searchQueryBodyReading(keywordLegs, fused, exclude, texts, shown string, seen int) string {
	return searchKeywordList(keywordLegs, exclude, seen) + fused +
		searchTotals(searchKeywordTotal, searchFusedReachable) + searchPageAndTailReading("legs", texts, shown, seen)
}

// searchPlacedQueryBody is searchQuery after its q: the keyword list over keywordLegs
// (searchKeywordLegs) without or with an exclusion (searchKindsCTE), fused by rank
// (searchRankFusedSQL), placed (placement, searchPlacement), counted, and paged from the placed
// list. seen is the parameter the acting credential is bound at.
func searchPlacedQueryBody(keywordLegs, exclude string, placement searchPlacement, seen int) string {
	return searchKeywordList(keywordLegs, exclude, seen) + searchRankFusedSQL + placement.sql("legs", searchExcludedParam, seen) +
		searchPlacedTotals(searchKeywordTotal) + searchPlacedPageAndTail(seen)
}

// searchKeywordList is the keyword body's kinds, its rows numbered within each kind (pos) with
// each kind's count of every match (matches), and legs, each kind's best $7.
// Null ranks mark non-candidates retained for totals, not rows allowed onto either ranked list.
func searchKeywordList(keywordLegs, exclude string, seen int) string {
	return searchKindsCTE(keywordLegs, exclude, seen) + `ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc nulls last, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7 and r is not null
),
`
}

// searchKeywordTotal sums every kind's full match count from ranked, before the candidate cut:
// a kind with no surviving top-k candidate still contributes its matches. searchFusedReachable
// counts the rows fused scores, which main's page can reach.
const (
	searchKeywordTotal   = `(select coalesce(sum(matches), 0) from (select max(matches) as matches from ranked group by kind) each_kind)`
	searchFusedReachable = `(select count(*) from fused)`
)

// searchTotals is the totals CTE both bodies count in, total and reachable each a scalar
// subquery: joined outside the page, so a page past the end still answers both.
func searchTotals(total, reachable string) string {
	return `totals as (
  select ` + total + ` as total,
         ` + reachable + ` as reachable
),
`
}

// searchWindowLimit is the LIMIT a window arm's candidate CTE takes, searchWindowCandidates as
// SQL. It is written into the statement rather than bound, so that the two queries built from
// searchQueryMeaningBody keep the parameters they have: the number is this build's own, never a
// caller's.
var searchWindowLimit = "limit " + strconv.Itoa(searchWindowCandidates)

// searchMeaningScan is what a meaning query's transaction sets before it runs, every statement
// local to that transaction and no other. beginSearchScan sets the first setting below, the
// server's bound, ahead of the list (searchScanSettings), and the list holds the rest:
//
//   - statement_timeout: the only bound the server itself holds on a meaning query,
//     searchStatementBound, and at a cut the meaning share of it (searchBoundsAtACut). The
//     request's own context does reach the query - runMeaningSearch and relatedMeaningSearch
//     each pass it to tx.Query - but pgx cancels out of band: a CancelRequest
//     is a new connection of its own, and under saturation, which is exactly when meaning searches
//     pile up, there is none to open, so the cancellation never arrives and a search whose caller
//     has gone keeps running. One measured 60-minute step of a load test left 219
//     backends on searchQueryMeaning, 5,049 seconds old on average, still running an hour after
//     the load had stopped, holding the connection pool full and 15 GiB of temporary files;
//     cancelling them by hand took that deployment from 221 active backends to 2 and released the
//     15 GiB. The bound sits between the two numbers it has to separate: a healthy meaning search,
//     under a second on production's data, and the 30-second deadline the generator and
//     Dispatch's own clients give a request. It holds each statement, not the whole search: a
//     search whose first statement finds nothing counts its rarest words under a bound of its own
//     (searchRarestWords) and runs a second, broadened statement under a bound of its own
//     (runSearch). A search with a broadened run can therefore pass the web app's
//     30-second deadline (REQUEST_DEADLINE_MS, packages/dispatch/web/src/api/client.ts): the page
//     then meets its own deadline error, which isRetryableQueryError retries, not 503
//     SEARCH_TIMEOUT. Either way the backend goes with the statement rather than an hour after its
//     caller left. A statement the bound ends is SQLSTATE 57014 (searchStatementEnded).
//     The search can return marked keyword results, and the related-item check reports its timeout.
//   - client_connection_check_interval: how often Postgres checks, while the statement runs, that
//     its client is still connected (searchClientConnectionCheck), 1 second. A request whose
//     caller has gone ends pgx's read and closes the connection, and the CancelRequest pgx sends
//     with it needs a connection the saturated server may refuse; with the check, the backend
//     reads the closed socket within a second and ends the statement itself, rather than running
//     it to the bound for nobody.
//   - hnsw.ef_search: how many nearest vectors the HNSW index walks before the kind, project
//     and model filters run. pgvector's default, 40, is spent on whichever kind holds the most
//     vectors - the document windows, tens of thousands of them against one row per issue - so
//     the issue and message arms are left with few candidates or none, and the project filter
//     can take the rest. 400 keeps them, at a wider walk of the index paid once per query.
//   - hnsw.iterative_scan: with it off, an arm whose kind filter rejects every one of those 400
//     answers nothing at all; relaxed_order lets the scan carry on past them instead of stopping
//     there. It does not promise the arm's LIMIT: measured on the load-test corpus, an arm forced
//     through embeddings_cosine over 1,104 qualifying rows took 245 of them, and that number did
//     not move at ef_search 40, 400 or 1,000, with iterative_scan relaxed_order or off, at
//     work_mem 256MB or hnsw.scan_mem_multiplier 16 - so neither the LIMIT nor
//     hnsw.max_scan_tuples (20,000) was what ended the walk, and how deep an arm reaches is the
//     index's own business (INFRA-988). That corpus's vectors are near-duplicates of each other,
//     the worst case for an HNSW walk's reach, so how much of the shortfall a corpus of real text
//     would see is an inference from it rather than a measurement of it. Relaxed rather than
//     strict: every arm re-ranks its rows by r (distinct on, then ranked), so nothing downstream
//     reads the index's order.
//
// Both meaning queries run in a transaction beginMeaningScan opens, and set them there.
var searchMeaningScan = []string{
	searchClientConnectionCheck,
	`set local hnsw.ef_search = 400`,
	`set local hnsw.iterative_scan = relaxed_order`,
}

// searchKeywordScan is what the keyword statement's transaction sets before it runs
// (beginKeywordScan), after the same bound: the same connection check as searchMeaningScan, for
// the same reasons, and neither index setting, since searchQuery reads no vector. The keyword
// statement serves the bar's keystroke request (keywords_only) and every search whose query
// embedding could not be had, so a deployment under load runs it as often as the meaning ones.
var searchKeywordScan = []string{
	searchClientConnectionCheck,
}

// SearchStatementBound is the 15-second bound on each regular search statement, as every
// deployment runs it: cmd/dispatch refuses a DISPATCH_SEARCH_HEDGE_AFTER that does not start the
// hedge inside it (Deps.SearchHedgeAfter).
const SearchStatementBound = 15 * time.Second

// searchStatementBound is the bound each regular search statement runs under, SearchStatementBound.
// A search whose first statement matches nothing can run another statement with its own bound.
// A search at a cut splits it between its meaning statement and the keyword statement a meaning
// timeout falls back to (searchBoundsAtACut), and a hedged search of the present ends its keyword
// statement within it too (runHedgedMeaningSearch).
// endSearchStatementsAt shortens the bound in timeout tests.
var searchStatementBound = SearchStatementBound

// The fallback of a search of the present uses a short budget so a slow meaning search cannot
// consume two full allowances. A search at a cut keeps a budget of its own out of the bound
// instead (searchKeywordBudgetAtACut), and a hedged search of the present runs its keyword
// statement beside the meaning statement rather than after it (runHedgedMeaningSearch).
const searchTimeoutFallbackBudget = time.Second

// searchKeywordBudgetAtACut is the part of searchStatementBound that a search at a cut keeps for
// the keyword statement at the cut (searchAsOfQuery), which its meaning timeout falls back to:
// 6 s, so the meaning statement at a cut runs under the other 9 s (searchBoundsAtACut).
//
// The keyword statement at a cut reads the keyword table of past text, and on production's data
// it takes seconds (2.9 s for a search of one project at a cut, limit 50), where the present's
// takes milliseconds. 6 s is about twice that, and the meaning statement keeps the other 9 s. The
// cost: a meaning statement at a cut that runs past 9 s is answered by its keyword hits, marked.
//
// Tests shorten it with the bound (splitSearchStatementsAtACut) and call no t.Parallel
// (endSearchStatementsAt says why).
var searchKeywordBudgetAtACut = 6 * time.Second

// searchBoundsAtACut splits searchStatementBound, read at the call since tests shorten it, between
// a search at a cut's meaning statement and the keyword statement its timeout falls back to: the
// keyword statement keeps searchKeywordBudgetAtACut and the meaning statement has the rest, so a
// search whose meaning statement runs out answers its keyword hits with its two statements
// together within the bound. A bound no longer than the budget, which only a test sets, is split
// in half, which keeps both statements inside it: the budget would give the keyword statement
// more than the whole bound and leave the meaning statement none.
func searchBoundsAtACut() (meaning, keyword time.Duration) {
	bound := searchStatementBound
	keyword = searchKeywordBudgetAtACut
	if keyword >= bound {
		keyword = bound / 2
	}
	return bound - keyword, keyword
}

// searchBounds is the bound of a search's meaning statement and the budget of the keyword
// statement its timeout falls back to, both read at the call since tests shorten them: at a cut
// the two shares of searchStatementBound (searchBoundsAtACut), and at the present the whole
// bound and the server's fallback allowance (searchFallbackAllowance).
func (s *server) searchBounds(ctx context.Context) (meaning, fallback time.Duration) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return searchBoundsAtACut()
	}
	return searchStatementBound, s.searchFallbackAllowance()
}

// searchFallbackAllowance is the budget the keyword fallback after a meaning timeout of a search
// of the present runs under: searchTimeoutFallbackBudget on every server the deployment builds,
// since register sets no searchFallbackBudget, and whatever a test set otherwise. A search at a
// cut keeps its own share of the bound instead (searchBoundsAtACut).
func (s *server) searchFallbackAllowance() time.Duration {
	return cmp.Or(s.searchFallbackBudget, searchTimeoutFallbackBudget)
}

// searchClientConnectionCheck is the connection check both scans set (searchMeaningScan says
// what it is for).
const searchClientConnectionCheck = `set local client_connection_check_interval = '1s'`

// searchStatementEnded reports whether err is Postgres ending a search statement itself - a
// meaning statement, or the keyword one - rather than answering it: SQLSTATE 57014,
// query_canceled, which is what searchStatementBound raises when a query outlasts it, and
// what an operator's pg_cancel_backend raises too. A caller's own context ending is not this
// error - pgx answers that with the context's error - so a caller that tells a timeout from a
// failure has to read the error as well as its context (relatedMeaningStage, searchFailed).
func searchStatementEnded(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}

// errSearchTimedOut is what runSearch answers, wrapped around Postgres's own error, when Postgres
// ended a search's keyword or meaning statement at its bound (endedSearchStatement) while the
// caller still waited for it: nothing was found, and a later search may answer. The handler
// answers it 503 SEARCH_TIMEOUT.
var errSearchTimedOut = errors.New("the search statement ran past its statement_timeout")

// endedSearchStatement is a search statement Postgres ended (searchStatementEnded), with the
// bound that statement ran under, put on it where that bound is known (searchEndedAt, in
// runKeywordSearch and runMeaningSearch). The 503 SEARCH_TIMEOUT a statement its bound ended is
// answered with names that bound (searchAnswer): a meaning statement at a cut runs under its
// share of searchStatementBound (searchBounds), not the whole. A fallback that fails after a
// meaning timeout answers the meaning statement's own error (runMeaningSearchWithFallback), so
// that 503 names the meaning statement's bound.
type endedSearchStatement struct {
	bound time.Duration
	err   error
}

func (e *endedSearchStatement) Error() string { return e.err.Error() }
func (e *endedSearchStatement) Unwrap() error { return e.err }

// searchEndedAt is err with bound on it (endedSearchStatement) where err is Postgres ending a
// search statement that ran under bound, and err as it came otherwise.
func searchEndedAt(err error, bound time.Duration) error {
	if !searchStatementEnded(err) {
		return err
	}
	return &endedSearchStatement{bound: bound, err: err}
}

// searchFailed wraps err, an error of a search's keyword or meaning statement or of the scan that
// bounds it, as runSearch answers it. A statement Postgres ended (SQLSTATE 57014,
// query_canceled) while ctx is still live is the bound's doing, or an operator's
// pg_cancel_backend, which found nothing either: errSearchTimedOut. One that meets ctx already
// ended is the caller's close and not the bound - Postgres answers the CancelRequest a client
// sends as it leaves with the same SQLSTATE - so it is wrapped in ctx's own error, and the
// handler answers it as it answers every request whose client closed it. Any other error is
// answered as it came.
func searchFailed(ctx context.Context, err error) error {
	if !searchStatementEnded(err) {
		return err
	}
	if ctx.Err() != nil {
		return fmt.Errorf("dispatch search: %w: %w", ctx.Err(), err)
	}
	return fmt.Errorf("dispatch search: %w: %w", errSearchTimedOut, err)
}

// beginMeaningScan opens the read transaction a meaning query runs in, searchMeaningScan's
// settings applied to it (beginSearchScan). Search's own query (runMeaningSearch) and the
// related-item check's (relatedMeaningSearch) both start here, so neither can read the index on
// other settings than the other, and neither can outlive the bound. At a cut the bound is the
// meaning statement's share of it (searchBounds), which leaves the keyword fallback its
// time; only a search runs at a cut, since the related-item check's routes hold no history.
func (s *server) beginMeaningScan(ctx context.Context) (pgx.Tx, error) {
	bound, _ := s.searchBounds(ctx)
	return s.beginSearchScan(ctx, searchMeaningScan, bound)
}

// beginKeywordScan opens a transaction with the bound for this keyword read.
func (s *server) beginKeywordScan(ctx context.Context, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, searchKeywordScan, bound)
}

// searchScanSettings puts the timeout before the other transaction settings.
func searchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+1)
	settings = append(settings, store.StatementTimeoutSetting(bound))
	return append(settings, scan...)
}

// beginSearchScan opens a read transaction with scan applied to it after the bound
// (searchScanSettings): `set local` holds every setting to this transaction, so a pooled
// connection carries none of them - the bound included - back to the next request. The caller
// ends the transaction, a rollback deferred, since no search statement writes; a transaction a
// setting failed on is rolled back here and never handed back.
//
// The settings go in one Exec, joined with "; ", rather than one Exec each: they carry no
// argument, so pgx sends them over the simple protocol, which takes a statement list and drains
// every result (pgx v5 conn.go's execSimpleProtocol), and every search and every related-item
// check pays one round trip of setup rather than one per setting.
//
// A setting Postgres refuses fails the whole Exec, and the Go-side error no longer names which
// of them failed; Postgres's own message still does, since it quotes the parameter it refused.
//
// At a cut the store refuses a list of statements, since the simple protocol would run every
// statement after the first unbound (asof.Bind), so each setting goes in an Exec of its own: a
// search at a cut runs under the bound its caller passes, a meaning statement under its share of
// searchStatementBound (searchBounds), and the same connection check as a search of the present,
// and pays one round trip for each setting.
func (s *server) beginSearchScan(ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	settings := searchScanSettings(scan, bound)
	if _, atCut := asof.CutFrom(ctx); atCut {
		for _, setting := range settings {
			if _, err := tx.Exec(ctx, setting); err != nil {
				_ = tx.Rollback(context.WithoutCancel(ctx))
				return nil, err
			}
		}
		return tx, nil
	}
	if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

// searchQueryMeaning extends searchQuery with a second list per kind, ranked by cosine distance
// to the query's own embedding ($9, a pgvector literal) against embeddings.embedding
// (0072_embeddings_core.up.sql), rather than ts_rank_cd. Each kind's meaning candidates are their
// own CTE (meaning_issue_candidates and so on) doing plainly `order by embedding <=> $9 limit n`
// - pgvector's HNSW index serves that shape directly (confirmed by
// TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan) - rather than joining meaning rows into
// one shared window spanning every kind, which would force a sequential scan of embeddings once
// per leg. The vector is the bound parameter itself ($9::vector), never a column of q: the index
// orders by distance only to a value fixed for the whole scan, and a column joined in from q is
// not one, so ordering by it sorts every candidate in memory instead. Each candidate CTE reads
// only vectors whose embeddings.model is $11, the query embedder's own identity
// (embed.Embedder.Identity, INFRA-393): a vector another model or place made lives in a different
// space, and its cosine distance to this query means nothing. The coverage pass (embedqueue.Cover)
// drops such vectors once the configured embedder has answered, so the filter has to catch what a
// differently configured process writes during a roll, and every vector of the identity before
// it while a newly configured embedder has not embedded anything yet. Each candidate set is then
// floor-filtered (searchMeaningFloor) before kinds ever sees it: a candidate below the floor is
// noise, not a weak match, and reaching legs at all would put it on the page as an answer and
// score it as one.
//
// Four of the five arms read windows of neighbouring blocks (INFRA-370: kinds document_block,
// comment_block, message_block and ask_part), where an issue's arm still reads the issue's one
// whole-text row. A window's id is "<owner key>#<suffix>", so the item it belongs to is
// split_part(id, '#', 1) - the artifact id for a document, "<kind>/<uuid>" for a comment, a
// message or an ask - and each arm projects the item's own kind and id, so fusion still ranks
// one row per item however many of its windows the index hands back. A window arm takes
// searchWindowCandidates of them, ten times the items any arm keeps, because one long
// document's windows would otherwise fill an arm of contracts.SearchKindDepth and leave every
// other document of the page out. Each arm then keeps the item's
// nearest window alone (distinct on (id), the highest cosine first) and carries that window's
// id and covers, the blocks its vector holds, on to legs_unique and the page, which names the
// one of them that matched (searchPageAndTailSQL).
//
// The comment arm is a named piece of its own (searchMeaningCommentArm), and it is two arms:
// scoped on the candidate row's own column or unscoped, it takes its windows through the index
// under the kind, model and project filters alone and joins the comment above that limit, where
// the three window arms beside it join inside the ordered select; scoped on the owner it joins
// inside that select as they do, which is the arm the release before this change ran and the
// arm a request narrowing by status, author or updated_since takes (meaningStatementFor).
//
// Every arm's project filter is one predicate on the candidate row itself,
// `e.project_key = $2` (meaningProjectScope), and the statement is composed three times: once
// scoped on that column, with the predicate in each candidate CTE; once scoped on the owner
// table each arm already joins, as every arm found a project before that column existed; and
// once unscoped, with no project predicate in any of them. runMeaningSearch picks between them
// over three things: whether the request narrows by any of q's three filters, whether the caller
// named a project, and whether the fill that labels the stored rows has finished
// (meaningStatementFor). A filtered request takes the joined one whatever the other two say,
// because its comment arm is the only one of the three that applies those filters inside its
// candidate limit. Statements rather than one predicate reading "$2 is empty, or it is the
// row's project", because one generic plan of that OR has to serve both cases and
// can lose the good plan of either: measured on the load-test deployment, the scoped form
// takes a small project's windows through embeddings_kind_project (800 of 800 rows, 13.7 ms)
// and the unscoped form takes every project's through embeddings_cosine (INFRA-988, migration
// 20261109120000's header holds the four measured plans). All three take the same nineteen
// parameters with the same meanings; in the unscoped one $2 is read by the keyword
// legs alone, which keep the project predicate they share with searchQuery.
//
// kinds unions searchKeywordLegs - the keyword text searchQuery's own kinds CTE uses, but for the
// parameters its O3 score reads the query's words at (searchScoredLegs), each arm already carrying
// 'keyword' as list - with the five meaning_* CTEs above. Every leg now carries which list it
// belongs to (list), and ranked's window partitions by
// (kind, list): each list keeps its own top $7, so a row that matches both lists for the same
// (kind, id) occupies two rows of legs - one per list - each carrying its own score, a
// ts_rank_cd rank on one list and a cosine similarity on the other. fused never weighs those two
// scales against each other: it places every kind's rows on their own list by that list's score
// and sums each item's reciprocal places grouped by (kind, id) (searchRankFusedSQL), so an item
// only the keyword list reached, only the meaning list reached, or both, is ranked once, and an
// item both lists found scores above what either list alone would have given it. legs_unique
// picks one representative row's owner/text-location columns per (kind, id) - both lists' rows
// carry the same ones, read from the same underlying issue/document/comment/ask/message -
// preferring the row that names a window, since only that row knows which blocks the hit covers,
// before the placement (searchPlacement) orders the fused list those rows and fused's score give
// and the page is cut from it. total is every distinct (kind, id) either list matched, not a sum
// of list sizes, so an id both lists reach is counted once, and each issue the placement added
// that the query does not match; reachable is every row of the placed list.
//
// Parameters: $1 q, $2 project, $3 limit, $4 firstTerm, $5 headlineOptions, $6 offset,
// $7 contracts.SearchKindDepth, $8 searchRankFusionK, $9 the query's embedding (a vector literal),
// $10 searchMeaningFloor, $11 the query embedder's identity, then searchQOpener's own six from
// $12: $12 the fallback's rarest words, $13 the words it excludes, $14 the issues the query names
// by key, $15 status, $16 author, $17 updated_since (searchMeaningQueryArguments), $18 the
// acting credential and $19 the reader's projects (searchSees). All three shapes take all
// nineteen; searchQueryMeaning reads $2 in its keyword legs alone. The shapes over several
// projects take the same nineteen, $2 their list (searchProjectScope): on the candidate row's own
// column, and on the owner each arm joins. The Until forms, the joined shapes a search naming the
// date window's end runs (meaningStatementFor), take $18 updated_to (searchWindow), the acting
// credential at $19 and the reader's projects at $20.
var (
	searchQueryMeaning = searchQOpener(12) + searchPlacedQueryMeaningBody(searchScoredLegs(searchOneProject, searchSince, 0, searchMeaningSeenParam), "",
		searchKinds(0).placement(searchOneProject, searchSince), searchMeaningSeenParam, meaningEveryProject, 0)
	searchQueryMeaningScoped = searchQOpener(12) + searchPlacedQueryMeaningBody(searchScoredLegs(searchOneProject, searchSince, 0, searchMeaningSeenParam), "",
		searchKinds(0).placement(searchOneProject, searchSince), searchMeaningSeenParam, meaningOneProject, 0)
	searchQueryMeaningJoined = searchQOpener(12) + searchPlacedQueryMeaningBody(searchScoredLegs(searchOneProject, searchSince, 0, searchMeaningSeenParam), "",
		searchKinds(0).placement(searchOneProject, searchSince), searchMeaningSeenParam, meaningOneProjectJoined, 0)

	searchQueryMeaningSeveral = searchQOpener(12) + searchPlacedQueryMeaningBody(searchScoredLegs(searchSeveralProjects, searchSince, 0, searchMeaningSeenParam), "",
		searchKinds(0).placement(searchSeveralProjects, searchSince), searchMeaningSeenParam, meaningSeveralProjects, 0)
	searchQueryMeaningSeveralJoined = searchQOpener(12) + searchPlacedQueryMeaningBody(searchScoredLegs(searchSeveralProjects, searchSince, 0, searchMeaningSeenParam), "",
		searchKinds(0).placement(searchSeveralProjects, searchSince), searchMeaningSeenParam, meaningSeveralProjectsJoined, 0)

	searchQueryMeaningJoinedUntil = searchQOpenerIn(12, searchUntil) + searchPlacedQueryMeaningBody(searchScoredLegs(searchOneProject, searchUntil, 0, searchMeaningSeenParamUntil), "",
		searchKinds(0).placement(searchOneProject, searchUntil), searchMeaningSeenParamUntil, meaningOneProjectJoined, 0)
	searchQueryMeaningSeveralJoinedUntil = searchQOpenerIn(12, searchUntil) + searchPlacedQueryMeaningBody(searchScoredLegs(searchSeveralProjects, searchUntil, 0, searchMeaningSeenParamUntil), "",
		searchKinds(0).placement(searchSeveralProjects, searchUntil), searchMeaningSeenParamUntil, meaningSeveralProjectsJoined, 0)
)

// meaningProjectScope is which of the three shapes of the meaning statement is being composed,
// and candidateProject is the whole of the difference: the project predicate each meaning
// candidate CTE carries, on the candidate row's own column (migration 20261109120000), on the
// owner table the arm already joins, or nothing at all. searchQueryMeaningBody's own comment
// argues the shapes; every statement built from it is built three times, search's and the
// related-item check's alike (related_statements.go).
//
// Why the joined shape outlived the column. project_key is nullable, and every row stored
// before 20261109120000 carries null until store.FillEmbeddingProjectKeys labels it - 31 m 41 s
// for 1,109,536 rows on a clone of the load-test database, and longer in production, where the
// HNSW index is there to maintain. `null = $2` is unknown in SQL, so for as long as that pass
// runs the column's own predicate hides every row it has not reached, and a project-scoped
// meaning search answers from the labelled part of the corpus alone. The joined predicate reads
// the project off the owner, which every row has whether it is labelled or not, so it answers
// for the whole corpus, at the recall and the plan this change exists to improve: the read
// path serves it until the fill's own row reads done, and the pass retires it for the
// unfiltered searches (meaningStatementFor), which is every search but the one narrowing by
// status, author or updated_since - that one keeps it for its filters' sake, not for the
// column's.
//
// column is the owner column the joined shape reads, one per arm, each of them a predicate on
// a table the arm joins: the issue arm an "$2 is empty, or it matches" over issues.project_key,
// the document arm the same over `p.key`, the ask arm over `coalesce(i.project_key, p.key)`,
// the message arm over its issue's `i.project_key`, and the comment arm the same coalesce,
// inside its candidate limit as the others carry theirs - which for that arm means its joins go
// below the limit too, since the column is theirs (searchMeaningCommentArmJoined). What
// meaningOneProject replaces is the plan that costs, not the rows it finds.
// meaningOneProject ignores column: the candidate row carries the project itself. What moves
// between the shapes beside the project predicate is where the comment arm carries q's three
// filters (searchRowFilters): inside the candidate limit under meaningOneProjectJoined, as every
// other arm carries them in every shape, and above it in the arm the other two scopes take,
// which is why a request narrowing by one of them runs the joined statement whatever project it
// names (meaningStatementFor).
//
// meaningSeveralProjects and meaningSeveralProjectsJoined are meaningOneProject and
// meaningOneProjectJoined over the list of projects a search of GET /api/v2/search-results names
// when it names more than one: each keeps a row whose project is any of the list, chosen between
// as the one-project shapes are (meaningStatementForSeveral).
type meaningProjectScope int

const (
	meaningEveryProject meaningProjectScope = iota
	meaningOneProject
	meaningOneProjectJoined
	meaningSeveralProjects
	meaningSeveralProjectsJoined
)

func (scope meaningProjectScope) candidateProject(column string) string {
	switch scope {
	case meaningOneProject:
		return " and e.project_key = $2"
	case meaningOneProjectJoined:
		return " and " + searchOneProject.of(column)
	case meaningSeveralProjects:
		return " and " + searchSeveralProjects.of("e.project_key")
	case meaningSeveralProjectsJoined:
		return " and " + searchSeveralProjects.of(column)
	default:
		return ""
	}
}

// joined reports whether the scope reads the project off the owner each arm joins, which puts
// the comment arm's joins inside its candidate limit (searchMeaningCommentArmJoined).
func (scope meaningProjectScope) joined() bool {
	return scope == meaningOneProjectJoined || scope == meaningSeveralProjectsJoined
}

// searchQueryMeaningBody is main's meaning body after its q, which the related-item check runs:
// over keywordLegs (searchKeywordLegs), fused (relatedFusedSQL, or main's weighted sum
// searchFusedSQL, as searchQueryBody takes it), without or with an exclusion (searchKindsCTE),
// and scoped to one project - on the row's own column or on the owner each arm joins - or to every
// one, each arm keeping a date window of its start alone, and paged as main's statements page
// (searchPageAndTailSQL). seen is the parameter the acting credential is bound at.
func searchQueryMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope) string {
	return searchMeaningArms(scope, searchSince, seen, 0) + searchMeaningRankedPage(keywordLegs, fused, exclude, searchPresentTexts, "", seen, 0)
}

// searchPlacedQueryMeaningBody is searchQueryMeaning after its q: the meaning arms of scope and
// of the kinds arms holds (searchKinds.candidateKinds), each keeping placement's window as
// keywordLegs keeps it, and the page of a placed statement (searchMeaningPlacedPage). keywordLegs
// must write the same kinds' arms. seen is the parameter the acting credential is bound at.
func searchPlacedQueryMeaningBody(keywordLegs, exclude string, placement searchPlacement, seen int, scope meaningProjectScope, arms searchKinds) string {
	return searchMeaningArms(scope, placement.window, seen, arms) + searchMeaningPlacedPage(keywordLegs, exclude, placement, seen, arms)
}

// searchMeaningArms is a meaning statement's meaning arms of scope, one for each kind kinds
// ranks, each keeping window (searchWindow): each kind's candidates nearest to the query's
// embedding and their projection onto the keyword legs' row shape.
//
// Each candidate CTE binds the predicate of its own node kind besides the one searchKindsCTE
// binds over every arm, and the rule of project access over its own rows
// (searchMeaningCandidateAccess) besides searchKindsCTE's: a candidate CTE cuts to its own limit
// by distance before anything downstream filters it, so a node the acting person may not see,
// or an item of a project the reader may not read, would otherwise take a place in that cut and
// hide one they may.
//
// The document arm probes document_search by its key once for each candidate artifact (the
// lateral join), because a plain join let the planner read all of document_search and probe
// artifacts once for each embedding row. The probe's `limit 1` keeps Postgres from pulling the
// subquery up into that join, and it changes no answer, since artifact_id is document_search's
// key.
func searchMeaningArms(scope meaningProjectScope, window searchWindow, seen int, kinds searchKinds) string {
	issue := `meaning_issue_candidates as (
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11` + scope.candidateProject("i.project_key") + `
     and ` + refs.VisibleKind("issue", "i.key", searchParam(seen)) + ` and ` + searchMeaningCandidateAccess(searchIssueKind, searchSees(seen)) +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
   order by distance
   limit $7
),
` + searchMeaningIssueProjection
	document := `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join artifacts a on a.id = ` + windowOwnerUUID + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11` + scope.candidateProject("p.key") + `
     and ` + refs.VisibleKind("artifact", "a.ref_key", searchParam(seen)) + ` and ` + searchMeaningCandidateAccess(searchDocumentKind, searchSees(seen)) +
		searchRowFilters("i.status", "a.created_by", "ds.created_at", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningDocumentProjection
	comment := searchMeaningCommentArm(scope, window, seen) + ",\n"
	ask := `meaning_ask_candidates as (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, ` + askBlockNodeSQL + ` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join asks k on k.id = ` + windowItemUUID + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11` + scope.candidateProject("coalesce(i.project_key, p.key)") + `
     and ` + refs.VisibleKind("ask", "k.id::text", searchParam(seen)) + ` and ` + searchMeaningCandidateAccess(searchAskKind, searchSees(seen)) +
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningAskProjection
	message := `meaning_message_candidates as (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join messages m on m.id = ` + windowItemUUID + `
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11` + scope.candidateProject("i.project_key") + `
     and ` + refs.VisibleKind("message", "m.id::text", searchParam(seen)) + ` and ` + searchMeaningCandidateAccess(searchMessageKind, searchSees(seen)) +
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningMessageProjection
	return joinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message})
}

func joinMeaningSearchArms(kinds searchKinds, arms [len(searchIndexedKinds)]string) string {
	var sql strings.Builder
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			sql.WriteString(arm)
		}
	}
	return sql.String()
}

// searchMeaningSimilarity converts the distance carried through the candidate limit
// to the score used by both ranking and the similarity floor. The projection uses
// the distance the scan already sorted, without reading or scoring the vector again.
const searchMeaningSimilarity = `1 - distance`

// searchMeaningIssueProjection, searchMeaningDocumentProjection, searchMeaningAskProjection and
// searchMeaningMessageProjection are the meaning arms over their candidate CTEs, each kind's
// candidates at or above the floor ($10) in the row shape of searchKeywordLegs, a window arm's
// item at its nearest window. searchQueryMeaningBody and searchAsOfMeaningBody share them, each
// over candidates of its own.
var (
	searchMeaningIssueProjection = `meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from meaning_issue_candidates where ` + searchMeaningSimilarity + ` >= $10
),
`
	searchMeaningDocumentProjection = `meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_document_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
`
	searchMeaningAskProjection = `meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, ` + store.CastableUUID(`anchor->>'artifact_id'`) + `), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_ask_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
`
	searchMeaningMessageProjection = `meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_message_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
)

// searchMeaningRankedPage is a meaning statement of main's after its meaning arms: kinds, the
// keyword legs unioned with the meaning arms of the kinds kinds ranks; each list's ranking and
// depth; fused, as the caller scores; one row per item; the totals; and main's page, its snippets
// cut from texts and the columns a hit shows read by shown (searchPageAndTailReading). seen is
// the parameter the acting credential is bound at.
func searchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown string, seen int, kinds searchKinds) string {
	return searchMeaningList(keywordLegs, exclude, seen, kinds) + fused + searchMeaningUnique +
		searchTotals(searchMeaningTotal, searchFusedReachable) + searchPageAndTailReading("legs_unique", texts, shown, seen)
}

// searchMeaningPlacedPage is searchQueryMeaning after its meaning arms: the same lists, fused by
// rank (searchRankFusedSQL), one row per item, placed (placement, searchPlacement), counted, and
// paged from the placed list. seen is the parameter the acting credential is bound at.
func searchMeaningPlacedPage(keywordLegs, exclude string, placement searchPlacement, seen int, kinds searchKinds) string {
	return searchMeaningList(keywordLegs, exclude, seen, kinds) + searchRankFusedSQL + searchMeaningUnique +
		placement.sql("legs_unique", searchMeaningExcludedParam, seen) + searchPlacedTotals(searchMeaningTotal) + searchPlacedPageAndTail(seen)
}

// searchMeaningList is a meaning statement's kinds, the keyword legs unioned with the meaning
// arms of the kinds kinds ranks, each list's rows numbered within each kind (pos), and legs, each
// list's best $7 of each kind.
func searchMeaningList(keywordLegs, exclude string, seen int, kinds searchKinds) string {
	var arms strings.Builder
	arms.WriteString(keywordLegs)
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
			arms.WriteString(kind)
		}
	}
	return searchKindsCTE(arms.String(), exclude, seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc nulls last, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7 and r is not null
),
`
}

// searchMeaningUnique is a meaning statement's legs_unique, one row of each item the legs hold,
// and searchMeaningTotal its count of what the query matches, every distinct item either list
// matched.
const (
	searchMeaningUnique = `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
`
	searchMeaningTotal = `(select count(*) from (select distinct kind, id from kinds) u)`
)

// searchMeaningCommentArm is searchQueryMeaningBody's comment arm. It is two arms, not one,
// and which of them is scope's: the arm this change buys, below, under meaningOneProject and
// meaningEveryProject, and the arm the release before it ran under meaningOneProjectJoined
// (searchMeaningCommentArmJoined). The two differ in where the comment's own tables are joined
// and therefore in nearly every line, so the second is written out rather than switched inside
// this one: a body that parameterised the join's place would read as neither arm.
//
// This arm is written apart from the three window arms beside it because its order differs
// from theirs and that order is the whole of it: it takes the nearest comment windows through
// the index first - under `embedding is not null`, which is embeddings_cosine's own partial
// predicate, and the kind, model and project filters, which the scan applies as it walks, so
// the ordering stays the index's to serve - and joins comments, issues, artifacts and projects
// above that limit, for the row's own fields alone.
//
// That join is a filter as well as a read: `join comments` drops a window whose comment row is
// gone, and above the limit it drops it after the window has taken a place in the candidate set,
// where main's arm drops it inside the ordered select. So 1,001 windows of comments that no longer
// exist, nearer than a project's three comments, would answer that project with none of them,
// where main answers all three (measured on such a corpus, INFRA-988). It loses no row today
// because no path deletes a comment row: a comment's delete (deleteCommentAs, dispatch://INFRA-1523)
// keeps the row and clears its body, and nothing outside the tests runs `delete from comments`.
// That delete drops the comment's windows in its own transaction (clearDeletedPostBody,
// refs.TombstoneItem), so no window of a deleted comment is left for this join to read; one
// left behind by some later defect would join here, and its hit carries the comment's delete
// mark (stampSearchPostMarks), which is the backstop for that case. A change that deletes comment rows must delete the comment's
// windows in the same transaction, or move this join back inside the limit.
//
// The three window arms beside it filter and join inside the ordered, limited select, and for
// comments that order costs the index. The item join is on an expression of the window's id
// (windowItemUUID), which carries no statistics, so the planner misreads it: measured on the
// load-test deployment (INFRA-988, EXPLAIN (ANALYZE, BUFFERS) of this route's own statement with
// the eleven arguments it took then), the join planned for 475 rows and got 120,519, its hash side
// planned 1,030 and got 158,727 per loop, and one hash batch became 32 spilled ones, 330 MB of
// temp I/O. With that join below the ordering, `order by embedding <=> $9` could not be served
// by embeddings_cosine at all: the arm read embeddings whole (1.27 M rows for the 117 K
// comment_block vectors it wanted), read comments whole, and top-N-sorted 120 K rows - 5,166 ms
// of the statement's 5,351 ms. The document arm, which does the same work the index can serve,
// read 1,060 rows in 146.8 ms.
//
// Searching first and filtering after is paid in candidate depth, and that is why this arm
// could not simply keep its project filter where the join is: with the filter above the limit,
// the windows of every project consume the candidate set a project-scoped search then filters,
// and a project holding 800 windows was answered with 2 of them while another project's were
// nearer, however deep the candidate set was made. The filter is a predicate on the candidate
// row itself here (scope.candidateProject, migration 20261109120000), inside the ordered,
// limited select where the other arms carry theirs: the limit is spent on the project that
// asked, and the planner chooses between embeddings_kind_project for a small project and the
// HNSW scan with the predicate inside it for a large one.
//
// The depth asked for is still ten times the items the arm keeps (searchWindowCandidates), for
// the reason that constant gives: one long thread's windows would otherwise fill the arm. What
// the index delivers against it is its own: searchMeaningScan sets hnsw.iterative_scan to
// relaxed_order, which lets an HNSW scan carry on past the first hnsw.ef_search = 400 vectors
// rather than stopping there, and that is the whole of what it promises. It does not fill the
// LIMIT - measured on the load-test corpus, this arm forced through embeddings_cosine over
// 1,104 qualifying rows took 245, unmoved by every scan setting tried (the list beside
// searchMeaningScan holds the numbers) - so the depth is a request, not a guarantee, and a
// project the index does not reach is as absent as one a predicate excluded.
//
// Everything else is as the other window arms have it, bar where q's filters run. The floor
// (searchMeaningFloor, $10) and the per-item window dedup - `distinct on` over the comment, its
// nearest window first, carrying that window's id and covers - run above the join rather than
// beside it, which is where the joined arm keeps them too, so neither of them moved. q's own
// three filters (searchRowFilters) did move: they run above the limit here, since status, author
// and written are columns of the comment and its issue, which only that select has joined, where
// the joined arm carries them inside it. A filter above the limit narrows the wrong rows - one
// author's searchWindowCandidates+1 nearer windows fill the candidate set, and a search for
// another author's comment is answered with none of them - so a request that names any of the
// three does not run this arm at all: it runs the joined statement, whose comment arm is main's
// (meaningStatementFor). The project predicate is the one filter that had to move the other
// way, down into the candidate CTE: it is the one a search names on nearly every request, so it
// is the one whose absence from the index scan spent the whole candidate set on other projects.
//
// seen is the parameter the acting credential is bound at: this arm binds the comment
// predicate inside its candidate CTE, over the comment the window belongs to
// (windowItemUUID), because the CTE cuts to its limit by distance before the join above it
// ever sees a row, so a comment the acting person may not see would otherwise take a place in
// that cut and hide one they may. It binds the rule of project access there too, for the same
// reason, over the window's own project (embeddings.project_key, the column the scoped shape
// reads, which is the comment's project, searchMeaningCommentProject), read from the bound
// reader's projects alone, so the arm reads no comment inside its limit. A window that column
// names no project for - one the fill has not labelled, or a comment of an agent's
// conversation, which no project owns - passes that test, and the comment's own rule
// (searchMeaningCandidateAccess) holds it above the limit, where the comment is joined.
func searchMeaningCommentArm(scope meaningProjectScope, window searchWindow, seen int) string {
	if scope.joined() {
		return searchMeaningCommentArmJoined(scope, window, seen)
	}
	return `meaning_comment_candidates as (
  select e.id as window_id, e.covers, ` + windowItemUUID + ` as comment_id,
         e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.candidateProject(searchMeaningCommentProject) + `
     and ` + refs.VisibleKind("comment", windowItemUUID+`::text`, searchParam(seen)) + `
     and (e.project_key is null or ` + access.ProjectClause("e.project_key", searchSees(seen)) + `)
   order by distance
   ` + searchWindowLimit + `
),
meaning_comment as (
  select distinct on (c.id) 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         meaning_comment_candidates.window_id, meaning_comment_candidates.covers,
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_comment_candidates
    join comments c on c.id = meaning_comment_candidates.comment_id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where ` + searchMeaningSimilarity + ` >= $10 and ` + searchMeaningCandidateAccess(searchCommentKind, searchSees(seen)) +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by c.id, r desc, meaning_comment_candidates.window_id
)`
}

// searchMeaningCommentProject is the project a comment belongs to read off the tables the arm
// joins: its issue's, or, for a comment anchored on a project document, that document's. It is
// the column embeddings_owner_project_key labels a comment window with (migration
// 20261109120000), so the joined arm and the labelled column answer the same project for the
// same row - which is what makes the switch between the two shapes a change of plan and not of
// answer. meaningOneProject and meaningEveryProject ignore it (candidateProject).
const searchMeaningCommentProject = `coalesce(i.project_key, p.key)`

// searchMeaningCommentArmJoined uses the comment's owner to check its project and
// filters before the candidate limit. This keeps windows whose project label has
// not been filled, and prevents windows outside the requested project, status,
// author, date range, or visibility from consuming the candidate budget.
func searchMeaningCommentArmJoined(scope meaningProjectScope, window searchWindow, seen int) string {
	return `meaning_comment_candidates as (
  select c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join comments c on c.id = ` + windowItemUUID + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.candidateProject(searchMeaningCommentProject) + `
     and ` + refs.VisibleKind("comment", "c.id::text", searchParam(seen)) + ` and ` + searchMeaningCandidateAccess(searchCommentKind, searchSees(seen)) +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningCommentJoinedProjection
}

// searchMeaningCommentJoinedProjection is the comment arm over the candidates of
// searchMeaningCommentArmJoined, which carry their comment's columns: each comment at its nearest
// window, at or above the floor. searchAsOfMeaningBody shares it over candidates of its own.
const searchMeaningCommentJoinedProjection = `meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_comment_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_comment_candidates.id, r desc, window_id
)`

// The shapes a search's request line names as search_shape (noteShape): the statement the search
// chose, noted before it runs, so a line that ends in 503 or 499 names it too: keyword is
// searchQuery for a request that asked for keywords alone, keyword-degraded is searchQuery because
// no embedder answered, and the three meaning shapes name meaningStatementFor's three statements.
// A search at a cut names the same two keyword shapes for the keyword statement at the cut
// (searchAsOfQuery), keyword too where an embedder is configured and the query holds no plain
// word to embed, and meaning-as-of for searchAsOfMeaningQuery, the one meaning statement it runs
// in place of meaningStatementFor's three. A broadened second run names its shape followed by
// searchShapeBroadened, which a search at a cut never runs, and a query of stop words alone, or
// a full search of the present whose query holds no plain word, runs no statement and names
// searchShapeNone. A request refused before taking a meaning slot names searchShapeBusy.
const (
	searchShapeKeyword         = "keyword"
	searchShapeKeywordDegraded = "keyword-degraded"
	searchShapeMeaningEvery    = "meaning-every"
	searchShapeMeaningScoped   = "meaning-scoped"
	searchShapeMeaningJoined   = "meaning-joined"
	searchShapeMeaningAsOf     = "meaning-as-of"
	searchShapeNone            = "none"
	searchShapeBusy            = "busy"
	searchShapeBroadened       = "+broadened"
)

// The values a search's request line names as search_fallback (accesslog.NoteSearchFallback),
// beside the meaning statement's own search_shape. keyword is a keyword read whose answer decided
// a search whose meaning statement ran out: marked hits on a 200, or a 503 SEARCH_TIMEOUT where the
// read failed or found nothing (runMeaningSearchWithFallback, runHedgedMeaningSearch).
// keyword-cancelled is written where, after the hedge started the keyword read, the meaning
// statement answered or failed otherwise than at its bound, and the search discarded the read,
// cancelling it if it still ran; on a 200 that is a full answer (runHedgedMeaningSearch). A line
// naming neither ran no keyword read beside or after its meaning statement.
const (
	searchFallbackKeyword          = searchShapeKeyword
	searchFallbackKeywordCancelled = "keyword-cancelled"
)

// searchRequestKeyHex is how many hex characters of the HMAC a search's line keeps: 16, which is
// 64 bits, so two different searches share a key by chance only once a log holds billions of them.
const searchRequestKeyHex = 16

// searchRequestKey is the keyed hash a search's request line names as search_key: the first
// searchRequestKeyHex hex characters of HMAC-SHA256 under the server's searchLogKey over the
// normalized request: query text, project scope, filters, page options, and whether the request
// asked for no count (?count=none), whose answer holds no total. Times are RFC 3339 UTC with
// nanoseconds, or empty when absent. The log counts repeats without holding query text.
// The key omits the caller: the line already names the caller, and a shared key counts
// repeats across them. The key is the server's own and is written nowhere, so neither the hash
// of a guessed query nor any other hash a reader can make matches it.
func (s *server) searchRequestKey(parameters searchParameters) string {
	since := ""
	if parameters.since != nil {
		since = parameters.since.UTC().Format(time.RFC3339Nano)
	}
	until := ""
	if parameters.until != nil {
		until = parameters.until.UTC().Format(time.RFC3339Nano)
	}
	asOf := ""
	if parameters.versions != nil {
		asOf = parameters.versions.Cut.UTC().Format(time.RFC3339Nano)
	}
	normalized, _ := json.Marshal([]any{parameters.text, parameters.project, parameters.projects,
		parameters.numberProject, parameters.status, parameters.author, since, until, parameters.kinds,
		parameters.limit, parameters.offset, parameters.keywordsOnly, parameters.trees, asOf, parameters.countNone})
	mac := hmac.New(sha256.New, s.searchLogKey)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil)[:searchRequestKeyHex/2])
}

// noteShape names shape on the search's request line beside its key (accesslog.NoteSearch),
// followed by searchShapeBroadened on the second, broadened run, and records it on the search's
// trace for its record, first, since the answerer's own search (goingSearch) holds no key: its
// context is another request's, so its line names nothing, while its record names its shape like
// every other search's.
func (p searchParameters) noteShape(ctx context.Context, shape string) {
	if len(p.broaden) > 0 {
		shape += searchShapeBroadened
	}
	searchTraceOf(ctx).noteShape(shape)
	if p.logKey == "" {
		return
	}
	accesslog.NoteSearch(ctx, p.logKey, shape)
}

// search answers GET /api/v1/search and GET /api/v1/search/results. The search's record starts
// at its first statement (startSearchRecord), so the record's id exists before the search runs and
// its time is the handler's whole, and is stored once the handler has written its answer. It reads
// for the acting person (actingReader) and answers from the projects the caller may read
// (callerViewer), each statement binding both.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
	defer record.finish()
	w, r = &record.writer, record.request
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	// Once the caller is resolved, since the origin names the caller the authentication layer
	// noted on the request's line (accesslog.Caller).
	origin := searchorigin.FromRoute(r, searchRouteOf(r))

	query := r.URL.Query()
	searchText := strings.TrimSpace(query.Get("q"))
	if problem := searchTextProblem(searchText); problem != nil {
		writeError(w, r, problem.code, problem.message)
		return
	}
	project := strings.TrimSpace(query.Get("project"))
	if project != "" && !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
		return
	}
	// number_project is the project of the page the search was made from, which a bare issue
	// number is read in and which nothing else reads: it is no filter, and a search carrying it
	// answers every project's rows as a search carrying nothing does. It is a key or empty, as
	// project is, and is refused under a code of its own.
	numberProject := strings.TrimSpace(query.Get("number_project"))
	if numberProject != "" && !projectKeyPattern.MatchString(numberProject) {
		writeError(w, r, apicode.InvalidNumberProject,
			projectKeyProblem("number_project", numberProject))
		return
	}
	// keywords_only is the bar's keystroke request: the search runs the keyword statement alone
	// and makes no embedding call, so a deployment whose embedder is live pays nothing for a
	// query a person is still typing. The route spells it as GET /api/v1/projects/{key}/related
	// does, true or false and nothing else (parseQueryBool), and refuses anything else - a blank
	// value, or the parameter repeated - under a code of its own, as every other parameter here
	// is refused. A request that leaves it out searches exactly as it always did.
	keywordsOnly := false
	if parsed, present, valid := parseQueryBool(query, "keywords_only", true, false); present {
		if !valid {
			writeError(w, r, apicode.InvalidKeywordsOnly, "keywords_only must be true or false")
			return
		}
		keywordsOnly = parsed
	}
	// count is what the answer counts (RB6): capped, the default, counts the matches up to
	// contracts.SearchCountCap, and none counts nothing, which the bar's keystroke request sends.
	// It is read as keywords_only is, one value and nothing else, and refused under a code of its
	// own (parseSearchCount).
	countNone, ok := parseSearchCount(query)
	if !ok {
		writeError(w, r, apicode.InvalidCount, "count must be capped or none")
		return
	}
	status, author, since, ok := parseSearchFilters(w, r, query)
	if !ok {
		return
	}

	limit := searchDefaultLimit
	if parsed, present, valid := parseQueryInt(query, "limit", 1, searchMaxLimit); present {
		if !valid {
			writeError(w, r, apicode.InvalidLimit, "limit must be an integer from 1 to 50")
			return
		}
		limit = parsed
	}
	offset := 0
	if parsed, present, valid := parseQueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			writeError(w, r, apicode.InvalidOffset, "offset must be a non-negative integer")
			return
		}
		offset = parsed
	}
	kinds, known := parseSearchKinds(query["kind"])
	if !known {
		writeError(w, r, apicode.InvalidQuery, "kind must be one of "+strings.Join(searchIndexedKinds[:], ", "))
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	// The query is read once for the whole request - the words a person wrote, the words they
	// excluded and the operators around them - and every later reader of it takes that one
	// reading (searchParameters.queryReading) rather than walking the text again.
	reading := readSearchQuery(searchText)
	parameters := searchParameters{text: searchText, project: project, numberProject: numberProject,
		status: status, author: author, since: since, kinds: kinds, limit: limit, offset: offset,
		keywordsOnly: keywordsOnly, countNone: countNone, trees: wantsDisplayTrees(r), reading: &reading,
		who: who, viewer: viewer}
	// At a cut the search reads the keyword table at the cut, which the fill must have reached
	// (decision 7). The reach is read with no cut on the context: the fill's row and the open
	// transactions decide whether the cut can be answered, and are no content of it. A search at a
	// cut does not broaden, so the answer leaves query.broadened out (D2). Only this version's
	// route reads at a cut: GET /api/v2/search-results holds no history (its row's Read), so no cut
	// reaches its handler.
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		versions, err := s.deps.Store.TextVersionsAt(asof.WithoutCut(r.Context()), cut.Time())
		var notReached *store.TextVersionsNotReachedError
		switch {
		case errors.As(err, &notReached):
			writeSearchNotFilled(w, r, cut, notReached)
			return
		case err != nil:
			s.writeHandlerError(w, r, err)
			return
		}
		parameters.versions = &versions
		leaveOut(r.Context(), "/query/broadened")
	}
	// The key is made once the cut is read, since the cut is a member of the request it hashes
	// (searchRequestKey): a search at a cut and the same search of the present are two searches.
	parameters.logKey = s.searchRequestKey(parameters)
	response, err := s.searchAnswer(r, origin, parameters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response.Filters = searchAppliedFilters(parameters)
	WriteJSON(w, http.StatusOK, response)
}

// callerViewer is what the caller of r may see (access.Resolve over the caller optionalActor
// resolved, with its credential): the viewer whose projects every statement of search, the
// related-item check and the near-copy gate binds (searchSees), and the replay of a keyed write's
// offers reads (answerLessUnreadableOffers). It is read as the projects stand now, with no cut on
// the context, as the reader's visibility is (refs.VisibleKind reads graph_nodes, which keeps no
// history): a search at a past time answers nothing of a project its caller may not read today.
// Every route that calls it has resolved its caller already, so optionalActor answers the
// decision it made then; an error is the handler's to answer.
//
// optionalActor names the credential's caller on the request's access line again
// (accesslog.Note), where the route may since have named the session a shared or personal
// credential acts as (recordedActor): the caller the line named before this read is named again
// after it, so the line keeps the caller the route resolved.
func (s *server) callerViewer(r *http.Request) (model.Viewer, error) {
	kind, id := accesslog.Caller(r.Context())
	caller, _, err := s.optionalActor(r)
	if kind != accesslog.KindAnonymous {
		accesslog.Note(r.Context(), kind, id)
	}
	if err != nil {
		return model.Viewer{}, err
	}
	return access.Resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, caller)
}

// searchTextProblem validates trimmed q for both versions of search. A single ASCII digit
// can be an issue number. Other queries need at least two characters. The maximum is counted
// in UTF-16 units, as in the client. See SEARCH_QUERY_MAX in dispatch-tools-constants.ts
// for the URL budget.
func searchTextProblem(searchText string) *apiError {
	if utf8.RuneCountInString(searchText) < 2 && !searchIssueNumberPattern.MatchString(searchText) {
		return errorf(apicode.InvalidQuery, "q must be at least 2 characters")
	}
	if length := itemblocks.Units16(searchText); length > contracts.SearchQueryMax {
		tooLong := capExceededError("q", length, contracts.SearchQueryMax)
		tooLong.message += "; " + contracts.SearchQueryHint
		return tooLong
	}
	return nil
}

// The values of a search's ?count= (RB6): searchCountCapped, the default, counts the matches up
// to contracts.SearchCountCap, and searchCountNone counts none of them.
const (
	searchCountCapped = "capped"
	searchCountNone   = "none"
)

// parseSearchCount reads GET /api/v1/search's ?count= as search reads its ?keywords_only=
// (parseQueryBool): its one value, trimmed, is capped or none, and a request that leaves it out
// reads capped. none is true for count=none. ok is false for any other value, a blank one and
// the parameter repeated, which the handler refuses 400 INVALID_COUNT.
func parseSearchCount(query url.Values) (none, ok bool) {
	values, present := query["count"]
	if !present {
		return false, true
	}
	if len(values) != 1 {
		return false, false
	}
	switch strings.TrimSpace(values[0]) {
	case searchCountCapped:
		return false, true
	case searchCountNone:
		return true, true
	}
	return false, false
}

// countAnswer applies the count the request asked for (?count=, RB6) to response, whose Total and
// Reachable are still the statement's own count (runSearch). count=none answers both null. A
// search at a past time answers its exact count, as it did before ?count= existed: it runs the
// statements it has always run (searchAsOfQuery, searchAsOfMeaningQuery), and its answer stays
// theirs. Any other search answers a count past contracts.SearchCountCap as the cap, with
// TotalCapped true. Reachable keeps its value: it counts the rows the pages can return, which
// each kind's contracts.SearchKindDepth bounds far below the cap.
//
// The statements still count every match, as they did before ?count= existed, and the cap and
// count=none are applied here, after the statement has run, so neither saves the statement any
// work yet. The keyword legs' move to the search table (INFRA-5537) makes the statement itself
// stop at the match past the cap, and read no count at all for count=none.
func (p searchParameters) countAnswer(response *model.SearchResponse) {
	switch {
	case p.countNone:
		response.Total, response.Reachable = nil, nil
	case p.versions == nil && *response.Total > contracts.SearchCountCap:
		capped := contracts.SearchCountCap
		response.Total, response.TotalCapped = &capped, true
	}
}

// noSearchMatches is the answer of a search whose query can match nothing, which runs no
// statement (runSearch): no results, and a count of 0.
func noSearchMatches(parameters searchParameters) model.SearchResponse {
	total, reachable := 0, 0
	return model.SearchResponse{Results: []model.SearchResult{}, Total: &total, Reachable: &reachable,
		Limit: parameters.limit, Offset: parameters.offset}
}

// searchAnswer is what both versions of the search route answer for parameters, once each has
// read its own query into them, for the search origin names (searchorigin.FromRoute).
// Each version writes it in its own shape, with the filters it narrowed by as
// that version names them. A statement its bound ended (errSearchTimedOut) is answered 503
// SEARCH_TIMEOUT in both. The answer carries the id of the search's record (search_id), which the
// route made at its handler's entry (startSearchRecord), and the reads it makes once runSearch has
// answered hits are steps of that record: asks_at_cut at a cut, and display. A page of no hit -
// a query of no lexeme among them - reads neither, and a step that did not run is not listed.
func (s *server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters searchParameters) (model.SearchResponse, error) {
	ctx := r.Context()
	response, err := s.runSearch(ctx, origin, parameters)
	// A statement its bound ended found nothing, and a later search, or a narrower one, may
	// answer: 503, naming the bound of the statement that ran out (endedSearchStatement) as its
	// statement_timeout held it (store.StatementTimeout), so a caller tells it from a failure and
	// does not send the same request again at once (the web app and the dispatch command do not).
	// A timeout that carries no bound of its own names the whole bound, and is still a 503.
	if errors.Is(err, errSearchTimedOut) {
		bound := searchStatementBound
		var ended *endedSearchStatement
		if errors.As(err, &ended) {
			bound = ended.bound
		}
		return model.SearchResponse{}, errorf(apicode.SearchTimeout,
			"the search statement ran past its %s bound, so nothing was found; try again later or narrow the query", store.StatementTimeout(bound))
	}
	if err != nil {
		return model.SearchResponse{}, err
	}
	parameters.countAnswer(&response)
	trace := searchTraceOf(ctx)
	// What search made of the words, for a caller that shows a person what it did with them;
	// answered on every path, the empty answer of a query with no lexemes included. Whether
	// search broadened the query is no reading of the text: runSearch stamps that on the
	// response itself, true only where the fallback ran.
	response.Query.Operators = parameters.queryReading().operators()
	response.SearchID = trace.recordID()
	if len(response.Results) == 0 {
		return response, nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		step := trace.start(searchStepAsksAtCut)
		err := s.searchAsksAtTheCut(ctx, response.Results, parameters.trees)
		step.endWith(ctx, err)
		if err != nil {
			trace.fail(ctx, err)
			return model.SearchResponse{}, err
		}
	}
	// TookMS counts the reads for the search's reader.
	started := time.Now()
	step := trace.start(searchStepDisplay)
	err = s.readSearchDisplay(ctx, response.Results, parameters.trees)
	step.endWith(ctx, err)
	if err != nil {
		trace.fail(ctx, err)
		return model.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

// readSearchDisplay is what a route search reads for its reader once runSearch has answered
// results: where each ask hit stands, and who wrote each comment, message and ask hit
// (attachAskStates, attachItemAuthors), with the display trees of the texts they carry for a
// caller that reads them (trees). It is read for the search routes alone: the write-time
// suggestions (relatedSearch) rank the same bodies but never show either.
func (s *server) readSearchDisplay(ctx context.Context, results []model.SearchResult, trees bool) error {
	reader := s.readDisplayTrees(ctx, trees)
	if s.beforeSearchAskStates != nil {
		if err := s.beforeSearchAskStates(ctx); err != nil {
			return err
		}
	}
	if err := s.attachAskStates(ctx, s.deps.Store.Pool, results, reader); err != nil {
		return err
	}
	if err := attachItemAuthors(ctx, s.deps.Store.Pool, results); err != nil {
		return err
	}
	reader.resolve()
	return nil
}

// runSearch is the search handler's own entry point. parameters.kinds are the kinds it leaves
// out of the ranking, the count and the page (none for a request naming no kind).
//
// A full search of the present whose query holds no plain word once its operators are read off
// (searchReading.words) - `-beta` alone, or `-"two words"` - answers no results before anything
// else, with no round trip at all, and names searchShapeNone: a keyword match of the full search
// needs at least one word of the query (INFRA-5537 RB1), and websearch_to_tsquery reads such a
// query as every item that lacks the words, which answers nothing the person asked for. No key
// form is such a query: each holds a plain word. The keystroke request (keywords_only) keeps the
// match such a query has always had (RB8), and a search at a cut keeps the statements it has
// always run (below), so neither of them answers such a query here.
//
// The keys a query names are resolved next and the numnode check runs behind them, both before
// any search statement - including before the one model-service call this function ever makes -
// so a stopword-only or operator-only query never pays for an embedding it would throw away. At a
// cut the same round trip also reads whether any plain word of the query gives a lexeme
// (plainto_tsquery of each word, stopWordsOnly), which a search at a cut chooses its post
// pipeline by (ranksFirstAtACut); a search of the present reads no such value, so it sends
// numnode alone. A query that names an issue by key answers that issue even when it holds no
// lexeme any item matches, so numnode cannot refuse it and its round trip is not made: a key
// needs no statement at all, wherever it stands in the query (searchOwnIssueKeys), and typing a
// key is what the bar does on every keystroke. Such a query always holds a plain word, the one the
// key stands in, so the check above that a full search has one never refuses it. Nor does such a
// query need the lexeme read: at a cut only a query that is wholly a key or a number names an
// issue, and the plain word that holds its key's number gives a lexeme, so its words alone choose
// rightly.
//
// It tries meaning search first when an embedder is configured. The text it embeds is the
// query's plain words joined by single spaces (RB3): every operator is left out, and so is every
// word an operator negates, so `alpha -beta "gamma delta" OR epsilon` embeds `alpha gamma delta
// epsilon`. The model reads no operator, and given the text as typed it would read beta as one
// more word the query is about. A search at a cut whose query holds no plain word, on a
// deployment with an embedder, has no text to embed: it runs the keyword statement at the cut
// (runKeywordsOnly) with no model-service call, and its answer is not stamped degraded, since the
// deployment's meaning search is there and this query asked nothing of it. It falls back to
// keywords if the embedding fails, or if PostgreSQL times out the meaning statement and a bounded
// keyword read finds results; at a cut the two statements share the bound (searchBoundsAtACut).
// An empty or failed timeout fallback answers 503 SEARCH_TIMEOUT.
// Each normal keyword or meaning statement, including searchRarestWords and a broadened statement,
// has its own server bound (searchStatementBound). Other errors keep their original classification
// (searchFailed). The key lookup, the numnode check and stampSearchPostMarks read by key or read
// no table, and run unbounded, as the handler's attachAskStates does after them.
//
// A request that asked for keywords only (?keywords_only=true) never reaches the embedder at
// all: it runs the keyword statement whatever the deployment configured, and its answer is not
// stamped degraded, because nothing about this deployment's meaning search is unavailable - the
// caller asked for the words alone. That is the bar's keystroke request, and an embedding per
// keystroke is the cost it exists to avoid.
//
// The query as typed is what it runs, however many words that query holds: one statement, and
// for every query matching anything the only search statement a search runs, so the common path
// costs what it cost before there was a fallback at all. A query that matches nothing - no row of
// any kind, which is what the statement's own count says - is run a second time over its rarest
// words (searchRarestWords, searchBroadenWords), and that second answer alone is stamped
// broadened. That count is the statement's whatever ?count= the request names, since the count
// the request asked for is applied to the answer after runSearch (searchParameters.countAnswer):
// the bar's keystroke request, which asks for no count, broadens such a query as every other
// search of the present does. An issue the query names by key is a match like any other and is
// in that count, so a query that names an issue that exists, and that its filters keep, is never
// broadened: `SRCH-12 quokka`, where no item holds quokka, answers SRCH-12, which is what the
// person asked for, and not the rows the rarest of its words match. A key that names no issue,
// or one the filters leave out, adds nothing to the count, and such a query is broadened as any
// other is.
// The query's embedding is taken once and both runs share it, so a broadened search
// still costs one model-service call. A search at a cut (parameters.versions) is never broadened:
// the fallback picks its words by counts over search_items, which holds the present text only and
// keeps no history, so a query that matched nothing at the cut answers no results (D2). The page
// answered is then stamped with the edit times and the delete marks of its comments and messages
// (stampSearchPostMarks), one read by id of the page's own posts.
//
// origin is where the search came from (searchorigin.FromRoute, searchorigin.ForAnswerRun), a
// parameter of its own so a call that names none does not build. The zero origin names no source
// (searchorigin.Origin) and is refused (errSearchWithoutOrigin) before any statement, storing no
// record. Every search it takes is one record of search_records (search_record.go): it adds each
// step it runs, the shape it chose, why its meaning half fell back, the vector set it read and
// what it answered to
// the trace its context carries, which the route that serves it made at its handler's entry
// (startSearchRecord) and stores once it has answered. Where ctx carries none, as for the
// answerer's searches (goingSearch), it makes its own and stores the record when it returns, with
// its own time and status.
func (s *server) runSearch(ctx context.Context, origin searchorigin.Origin, parameters searchParameters) (response model.SearchResponse, err error) {
	if !origin.Valid() {
		return model.SearchResponse{}, errSearchWithoutOrigin
	}
	trace := searchTraceOf(ctx)
	if trace == nil {
		trace = newSearchTrace()
		ctx = withSearchTrace(ctx, trace)
		// Deferred first, so it runs after the settle below has recorded how the search ended.
		defer func() {
			trace.totalUS = time.Since(trace.started).Microseconds()
			s.storeSearchRecord(ctx, trace)
		}()
	}
	trace.take(origin, parameters)
	defer func() { trace.settle(ctx, response, err) }()
	reading := parameters.queryReading()
	if len(reading.words) == 0 && !parameters.keywordsOnly && parameters.versions == nil {
		parameters.noteShape(ctx, searchShapeNone)
		return noSearchMatches(parameters), nil
	}
	step := trace.start(searchStepKeys)
	keys, err := s.searchOwnIssueKeys(ctx, parameters)
	step.endWith(ctx, err)
	if err != nil {
		return model.SearchResponse{}, err
	}
	parameters.ownKeys = keys
	if len(keys) == 0 {
		const nodesSQL = "select numnode(websearch_to_tsquery('english', $1))"
		var nodes int
		step := trace.start(searchStepNumnode)
		if parameters.versions == nil {
			err = s.deps.Store.Pool.QueryRow(ctx, nodesSQL, parameters.text).Scan(&nodes)
		} else {
			var lexemes bool
			err = s.deps.Store.Pool.QueryRow(ctx,
				nodesSQL+", exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				parameters.text, reading.words).Scan(&nodes, &lexemes)
			parameters.stopWordsOnly = !lexemes
		}
		step.endWith(ctx, err)
		if err != nil {
			return model.SearchResponse{}, err
		}
		if nodes == 0 {
			parameters.noteShape(ctx, searchShapeNone)
			return noSearchMatches(parameters), nil
		}
	}
	run := s.runKeywordOnlyDegraded
	switch {
	case parameters.keywordsOnly || (s.deps.Embedder != nil && len(reading.words) == 0):
		// A search at a cut is the one full search that comes here with no plain word (the
		// present's is answered above), and it has no text to embed.
		run = s.runKeywordsOnly
	case s.deps.Embedder == nil:
		trace.noteNoEmbedder()
	default:
		// Reserve a slot before calling the embedder, so an overloaded request neither
		// waits for an embedding nor sends another expensive statement to the database.
		slots := s.meaningSearchSlots()
		if parameters.waitForMeaning {
			if err := slots.waitForAnswerer(ctx); err != nil {
				return model.SearchResponse{}, err
			}
		} else if refusal := slots.admitInteractive(); refusal != nil {
			parameters.noteShape(ctx, searchShapeBusy)
			return model.SearchResponse{}, refusal
		}
		defer slots.release()
		// embedQuery records its own step and why the search fell back where it did.
		vector, err := s.embedQuery(ctx, strings.Join(reading.words, " "))
		if err != nil {
			slog.Warn("dispatch search: query embedding unavailable, answering keyword-only", "error", err)
		} else {
			trace.noteVectorSet(s.deps.Embedder.Identity())
			run = func(ctx context.Context, parameters searchParameters) (model.SearchResponse, error) {
				return s.runMeaningSearchWithFallback(ctx, parameters, vector)
			}
		}
	}
	// The words and phrases the query excludes: the placement holds each issue it adds to them
	// (searchPlacement), and the broadened run below ANDs them onto its words (searchQOpener). A
	// search at a cut places nothing and never broadens, and binds them empty, as main's did.
	if parameters.versions == nil {
		parameters.excluded = reading.excludedWords()
	}
	// statementStep runs one statement - the query as typed, and then a broadened run's - as the
	// step name: the trace holds the step open while run runs (searchTrace.startStatement), and
	// ends it once run returns, unless the meaning run's keyword fallback ended it already
	// (searchTrace.handOffStatement).
	statementStep := func(name string, parameters searchParameters) (model.SearchResponse, error) {
		trace.startStatement(name)
		response, err := run(ctx, parameters)
		if err != nil {
			err = searchFailed(ctx, err)
		}
		trace.endStatement(ctx, err)
		return response, err
	}
	started := time.Now()
	if response, err = statementStep(searchStepStatement, parameters); err != nil {
		return model.SearchResponse{}, err
	}
	// The statement's own count, never the request's: scanSearchRows always sets it.
	if *response.Total == 0 && parameters.versions == nil {
		step := trace.start(searchStepRarestWords)
		words, err := s.searchRarestWords(ctx, parameters, searchBroadenWords)
		if err != nil {
			err = searchFailed(ctx, err)
		}
		step.endWith(ctx, err)
		if err != nil {
			return model.SearchResponse{}, err
		}
		if len(words) > 0 {
			parameters.broaden = words
			if response, err = statementStep(searchStepBroadenedStatement, parameters); err != nil {
				return model.SearchResponse{}, err
			}
			response.Query.Broadened = true
			// What the caller waited for is all three reads: the query as typed, its words'
			// counts, and the fallback itself.
			response.TookMS = time.Since(started).Milliseconds()
		}
	}
	step = trace.start(searchStepPostMarks)
	err = s.stampSearchPostMarks(ctx, response.Results)
	step.endWith(ctx, err)
	if err != nil {
		return model.SearchResponse{}, err
	}
	return response, nil
}

// runMeaningSearchWithFallback tries one bounded keyword read after PostgreSQL cancels
// a meaning statement while the caller still waits. It returns the original error
// if the fallback cannot return a nonempty page. The read has the server's fallback allowance at
// the present (searchFallbackAllowance) and, at a cut, the keyword share of the bound the meaning
// statement left it (searchBounds), since the keyword statement at a cut takes seconds. A search
// of the present on a server that sets Deps.SearchHedgeAfter (DISPATCH_SEARCH_HEDGE_AFTER) runs
// its keyword read beside the meaning statement instead (runHedgedMeaningSearch); a search at a
// cut keeps its split whatever that setting is.
//
// runSearch holds the meaning statement's step open on the search's trace while this runs
// (searchTrace.startStatement). Once the keyword read is to run, the statement's step ends there,
// timed out, and the read is a step of its own after it, keyword_fallback, with the read's own
// outcome (searchTrace.handOffStatement, searchKeywordFallbackOutcome). Once it has run, whatever
// it found, the search's record names the fallback reason meaning_timeout and no vector set, since
// no vector answered it (noteMeaningTimeout): its hits, or the 503 SEARCH_TIMEOUT where it found
// none. A meaning statement that answered or failed otherwise, and one that ended with under a
// millisecond left for the read, which then runs none, leave the statement's step for runSearch to
// end and the record a meaning search's.
func (s *server) runMeaningSearchWithFallback(ctx context.Context, parameters searchParameters, vector []float32) (model.SearchResponse, error) {
	if _, atCut := asof.CutFrom(ctx); !atCut && s.deps.SearchHedgeAfter > 0 {
		return s.runHedgedMeaningSearch(ctx, parameters, vector)
	}
	started := time.Now()
	response, err := s.runMeaningSearch(ctx, parameters, vector)
	if !errors.Is(searchFailed(ctx, err), errSearchTimedOut) {
		return response, err
	}

	_, budget := s.searchBounds(ctx)
	fallbackCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline, _ := fallbackCtx.Deadline()
	bound := time.Until(deadline)
	shape := logMeaningStatementEnded(ctx, parameters, err)
	if bound < time.Millisecond {
		return model.SearchResponse{}, err
	}
	if parameters.logKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := searchTraceOf(ctx)
	fallback := trace.handOffStatement(searchOutcomeTimedOut, searchStepKeywordFallback)
	response, fallbackErr := s.runKeywordSearch(fallbackCtx, parameters, bound)
	fallback.end(searchKeywordFallbackOutcome(ctx, fallbackCtx, fallbackErr))
	trace.noteMeaningTimeout()
	if fallbackErr != nil && fallbackCtx.Err() == nil && !searchStatementEnded(fallbackErr) {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", fallbackErr, "search_key", parameters.logKey, "search_shape", shape)
	}
	if fallbackErr != nil || len(response.Results) == 0 || fallbackCtx.Err() != nil {
		return model.SearchResponse{}, err
	}
	response.Degraded = contracts.SearchDegradedMeaningTimeout
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

// logMeaningStatementEnded logs err, the meaning statement Postgres ended at its bound, with the
// search's key and the shape its request line names, and answers that shape for the lines that
// follow it.
func logMeaningStatementEnded(ctx context.Context, parameters searchParameters, err error) string {
	shape := ""
	if parameters.logKey != "" {
		shape = accesslog.SearchShape(ctx)
	}
	slog.WarnContext(ctx, "dispatch search: meaning statement ended", "error", err, "search_key", parameters.logKey, "search_shape", shape)
	return shape
}

// runHedgedMeaningSearch is runMeaningSearchWithFallback for a search of the present on a server
// that sets Deps.SearchHedgeAfter. It runs the meaning statement under searchStatementBound, as
// every search of the present does, and once that statement has run for Deps.SearchHedgeAfter it
// starts the keyword statement beside it on a second connection of the pool (runKeywordSearch, in
// a transaction of its own) under what is left of the bound, so the two end within the bound
// together. A meaning statement that answers before then runs no second statement, and one that
// Postgres ended before then (an operator's pg_cancel_backend) starts the keyword read at once,
// under what is left of the bound.
//
// The meaning answer wins whenever it comes: a meaning statement that answers, or that fails
// otherwise than at its bound, is answered as it came, and the keyword read the hedge started has
// lost and is discarded, and cancelled if it still runs: its context ends, pgx closes the
// connection the statement runs on, and Postgres ends the statement once it finds that connection
// closed (searchClientConnectionCheck). A meaning statement its bound ended (errSearchTimedOut) is
// answered once the keyword read has ended: by its hits, marked meaning_timeout, or, where it
// failed or found nothing, by the meaning statement's own error, the 503 SEARCH_TIMEOUT naming the
// meaning statement's bound, as runMeaningSearchWithFallback answers it. Keyword hits are served
// only once Postgres has ended the meaning statement, so the statement they beat has stopped
// before the search answers.
//
// The meaning statement and the keyword read run side by side, each in a read transaction of its
// own that takes no lock the other could wait on, so each takes its connection on a hold mark of
// its own (store.ForConcurrentRead): on the request's one mark the pool would refuse the second
// (store.ErrNestedAcquire). A search whose meaning statement runs past Deps.SearchHedgeAfter
// therefore holds two of the pool's connections until it answers.
//
// The request line names searchFallbackKeyword where the keyword read's answer decided the search,
// and searchFallbackKeywordCancelled where the hedge started the read and the meaning statement
// then decided the search.
//
// The search's record says what runMeaningSearchWithFallback's says. A meaning statement its bound
// ended, with a keyword read run, ends the statement's step there, timed out, and the step
// keyword_fallback follows it with the read's own outcome (searchKeywordFallbackOutcome), and the
// record names the fallback reason meaning_timeout and no vector set (noteMeaningTimeout). Steps
// never overlap, so that step counts from the meaning statement's end, which is the wait the read
// still made the search; a read the hedge started earlier ran beside the statement's step. A
// meaning statement that decided the search leaves the record a meaning search's, and the read
// it beat is no step of it.
func (s *server) runHedgedMeaningSearch(ctx context.Context, parameters searchParameters, vector []float32) (model.SearchResponse, error) {
	meaningCtx, err := store.ForConcurrentRead(ctx)
	if err != nil {
		return model.SearchResponse{}, err
	}
	keywordRead, err := store.ForConcurrentRead(ctx)
	if err != nil {
		return model.SearchResponse{}, err
	}
	started := time.Now()
	deadline := started.Add(searchStatementBound)
	read := make(chan hedgedKeywordRead, 1)
	// cancelKeyword is nil until a keyword read starts, and ends that read's context. It is
	// written once, under start, and read only after a call of start.Do has returned, which orders
	// the write before the read.
	var start sync.Once
	var cancelKeyword context.CancelFunc
	startKeyword := func() {
		start.Do(func() {
			bound := time.Until(deadline)
			if bound < time.Millisecond {
				return
			}
			keywordCtx, cancel := context.WithDeadline(keywordRead, deadline)
			cancelKeyword = cancel
			go func() {
				response, err := s.runKeywordSearch(keywordCtx, parameters, bound)
				read <- hedgedKeywordRead{response: response, err: err, outcome: searchKeywordFallbackOutcome(ctx, keywordCtx, err)}
			}()
		})
	}
	hedge := time.AfterFunc(s.deps.SearchHedgeAfter, startKeyword)
	response, err := s.runMeaningSearch(meaningCtx, parameters, vector)
	hedge.Stop()
	if !errors.Is(searchFailed(ctx, err), errSearchTimedOut) {
		// A start the hedge's timer began has ended once this returns, and none begins after it.
		start.Do(func() {})
		if cancelKeyword != nil {
			if parameters.logKey != "" {
				accesslog.NoteSearchFallback(ctx, searchFallbackKeywordCancelled)
			}
			if !s.keepLosingKeywordRead {
				cancelKeyword()
			}
		}
		return response, err
	}

	shape := logMeaningStatementEnded(ctx, parameters, err)
	startKeyword()
	if cancelKeyword == nil {
		return model.SearchResponse{}, err
	}
	defer cancelKeyword()
	if parameters.logKey != "" {
		accesslog.NoteSearchFallback(ctx, searchFallbackKeyword)
	}
	trace := searchTraceOf(ctx)
	fallback := trace.handOffStatement(searchOutcomeTimedOut, searchStepKeywordFallback)
	keyword := <-read
	fallback.end(keyword.outcome)
	trace.noteMeaningTimeout()
	if keyword.outcome == searchOutcomeFailed {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", keyword.err, "search_key", parameters.logKey, "search_shape", shape)
	}
	if keyword.err != nil || len(keyword.response.Results) == 0 {
		return model.SearchResponse{}, err
	}
	keyword.response.Degraded = contracts.SearchDegradedMeaningTimeout
	keyword.response.TookMS = time.Since(started).Milliseconds()
	return keyword.response, nil
}

// hedgedKeywordRead is what the keyword read a hedged search started answered
// (runHedgedMeaningSearch), and that read's outcome as it answered (searchKeywordFallbackOutcome):
// the search reads the answer only once the meaning statement has run out, past the read's
// deadline, so the outcome is read when the read returns, as runMeaningSearchWithFallback reads
// fallbackCtx then.
type hedgedKeywordRead struct {
	response model.SearchResponse
	err      error
	outcome  string
}

// stampSearchPostMarks sets the marks of each comment and message hit of results whose author
// edited or deleted it since it was written: EditedAt, and DeletedAt with DeletedBy as
// model.DeletedPostMark reads them, so every reader of a hit can say the post was edited or is
// deleted. It is one read by id of the page's own posts, made after the search statement rather
// than inside it: the search and meaning statements end in one column shape that the oracles of
// their arms compare row for row with earlier releases' (document_search_oracle_test.go), and the
// page is at most searchMaxLimit rows. A page with no comment or message reads nothing.
//
// A delete clears the post's body, so the keyword arm drops the post with it: its search vector
// follows the body. The meaning arm drops it too, since the delete drops the post's windows in
// its own transaction (clearDeletedPostBody, refs.TombstoneItem). This stamp is the backstop
// for a hit of a deleted post all the same, which no path of this build produces: it carries the
// empty snippet the cleared body gives, and the mark is what tells its reader the post is deleted.
func (s *server) stampSearchPostMarks(ctx context.Context, results []model.SearchResult) error {
	var comments, messages []string
	for _, result := range results {
		switch result.Kind {
		case "comment":
			comments = append(comments, result.ID)
		case "message":
			messages = append(messages, result.ID)
		}
	}
	if len(comments) == 0 && len(messages) == 0 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by from comments c
		where c.id = any($1::uuid[]) and (c.edited_at is not null or c.deleted_at is not null)
		union all
		select 'message', m.id::text, m.edited_at, m.deleted_at, m.deleted_by from messages m
		where m.id = any($2::uuid[]) and (m.edited_at is not null or m.deleted_at is not null)`, comments, messages)
	if err != nil {
		return fmt.Errorf("read the marks of the search's posts: %w", err)
	}
	defer rows.Close()
	type postMarks struct {
		editedAt, deletedAt *time.Time
		deletedBy           *model.Actor
	}
	marked := make(map[[2]string]postMarks)
	for rows.Next() {
		var kind, id string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&kind, &id, &editedAt, &deletedAt, &deletedBy); err != nil {
			return fmt.Errorf("scan the marks of a search's post: %w", err)
		}
		marks := postMarks{editedAt: editedAt}
		if marks.deletedAt, marks.deletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("the %s %s: %w", kind, id, err)
		}
		marked[[2]string{kind, id}] = marks
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the marks of the search's posts: %w", err)
	}
	for index := range results {
		if marks, found := marked[[2]string{results[index].Kind, results[index].ID}]; found {
			results[index].EditedAt = marks.editedAt
			results[index].DeletedAt, results[index].DeletedBy = marks.deletedAt, marks.deletedBy
		}
	}
	return nil
}

// runKeywordOnlyDegraded runs the keyword-only fallback and stamps the response Degraded on
// success: the one thing both of runSearch's fallback branches (no embedder configured, or the
// query's own embedding failing) do identically. runSearch has already run the numnode check
// before ever reaching here. It names its shape on the request line first (noteShape).
func (s *server) runKeywordOnlyDegraded(ctx context.Context, parameters searchParameters) (model.SearchResponse, error) {
	parameters.noteShape(ctx, searchShapeKeywordDegraded)
	response, err := s.runKeywordSearch(ctx, parameters, searchStatementBound)
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

// runKeywordsOnly runs the keyword statement for a request that asked for keywords alone
// (keywords_only), and for a search at a cut whose query holds no plain word to embed
// (runSearch), naming that shape on the request line first (noteShape).
func (s *server) runKeywordsOnly(ctx context.Context, parameters searchParameters) (model.SearchResponse, error) {
	parameters.noteShape(ctx, searchShapeKeyword)
	return s.runKeywordSearch(ctx, parameters, searchStatementBound)
}

// runKeywordSearch runs the keyword statement for the requested kinds (searchKinds.statements).
// At a cut it uses searchAsOfQuery. The caller has already checked the query text or resolved
// its issue key. The text is trimmed and nonempty.
//
// The read transaction enforces bound and checks that its client is still connected.
// The caller receives the PostgreSQL error, with bound on it where Postgres ended the statement
// (searchEndedAt). A failed fallback keeps the original timeout.
// Rollback releases the connection even when the caller has left.
func (s *server) runKeywordSearch(ctx context.Context, parameters searchParameters, bound time.Duration) (model.SearchResponse, error) {
	started := time.Now()
	tx, err := s.beginKeywordScan(ctx, bound)
	if err != nil {
		return model.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	statements := parameters.kinds.statements()
	several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil
	statement := statements.keyword
	switch {
	case parameters.versions != nil:
		statement = searchAsOfQuery(*parameters.versions, parameters.ranksFirstAtACut(), parameters.kinds)
	case several && until:
		statement = statements.keywordSeveralUntil
	case several:
		statement = statements.keywordSeveral
	case until:
		statement = statements.keywordUntil
	}
	rows, err := tx.Query(ctx, statement, searchQueryArguments(parameters)...)
	if err != nil {
		return model.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees)
	if err != nil {
		return model.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

// runMeaningSearch runs the combined statement once a validated search has a query embedding.
// Its result shape matches runKeywordSearch.
//
// Which of the three is meaningStatementFor's, over the project the caller named and the one
// row that says whether the fill has labelled the corpus (embeddingProjectKeysFilled), and
// meaningStatementForSeveral's for a search naming several projects; meaningProjectScope says
// why the choice is made here, in Go, rather than written as one "$2 is empty, or it matches"
// predicate the planner would have to serve all three ways. The arguments are the same nineteen
// whichever it is, $2 among them: the keyword legs read it in all three. A search naming the date
// window's end is filtered, and runs the joined shape's Until form with a twentieth (searchWindow).
// Each of them is held to the kinds this search ranks, so the choice of scope and the kind
// parameter compose. A search at a cut runs searchAsOfMeaningQuery, of one shape for each answer
// of searchParameters.ranksFirstAtACut and held to those same kinds, with the same arguments.
//
// The meaning statement runs with searchMeaningScan's settings (beginMeaningScan), under the
// bound searchBounds gives it, which it carries where Postgres ended it (searchEndedAt). It
// returns a statement cancellation to its caller, which can serve marked keyword results for a
// statement timeout and otherwise leaves the error unchanged.
func (s *server) runMeaningSearch(ctx context.Context, parameters searchParameters, vector []float32) (model.SearchResponse, error) {
	started := time.Now()
	bound, _ := s.searchBounds(ctx)
	tx, err := s.beginMeaningScan(ctx)
	if err != nil {
		return model.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var statement, shape string
	if parameters.versions != nil {
		statement = searchAsOfMeaningQuery(*parameters.versions, parameters.ranksFirstAtACut(), parameters.kinds)
		shape = searchShapeMeaningAsOf
	} else {
		// Each flag is read only where it can change the statement: a filtered search runs the
		// joined one whatever the fill has reached, and a search naming no project runs the
		// unscoped one, so neither pays for the progress row's savepoint. The choice is made over
		// this search's own kinds, so a request naming a kind runs the scope it would have run
		// anyway with that kind's rows left out, rather than one choice overriding the other.
		filtered := parameters.filtered()
		statements := parameters.kinds.statements()
		several := parameters.projectScope() == searchSeveralProjects
		filled := !filtered && (parameters.project != "" || several) && embeddingProjectKeysFilled(ctx, tx)
		statement, shape = meaningStatementFor(statements, parameters.project, filled, filtered)
		if several {
			statement, shape = meaningStatementForSeveral(statements, filled, filtered)
		}
		if parameters.until != nil {
			// The end of the date window is one of q's filters, so the statement is a joined one,
			// read in its form that binds the end (searchWindow).
			statement, shape = statements.meaningJoinedUntil, searchShapeMeaningJoined
			if several {
				statement = statements.meaningSeveralJoinedUntil
			}
		}
	}
	parameters.noteShape(ctx, shape)
	rows, err := tx.Query(ctx, statement,
		searchMeaningQueryArguments(parameters, vector, s.deps.Embedder.Identity())...)
	if err != nil {
		return model.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees)
	if err != nil {
		return model.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

// meaningStatementFor is the meaning statement a search of project runs, and the shape that
// names it on the search's request line (noteShape). filled is what embeddingProjectKeysFilled
// answered in that search's own transaction, and filtered whether the request narrows by any of
// q's three filters (searchParameters.filtered).
//
// A filtered search takes the joined statement, whatever project it names and whatever the fill
// has reached, because that is the only one of the three whose comment arm applies those filters
// inside its ordered, limited candidate select. The arm the other two take reads the nearest
// searchWindowCandidates comment windows first and filters above that limit, so one author's
// thousand nearer windows fill the candidate set and a search for another author's comment is
// answered with none of them, where the route says each of the three narrows every leg
// (GET /api/v1/search's route file) and the web client shows them as doing so
// (packages/dispatch/web/src/api/client.ts). What it costs that search is main's plan, the joins
// below the ordering that searchMeaningCommentArm measures, and that is the price of answering
// the contract the route states.
//
// One statement serves the filtered searches that name a project and those that do not: every
// joined arm's project predicate reads "$2 is empty, or the owner matches it"
// (meaningProjectScope.candidateProject), which a search naming no project answers by binding $2
// empty, exactly as the keyword legs it unions already do.
//
// Unfiltered, the choice is the project's and the fill's: a search naming no project takes the
// unscoped statement, a project on a database whose fill has finished takes the one reading
// `e.project_key = $2`, and a project on a database whose fill is still running takes the joined
// one, the only one of the three that can answer for a row the fill has not reached
// (meaningProjectScope). The related-item check chooses among its own three the same way and has
// no filtered case to choose for: its q binds all three filters empty (relatedQOpener), so no
// caller of it can narrow by them (relatedMeaningStatementFor).
//
// The three it chooses between are the kind set's own (searchStatements), so a request naming a
// kind runs the scope it would have run anyway with that kind's rows left out: the choice of
// scope and the kind parameter compose rather than one overriding the other.
func meaningStatementFor(statements *searchStatements, project string, filled, filtered bool) (statement, shape string) {
	switch {
	case filtered:
		return statements.meaningJoined, searchShapeMeaningJoined
	case project == "":
		return statements.meaningEvery, searchShapeMeaningEvery
	case filled:
		return statements.meaningScoped, searchShapeMeaningScoped
	default:
		return statements.meaningJoined, searchShapeMeaningJoined
	}
}

// meaningStatementForSeveral is meaningStatementFor for a search naming several projects (GET
// /api/v2/search-results), chosen as a search of one project chooses: the shape reading each
// candidate row's own column once the fill has labelled the corpus and the request narrows by
// none of q's filters, and the joined shape otherwise, each the kind set's own (searchStatements).
// Its shapes are the one-project shapes' names (noteShape).
func meaningStatementForSeveral(statements *searchStatements, filled, filtered bool) (statement, shape string) {
	if filled && !filtered {
		return statements.meaningSeveral, searchShapeMeaningScoped
	}
	return statements.meaningSeveralJoined, searchShapeMeaningJoined
}

// embeddingProjectKeysFilled answers whether store.FillEmbeddingProjectKeys has labelled every
// embeddings row stored before migration 20261109120000 added project_key: the done of the one
// row 20261109120100 creates for that pass to record its place in, read on the caller's own
// transaction, which is the connection the meaning statement is about to run on.
//
// Read per search, with no cache and no flag taken at boot. During a rolling deploy one process
// makes the pass and the other skips it (api.RunEmbeddingProjectKeyFill,
// cmd/dispatch/main.go), and the process that skipped it has no way of its own to learn that
// the other has finished: an in-memory flag would leave half the deployment searching the
// older way for as long as the release lived. This row is the one answer both of them read,
// and it costs one read of a one-row table on a connection the search already holds.
//
// A read that fails answers false, which serves the joined statement: that one finds a row
// whether it is labelled or not, so of the two answers it is the one that cannot drop rows
// from the page, where answering true over a half-labelled table would silently lose every
// row the pass has not reached. A worse plan is the right price for a complete answer, and the
// failure is logged rather than swallowed: a progress row this process cannot read is a fact
// about the deployment, not about this request.
//
// The read runs inside a savepoint of its own (pgx opens one per nested Begin) because a
// failure the server raises aborts the transaction it is raised in, and that is the
// transaction the meaning statement is about to run on: without the savepoint the promise
// above is not kept, and the search answers 500 rather than the joined statement's page. Both
// failures were measured that way at this change's head (INFRA-988) - the progress table
// missing, and a value this process cannot scan, whose first search on each pooled connection
// met `cached plan must not change result type` (SQLSTATE 0A000), which pgx does not retry
// inside a transaction. Rolling back to the savepoint leaves the transaction exactly as it was.
//
// A missing table is not a binary newer than its database: the boot migrates before it serves
// (cmd/dispatch/main.go), so a process that serves a search has applied every migration it
// carries. What does reach that state is a database somebody repaired by hand, one restored
// from a dump taken before the migration, or one somebody is in the middle of moving - and each
// of them is a fact about the deployment, which is why the read says so and answers the
// complete page rather than failing the request.
//
// The savepoint also carries the bound on how long that read may wait. The row is one row of a
// one-row table, so the only wait it can take is a lock somebody else holds on the table, and
// behind an ACCESS EXCLUSIVE lock the read waited out searchStatementBound's whole 15
// seconds before it degraded - 15,002 ms measured at this change's head, against 202 ms with
// the setting below (INFRA-988). A search that is going to answer from the joined statement
// anyway must not spend a quarter of a minute learning that, so the savepoint sets
// embeddingProjectKeysFilledLockWait before the read and the deferred rollback takes it back
// off the transaction the meaning statement then runs on.
//
// What it costs is three round trips on a connection the caller already holds - the savepoint,
// the lock bound and the rollback - for every search that reads it: a project-scoped meaning
// search narrowing by none of q's filters, and the related-item check of one project, which
// narrows by none of them ever (relatedMeaningSearch). The other way out was to read the row
// before beginMeaningScan opens the transaction at all, which costs no savepoint
// but a second acquisition from the pool per search, and the pool is the resource a deployment
// under meaning-search load runs out of first (searchMeaningScan's own measurement of 219
// backends holding it full). This way also keeps the read where both callers already make it,
// on the transaction they pass in (runMeaningSearch, relatedMeaningSearch), rather than in two
// places that could drift apart.
func embeddingProjectKeysFilled(ctx context.Context, tx pgx.Tx) bool {
	degraded := func(err error) bool {
		slog.Warn("dispatch: a project-scoped meaning search could not read the embeddings project_key fill's progress, so it searched by each arm's own owner",
			"error", err)
		return false
	}
	read, err := tx.Begin(ctx)
	if err != nil {
		return degraded(err)
	}
	// Rolled back whether the read answered or failed: it wrote nothing either way, and the
	// rollback is what hands the transaction back usable when it failed.
	defer func() { _ = read.Rollback(ctx) }()
	// Inside the savepoint, so the rollback above restores whatever the transaction had: a
	// `set local` is undone by a rollback to the savepoint it was made in, exactly as the read's
	// own failure is.
	if _, err := read.Exec(ctx, embeddingProjectKeysFilledLockWait); err != nil {
		return degraded(err)
	}
	var done bool
	if err := read.QueryRow(ctx, embeddingProjectKeysFilledQuery).Scan(&done); err != nil {
		return degraded(err)
	}
	return done
}

// embeddingProjectKeysFilledLockWait bounds the progress read's wait for the one lock it can
// queue behind, set inside the savepoint that read runs in (embeddingProjectKeysFilled). 200 ms
// is far above what taking an uncontended lock on a one-row table costs and far below the 15
// seconds a search may not spend on a flag: a read that waits that long is behind a lock
// somebody holds on embeddings_project_key_backfill - a hand repair, a migration of a later
// release - and the answer it would give is the one a failed read already gives.
const embeddingProjectKeysFilledLockWait = `set local lock_timeout = '200ms'`

// embeddingProjectKeysFilledQuery reads that row's done and nothing else of it: the kind and id
// beside it are the pass's keyset cursor, which the pass alone reads
// (store.FillEmbeddingProjectKeys).
const embeddingProjectKeysFilledQuery = `select done from embeddings_project_key_backfill`

// scanSearchRows reads searchQuery's and searchQueryMeaning's shared column shape - every column
// through the headline and the text it was cut from - into a SearchResponse. q is the original
// query text, for each result's href (searchHref's own query-string echo). Its Total and
// Reachable are the statement's own count, 0 where it answered no row, and always set: runSearch
// decides by that count whether to broaden, and the search route applies the count the request
// asked for to it afterwards (searchParameters.countAnswer).
func scanSearchRows(rows pgx.Rows, q string, limit, offset int, trees bool) (model.SearchResponse, error) {
	response := model.SearchResponse{Results: []model.SearchResult{}, Limit: limit, Offset: offset}
	var total, reachable int
	for rows.Next() {
		var result model.SearchResult
		var kind, ownerKind, id, headline, source *string
		var ownerKey, ownerTitle, ownerStatus, ownerProject, ownerSlug, ownerArtifactID, ownerName, slug, name *string
		var primary bool
		var blockID *string
		var matchBlockID *string
		var rank *float64
		if err := rows.Scan(
			&total,
			&reachable,
			&kind,
			&ownerKind,
			&ownerKey,
			&ownerTitle,
			&ownerStatus,
			&ownerProject,
			&ownerSlug,
			&ownerArtifactID,
			&ownerName,
			&slug,
			&name,
			&primary,
			&id,
			&blockID,
			&matchBlockID,
			&rank,
			&headline,
			&source,
		); err != nil {
			return model.SearchResponse{}, err
		}
		// A page past the last reachable row is one row of totals and no hit.
		if kind == nil {
			continue
		}
		result.Kind, result.ID, result.Rank, result.BlockID = *kind, *id, *rank, matchBlockID
		if *ownerKind == "issue" {
			result.Owner = model.SearchOwner{Kind: *ownerKind, Key: *ownerKey, Title: *ownerTitle, Status: *ownerStatus}
			result.Issue = &model.SearchIssue{Key: *ownerKey, Title: *ownerTitle, Status: *ownerStatus}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       *ownerKind,
				Project:    deref(ownerProject),
				Slug:       *ownerSlug,
				ArtifactID: *ownerArtifactID,
				Name:       *ownerName,
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: *name}
		}
		// A null headline is an empty snippet, not a panic. ts_headline answers null when the
		// text it is given is null, and txt.text is null for a document hit whose latest
		// artifact_versions row carries no markdown while an earlier one holds the markdown the
		// search matched (searchPageAndTailSQL's document arm reads the latest version alone).
		// The write path never leaves that shape: a file or an image upload onto a document is
		// refused (ARTIFACT_ROLE_NAME, ARTIFACT_KIND_MISMATCH), and a document holds versions
		// without markdown only where an upload made a role document of a file or an image
		// (storeArtifact), before its first markdown version and never after it. So this is a
		// bound on the scan and not a path a caller drives: deref costs nothing per row, and
		// without it one row of a database somebody wrote by hand takes the process down for
		// every search.
		headlineText := deref(headline)
		// The snippet is the headline set back into the text ts_headline read and widened to the
		// constructs it cut into (pmdoc.SearchSnippet), read once for both the HTML snippet and its
		// tree, so the two show the same text.
		snippet := pmdoc.SearchSnippet(headlineText, deref(source), markStart, markEnd)
		result.Snippet = markSnippet(snippet)
		// A snippet's tree is no stored tree and is never primed from the table or stored in it:
		// it is one query's own headline, cut and marked for this search alone
		// (pmdoc.DisplaySnippetJSON), so there is nothing two readers would share. A null
		// headline is the empty snippet here too, for the reason above: the tree of no text.
		if trees {
			mode := texttrees.ModeOfKind(result.Kind)
			result.SnippetTree = model.DisplayTree(pmdoc.DisplaySnippetJSON(snippet, markStart, markEnd, mode))
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, matchBlockID, q)
		response.Results = append(response.Results, result)
	}
	if err := rows.Err(); err != nil {
		return model.SearchResponse{}, err
	}
	response.Total, response.Reachable = &total, &reachable
	return response, nil
}

// embedQuery embeds q for meaning search (embed.InputQuery - Cohere's embed-v4 asymmetric mode
// embeds a query differently from a stored document), bounded by searchEmbedTimeout so one
// degraded request never holds the whole search handler open on a slow or wedged model service.
//
// For a search, whose context carries its trace, the embedding is a step of the search's record,
// and an embedding that failed names why the search fell back, read from ctx and the bounded
// context (searchFallbackReason) before the bound is let go. The related-item check embeds through
// here too, on a context that carries no trace, and records nothing.
func (s *server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	step := searchTraceOf(ctx).start(searchStepEmbed)
	bounded, cancel := s.clock().WithTimeout(ctx, searchEmbedTimeout)
	defer cancel()
	vectors, err := s.deps.Embedder.Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		// Not a timeout: the Embedder interface promises one vector per input text, and this is
		// a contract violation by whatever implementation answered, never something an actual
		// deadline produces. runSearch logs this exactly like a real timeout and falls back to
		// keyword-only, which is still the right behavior for callers - the distinct message
		// matters only to whoever reads the log.
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	step.endEmbedding(searchFallbackReason(ctx, bounded, err))
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

// firstTerm is the first plain word of a query text, the operators a person wrote around it
// skipped. A search binds the first term of the reading it has already taken
// (searchReading.firstTerm, searchQueryBase); this reads a text no reading was taken of, which
// is what the package's own tests of the snippet window hold.
func firstTerm(query string) string {
	return readSearchQuery(query).firstTerm()
}

func markSnippet(headline string) string {
	return strings.NewReplacer(markStart, "<mark>", markEnd, "</mark>").Replace(html.EscapeString(headline))
}

// issueDocumentHref is the SPA route for one of an issue's documents: the primary document is
// the issue's Spec tab, every other artifact its own Artifacts route.
func issueDocumentHref(issueHref, slug string, primary bool) string {
	if primary {
		return issueHref + "/spec"
	}
	return issueHref + "/artifacts/" + url.PathEscape(slug)
}

// projectDocumentHref is the SPA route of a document of a project.
func projectDocumentHref(project, slug string) string {
	return "/projects/" + url.PathEscape(project) + "/documents/" + url.PathEscape(slug)
}

// searchHref is where a hit's reader should land. A comment or ask that carries a document —
// the document its anchor quotes, or the one holding its typed block — belongs beside that
// document, so its href opens the document itself and names the item in the query, exactly as
// the SPA's own thread links do. An ask whose typed block is a node of the reference graph
// (blockID, askBlockNodeSQL) names that block in the fragment instead, which a reader of the
// href reads as the block's node; one whose block is no node names the ask. An item with no
// document is a Conversation turn, named by its own route so the turn is focused.
//
// matchBlock is the block a meaning hit matched (INFRA-370), which a document hit names in its
// fragment so the reader lands on the passage rather than at the top of the document. A comment,
// a message and an ask keep the href they had: no item page reads a fragment, and the ask's own
// fragment names the document block it is typed on, which is another block than the part of the
// ask that matched.
func searchHref(kind string, owner model.SearchOwner, artifact *model.SearchArtifact, primary bool, id string, blockID, matchBlock *string, query string) string {
	issueHref := "/issues/" + owner.Key
	// The document a hit belongs beside: a project document's own route, or the issue document
	// its anchor names. An issue item with no document has none, and keeps its own route.
	documentHref := ""
	if owner.Kind == "document" {
		documentHref = projectDocumentHref(owner.Project, owner.Slug)
	} else if artifact != nil {
		documentHref = issueDocumentHref(issueHref, artifact.Slug, primary)
	}

	switch kind {
	case "issue":
		return issueHref
	case "document":
		// A document hit always has its artifact, so documentHref above is its document's.
		href := documentHref
		href += "?q=" + url.QueryEscape(query)
		if matchBlock != nil {
			href += "#b-" + text.EncodeBlockID(*matchBlock)
		}
		return href
	case "comment":
		if documentHref == "" {
			return issueHref + "/comments/" + id
		}
		return documentHref + "?comment=" + url.QueryEscape(id)
	case "ask":
		if documentHref == "" {
			return issueHref + "/asks/" + id
		}
		if blockID != nil {
			return documentHref + "#b-" + text.EncodeBlockID(*blockID)
		}
		return documentHref + "?ask=" + url.QueryEscape(id)
	case "message":
		return issueHref + "/messages/" + id
	default:
		return ""
	}
}
