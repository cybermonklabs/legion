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

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	searchMinLimit     = 1
	searchDefaultLimit = 20
	searchMaxLimit     = 50
	// searchFusionK is the fusion constant: a row's legs contribute their own weighted scores,
	// and their sum is divided by searchFusionK + 1 - the score reciprocal rank fusion gave the
	// first row of a list, 1/61 - so the keyword leg's rank and the meaning leg's cosine, each on
	// a scale of its own and weighted below, are softened onto that one scale, the scale every
	// result's rank has been published on since LEGION-386: a row one leg found at full strength
	// still scores about 1/61, as the best row of a list did. 60 is the value of the paper that
	// introduced the method (Cormack, Clarke and Buettcher, 2009) and Elasticsearch's and
	// OpenSearch's default; nothing tunes it.
	searchFusionK = 60
	// searchKeywordWeight is what a keyword hit's own rank is worth in the fused score, and the
	// unit searchMeaningWeight is written in: 1, so a keyword-only search ranks by the row's
	// length-normalised ts_rank_cd (searchKeywordRank) and nothing else.
	searchKeywordWeight = 1.0
	// searchMeaningWeight is what a meaning hit's cosine similarity is worth beside it. The two
	// legs score on different scales, and 0.4 is what lines them up on the corpus
	// searchMeaningFloor was derived from: ts_rank_cd with length normalisation scores a title
	// hit 0.5, an issue matched by its spec alone 0.167 and a one-word comment or message body
	// 0.091 (measured on this corpus's own lexeme weights, A 1.0, C 0.2, D 0.1), while a meaning
	// hit's cosine runs 0.45-0.50 for a true paraphrase and 0.9 for a near-copy. At 0.4 a
	// near-copy (0.36) still sits below a title hit, a true paraphrase (0.20) above an issue
	// found by its spec alone, and a hit at the floor (0.10) beside the weakest keyword hit
	// there is, so meaning fills what the words miss without displacing an exact match.
	searchMeaningWeight = 0.4
	// searchOwnKeyLead is what q.own_key is worth: an issue whose key is the whole query leads
	// the page, since ts_rank_cd scores its own key no higher than the title of another issue
	// citing it (TestSearchListsAnIssueFirstForItsOwnKey). 1 is above every score the legs can
	// reach together, (searchKeywordWeight + searchMeaningWeight) / (searchFusionK + 1), about
	// 0.023, so the lead is absolute rather than one more term to be outweighed.
	searchOwnKeyLead = 1.0
	// searchAuthorMax bounds the author filter's value, in UTF-16 units as every other cap on
	// this route counts: 320 is the longest address RFC 5321 allows, and an author is a person's
	// login (an address) or a session's id, which is shorter.
	searchAuthorMax = 320
	// searchEmbedTimeout bounds the one model-service call search makes (the query's own embedding).
	// Past it, or any other embedder failure, search answers keyword-only and says so (LEGION-549)
	// rather than making every search wait indefinitely on a degraded embedder.
	searchEmbedTimeout = 3 * time.Second
	// searchEmbedWaitReserve is the part of a search's bound that the wait for its query embedding
	// leaves the page statement (queryEmbedding.collect): a search of the present collects the
	// embedding in its open transaction, after its read and capped count, and the page statement
	// runs in that transaction after it. An embedding that has not answered when only this much of
	// the bound is left is ended, and the search answers by keywords from its read. Under the 4.5 s
	// bound (SearchStatementBound) the wait ends 2.8 s after the transaction's first statement at the
	// latest, or sooner at the embedding's own bound (searchEmbedTimeout), and the page statement runs
	// under what the wait left, so the transaction stays within the bound. The reserve leaves a page
	// whose pages are in memory enough of the bound to finish after the wait: such a page measured
	// 0.30 to 0.44 s. 1.7 s is the top of the estimate of 1.0 to 1.7 s for the statement once its
	// walks were bounded, made before they were built, and no cold measurement: the bounded statement
	// then measured 7.6 to 21 s cold, at 0.687 ms a read, on the recipe's fixture, while it still held
	// the keyword legs' scans (dispatch://LINUX-2878). So a cold page runs past the bound into
	// meaning_timeout whatever the wait leaves it, and no reserve within 4.5 s changes that.
	searchEmbedWaitReserve = 1700 * time.Millisecond
	// searchMeaningFloor is the lowest cosine similarity a meaning-leg row may score to reach legs
	// at all: below it, a row is noise, not a weak match, and letting it through would put a row
	// the query means nothing to on the page, where every row is read as an answer, and give it
	// searchMeaningWeight's share of a score besides. Chosen from embed-v4 pairs on
	// this corpus: true paraphrase matches scored 0.45-0.50, same-domain-different-issue
	// near-misses 0.34-0.40, and unrelated content topped out at 0.18 (one query, eight unrelated
	// documents) - 0.25 sits with a wide margin on both sides of that gap. It is not re-derived
	// per request or per corpus; a corpus whose true matches cluster lower would need a new floor
	// chosen the same way.
	searchMeaningFloor = 0.25
	// headlineOptions is ts_headline's options after the row's StartSel and StopSel
	// (searchHeadlineSelectSQL). A headline that a comment here or in pmdoc says was measured with
	// headlineOptions was cut with them after StartSel U+E000 and StopSel U+E001, the first pair
	// of searchSentinelLateralSQL, as the tests' headlineOptionsFor writes them.
	headlineOptions = "MaxWords=24, MinWords=12, MaxFragments=1"
	// searchWindowCandidates is how many nearest windows one window arm takes before its
	// `distinct on (id)` keeps the nearest window of each item, in a search at a cut and in the
	// related-item check: the present's ask and message arms walk searchMeaningWalkWindows. Every
	// arm is held to contracts.SearchKindDepth items afterwards (ranked), but a window is not an
	// item: one long document holds hundreds of them, and at a candidate depth of SearchKindDepth
	// its windows alone fill the arm, which then yields that one document and every other document
	// the query matches is lost. Ten times the depth leaves room for a thousand windows, which is
	// the one document's hundreds and the rest of the page's items beside them. No statement of
	// this build runs a document or comment window arm (searchMeaningUnindexedKinds), so none reads
	// embeddings_cosine, which this release drops (store.RetiredIndexes).
	searchWindowCandidates = 10 * contracts.SearchKindDepth
	// searchMeaningWalkWindows is how many nearest windows the ask and message arms of a meaning
	// statement of the present walk (searchMeaningArms): twice the items an arm keeps, room for an
	// item's second window and for the windows the arm's floor drops. Each window walked costs pages
	// when the caches are cold: its kind's HNSW graph holds about one vector a page, and the walk
	// reads its row and its owner's rows. Measured on the recipe's fixture with every cache emptied,
	// the two walks read 16,048 pages at searchWindowCandidates (11.4 s at production's 0.687 ms a
	// page) and 4,120 at this depth (2.9 s), and the page's first ten hits were those of the deeper
	// walk at the median of 25 query vectors and five readers, its first fifty the deeper walk's fifty.
	searchMeaningWalkWindows = 2 * contracts.SearchKindDepth
)

// searchKeywordLegs is the five-kind keyword-ranked union - issue, document, comment, ask,
// message, each matched against q.tsq and ranked by rank of its own search column - shared
// verbatim by searchQueryBody's "kinds" CTE and searchQueryMeaningBody's "kinds" CTE, where it is
// unioned with the five meaning_* CTEs below it - this, searchFusedSQL and searchPageAndTailReading
// are the whole of the duplication between the two queries. rank is search's ts_rank_cd
// (searchKeywordRank) or the related-item check's coordination rank
// (relatedCoordinationRank). Every arm carries 'keyword' as its own list column, which the shared
// fused CTE reads to weigh this leg's score against the meaning leg's; in the keyword-only query
// it is the only value the column ever takes. Every arm carries q's three filters
// (searchRowFilters) in the arm itself, so a filtered search reads its own matches as deep as
// any other search reads, rather than a page of unfiltered ones with the rest struck out.
//
// The issue arm is two arms, not one: the issues q.tsq finds, and the issues the query names by
// key (q.own_keys, searchOwnIssueKeys). A key is indexed with its project ('infra' <-> '-1042'),
// so the number alone, or a space where the hyphen is, matches no issue's vector, and the issue
// a person asked for would be absent from the answer rather than first in it - but the two are
// different access paths, and one predicate ORing them together is never an index condition on
// issues_search: it is a join filter over a sequential scan of issues, or at best the recheck
// of a BitmapOr that re-tests the vector of every candidate row on the heap. Either way the arm
// pays for the whole row, which an issue's own spec in issues.search made expensive (migration
// 20261105145242_issues_search_spec): 8.5 kB a row against 190 bytes, 36 MB of out-of-line
// values the planner prices at nothing (INFRA-1042). Split, the vector match is
// `i.search @@ q.tsq` alone, the shape the comment, ask, message and document arms already take,
// and the planner reads issues_search for it. Measured on a fixture of production's size with
// the parameters bound as the route binds them (explain (analyze, buffers) of a generic plan):
// the OR takes a BitmapOr of issues_search and issues_pkey whose recheck is the OR itself, 2.4
// and 6.0 ms over 32 and 147 buffers for two queries; the two arms take one bitmap index scan
// of issues_search whose condition is the match alone, 0.2 and 1.1 ms over 10 and 40 buffers,
// with the key arm never executed for a query that names no issue.
//
// The two arms are disjoint, so the union is `union all` and no issue is listed twice: the
// vector arm leaves out every issue the key arm answers (`not (i.key = any(q.own_keys))`), and
// an issue matched both ways comes from the key arm alone, with the own flag and the ts_rank_cd
// rank it had when one arm carried both. own is therefore a constant per arm - false on the
// vector arm, true on the key arm - rather than a test. The key arm reads the keys themselves
// (unnest) and joins issues on its primary key, so a search naming no issue walks no row of
// issues at all and one naming an issue reads that issue by key. Both arms carry q's project
// narrowing and q's three filters, as the one arm did.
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
// The document arm is a named piece of its own (searchDocumentKeywordLeg), so that it can be
// ranked, read and measured apart from the four arms beside it.
//
// Every arm narrows its rows to the one project $2 names, or keeps every project's where $2 is
// empty, and to the projects the caller may read now (searchProjectScope.ofReadable), and by a
// date window of its start alone. buildSearchKeywordLegs also supports multiple projects, an end
// to the date window, and an explicit kind set.
func searchKeywordLegs(rank func(searchColumn string) string) string {
	return buildSearchKeywordLegs(rank, searchOneProject, searchSince, 0)
}

// searchProjectScope is how a statement narrows its rows to the projects a search names: to the
// one project $2 names, or to every project where $2 is empty (searchOneProject); or to each
// project of the list $2 names (searchSeveralProjects), two or more. The forms are separate so
// one-project and all-project searches keep their query plans.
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

// parameter is $2 written with the type the scope reads it as: one project's key, empty for every
// project, or the list of several.
func (scope searchProjectScope) parameter() string {
	if scope == searchSeveralProjects {
		return "$2::text[]"
	}
	return "$2::text"
}

// ofReadable is of beside searchReadable over the same column: the rows of a project the scope
// names that the caller may read now. The issue, document and message keyword arms narrow their
// rows by it, and the comment and ask arms, whose rows can belong to no project, by
// ofOwnedReadable.
func (scope searchProjectScope) ofReadable(column string) string {
	return scope.ofReadableBy(column, searchViewer)
}

// ofReadableBy is ofReadable for the viewer expression viewer, as searchBM25OwnerFilter binds it.
func (scope searchProjectScope) ofReadableBy(column, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.ProjectClause(column, viewer))
}

// ofOwnedReadable is of beside searchOwnedReadable: the rows of the projects the scope names that
// the caller may read now, and with every project named, the rows of no project whose owner rule
// admits the caller. session is the session of the conversation file such a row sits on.
func (scope searchProjectScope) ofOwnedReadable(column, session string) string {
	return scope.ofOwnedReadableBy(column, session, searchViewer)
}

// ofOwnedReadableBy is ofOwnedReadable for the viewer expression viewer, as searchBM25OwnerFilter binds it.
func (scope searchProjectScope) ofOwnedReadableBy(column, session, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.OwnedRowClause(column, session, viewer))
}

// searchWindow is the date window a statement's legs keep: from its start alone (searchSince); or
// from its start to its end (searchUntil).
// searchQOpenerIn binds the end, and searchRowFilters reads it, in that form alone.
type searchWindow int

const (
	searchSince searchWindow = iota
	searchUntil
)

// buildSearchKeywordLegs emits only the arms admitted by kinds for the given project and date scope.
// An issue arm matches and ranks the issue's effective vector (issue_search_effective, migration
// 20261221032447): its own row, or once that row holds the key and the title alone, the row joined
// with its spec row. Its candidates come from both GINs, the spec row's only for an issue whose own
// row is narrowed; for the related check's query, an OR of single lexemes (relatedTerms.TSQuery),
// the union of the two matches is the match of the joined vector.
func buildSearchKeywordLegs(rank func(string) string, projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rank("e.search") + ` as r
    from q, issues i
    left join issue_spec_search s on s.issue_key = i.key
    cross join lateral (select issue_search_effective(i.search, s.search) as search) e
   where i.key in (select h.key from issues h where h.search @@ q.tsq
                   union
                   select hs.issue_key from issue_spec_search hs join issues h on h.key = hs.issue_key
                    where hs.search @@ q.tsq and not issue_search_whole(h.search))
     and not (i.key = any(q.own_keys)) and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank("e.search") + `
    from q, unnest(q.own_keys) as named(key), issues i
    left join issue_spec_search s on s.issue_key = i.key
    cross join lateral (select issue_search_effective(i.search, s.search) as search) e
   where i.key = named.key and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window)
	document := searchDocumentKeywordLegIn(rank, projects, window)
	comment := `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + rank("c.search") + `
    from comments c
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.search @@ q.tsq and ` + projects.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
	ask := `
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ` + rank("k.search") + `
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ` + projects.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window)
	message := `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ` + rank("m.search") + `
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window)
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message})
}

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
	return searchStatusFilter(status) + searchAuthorFilter(author) + searchWrittenFilter(written, window)
}

// searchStatusFilter, searchAuthorFilter and searchWrittenFilter are searchRowFilters' three
// filters; the status and author filters are also made alone. Each opens with its own test that
// the search does not narrow by it, so with that value empty it reads none of its expressions.
func searchStatusFilter(status string) string {
	return `
     and (q.status_filter = '' or ` + status + ` = q.status_filter)`
}

func searchAuthorFilter(author string) string {
	return `
     and (q.author_filter = '' or ` + author + `->>'id' = q.author_filter)`
}

func searchWrittenFilter(written string, window searchWindow) string {
	filter := `
     and (q.updated_since is null or ` + written + ` >= q.updated_since)`
	if window == searchUntil {
		filter += `
     and (q.updated_to is null or ` + written + ` < q.updated_to)`
	}
	return filter
}

// searchDocumentKeywordLeg is searchKeywordLegs' document arm, written apart from the four arms
// beside it so that it can be ranked, read and measured on its own: it is a small part of the
// cost of every statement that unions it, and a cost that small is legible only when the arm is
// read apart from theirs.
//
// It reads each document by the reading rule of migration 20261221070000 (documentSearchMatching):
// its complete chunk state's version, candidates from the chunk GIN, or its document_search row,
// candidates from that row's GIN, rather than a lateral over artifact_versions: that table's search
// column has no index and can have none (0010 left it out, and its 5.2 GiB makes an index build a
// long lock), so an arm reading it tests every document's latest version in turn. The match and the
// rank read the version's own vector, the bytes document_search holds for it, and the join to
// artifacts decides the arm's project, kind and issue; an anti-join on artifact_deletions leaves out
// a document an earlier build's delete marked, whose search rows stay.
//
// The text carries no newline of its own at either end: searchKeywordLegs joins it to its
// neighbours with the union the arms are separated by, and a caller running the arm by itself
// wraps it in a select of its own.
func searchDocumentKeywordLeg(rank func(searchColumn string) string) string {
	return searchDocumentKeywordLegIn(rank, searchOneProject, searchSince)
}

// searchDocumentKeywordLegIn is searchDocumentKeywordLeg narrowed by projects (searchProjectScope)
// and by window.
func searchDocumentKeywordLegIn(rank func(searchColumn string) string, projects searchProjectScope, window searchWindow) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from ` + documentSearchMatching("(select q.tsq from q)") + ` v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq and ` + projects.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", window)
}

// searchKeywordRank is search's rank of a keyword arm's row by its search vector, searchColumn.
// 32 is ts_rank_cd's "divide the rank by itself plus one" normalisation flag: the raw rank grows
// with every further matching lexeme a text holds, and dividing it by itself plus one maps it
// onto [0, 1), so a long document no longer scores above a short issue merely by holding more of
// the query's lexemes, and the one score every kind is ranked on at a cut (searchFusedSQL) can weigh a
// rank against a cosine similarity. The related-item check's own rank already passes it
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

// searchFusedSQL is the one score every match of a search at a cut is ranked by, which
// searchAsOfQuery and searchAsOfMeaningQuery each pass their body as its "fused" CTE: one scored list
// across every kind, rather than five lists of their own merged by the position a row holds in
// its kind. Each leg contributes its own score - the keyword leg's length-normalised ts_rank_cd
// (searchKeywordRank), the meaning leg's cosine similarity - weighted onto the one scale the
// two can be added on (searchKeywordWeight, searchMeaningWeight), the sum divided by
// searchFusionK + 1. Grouping by
// (kind, id) is what makes a row both legs found one row scoring the sum of both, which is
// strictly above what either leg alone gives it, since every leg's own term is positive (a
// matched tsquery ranks above zero, and a meaning row below searchMeaningFloor never reaches
// legs). No kind is ranked ahead of another here or in the page, which orders by this score
// alone, then recency, then id (searchPageAndTailReading); what position still decides is depth, how
// many of a leg's rows reach legs at all ($7, contracts.SearchKindDepth), and nothing else. An
// issue the query names by key leads the page by searchOwnKeyLead, read from the own column the
// issue arm carries (q.own_keys), and own_lead carries that fact out of the score so the page can
// order such issues among themselves by their key, which for one number is their project's order
// (searchPageAndTailReading). A search of the present ranks by no such sum: it fuses its BM25 lists
// and its meaning list by the reciprocal of each hit's place in each (searchBM25FusedSQL).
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
	windowItemUUID  = windowItemUUIDOf("e")
)

// windowItemUUIDOf renders the guarded post id for a window-row alias.
func windowItemUUIDOf(alias string) string {
	return store.CanonicalUUID("split_part(split_part(" + alias + ".id, '#', 1), '/', 2)")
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
      when 'document' then (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select ` + askSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
`

// searchHeadlineSelectSQL and searchSentinelLateralSQL give each hit of the page the pair of
// private-use characters its headline is cut and read with, selected beside the headline and
// src.text for scanSearchRows: the first of eight pairs, U+E000 and U+E001 to U+E00E and U+E00F,
// of which src.text, the text ts_headline reads, holds neither character (is_free), so no
// character of that text is read as a match. Where src.text holds a character of every pair, or
// is null, the pair is the first and is_free is false, and scanSearchRows reads the headline
// alone.
//
// The page's own select names each of its columns, so the outer select of searchPageAndTailReading
// can list them and add two of its own, and nothing of the page's shape is read by position there.
const (
	searchHeadlineSelectSQL = `ts_headline('english', src.text, q.tsq,
         'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || $5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free,
       src.window_start, origin.text as origin_text, origin.pieces as origin_pieces`
	searchSentinelLateralSQL = `  -- The pair of private-use characters the headline is cut and read with (searchHeadlineSelectSQL).
  left join lateral (
    select p.start_sel, p.stop_sel,
           coalesce(strpos(src.text, p.start_sel) = 0 and strpos(src.text, p.stop_sel) = 0, false) as is_free
      from (values (1, U&'\E000', U&'\E001'), (2, U&'\E002', U&'\E003'), (3, U&'\E004', U&'\E005'),
                   (4, U&'\E006', U&'\E007'), (5, U&'\E008', U&'\E009'), (6, U&'\E00A', U&'\E00B'),
                   (7, U&'\E00C', U&'\E00D'), (8, U&'\E00E', U&'\E00F')) as p(ord, start_sel, stop_sel)
     order by is_free desc, p.ord
     limit 1
  ) sel on true
`
)

// searchPartsSelectSQL is the second headline and the text it is cut from, selected over the
// finished page row rather than beside the first headline: a lateral with no from clause is
// another relation of the page tail's join search, which the planner pays for on every search,
// while the outer select is planned over one subquery, so the page's own planning stays as it was.
//
// headline_parts is cut only where the first headline marks nothing, the pair is free, the text
// joins two letters or digits with a `.`, `:` or `/`, and the text holds a lexeme of the query
// (searchPartsGateSQL): Postgres's parser reads such a run as one host, file path or URL token,
// and ts_headline marks no part of it, so a hit found through a part (the meaning list, or the
// words the search table adds) has nothing marked. It is cut from text_parts, the text with each
// such `.`, `:` or `/` written as a space, a text of the same length, and scanSearchRows sets its
// marks back onto the text as written (pmdoc.PartsHeadline). Both are null on every other row.
const searchPartsSelectSQL = `case when ` + searchPartsGateSQL + `
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || $5)
       end as headline_parts,
       case when ` + searchPartsGateSQL + `
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts`

// searchPartsGateSQL keeps the second headline off the rows it could mark nothing in: a hit the
// meaning list found for words its text does not hold, which is most of them, and whose text joins
// a name, as any URL, version or time does, would otherwise pay a second ts_headline over its
// window for no mark. A stem is the start of the word it was cut from in most cases (`fallibl` of
// `fallible`), and where the stemmer wrote a final `y` as `i` (`queri` of `query`, `polici`,
// `registri`) the word is the stem with that `i` written back as `y`, so the gate tests both as
// substrings of the text, in lower case. The rare word neither reaches (`die` of `dying`) leaves
// its part unmarked, as before the second headline.
const searchPartsGateSQL = `p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)`

// searchPageAndTailReading is the "page the fused ranking, then stitch back the snippet" tail shared
// by searchQueryBody and searchQueryMeaningBody - the other half of the LEGION-549 round-5 dedup above:
// identical but for legsSource, the name of the CTE each query's own ranked/fused machinery hands
// it - searchQueryBody's single-list legs, or searchQueryMeaningBody's legs_unique (one representative
// row per (kind, id) after scoring the keyword and the meaning list together, searchFusedSQL).
// legsSource is always one of those two Go identifiers below, never caller input, so there is no
// SQL injection surface in formatting it directly into the query text.
//
// The order is the fused score, then the key of an issue the query named (own_lead), then
// recency, then id, and no kind is named in it: a kind leads only by scoring highest. id breaks
// what is left, so the order is total and consecutive offsets walk the reachable rows once while
// the corpus holds still. The own_lead term orders nothing but those issues: for every other row
// it is null, and every issue it does order already stands above them by searchOwnKeyLead. A
// number alone names one issue of each project (searchOwnIssueKeys), and their ids are their
// keys, so ordering them by id is ordering them by project key.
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
// item's (refs.ParseItemBlockNode). None of those is a finding of a lens, or any other standing
// kind, so the predicate binds no staleness test (refs.NodeKinds).
//
// texts is the lateral join that gives each hit of the page the text its snippet is cut from
// (txt.text): searchPresentTexts, or at a cut searchAsOfTexts. texts, like legsSource, is always
// this package's own text, never a request's.
//
// shown is empty for every statement of the present, and the page is the CTE `page`. At a cut it
// is searchAsOfShown: the ranked page is then searchAsOfRankedPage, and shown, which this text
// follows with nothing but the select, defines `page` over it, with the columns a hit only shows
// read for the page's own rows. An empty shown adds nothing to the text.
func searchPageAndTailReading(legsSource, texts, shown string, seen int) string {
	visibleBlock := refs.VisibleEnd(searchBlockKinds, `case r.kind when 'document' then 'block' else r.kind || '_block' end`,
		`case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`,
		true, searchParam(seen))
	page := "page"
	if shown != "" {
		page = searchAsOfRankedPage
	}
	return fmt.Sprintf(`%[4]s as (
  select l.*, f.score, f.own_lead
    from %[1]s l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)%[5]s
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.artifact_slug, p.artifact_name, p.artifact_is_primary, p.id, p.block_id, p.hit_block_id, p.score::float8,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[10]s, p.capped
  from (
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text as owner_artifact_id, r.owner_name,
       ar.slug as artifact_slug, ar.name as artifact_name, coalesce(ar.is_primary, false) as artifact_is_primary,
       r.id, r.block_id, hit.block_id as hit_block_id, r.score,
       %[6]s, t.capped,
       r.own_lead, r.updated_at
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
%[2]s  -- The window of the text the headline is cut from: the %[9]d characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, %[9]d)) as text,
           source_start.window_start
  ) src on true
%[8]s
%[7]s  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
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
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
  ) p
 -- The page's own order, carried here: the outer select joins nothing, but SQL promises the order
 -- of a subquery to no reader of it.
 order by p.score desc, case when p.own_lead then p.id end, p.updated_at desc, p.id
`, legsSource, texts, visibleBlock, page, shown, searchHeadlineSelectSQL, searchSentinelLateralSQL, searchOriginLateral(seen), pmdoc.SearchWindowChars, searchPartsSelectSQL)
}

// searchQueryBody scores every kind of content on one list, so a page holds the query's best matches
// whatever kind they are: kinds unions the five kinds' matches (searchKeywordLegs) with no
// per-kind limit or order of its own; one window over it, partitioned by kind, orders each
// kind's matches by own, then ts_rank_cd, then recency, then id, and numbers them (pos), and the
// same partition's count(*), taken before any cut, is that kind's every match (matches).
// Filtering to pos <= $7 (contracts.SearchKindDepth) then keeps each kind's best $7 as legs,
// which is how deep a kind is read and no longer where it is ranked: fused (searchFusedSQL)
// scores what survives by each row's own rank, and the page orders by that score, then the key of
// an issue the query named (own_lead, which orders nothing else), then recency, then id, which
// makes the order total, so consecutive offsets cover the reachable rows once
// while the corpus holds still. A kind's one weak match therefore no longer outranks the second
// of fifty strong ones in another kind, and no kind leads a tie by being named first. An issue
// the query names by key leads the page (searchOwnKeyLead), since ts_rank_cd scores its own key
// no higher than the title of another issue citing it. legs and fused carry no row's text, so
// the union, the window and the fused score cost nothing per kind's full body; only the page's
// own rows pay for one lateral fetch of their text and, after that, a snippet. totals is joined
// outside the page, so a page past the end still answers how many rows the query matches. A search
// at a cut runs this body over its own legs (search_as_of.go); the related-item check runs its
// part after kinds (searchRankedBody) over its own q, legs and kinds CTE (relatedKeywordText). A
// search of the present runs searchBM25QueryBody.
//
// Parameters of a search's form of it: $1 q, $2 project (empty for every project), $3 limit,
// $4 firstTerm, $5 headlineOptions, $6 offset, $7 contracts.SearchKindDepth, $8 searchFusionK,
// then searchQOpener's own four from $9: $9 the issues the query names by key, $10 status,
// $11 author, $12 updated_since (searchQueryArguments), $13 the acting credential
// (refs.VisibilityArg), $14 the caller's viewer, and searchOriginLateral's two: $15 whether the
// search reads display trees and $16 its cut. Over several projects $2 is their list
// (searchProjectScope); the Until forms bind updated_to at $13, the credential at $14,
// the viewer at $15 and the origin parameters at $16 and $17.

// searchSeenParam and searchMeaningSeenParam are where each of search's own two queries binds
// the acting credential: after every parameter the query already had, the opener's own four
// included. An Until form's opener binds a fifth, the date window's end, and the credential comes
// after it (searchSeenParamUntil, searchMeaningSeenParamUntil). The viewer follows the credential,
// then searchOriginLateral's two parameters. The related-item check numbers its own
// (related_statements.go).
const (
	searchSeenParam             = 13
	searchSeenParamUntil        = searchSeenParam + 1
	searchMeaningSeenParam      = 16
	searchMeaningSeenParamUntil = searchMeaningSeenParam + 1
)

// searchQOpener opens search's statements with the query's tsquery (websearch_to_tsquery of the
// query as searchWebsearchText gives it), first term, own keys, filters, the caller's viewer and
// the project it names. base is the first of its four parameters. Meaning statements inline q so a
// custom plan can fold inactive filters before costing vector walks.
func searchQOpener(base int, inline bool) string {
	return searchQOpenerIn(base, searchSince, inline, searchOneProject)
}

// searchQOpenerIn also binds the date window's end under searchUntil, and names $2 as the scope
// projects reads it (searchProjectScope.parameter). Every arm reads $2 itself
// (searchProjectScope.of), and none reads q's column, which is there so the statement gives $2 its
// type where no arm reads it: in a statement of the present whose kinds run no named-key issue arm,
// since its capped count is a statement of its own (searchBM25Totals).
func searchQOpenerIn(base int, window searchWindow, inline bool, projects searchProjectScope) string {
	until, viewer := "", base+5
	if window == searchUntil {
		until = fmt.Sprintf(",\n         $%d::timestamptz as updated_to", base+4)
		viewer++
	}
	materialization := ""
	if inline {
		materialization = "not materialized "
	}
	return fmt.Sprintf(`
with q as %[6]s(select websearch_to_tsquery('english', %[8]s) as tsq,
         $4::text as term, $%[1]d::text[] as own_keys,
         $%[2]d::text as status_filter, $%[3]d::text as author_filter, $%[4]d::timestamptz as updated_since%[5]s,
         $%[7]d::jsonb as viewer, %[9]s as projects),
`, base, base+1, base+2, base+3, until, materialization, viewer, searchWebsearchText, projects.parameter())
}

// searchViewer is the caller's viewer as an arm reads it: q's own column, read once for the
// statement (an InitPlan), so an arm whose from list holds no q, a meaning arm's walk of an index
// among them, binds it as an arm that joins q does.
const searchViewer = `(select q.viewer from q)`

// searchReadable passes a row of the project the expression project names when the caller may
// read that project now (access.ProjectClause over searchViewer), and no row of no project: it is
// the test of an arm whose rows each belong to a project - an issue, a document of a project, a
// message on an issue. Candidate arms bind it, searchOwnedReadable or searchLabelReadable before
// their limit. A search of the present binds its own viewer's form of searchReadable and
// searchOwnedReadable (ofReadableBy and ofOwnedReadableBy, in searchBM25OwnerFilter) in two
// places: in every scan of its BM25 read, and in its capped count (searchBM25Filters in
// searchBM25Counted). So unreadable rows take no place in a limit, count or rank. Each is written
// in the form searchPlanNeutral gives it.
func searchReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(project, searchViewer))
}

// searchJoinedReadable is searchReadable for a meaning arm whose from list holds the window row
// `e` (embeddings) and q, written so the planner tests it on the arm's joined row: the viewer is
// read off the joined q (q.viewer), and the project through `e`, the window, which is never null
// (`case when e.id is not null then project end` is project). A test that names the window, the
// owner and q is placed on the join that brings the last of them in, the top of the arm's join
// tree, where it costs the same rows whichever way each join below it is made. On the owner's
// scan, which is where a test of the owner's column alone is placed, it is a cost every issue the
// arm could hash pays, which can tilt the message arm's issue join from a hash of issues to a probe
// of issues_pkey per window, or move its embeddings read from embeddings_kind_project to the
// whole table (TestTheProjectAccessTestsKeepEachStatementsPlan).
func searchJoinedReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer"))
}

// searchJoinedReadableOrNone is searchJoinedReadable for an arm whose rows can belong to no
// project: a row of a project passes where the caller may read it, and a row of no project passes
// here, for its owner rule to test above the arm's limit (searchMeaningAskOwnerRule).
func searchJoinedReadableOrNone(project string) string {
	return searchPlanNeutral(`(` + project + ` is null or ` +
		access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer") + `)`)
}

// searchPlanNeutral writes test, an access test that is true or false and never null, as a null
// test of the same value: true where test is true, false where it is false. The planner prices a
// null test of an expression it holds no statistics of as passing nearly every row
// (DEFAULT_NOT_UNK_SEL, 0.995), where it prices the test as written - a coalesce, a case - as
// passing half (boolvarsel's default, 0.5). At half, each arm the test sits in is priced as reading
// twice the rows to fill its limit, and the planner can trade the owner reads by primary key for
// whole reads of issues, artifacts and embeddings. Nearly every row is what the test passes for
// every reader of a deployment whose projects are public; a reader the test holds to fewer
// projects reads further into the same plan.
func searchPlanNeutral(test string) string {
	return searchAccessTestMarker + `(nullif(` + test + `, false) is not null)`
}

// searchAccessTestMarker opens each access test searchPlanNeutral writes, so a reader of a
// statement finds every one of them: TestTheProjectAccessTestsKeepEachStatementsPlan reads each
// statement's plan beside the plan of the same statement with each of them made true.
const searchAccessTestMarker = "/* access test */ "

// searchOwnedReadable is searchReadable for a comment's or an ask's row, which can belong to no
// project: the row's owner rule (access.OwnedRowClause, ItemOwnerClause's rule over the owner the
// arm has joined) for the caller's viewer. project is the row's project, its issue's or its
// document's, and session the session of the conversation file a row of no project sits on (the
// joined document's session_id): a row of a project passes where the caller may read that project,
// and a row of none where the caller may read that conversation - its own session, and the
// readers the session and content rules admit (access.PartyClause) - whatever other project is
// private. The party rule is read for a row of no project alone, through functions each such row
// calls and one read of the session fill's marker per statement.
func searchOwnedReadable(project, session string) string {
	return searchPlanNeutral(access.OwnedRowClause(project, session, searchViewer))
}

// searchLabelReadable tests a window's project label. When unlabelledPasses is true, an
// unlabelled window passes for its owner to be checked above the walk's limit; otherwise only
// labelled windows of readable projects pass. The latter form keeps its null test outside
// searchPlanNeutral so the planner can use the label to narrow the walk. Present search statements
// exclude the comment meaning arm (searchMeaningUnindexedKinds).
func searchLabelReadable(label string, unlabelledPasses bool) string {
	if unlabelledPasses {
		return searchPlanNeutral(`(` + label + ` is null or ` + access.ProjectClause(label, searchViewer) + `)`)
	}
	return `(` + label + ` is not null and ` + searchPlanNeutral(access.ProjectClause(label, searchViewer)) + `)`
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
// seen is the parameter the acting credential is bound at. This is the one choke point both
// bodies pass through, and the related-item check's two shapes of each with them, so binding
// the registry's predicate here (refs.VisibleEnd, over the arms' own kind and id) reaches
// every keyword arm at once; a meaning arm binds its own besides, because its candidate CTE
// cuts to its limit before this filter ever sees a row. A search row's kind is the reader's
// word for it, and `document` is the node kind `artifact`. A row is an issue, a document, an ask,
// a comment or a message (searchRowKinds), none of them a standing kind, so the predicate binds no
// staleness test (refs.NodeKinds).
//
// The arms are a union whose first select names every column, so the derived table the filter
// reads carries those names on to ranked below unchanged.
func searchKindsCTE(arms, exclude string, seen int) string {
	return searchKindsCTEOver(arms, exclude, refs.VisibleEnd(searchRowKinds, searchRowKindSQL, `arms.id::text`, false, searchParam(seen)))
}

// searchRowKindSQL is the node kind of an arms row: its kind, with `document` read as `artifact`.
const searchRowKindSQL = `case arms.kind when 'document' then 'artifact' else arms.kind end`

// searchKindsCTEOver is searchKindsCTE with visible, the predicate over an arms row that the
// acting person may see it.
func searchKindsCTEOver(arms, exclude, visible string) string {
	if exclude != "" {
		visible = `not (` + exclude + `) and ` + visible
	}
	return `kinds as (select * from (` + arms + `
) arms where ` + visible + `
),
`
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

// searchMeaningUnindexedKinds are the kinds whose windows have no vector index of their own: a
// document's (document_block) and a comment's (comment_block). The issue, ask and message arms
// each have an HNSW index of their own kind's vectors alone to walk (migrations 20261206023335 to
// 20261206023337). A document or comment arm either reads every vector of its kind, each an
// out-of-line vector(1536), or walks embeddings_cosine, which holds every kind's vectors, under
// a kind filter, and on a corpus of production's size either read alone outlasts the statement's
// bound (SearchStatementBound). So every meaning statement of the present, search's in each
// project scope and the related-item check's, leaves those two arms out
// (buildSearchMeaningBody), and finds documents and comments by their keyword arms alone until
// those kinds have an index of their own: a document or comment that shares no word with the
// query is not found at the present. Each document and comment its kind's keyword arm keeps takes
// the meaning of its own windows instead, read through embeddings_window_owner within a window
// budget of each kind (searchOwnWindowLegs). So a search of the present whose kinds are those
// alone still runs a meaning statement, which reads the query's vector, the floor and the
// embedder's identity in those windows alone; since it runs no meaning arm, runSearch gives it a
// meaning slot only if one is free, and with none answers it by its keyword statement, unmarked
// and with no embedding call, as the search with keywords_only answers (searchKinds.hasMeaningArm),
// where any other interactive search waits in line for a slot (meaningSlots.waitInteractive). A
// search at a cut leaves both arms out too (searchAsOfMeaningBody) and has no own-window legs, so
// it finds and ranks documents and comments by their words alone; a search at a cut whose kinds
// are those alone runs its keyword statement, with no slot and no embedding call (runSearch). An
// index of their own for those two kinds, a binary HNSW graph of each kind's vectors alone,
// removes every use of this set at once: the masks in buildSearchMeaningBody and
// searchAsOfMeaningBody, the own-window legs that stand in for the present's arms, and the keyword
// answer a set with no other arm takes at a cut or when every slot is held. Restoring the arms at
// the present alone would give a keyword-matched document or comment two meaning rows, its arm's
// and its own windows', and count its meaning twice.
const searchMeaningUnindexedKinds = searchKinds(1<<searchDocumentKind | 1<<searchCommentKind)

// hasMeaningArm reports whether a meaning statement over this set runs a meaning arm, at the
// present or at a cut: whether it ranks a kind outside searchMeaningUnindexedKinds.
func (k searchKinds) hasMeaningArm() bool {
	return k|searchMeaningUnindexedKinds != searchNoKind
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

// searchStatements is one set's statements: the keyword statement of the present
// (searchKinds.statements, searchBM25QueryBody) and each of the three meaning statements of the
// present (searchBM25MeaningPage), every one of them over that set's kinds alone, and beside them
// the forms /api/v2's search runs over the same kinds: over several projects (the keyword
// statement of the present over several projects and the meaning shapes of several projects) and
// naming the date window's end (the Until forms,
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
	// bm25Read and its several and Until forms are the bm25 read each statement of the present
	// takes its keyword candidates from (searchBM25ReadSQL), run before it in its transaction, one
	// of each for each path a read takes (searchBM25Path).
	bm25Read             [searchBM25Paths]string
	bm25ReadSeveral      [searchBM25Paths]string
	bm25ReadUntil        [searchBM25Paths]string
	bm25ReadSeveralUntil [searchBM25Paths]string
	// bm25ReadNames says whether the reads of each path bind the optional name-query argument
	// (searchBM25ReadSQL's names), one flag a path: the wide read scans a kind whose own index is
	// missing and the narrow read does not, so one search's two paths can differ.
	bm25ReadNames [searchBM25Paths]bool
	// bm25Capped and its several and Until forms are the bm25 read in its capped form
	// (searchBM25CappedReadSQL), which takes no path; bm25CappedNames says they bind the name
	// query, and bm25CappedSliced the slice their scans read.
	bm25Capped             string
	bm25CappedSeveral      string
	bm25CappedUntil        string
	bm25CappedSeveralUntil string
	bm25CappedNames        bool
	bm25CappedSliced       bool
	// bm25Count and its several and Until forms are the capped count a statement of the present
	// binds the answer of (searchBM25CountSQL), run after the read in its transaction
	// (countBM25), and "" where the count's GIN index is missing and the statement counts inside
	// itself (searchBM25MatchCount). The count reads the GIN index whatever path the read took, so it
	// has one form a scope and window.
	bm25Count             string
	bm25CountSeveral      string
	bm25CountUntil        string
	bm25CountSeveralUntil string
	// bm25Own and its several and Until forms are the count of the read's own candidates a keyword
	// statement binds in place of the capped count after a complete read or the capped read
	// (searchBM25OwnCountSQL, countBM25), and "" where the count's GIN index is missing and the
	// keyword statement counts inside itself (searchBM25KeywordCount).
	bm25Own             string
	bm25OwnSeveral      string
	bm25OwnUntil        string
	bm25OwnSeveralUntil string
}

var searchStatementsByKinds [int(searchNoKind) + 1]searchStatements

// statements answers the texts this set runs, building them on the first ask. The set that
// leaves nothing out builds the keyword statement, the three meaning texts and their several and
// Until forms themselves: its exclusion is empty, and searchKindsCTE writes the arms as they
// stand for an empty one. Each binds the acting credential where its search binds it
// (searchSeenParam, searchMeaningSeenParam, and their Until forms), the words, the conditions and
// the bm25 read's answer after it (searchBM25ParamsFor, searchBM25StatementArguments), and takes its
// keyword candidates from the bm25 read (bm25Read and its forms, readBM25). A search at a cut runs
// statements of its own (search_as_of.go).
func (k searchKinds) statements() *searchStatements {
	pair := &searchStatementsByKinds[k]
	pair.once.Do(func() { pair.build(k, 0) })
	return pair
}

// searchStatementsAround holds the statements for each set of kinds and missing indexes,
// built on first use and retained for the process lifetime.
var searchStatementsAround sync.Map

// searchStatementsAroundKey is the key of searchStatementsAround: the set of kinds left out and
// the set of search indexes missing.
type searchStatementsAroundKey struct {
	kinds   searchKinds
	missing store.SearchIndexSet
}

// statementsAround answers the texts this set runs while the search indexes missing are not
// built: its statements (statements) where every one is, and otherwise the ones that read none of
// the missing indexes (searchBM25ReadSQL, searchBM25Totals), built on the first ask and kept in
// searchStatementsAround.
func (k searchKinds) statementsAround(missing store.SearchIndexSet) *searchStatements {
	if missing == 0 {
		return k.statements()
	}
	key := searchStatementsAroundKey{kinds: k, missing: missing}
	if built, ok := searchStatementsAround.Load(key); ok {
		return built.(*searchStatements)
	}
	built := &searchStatements{}
	built.build(k, missing)
	kept, _ := searchStatementsAround.LoadOrStore(key, built)
	return kept.(*searchStatements)
}

// statements answers the texts this search runs: its kinds' statements, read around the search
// indexes it found missing (searchKinds.statementsAround).
func (p searchParameters) statements() *searchStatements {
	return p.kinds.statementsAround(p.missingIndexes)
}

// build writes every statement of the set k, read around the search indexes missing.
func (pair *searchStatements) build(k searchKinds, missing store.SearchIndexSet) {
	exclude := k.exclusion()
	k = k.candidateKinds()
	keyword := func(projects searchProjectScope, window searchWindow, seen int) string {
		return searchQOpenerIn(9, window, false, projects) +
			searchBM25QueryBody(projects, window, k, exclude, searchBM25ParamsFor(9, seen, window), missing)
	}
	pair.keyword = keyword(searchOneProject, searchSince, searchSeenParam)
	pair.keywordSeveral = keyword(searchSeveralProjects, searchSince, searchSeenParam)
	pair.keywordUntil = keyword(searchOneProject, searchUntil, searchSeenParamUntil)
	pair.keywordSeveralUntil = keyword(searchSeveralProjects, searchUntil, searchSeenParamUntil)
	for path := range searchBM25Paths {
		pair.bm25Read[path], pair.bm25ReadNames[path] = searchBM25ReadSQL(searchOneProject, searchSince, k, missing, path, searchBM25ProductionDepths)
		pair.bm25ReadSeveral[path], _ = searchBM25ReadSQL(searchSeveralProjects, searchSince, k, missing, path, searchBM25ProductionDepths)
		pair.bm25ReadUntil[path], _ = searchBM25ReadSQL(searchOneProject, searchUntil, k, missing, path, searchBM25ProductionDepths)
		pair.bm25ReadSeveralUntil[path], _ = searchBM25ReadSQL(searchSeveralProjects, searchUntil, k, missing, path, searchBM25ProductionDepths)
	}
	pair.bm25Capped, pair.bm25CappedNames, pair.bm25CappedSliced = searchBM25CappedReadSQL(searchOneProject, searchSince, k, missing)
	pair.bm25CappedSeveral, _, _ = searchBM25CappedReadSQL(searchSeveralProjects, searchSince, k, missing)
	pair.bm25CappedUntil, _, _ = searchBM25CappedReadSQL(searchOneProject, searchUntil, k, missing)
	pair.bm25CappedSeveralUntil, _, _ = searchBM25CappedReadSQL(searchSeveralProjects, searchUntil, k, missing)
	count := func(projects searchProjectScope, window searchWindow) (string, string) {
		if missing.Has(searchBM25CountIndex) {
			return "", ""
		}
		p := searchBM25ReadParams(window)
		return searchBM25CountSQL(projects, k, p), searchBM25OwnCountSQL(projects, k, p)
	}
	pair.bm25Count, pair.bm25Own = count(searchOneProject, searchSince)
	pair.bm25CountSeveral, pair.bm25OwnSeveral = count(searchSeveralProjects, searchSince)
	pair.bm25CountUntil, pair.bm25OwnUntil = count(searchOneProject, searchUntil)
	pair.bm25CountSeveralUntil, pair.bm25OwnSeveralUntil = count(searchSeveralProjects, searchUntil)
	meaning := func(projects searchProjectScope, window searchWindow, seen int, scope meaningProjectScope) string {
		meaningKinds := k | searchMeaningUnindexedKinds
		return searchQOpenerIn(12, window, true, projects) + searchMeaningArms(seen, scope, window, meaningKinds, searchMeaningWalkOfThePresent) +
			searchBM25MeaningPage(projects, window, k, meaningKinds, exclude, searchBM25ParamsFor(12, seen, window), missing)
	}
	pair.meaningEvery = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningEveryProject)
	pair.meaningScoped = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningOneProject)
	pair.meaningJoined = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningOneProjectJoined)
	pair.meaningSeveral = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam, meaningSeveralProjects)
	pair.meaningSeveralJoined = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam, meaningSeveralProjectsJoined)
	pair.meaningJoinedUntil = meaning(searchOneProject, searchUntil, searchMeaningSeenParamUntil, meaningOneProjectJoined)
	pair.meaningSeveralJoinedUntil = meaning(searchSeveralProjects, searchUntil, searchMeaningSeenParamUntil, meaningSeveralProjectsJoined)
}

// searchParam is the placeholder of a numbered parameter, as the query bodies name theirs.
func searchParam(number int) string {
	return "$" + strconv.Itoa(number)
}

// searchRowKinds is the node kind of every row a search arm answers, as the graph addresses it:
// an issue, a document, an ask, a comment and a message, each of searchRowNodeKinds.
// searchBlockKinds is the node kind of every block a meaning hit can name: a document's block and
// each item kind's (refs.ItemKind.BlockKind).
var (
	searchRowNodeKinds = []string{"issue", "artifact", string(refs.ItemAsk), string(refs.ItemComment), string(refs.ItemMessage)}
	searchRowKinds     = refs.KindsOf(searchRowNodeKinds...)
	searchBlockKinds   = refs.KindsOf(refs.BlockNodeKind, refs.ItemAsk.BlockKind(), refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind())
)

// searchQueryBody is the weighted keyword statement after its q, over keywordLegs
// (searchKeywordLegs), fused (the
// "fused" CTE scoring what the legs matched, searchFusedSQL or relatedFusedSQL) and without or
// with an exclusion (searchKindsCTE): every CTE it reads q from and the page. seen is the
// parameter the acting credential is bound at, which every caller numbers after its own.
func searchQueryBody(keywordLegs, fused, exclude string, seen int) string {
	return searchQueryBodyReading(keywordLegs, fused, exclude, searchPresentTexts, "", seen, false)
}

// searchQueryBodyReading is searchQueryBody with the page's texts and shown
// (searchPageAndTailReading), whose total is marked as a lower bound where capped holds: the
// capped read's at a cut (searchAsOfCappedQuery), whose legs hold only the matches it read.
func searchQueryBodyReading(keywordLegs, fused, exclude, texts, shown string, seen int, capped bool) string {
	return searchRankedBody(searchKindsCTE(keywordLegs, exclude, seen), fused, texts, shown, seen, strconv.FormatBool(capped))
}

// searchRankedBody is searchQueryBodyReading after its kinds CTE, kinds, with capped the SQL of
// the totals row's capped column.
func searchRankedBody(kinds, fused, texts, shown string, seen int, capped string) string {
	return kinds + `ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + fused + `totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable,
         ` + capped + ` as capped
),
` + searchPageAndTailReading("legs", texts, shown, seen)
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
//   - statement_timeout: the server's own bound on a meaning query, searchStatementBound, and at a
//     cut the meaning share of searchCutBound (searchBoundsAtACut). The request's own context does reach the query -
//     runMeaningSearch and relatedMeaningSearch each pass it to tx.Query - but pgx cancels out of
//     band: a CancelRequest
//     is a new connection of its own, and under saturation, which is exactly when meaning searches
//     pile up, there is none to open, so the cancellation never arrives and a search whose caller
//     has gone keeps running. One measured 60-minute step of a load test left 219
//     backends on search's meaning statement, 5,049 seconds old on average, still running an hour after
//     the load had stopped, holding the connection pool full and 15 GiB of temporary files;
//     cancelling them by hand took that deployment from 221 active backends to 2 and released the
//     15 GiB. It holds the search's statements together where a search runs two in one
//     transaction - a search of the present runs the bm25 read and then the statement that ranks
//     its page, and the second runs under what the first left of the bound (searchStatementLeft) - and each
//     statement alone otherwise, and the transaction's own bound lies past it
//     (searchTransactionMargin). Either way the backend goes with the statement rather than an hour
//     after its caller left. A statement the bound ends is SQLSTATE 57014 (searchStatementEnded).
//     The search can return marked keyword results, and the related-item check reports its
//     timeout.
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
//     hnsw.max_scan_tuples (20,000) was what ended the walk. Near-duplicate vectors can exhaust
//     the graph before its limit (INFRA-988). The issue, ask and message arms reuse a short
//     per-kind walk when it covers all qualifying rows, or use an exact sort otherwise
//     (searchMeaningCandidates). The document and comment arms keep the shared index's approximate
//     reach. Relaxed rather than
//     strict: every arm re-ranks its rows by r (distinct on, then ranked), so nothing downstream
//     reads the index's order.
//   - plan_cache_mode: custom plans keep the bound project and filters visible to
//     costing after a pooled statement is cached. A generic plan can replace an
//     ordered HNSW walk with a project scan and sort from its sixth execution.
//
// A meaning search opens its transaction through beginMeaningRead, which adds what
// searchParameters.readScan says; a related-item check opens its own through beginMeaningScan.
var searchMeaningScan = []string{
	searchClientConnectionCheck,
	`set local hnsw.ef_search = 400`,
	`set local hnsw.iterative_scan = relaxed_order`,
	`set local plan_cache_mode = force_custom_plan`,
}

// searchMeaningWalkScan is what a meaning transaction of the present sets after searchMeaningScan,
// for the walks of its statement (searchMeaningWalkWindows), which beginMeaningRead alone gives it:
// a related-item check and a search at a cut walk deeper and keep searchMeaningScan's.
//   - hnsw.ef_search, searchMeaningWalkSearch: the walk's first list of candidates, which the
//     iterative scan grows past while the arm's limit wants rows. searchMeaningScan's 400 is a
//     first list twice as deep as either walk: on the recipe's fixture cold, the issue walk of
//     100 read 1,485 pages under it and 870 under 100, with the page's first ten hits unchanged;
//     pgvector's default of 40 read about as little and lost one of them for one vector in ten.
//   - hnsw.max_scan_tuples, searchMeaningWalkTuples: the most index tuples one walk visits before
//     it ends short, which is what a walk costs a reader whose filters most of the nearest windows
//     fail, a search of a small project or a person in few projects: on production's corpus such
//     a reader's rows are rarer than on any fixture, so the walk reaches this bound and reads about
//     a page for each tuple it visits cold, where pgvector's default of 20,000 lets it read
//     thousands of pages more. On the recipe's fixture cold, 1,000 kept the first ten and the
//     first fifty hits of a walk of searchWindowCandidates windows at the median of 25 query
//     vectors for each of five readers, and at least nine of the first ten at the 10th
//     percentile; 500 lost some (at the 10th percentile 5 to 7 of the first ten); 2,000 kept them
//     too and filled one page of 25 that 1,000 left 13 rows short for the two narrowest readers,
//     for 2,454 more pages (1.7 s) in a search of the smallest project.
var searchMeaningWalkScan = []string{
	`set local hnsw.ef_search = ` + strconv.Itoa(searchMeaningWalkSearch),
	`set local hnsw.max_scan_tuples = ` + strconv.Itoa(searchMeaningWalkTuples),
}

const (
	searchMeaningWalkSearch = 100
	searchMeaningWalkTuples = 1000
)

// searchKeywordScan is what the keyword statement's transaction sets before it runs
// (beginKeywordRead, with what searchParameters.readScan adds), after the same bound: the same
// connection check as searchMeaningScan, for the same reasons, and neither index setting, since
// the keyword statement of the present (searchKinds.statements, searchBM25QueryBody) reads no
// vector. The keyword statement serves the bar's keystroke request (keywords_only) and every
// search whose query embedding could not be had, so a deployment under load runs it as often as
// the meaning ones.
var searchKeywordScan = []string{
	searchClientConnectionCheck,
}

// SearchStatementBound is the bound on a search's statements, 4.5 s, as every deployment runs it:
// a search of the present's bm25 read and the statement after it share it (readBM25), and the
// transaction they run in ends within it and searchTransactionMargin, under the 5 s within which
// the server ends each of its transactions. Cold, on production's corpus, a search by meaning
// reads more pages than fit in it (docs/site/src/content/docs/dispatch/server/search.md), and answers 503
// SEARCH_TIMEOUT at it rather than hold its transaction and its connection open for seconds more.
// cmd/dispatch refuses a DISPATCH_SEARCH_HEDGE_AFTER that does not start the hedge inside it
// (Deps.SearchHedgeAfter).
const SearchStatementBound = 4500 * time.Millisecond

// searchStatementBound is the bound of each regular search statement on a server that sets no
// bound of its own (server.searchBound), read where no server is at hand.
const searchStatementBound = SearchStatementBound

// statementBound is the bound each regular search statement runs under on s:
// searchStatementBound on every server the deployment builds, since register sets no searchBound,
// and whatever a test set on its own server otherwise (endSearchStatementsAt). A test's server
// that sets it splits it at a cut too (searchBoundsAtACut), and a hedged search of the present
// ends its keyword statement within it (runHedgedMeaningSearch).
func (s *server) statementBound() time.Duration {
	return cmp.Or(s.searchBound, searchStatementBound)
}

// searchKeywordBound is the bound on the keyword half of a search on a server that sets no bound
// of its own (server.searchKeywordHalf): the bm25 read (readBM25), and in a search answered by
// keywords the keyword statement after it, which run within it together (runKeywordSearch). A
// search's statements hold its transaction open, and the server keeps each of its transactions
// within 5 s: on a cache a boot left cold, the bm25 read of a common word reads thousands of
// pages, a few milliseconds each on a cloud disk. 4.5 s leaves the rest of the 5 s to the
// transaction's settings and the reading of its rows (searchTransactionMargin). It is the whole of
// searchStatementBound, so on every server the deployment builds a search's bm25 read and the
// meaning statement after it share one bound, and a test's server can set the two apart
// (endSearchKeywordHalfAt). A search whose keyword half its bound ends answers as for any
// statement its bound ended: 503 SEARCH_TIMEOUT naming this bound, or the keyword fallback of a
// meaning search.
const searchKeywordBound = 4500 * time.Millisecond

// keywordBound is the bound on the keyword half of a search on s: searchKeywordBound on every
// server the deployment builds, since register sets no searchKeywordHalf, and whatever a test set
// on its own server otherwise (endSearchKeywordHalfAt).
func (s *server) keywordBound() time.Duration {
	return cmp.Or(s.searchKeywordHalf, searchKeywordBound)
}

// searchBM25ExactBound is the bound on the exact pass of a search by keywords that names no
// project, or several, its exact bm25 read and the statement after it in one transaction
// (runKeywordSearch), on a server that sets no bound of its own (server.searchExactRead). With its
// pages in memory 53 of the recipe's fixture's 57 searches that write no phrase finished that pass
// within it, and every one that names no project, the most common word's at 0.7 to 1.0 s, so a
// search whose read is in memory answers the exact read's hits, as it did with no such bound.
// With every cache emptied none of them fit it, and a reader few matches pass or a phrase took 30
// s and more, past any bound under the 5 s the server keeps each transaction to; there the search
// reads the capped form in a transaction of its own after this one (readCappedBM25), with the
// whole of its bound, so the search answers within this bound and that one's.
const searchBM25ExactBound = 3 * time.Second

// searchBM25ScopedExactBound is searchBM25ExactBound for a search that names one project. Its
// exact read reads every match of each word in score order until its kinds' depths pass the
// project, and in the fixture's largest project the most common word, `fab`, and `vyort` took 3.2
// and 3.4 s with their pages in memory, past 3 s, where the capped page kept 0 and 9 of the exact
// page's first ten. So such a search keeps its exact pass for the whole keyword half's bound
// (searchKeywordBound), its transaction within the 5 s the server keeps each to, and the capped
// pass after it keeps its own.
const searchBM25ScopedExactBound = searchKeywordBound

// exactReadBound is the bound on the exact pass of parameters' search by keywords on s:
// searchBM25ScopedExactBound for a search of the present that names one project,
// searchBM25ExactBound for any other search of the present, and the keyword half's whole bound
// (searchKeywordBound) for a search at a cut, whose exact statement reads no bm25 index, on every
// server the deployment builds, since register sets no searchExactRead, and whatever a test set on
// its own server otherwise.
func (s *server) exactReadBound(parameters searchParameters) time.Duration {
	if s.searchExactRead != 0 {
		return s.searchExactRead
	}
	if parameters.versions != nil {
		return searchKeywordBound
	}
	if parameters.namesOneProject() {
		return searchBM25ScopedExactBound
	}
	return searchBM25ExactBound
}

// The fallback of a search of the present uses a short budget so a slow meaning search cannot
// consume two full allowances. A search at a cut keeps a budget of its own instead
// (searchKeywordBudgetAtACut), and a hedged search of the present runs its keyword statement
// beside the meaning statement rather than after it (runHedgedMeaningSearch).
const searchTimeoutFallbackBudget = time.Second

// searchKeywordBudgetAtACut is the part of a search at a cut's whole bound (searchCutBound) that
// it keeps for the keyword statement at the cut (searchAsOfQuery), which its meaning timeout falls
// back to in a transaction of its own: the keyword half's bound (searchKeywordBound).
//
// The keyword statement at a cut reads the keyword table of past text, and on production's data
// it takes seconds (2.9 s for a search of one project at a cut, limit 50), where the present's
// takes milliseconds, so the present's fallback of 1 s cannot hold it.
//
// A test that shortens the bound on its own server can give that server a budget of its own
// beside it (server.searchCutKeywordBudget, splitSearchStatementsAtACut).
const searchKeywordBudgetAtACut = searchKeywordBound

// searchCutBound is the whole bound a search at a cut splits on a server that sets no bound of its
// own: its meaning statement's, the statement bound, and the keyword statement's its timeout falls
// back to (searchKeywordBudgetAtACut), 9 s together. The two run one after the other, each in a
// transaction of its own that ends within 5 s, so a search at a cut whose meaning statement runs
// out answers its keyword hits, marked, within 9 s.
const searchCutBound = SearchStatementBound + searchKeywordBudgetAtACut

// searchBoundsAtACut splits s's whole bound at a cut (server.cutStatementBound, or the bound of a
// test's server, server.searchBound, or searchCutBound where neither is set) between its meaning
// statement and the keyword statement its timeout falls back to. The keyword statement keeps s's
// budget at a cut, searchKeywordBudgetAtACut unless a test set its own
// (server.searchCutKeywordBudget), and the meaning statement has the rest, so the two statements
// together stay within the bound. A bound no longer than the keyword budget, which only a test
// sets, is split in half so both statements keep a share.
func (s *server) searchBoundsAtACut() (meaning, keyword time.Duration) {
	bound := cmp.Or(s.cutStatementBound, s.searchBound, searchCutBound)
	keyword = cmp.Or(s.searchCutKeywordBudget, searchKeywordBudgetAtACut)
	if keyword >= bound {
		keyword = bound / 2
	}
	return bound - keyword, keyword
}

// searchBounds is the bound of a search's meaning statement on s and the budget of the keyword
// statement its timeout falls back to: at a cut those of searchBoundsAtACut, and at the present
// the regular bound and the server's fallback allowance (searchFallbackAllowance).
func (s *server) searchBounds(ctx context.Context) (meaning, fallback time.Duration) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.searchBoundsAtACut()
	}
	return s.statementBound(), s.searchFallbackAllowance()
}

// searchFallbackAllowance is the budget the keyword fallback after a meaning timeout of a search
// of the present runs under: searchTimeoutFallbackBudget on every server the deployment builds,
// since register sets no searchFallbackBudget, and whatever a test set otherwise. A search at a
// cut keeps its own budget instead (searchBoundsAtACut).
func (s *server) searchFallbackAllowance() time.Duration {
	return cmp.Or(s.searchFallbackBudget, searchTimeoutFallbackBudget)
}

const searchClientConnectionCheckInterval = time.Second

// searchClientConnectionCheck is the connection check both scans set (searchMeaningScan says
// what it is for).
var searchClientConnectionCheck = `set local client_connection_check_interval = '` + searchClientConnectionCheckInterval.String() + `'`

// searchStatementEnded reports whether err is Postgres ending a search statement itself - a
// meaning statement, or the keyword one - rather than answering it: SQLSTATE 57014,
// query_canceled, which is what searchStatementBound raises when a query outlasts it, what a
// meaning walk raises at its gate (searchMeaningWalkCalls), and what an operator's
// pg_cancel_backend raises too. A caller's own context ending is not this error - pgx answers that
// with the context's error - so a caller that tells a timeout from a failure has to read the error
// as well as its context (relatedMeaningStage, searchFailed).
func searchStatementEnded(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

// errSearchTimedOut is what runSearch answers, wrapped around Postgres's own error, when Postgres
// ended a search's keyword or meaning statement at its bound (endedSearchStatement) while the
// caller still waited for it: the search did not finish, so its result is unknown, and a later
// search may answer. The handler answers it 503 SEARCH_TIMEOUT.
var errSearchTimedOut = errors.New("the search statement ran past its statement_timeout")

// searchTimeoutMessage is the message of a search's 503 SEARCH_TIMEOUT, given the bound of the
// statement that ran out. It says the result is unknown, since a reader who took it for an empty
// result would conclude that nothing matches, when the search never finished to say so. It asks
// for no retry, since a refusal that tells every caller to try again multiplies the load that
// caused it; the one hint it gives is what a caller can change.
const searchTimeoutMessage = "the search did not finish within its %s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound"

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
// search statement that ran under bound, and err as it came otherwise, a bound already on it
// included: the statement that ran out named its own.
func searchEndedAt(err error, bound time.Duration) error {
	var ended *endedSearchStatement
	if !searchStatementEnded(err) || errors.As(err, &ended) {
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
	switch store.ReadCancellation(ctx, err) {
	case store.TimedOut:
		return fmt.Errorf("dispatch search: %w: %w", errSearchTimedOut, err)
	case store.CallerLeft:
		return fmt.Errorf("dispatch search: %w: %w", ctx.Err(), err)
	default:
		return err
	}
}

// searchTransactionMargin is how far a search transaction's transaction_timeout lies past the
// bound on its statements (searchScanSettings), and how far the context its statements run on
// ends past that (beginSearchScan). Postgres ends a statement at its own bound first, which
// answers SQLSTATE 57014 on a connection that stays whole, so the search answers 503
// SEARCH_TIMEOUT (searchFailed) or runs its fallback; each long statement's bound ends at the end
// of the transaction's, however late the statement started (searchStatementLeft), so the margin
// holds only the error's way back to the client and the rollback. The transaction's bound, which
// ends the session (SQLSTATE 25P04), ends one whose client stopped between its statements, and the
// context ends a transaction whose server stopped answering. At production's 4.5 s statement
// bound the transaction ends within 4.75 s, under the 5 s within which the server ends each of its
// transactions.
const searchTransactionMargin = 250 * time.Millisecond

// searchRead is the work of a search transaction (beginSearchScan): its statements on tx, run on
// ctx, each of them ending by deadline, the end of the bound counted from the transaction's begin
// on this process's clock, which a wait in the transaction reads (queryEmbedding.collect) and by
// which a read that deepens leaves the statement after it its share (deepenBM25Read,
// readAsOfWindows). A long statement reads the same end on Postgres's clock (searchStatementLeft).
type searchRead func(ctx context.Context, tx pgx.Tx, deadline time.Time) error

// beginMeaningScan runs read in a related-item check's bounded meaning transaction:
// searchMeaningScan alone, since a check runs no BM25 read and holds no count. A search runs its
// own through beginMeaningRead.
func (s *server) beginMeaningScan(ctx context.Context, read searchRead) error {
	bound, _ := s.searchBounds(ctx)
	return s.beginSearchScan(ctx, searchMeaningScan, bound, read)
}

// beginKeywordRead runs read in the transaction of a search by keywords (runKeywordPass), and
// beginMeaningRead in the meaning statement's (runMeaningSearch), under bound, with the settings
// searchReadScan adds to scan; a meaning transaction of the present also bounds its walks
// (searchMeaningWalkScan).
func (s *server) beginKeywordRead(ctx context.Context, parameters searchParameters, bound time.Duration, read searchRead) error {
	return s.beginSearchScan(ctx, s.searchReadScan(parameters, searchKeywordScan, bound), bound, read)
}

func (s *server) beginMeaningRead(ctx context.Context, parameters searchParameters, bound time.Duration, read searchRead) error {
	scan := searchMeaningScan
	if parameters.versions == nil {
		scan = append(slices.Clip(scan), searchMeaningWalkScan...)
	}
	return s.beginSearchScan(ctx, s.searchReadScan(parameters, scan, bound), bound, read)
}

// searchReadScan is what searchParameters.readScan adds to scan and, for a search of the present
// whose bound is longer than the keyword half's (keywordBound), as a test's server can make a
// meaning search's, that bound last (searchBM25ReadBound), which holds every statement up to and
// including the bm25 read. readBM25 then bounds the rest of the transaction by what the read left
// of bound.
func (s *server) searchReadScan(parameters searchParameters, scan []string, bound time.Duration) []string {
	scan = parameters.readScan(scan)
	if parameters.versions == nil && bound > s.keywordBound() {
		scan = append(scan, s.searchBM25ReadBound())
	}
	return scan
}

// readScan is scan with what a search adds to it. A search of the present adds the BM25 read's
// plan settings (searchBM25ReadPlanSettings), which for an unfiltered, project-scoped meaning
// search also cover the fill-progress read before the BM25 read. A search at a cut adds nothing:
// it runs no BM25 read and counts with a statement of its own.
func (p searchParameters) readScan(scan []string) []string {
	if p.versions != nil {
		return scan
	}
	return append(slices.Clip(scan), searchBM25ReadPlanSettings)
}

// countScan is what the capped count of a search of the present runs under (countBM25):
// searchCountWorkMem where the search names a project or several, else nothing, the server's
// default.
func (p searchParameters) countScan() []string {
	if !p.namesProjects() {
		return nil
	}
	return []string{searchCountWorkMem}
}

// searchCountWorkMemSize is the work_mem the capped count of a search of the present that names a
// project or several runs at (countBM25, which says why the count alone runs at it), so its bitmap
// of the GIN index (searchBM25CountSQL) of every project's rows that hold a word of the query stays
// exact: lossy, it makes the count test the words again on every row of each lossy block.
// The "Ranking and paging" section of docs/site/src/content/docs/dispatch/server/search.md holds
// the measurement, the choice of 16 MB, why a search of every project keeps the default and the
// memory it can take.
const searchCountWorkMemSize = "16MB"

// searchCountWorkMem and searchCountWorkMemReset set the count's work_mem and set it back (countBM25).
// Both are `set local`, so neither outlasts the transaction, even where the reset never runs.
const (
	searchCountWorkMem      = `set local work_mem = '` + searchCountWorkMemSize + `'`
	searchCountWorkMemReset = `set local work_mem to default`
)

// searchScanSettings puts the bounds before the other transaction settings: the statements'
// bound, then the transaction's, searchTransactionMargin past it, and the record of the end of
// the statements' bound (searchDeadlineSetting). transaction_timeout is set to 0 first: PostgreSQL
// leaves running the timer a session default armed at the begin when a positive value replaces it,
// and arms one anew only from 0.
func searchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+4)
	settings = append(settings, store.StatementTimeoutSetting(bound), `set local transaction_timeout = 0`,
		`set local transaction_timeout = `+strconv.FormatInt(store.StatementTimeout(bound+searchTransactionMargin).Milliseconds(), 10),
		searchDeadlineSetting(bound))
	return append(settings, scan...)
}

// searchDeadlineSetting is the setting that records in a search transaction the end of its
// statements' bound, bound past the transaction's begin on Postgres's clock (transaction_timestamp),
// in milliseconds since the epoch, local to the transaction, for the statement before each long
// statement to read (searchStatementLeft).
func searchDeadlineSetting(bound time.Duration) string {
	return `select set_config('` + searchDeadlineParameter + `', (extract(epoch from transaction_timestamp()) * 1000 + ` +
		strconv.FormatInt(bound.Milliseconds(), 10) + `)::text, true)`
}

const searchDeadlineParameter = "dispatch.search_deadline"

// searchStatementLeft sets statement_timeout to what is left until the end of the transaction's
// bound (searchDeadlineSetting), at least 1 ms, as Postgres's clock reads it as it runs.
// Postgres starts a statement's own timer as the statement starts, so a statement whose timeout
// was set a round trip and a description earlier ends that much past the transaction's bound,
// and a transaction_timeout searchTransactionMargin past the bound ends the session first. Run
// right before the statement, in its pipeline (queryWithin), it leaves no round trip and no
// description between, and the statement ends at the end of the bound however late it began.
// searchReadLeft is the same for a bm25 read, held as well to the bound in force as it starts, the
// keyword half's where the scan set it (searchReadScan); a statement_timeout of 0, none, holds it
// to nothing more.
const (
	searchStatementLeft = `select set_config('statement_timeout', greatest(1, ` + searchMillisecondsLeft + `)::bigint::text, true)`
	searchReadLeft      = `select set_config('statement_timeout', greatest(1, least(` + searchMillisecondsLeft +
		`, nullif(extract(epoch from current_setting('statement_timeout')::interval) * 1000, 0)))::bigint::text, true)`
	searchMillisecondsLeft = `ceil(current_setting('` + searchDeadlineParameter + `')::numeric - extract(epoch from clock_timestamp()) * 1000)`
)

// queryWithin runs statement on tx, a search transaction (beginSearchScan), right after left
// (searchStatementLeft or searchReadLeft), in one pipeline (store.Pipeline), and hands its rows to
// read. Before that pipeline pgx describes a statement its connection has not described, and the
// store a statement at a cut (store.Pipeline): the description parses the statement, which waits
// on any lock a table of it is held in that a read conflicts with. So left runs once on its own
// first, and the description ends within a round trip of the end of the bound: within the
// transaction_timeout, which began at least a round trip after the transaction did. A statement
// sent over the simple protocol (searchBM25ReadArguments) cannot follow left in a pipeline, which
// pgx sends in its connection's mode; it has no description, and Postgres parses it inside its
// own timer, so it follows left alone, that one round trip after it.
func queryWithin(ctx context.Context, tx pgx.Tx, left string, read func(pgx.Rows) error, statement string, arguments ...any) error {
	if _, err := tx.Exec(ctx, left); err != nil {
		return err
	}
	if len(arguments) > 0 && arguments[0] == pgx.QueryExecModeSimpleProtocol {
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if err := read(rows); err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	}
	batch := &pgx.Batch{}
	store.QueueExec(batch, "bound the statement to what is left of its transaction's bound", left)
	batch.Queue(statement, arguments...).Query(read)
	return store.Pipeline(ctx, tx, batch)
}

// beginSearchScan runs read in a read-only transaction with scan applied to it after the bounds
// (searchScanSettings), and answers read's error: `set local` holds every setting to this
// transaction, so a pooled connection carries none of them - the bounds included - back to the
// next request. The transaction is store.Pool.RunReadOnly's, which rolls it back, since no search
// statement writes, and runs it again from its begin on a new connection where a failover cuts it,
// at its begin or at any statement, so each run of read starts afresh and under bounds of its own.
// read runs on a context that ends searchTransactionMargin past the transaction's bound.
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
// statement after the first unbound (asof.Bind), so the settings go as one batch in one pipeline
// (store.Pipeline): a search at a cut runs under the bound its caller passes (searchBounds), and
// the same connection check as a search of the present, and pays one round trip for them, two on
// a connection that has not prepared them.
//
// A search of the present runs its bm25 read (readBM25 or readCappedBM25), the count after it
// (countBM25), and the statement that ranks the page from their answers in this transaction, so the
// transaction is REPEATABLE READ: all of them read one snapshot, so an item a write moves out of the
// search's filters between them (an issue's status changed, a comment hidden) is in all of them or
// in none, and the total the count gave counts the items the page holds. Under READ COMMITTED the
// page statement can see a write the read or the count did not, and answer an issue of a status the
// search leaves out, or a total that counts a hit the page no longer holds. A search by meaning
// waits for its query embedding in this transaction between its count and its page, within its
// bound (runMeaningSearch, searchEmbedWaitReserve). The transaction is READ ONLY
// (Pool.RunReadOnly), since nothing in it writes: not a search's statements, not a related-item
// check's, whose transaction opens here too, and not the savepoint of the fill-progress read
// (embeddingProjectKeysFilled). So it meets no serialization failure. Its scan holds the read's plan
// settings after its own (searchParameters.readScan), made in this same Exec. A search at a cut
// runs one statement and keeps the default isolation.
//
// Each read reads what its caller sees on the transaction this runs it in, before any row
// (snapshotViewerOf), and binds that read wherever its statements bind a viewer: runKeywordSearch,
// runMeaningSearch, relatedMeaningSearch and relatedOtherProjects. Of the present, the read is the
// transaction's own snapshot, so the rows are held to the grants of the snapshot they are read in:
// a project the caller lost after the sight gate's read, which judged the request before its body
// was read, answers no row of it, whenever the row was written. At a cut the read is a statement
// of this transaction too, bound to the cut as every statement here is (asof.Bind), and still reads
// present grants: VisibleProjectsSQL names public.projects by its schema, which no shadow replaces,
// and the other access tables it reads have no shadow (asof's shadows). A search at a cut so holds
// its historical rows to its caller's access now, as it always has, read on the search's own
// transaction.
func (s *server) beginSearchScan(ctx context.Context, scan []string, bound time.Duration, read searchRead) error {
	settings := searchScanSettings(scan, bound)
	_, atCut := asof.CutFrom(ctx)
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead}
	if atCut {
		options = pgx.TxOptions{}
	}
	return s.deps.Store.Pool.RunReadOnly(ctx, options, func(tx pgx.Tx) error {
		started := time.Now()
		ctx, cancel := context.WithDeadline(ctx, started.Add(bound+2*searchTransactionMargin))
		defer cancel()
		if atCut {
			batch := &pgx.Batch{}
			for _, setting := range settings {
				store.QueueExec(batch, "set the search transaction's settings", setting)
			}
			if err := store.Pipeline(ctx, tx, batch); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
			return err
		}
		return read(ctx, tx, started.Add(bound))
	})
}

// searchQueryMeaningBody extends searchQueryBody with a second list per kind, ranked by cosine distance
// to the query's own embedding ($9, a pgvector literal) against embeddings.embedding
// (0072_embeddings_core.up.sql), rather than ts_rank_cd. Each kind's meaning candidates are their
// own CTE (meaning_issue_candidates and so on), with a walk doing plainly
// `order by embedding <=> $9 limit n`, which pgvector's HNSW index serves directly
// (TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan), rather than joining meaning rows into
// one shared window spanning every kind, which would force a sequential scan of embeddings once
// per leg. The document and comment arms are written for embeddings_cosine, which held every kind's
// vectors; no statement of this build runs them (searchMeaningUnindexedKinds), and this release
// drops that graph (store.RetiredIndexes). The issue, ask and message arms each have the HNSW index of its own
// kind's vectors alone (migrations 20261206023335 to 20261206023337) to walk, because in the
// shared graph such a kind is a small share - 0.6%, 0.75% and 2.2% of production's 3,471,625
// vectors on 2026-12-06 - and the planner sorted every vector of it exactly instead: about 1.14
// million of the statement's 1.25 million shared buffers in production's split of 2026-11-26
// (dispatch://INFRA-6601). Whether a statement's plan walks such an index is the planner's choice;
// searchMeaningIssueArm says what the issue arm needed for it. Each of those indexes is partial on the arm's own
// `kind = '…' and embedding is not null`, which the arm writes as literals so the planner proves
// it in a generic plan too. The vector is the bound parameter itself ($9::vector), never a column
// of q: the index orders by distance only to a value fixed for the whole scan, and a column
// joined in from q is not one, so ordering by it sorts every candidate in memory instead. Each
// candidate CTE reads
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
// The per-kind arms count their materialized walk once (searchMeaningCandidates). A full walk
// supplies the candidates. A short walk checks whether more rows qualify: it is reused when
// complete, or replaced by an exact sort otherwise, with `distance + 0` preventing another
// HNSW walk. This also applies to both issue branches and every joined scope. A statement of the
// present sorts exactly only a scope of at most searchMeaningExactScope rows, since its walks run
// under a bound (searchMeaningWalkScan) and a short walk can then stand for any scope.
//
// Four of the five arms read windows of neighbouring blocks (INFRA-370: kinds document_block,
// comment_block, message_block and ask_part), where an issue's arm still reads the issue's one
// whole-text row. A window's id is "<owner key>#<suffix>", so the item it belongs to is
// split_part(id, '#', 1) - the artifact id for a document, "<kind>/<uuid>" for a comment, a
// message or an ask - and each arm projects the item's own kind and id, so fusion still ranks
// one row per item however many of its windows the index hands back. A window arm takes more
// windows than the items it keeps, because one long item's windows would otherwise fill an arm of
// contracts.SearchKindDepth and leave every other item of the page out: searchWindowCandidates,
// ten times the items, at a cut and in the related-item check, and searchMeaningWalkWindows in
// the ask and message arms of a statement of the present. Each arm then keeps the item's
// nearest window alone (distinct on (id), the highest cosine first) and carries that window's
// id and covers, the blocks its vector holds, on to legs_unique and the page, which names the
// one of them that matched (searchPageAndTailReading).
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
// 20261109120000's header holds the four measured plans). The shapes bind the same base
// parameters. In the unscoped one, at a cut, $2 is read by the keyword legs alone; at the
// present it is read by the named-key issue arm and by the count statement (countBM25), and named
// by q (searchQOpenerIn), which types it even where no named-key issue arm runs.
//
// kinds unions searchKeywordLegs - the same five-arm keyword text searchQueryBody's own kinds CTE
// uses verbatim, each arm already carrying 'keyword' as list - with the five meaning_* CTEs
// above. Every leg now carries which list it belongs to (list), and ranked's window partitions by
// (kind, list): each list keeps its own top $7, so a row that matches both lists for the same
// (kind, id) occupies two rows of legs - one per list - each carrying its own score, a
// ts_rank_cd rank on one list and a cosine similarity on the other. fused weighs those two scales
// against each other and sums them grouped by (kind, id) (searchFusedSQL): an item only the
// keyword list reached, only the meaning list reached, or both, is ranked once, and an item both
// lists found scores above what either list alone would have given it. legs_unique picks one
// representative row's owner/text-location columns per (kind, id) - both lists' rows carry the
// same ones, read from the same underlying issue/document/comment/ask/message - preferring the
// row that names a window, since only that row knows which blocks the hit covers, before the
// page is cut and joined back to fused's score. total is every distinct (kind, id) either list
// matched, not a sum of list sizes, so an id both lists reach is counted once.
//
// Parameters of a search's form of it: $1 q, $2 project, $3 limit, $4 firstTerm,
// $5 headlineOptions, $6 offset, $7 contracts.SearchKindDepth, $8 searchFusionK, $9 the query's
// embedding (a vector literal), $10 searchMeaningFloor, $11 the query embedder's identity, then
// searchQOpener's own four from $12: $12 the issues the query names by key, $13 status,
// $14 author, $15 updated_since (searchMeaningQueryArguments), $16 the acting credential,
// $17 the caller's viewer, $18 whether the search reads display trees and $19 its cut.
// The Until forms bind $16 updated_to, the credential at $17, the viewer at $18 and the
// origin parameters at $19 and $20. A statement of the present appends the BM25 read's six
// parameters (searchBM25StatementArguments).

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

// searchQueryMeaningBody is the weighted meaning statement after its q, over keywordLegs
// (searchKeywordLegs),
// fused (searchFusedSQL or relatedFusedSQL, as searchQueryBody takes it), without or with an
// exclusion (searchKindsCTE), and scoped to one project - on the row's own column or on the
// owner each arm joins - or to every one, each arm keeping a date window of its start alone. seen
// is the parameter the acting credential is bound at.
//
// Each candidate CTE binds the predicate of its own node kind besides the one searchKindsCTE
// binds over every arm, and the caller's project access (searchReadable) over the project its
// owner gives - the issue's, the document's, or the window's own label where the arm joins no
// owner below its limit, and the owner's again above it: a candidate CTE cuts to its own limit by
// distance before anything downstream filters it, so a node the acting person may not see, or
// one of a project they may not read, would otherwise take a place in that cut and hide a node
// they may. The document arm leaves out a document an earlier build's delete marked the same way,
// inside its limit: its windows stay embedded, since that delete kept every row of the document.
//
// The document arm probes document_search_current, the reading rule of migration 20261221070000, by
// its key once for each candidate artifact (the lateral join), because a plain join let the planner
// read all of document_search and probe artifacts once for each embedding row. The probe's `limit
// 1` keeps Postgres from pulling the subquery up into that join, and it changes no answer, since a
// document is read from one arm of the view.
func searchQueryMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope) string {
	return buildSearchMeaningBody(keywordLegs, fused, exclude, seen, scope, searchSince, 0)
}

// buildSearchMeaningBody emits the selected meaning arms and the page over them and keywordLegs,
// with the own-window legs of the kinds the present leaves out of its meaning arms
// (searchOwnWindowLegs). The related-item check builds its meaning statements from the same parts
// over its own kinds CTE (relatedMeaningText); present search follows searchMeaningArms with
// searchBM25MeaningPage. Window-owner joins inside the candidate limit probe a primary key through
// a lateral LIMIT 1, preventing an expensive join when q is inlined.
func buildSearchMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope, window searchWindow, kinds searchKinds) string {
	arms := kinds | searchMeaningUnindexedKinds // the present leaves those kinds' arms out
	return searchMeaningArms(seen, scope, window, arms, searchMeaningWalkOfTheCheck) +
		searchMeaningRankedPageOver(keywordLegs, fused, exclude, searchPresentTexts, "", seen, arms, searchOwnWindowLegs(kinds, seen))
}

// searchMeaningArms is the meaning arms' CTEs of the kinds a statement ranks, each
// meaning_<kind> in the keyword arms' column shape, under scope's project predicate and window's
// filters, with the acting credential at seen, the issue, ask and message arms walking as walk
// says: searchMeaningWalkOfThePresent in a statement of the present, searchMeaningWalkOfTheCheck in
// the related-item check's.
func searchMeaningArms(seen int, scope meaningProjectScope, window searchWindow, kinds searchKinds, walk searchMeaningWalk) string {
	issue := searchMeaningIssueArm(scope, window, seen, walk)
	document := `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from artifacts a where a.id = ` + windowOwnerUUID + ` limit 1) a on true
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select ds.created_at from document_search_current ds where ds.artifact_id = a.id limit 1) ds on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11` + scope.candidateProject("p.key") + `
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and ` + searchJoinedReadable("p.key") + `
     and ` + refs.VisibleKind("artifact", "a.ref_key", searchParam(seen)) +
		searchRowFilters("i.status", "a.created_by", "ds.created_at", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningDocumentProjection
	comment := searchMeaningCommentArm(scope, window, seen) + ",\n"
	// The window arms of the shapes that read the label (every shape but the joined ones) drop a
	// window of a project the caller may not read on that label before they read its owner. In a
	// joined shape, whose owner-side estimate is a handful of rows (q's filters), a filter on the
	// window's scan can move the ask arm's embeddings read to the inner side of a nested loop
	// rescanned once a candidate; the joined shapes read a named project's owners first and gain
	// nothing from it.
	label := ""
	if !scope.joined() {
		label = "\n     and " + searchLabelReadable("e.project_key", true)
	}
	// windowCount is the selection a window arm's exact-scope count reads (searchMeaningCandidates):
	// in a shape that reads the label, the arm's tests but the joined access test, which reads each
	// counted window's owner project, one read a row for up to searchMeaningExactScope rows. The count
	// is only the gate between the walk and the exact sort, and both still apply every test, so a
	// window whose label the caller may read but whose owner's project he may not is counted and never
	// shown. Such an overcount can cost a scope past the cap the exact sort that would have restored
	// the walk's missed rows, or a scope within it an exact sort that finds nothing the walk lacked;
	// it shows nothing it should not. A joined shape reads no label, so its count keeps the access
	// test: counted without one, a small readable scope would read as large and keep a short walk.
	windowCount := func(from, access, tests string) (string, string) {
		if scope.joined() {
			return from + access + tests, ""
		}
		return from + access + tests, from + tests
	}
	askSelection, askCount := windowCount(`
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, `+askBlockNodeSQL+` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from asks k where k.id = `+windowItemUUID+` limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11`+scope.candidateProject("coalesce(i.project_key, p.key)"),
		"\n     and "+searchJoinedReadableOrNone("coalesce(i.project_key, p.key)"),
		label+"\n     and "+refs.VisibleKind("ask", "k.id::text", searchParam(seen))+
			searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window))
	ask := searchMeaningCandidates("meaning_ask", askSelection, askCount,
		"e.embedding <=> $9::vector", strconv.Itoa(walk.windows), walk) + searchMeaningAskProjectionWhere(searchMeaningAskOwnerRule)
	messageSelection, messageCount := windowCount(`
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = `+windowItemUUID+` limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key"),
		"\n     and "+searchJoinedReadable("i.project_key"),
		label+"\n     and "+refs.VisibleKind("message", "m.id::text", searchParam(seen))+
			searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window))
	message := searchMeaningCandidates("meaning_message", messageSelection, messageCount,
		"e.embedding <=> $9::vector", strconv.Itoa(walk.windows), walk) + searchMeaningMessageProjection
	return joinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message})
}

// searchMeaningWalk is how the per-kind arms of a meaning statement walk: how many windows an ask
// or a message arm takes, and whether a short walk's exact sort is held to searchMeaningExactScope
// (searchMeaningCandidates). A statement of the present walks under searchMeaningWalkScan's bound
// and holds its exact sorts to that scope too, so no read of it grows with the corpus; the
// related-item check walks searchWindowCandidates windows under searchMeaningScan alone.
type searchMeaningWalk struct {
	windows int
	bounded bool
}

var (
	searchMeaningWalkOfThePresent = searchMeaningWalk{windows: searchMeaningWalkWindows, bounded: true}
	searchMeaningWalkOfTheCheck   = searchMeaningWalk{windows: searchWindowCandidates}
)

// searchWalkCall bounds one kind of call a walk makes of its HNSW index: wall, how long the
// longest such call took cold, and growth, how many times as many blocks the same calls read on an
// index built the same way from a sample 2.4 times as large, the ruled scale of production's
// indexes to the recipe fixture's.
type searchWalkCall struct {
	wall   time.Duration
	growth float64
}

// bound is how long the call takes at most at production's size: its wall, grown, and
// searchWalkCallMargin of that again.
func (c searchWalkCall) bound() time.Duration {
	return time.Duration(float64(c.wall) * c.growth * (1 + searchWalkCallMargin))
}

// searchWalkCalls bounds a walk's first call of its index and each call that resumes the walk
// (hnsw.iterative_scan).
type searchWalkCalls struct {
	first, resumed searchWalkCall
}

// searchWalkReaders bounds a walk's calls under each of the settings a walk runs under: the
// related-item check's, searchMeaningScan alone, which a search at a cut keeps too, and a search of
// the present's, searchMeaningWalkScan after them.
type searchWalkReaders struct {
	check, present searchWalkCalls
}

// of is the bounds of a walk's calls under the settings walk runs under: a bounded walk is the
// present's (searchMeaningWalk), every other one the check's.
func (r searchWalkReaders) of(walk searchMeaningWalk) searchWalkCalls {
	if walk.bounded {
		return r.present
	}
	return r.check
}

// searchMeaningWalkCalls bounds each call a walk makes of its HNSW index, by the walk's candidates'
// name (searchMeaningCandidates) and the settings it walks under. pgvector makes each call as one
// call that checks for no cancel, so a statement timeout or a cancel landing inside one waits for
// it to end; a walk starts no call once the time left to its transaction's deadline
// (searchWalkDeadline) is less than the call's bound and searchWalkGateMargin (searchWalkLeft).
//
// Each wall is the longest call over the recipe's fixture's nine inputs, in milliseconds, the
// longer of two runs of the measurement: at 57a0caa8, on a node that read a block in 0.837 ms, and
// at 760e0e4e, on one that read a block in 0.7308 ms, neither faster than production's 0.687 ms,
// so no wall is corrected for it. Each input was read cold (PostgreSQL stopped, the database's
// files dropped from the page cache, started again with empty shared buffers): its query vector
// read from embeddings_cosine_issue (issue walks), embeddings_cosine_ask_part (ask walks) or
// embeddings_cosine_message_block (message walks), nearest first, one row a fetch, to 25,000 rows
// or the index's end, under the reader's settings, a fetch during which the index's block reads
// grew timed as one call. A call's time does not follow the node's read time alone: six of the
// twelve took longer on the faster node. The growth is the largest such call's blocks on an index
// of a 2.4-times sample of the window kinds' vectors over the largest on an index of a sample of
// the kind's own size, built with the same operator class and defaults and read with the same nine
// vectors under the same reader's settings, and at least 1: under the check's settings the first
// calls of the larger issue and ask indexes read fewer blocks, and under a search of the present's
// the message walk made one call of the larger index, so its resumed call has no growth measured.
var searchMeaningWalkCalls = func() map[string]searchWalkReaders {
	call := func(wallMS int, growth float64) searchWalkCall {
		return searchWalkCall{wall: time.Duration(wallMS) * time.Millisecond, growth: growth}
	}
	issue := searchWalkReaders{
		check:   searchWalkCalls{first: call(1114, 1), resumed: call(1513, 1.461)},
		present: searchWalkCalls{first: call(363, 1.951), resumed: call(588, 1.446)},
	}
	ask := searchWalkReaders{
		check:   searchWalkCalls{first: call(1430, 1), resumed: call(1230, 1.481)},
		present: searchWalkCalls{first: call(292, 1.817), resumed: call(715, 1.056)},
	}
	return map[string]searchWalkReaders{
		"meaning_issue":          issue,
		"meaning_issue_filtered": issue,
		"meaning_ask":            ask,
		"other_project":          ask,
		"meaning_message": {
			check:   searchWalkCalls{first: call(980, 2.193), resumed: call(1904, 1.400)},
			present: searchWalkCalls{first: call(964, 1.882), resumed: call(352, 1)},
		},
	}
}()

// searchWalkCallMargin is how much longer than its grown wall a call may take within its bound: a
// cold call slower than the longest the measurement saw.
const searchWalkCallMargin = 0.15

// searchTransactionEnd is how long after its start a meaning transaction that names no end of its
// own ends (searchWalkDeadline), the 5 s within which the server ends each of its transactions, and
// searchWalkGateMargin what a gate keeps of the time left besides the call: the cancel that call
// delays and the rollback after it, which ended the transaction 4 to 8 ms after a call returned on
// the fixture.
const (
	searchTransactionEnd = 5 * time.Second
	searchWalkGateMargin = 100 * time.Millisecond
)

// searchWalkDeadline is when a walk's transaction ends, on Postgres's clock, which its gates
// measure the time left against (searchMeaningCandidates): the end of the statements' bound that a
// search transaction records (searchDeadlineSetting), the end its long statements run to
// (searchStatementLeft); else the transaction's start plus its transaction_timeout, past which
// Postgres ends the session; else its start plus searchTransactionEnd, so a transaction that names
// no end of its own is held to the server's and not let through. A pooled session keeps the
// parameter, empty, past the transaction that set it, so an empty value names no deadline.
var searchWalkDeadline = `coalesce(
    to_timestamp(nullif(current_setting('` + searchDeadlineParameter + `', true), '')::numeric / 1000),
    transaction_timestamp() + nullif(current_setting('transaction_timeout')::interval, interval '0'),
    transaction_timestamp() + interval '` + strconv.FormatInt(searchTransactionEnd.Milliseconds(), 10) + ` milliseconds')`

// searchWalkLeft is the least time that must be left to its transaction's deadline for a call to
// start: the call's bound and searchWalkGateMargin, in whole milliseconds, rounded up.
func searchWalkLeft(call searchWalkCall) time.Duration {
	return (call.bound() + searchWalkGateMargin + time.Millisecond - 1).Truncate(time.Millisecond)
}

// searchMeaningExactScope is the most qualifying rows a statement of the present sorts exactly
// where its walk comes back short (searchMeaningCandidates). HNSW ends a walk early over
// near-duplicate vectors (INFRA-988): on the search results fixture an issue walk of 100 came back
// with 11 to 33 of them, and an exact sort of the scope restores the rest. That sort reads every
// qualifying row's vector, about a page each cold, so it is held to a scope it can read within the
// statement's bound: 1,000 rows, about 0.7 s cold at production's 0.687 ms a page. A wider scope
// keeps the walk's own reach.
const searchMeaningExactScope = 1000

// searchMeaningCandidates keeps an HNSW walk's fast path and exact-sort candidate reach.
// A full walk supplies the candidates. For a short walk, count at most one more qualifying
// row than it returned, without reading or scoring vectors. If that is the entire scope,
// reuse the walk, which already scored every qualifying row. Otherwise replace it with an
// exact sort. OFFSET 0 keeps the exact read's distance projection below its distance-plus-zero
// sort, so the planner cannot both score the vector again and serve the sort with HNSW.
//
// bounded holds the exact sort to a scope of at most searchMeaningExactScope rows: the count reads
// at most one row past it, and a scope past it keeps the short walk, the nearest of its rows the
// walk's bound (hnsw.max_scan_tuples) let it reach. Unbounded, a walk the bound cut short would
// sort every qualifying row of the kind, which on a corpus of production's size reads each one's
// vector from disk cold. count is the selection that bounded count reads, empty for selection
// itself: a window arm's leaves out a test the walk and the exact sort both still apply
// (searchMeaningArms' windowCount).
//
// The walk tests meaning_walk_within twice (migration 20261221200000), each ending the statement
// once the time left to its transaction's deadline, which the gate's CTE reads once
// (searchWalkDeadline), is less than the call it comes before needs (searchWalkLeft).
// Once before the index's first call: a one-row CTE the walk joins laterally and tests inside the
// scan's own select, so the scan's gating Result reads it before the scan starts. And on every row
// the scan hands up, the last of which comes before the call that resumes the walk: the row's kind
// places that test at the scan of embeddings, so a row a later filter or join refuses is still
// tested. The exact sort and the counts call no HNSW index and take no gate.
func searchMeaningCandidates(name, selection, count, distance, depth string, walk searchMeaningWalk) string {
	walked, full := name+"_walk", name+"_walk_full"
	calls := searchMeaningWalkCalls[name].of(walk)
	opener := walked + `_gate as materialized (
  select deadline, public.meaning_walk_within('` + name + `', deadline, ` + strconv.FormatInt(searchWalkLeft(calls.first).Milliseconds(), 10) + `) as open
    from (select ` + searchWalkDeadline + ` as deadline) transaction_end
),
`
	scan := `
  select walked.* from ` + walked + `_gate gate cross join lateral (` + selection + `
     and gate.open
     and public.meaning_walk_within(e.kind, gate.deadline, ` + strconv.FormatInt(searchWalkLeft(calls.resumed).Milliseconds(), 10) + `) is not null
   order by ` + distance + `
   limit ` + depth + `) walked`
	check := `n = (
    select count(*) from (` + selection + `
     limit walked.n + 1
    ) exact_scope
  )`
	if walk.bounded {
		if count == "" {
			count = selection
		}
		scope := strconv.Itoa(searchMeaningExactScope)
		// The count is a column of a select of its own: NOT BETWEEN repeats its operand, once for
		// each bound, so a subquery written there runs twice.
		check = `(
    select qualifying not between n + 1 and ` + scope + ` from (
      select count(*) as qualifying from (` + count + `
       limit ` + scope + ` + 1
      ) exact_scope
    ) counted
  )`
	}
	return opener + walked + ` as materialized (` + scan + `
),
` + full + ` as materialized (
  select case when n = ` + depth + ` then true else ` + check + ` end as complete
    from (select count(*) as n from ` + walked + `) walked
),
` + name + `_candidates as (
  select * from ` + walked + ` where (select complete from ` + full + `)
  union all
(select scored.* from (` + selection + `
     and not (select complete from ` + full + `)
     offset 0
  ) scored
   order by scored.distance + 0
   limit ` + depth + `)
),
`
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
// item at its nearest window. searchQueryMeaningBody and searchAsOfMeaningBody share the issue, ask
// and message projections, each over candidates of its own; a search at a cut has no document arm.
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
	searchMeaningAskProjection     = searchMeaningAskProjectionWhere("")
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

// searchMeaningAskProjectionWhere is searchMeaningAskProjection with extra, a condition beside the
// floor of its candidates, which the present's ask arm sets to searchMeaningAskOwnerRule and a
// search at a cut, whose candidates hold the owner rule already, leaves empty.
func searchMeaningAskProjectionWhere(extra string) string {
	return `meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, ` + store.CastableUUID(`anchor->>'artifact_id'`) + `), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_ask_candidates where ` + searchMeaningSimilarity + ` >= $10` + extra + `
   order by meaning_ask_candidates.id, r desc, window_id
),
`
}

// searchMeaningAskOwnerRule is the present ask arm's owner rule for an ask of no project - one on
// an agent conversation's file - applied above the arm's candidate limit, over the candidates
// alone: access.ItemOwnerClause, which reads the ask's document by its id for the conversation's
// session and holds that session to the party and content rules. Inside the walk the arm tests the
// project of an ask that has one and lets an ask of no project through
// (searchJoinedReadableOrNone): the rule's reads - the session's ties, the fill's one-row marker -
// are no index walk of embeddings, and inside the walk they turned the arm's read of
// embeddings_cosine_ask_part into one with a whole read in it
// (TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan). An ask of no project the caller may
// not read can so take a place in the walk's limit and is never answered; asks of no project are
// the few left on conversation files from before such files took no asks (ARTIFACT_AGENT_OWNED).
var searchMeaningAskOwnerRule = `
     and (owner_project is not null or issue_key is not null or ` +
	access.ItemOwnerClause("issue_key", "coalesce(artifact_id, block_artifact_id)", searchViewer) + `)`

// searchMeaningRankedPage joins the selected keyword and meaning arms, then ranks and pages
// their results. seen is the parameter for the acting credential. A search at a cut runs it: its
// legs are each list's first $7 rows (searchRankedLegs).
func searchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown string, seen int, kinds searchKinds) string {
	return searchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown, seen, kinds, searchRankedLegs)
}

// searchMeaningRankedPageOver is searchMeaningRankedPage over legs, the CTE that hands fused and
// legs_unique their rows from ranked: searchRankedLegs, or at the present searchOwnWindowLegs.
func searchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown string, seen int, kinds searchKinds, legs string) string {
	return searchMeaningRankedPageOf(searchKindsCTE(searchMeaningKindArms(keywordLegs, kinds), exclude, seen), fused, texts, shown, seen, legs, "false")
}

// searchMeaningKindArms is keywordLegs with the meaning arm of each kind the set kinds ranks.
func searchMeaningKindArms(keywordLegs string, kinds searchKinds) string {
	var arms strings.Builder
	arms.WriteString(keywordLegs)
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
			arms.WriteString(kind)
		}
	}
	return arms.String()
}

// searchMeaningRankedPageOf is searchMeaningRankedPageOver after its kinds CTE, kinds, with capped
// the SQL of the totals row's capped column.
func searchMeaningRankedPageOf(kinds, fused, texts, shown string, seen int, legs, capped string) string {
	return kinds + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
` + legs + fused + `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable,
         ` + capped + ` as capped
),
` + searchPageAndTailReading("legs_unique", texts, shown, seen)
}

// searchRankedLegs is the legs CTE of a meaning statement whose every list is an arm of kinds:
// each list's first $7 rows, as ranked numbers them.
const searchRankedLegs = `legs as (
  select * from ranked where pos <= $7
),
`

// searchOwnWindowKind is a kind whose keyword candidates searchOwnWindowLegs can rank with the
// meaning of their own windows, and what its leg reads (searchOwnWindowLeg).
type searchOwnWindowKind struct {
	// kind is the kind's place in searchIndexedKinds.
	kind int
	// windowKind is its windows' kind in embeddings, and ownerKey writes a window's owner key from
	// the candidate row l (refs.ItemKind.WindowOwnerKey).
	windowKind, ownerKey string
	// blockKind and blockOwner name a covered block's node as the store keys it: blockKind, and
	// blockOwner joined to the block's id by '#', from the candidate row and join's own columns.
	blockKind, blockOwner, join string
	// budget is the kind's window budget.
	budget int
}

// searchOwnWindowKinds is each kind an own-window leg can read. searchOwnWindowLegs reads only
// those searchMeaningUnindexedKinds holds, the kinds whose meaning arms the present leaves out, so
// that constant switches a kind's arm off and its leg on together
// (TestNoKindIsBothAMeaningArmAndAnOwnWindowLeg).
var searchOwnWindowKinds = [...]searchOwnWindowKind{
	{kind: searchDocumentKind, windowKind: refs.DocumentWindowKind, ownerKey: "l.id",
		blockKind: refs.BlockNodeKind, blockOwner: "ar.ref_key", join: "\n    join artifacts ar on ar.id = l.artifact_id",
		budget: searchOwnWindowDocumentWindows},
	{kind: searchCommentKind, windowKind: refs.ItemComment.WindowKind(), ownerKey: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		blockKind: refs.ItemComment.BlockKind(), blockOwner: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		budget: searchOwnWindowCommentWindows},
}

// searchOwnWindowLegs is the legs CTE of a meaning statement of the present over kinds, the set
// the statement leaves out: each list's first $7 rows (ranked_legs), and, for each kind of
// searchOwnWindowKinds that searchMeaningUnindexedKinds holds and the set ranks, a meaning row for
// each of the kind's keyword candidates there, its keyword list's $7 rows, that fits the kind's
// budget, read from that item's own windows (searchOwnWindowLeg). Which candidates are read
// depends on the corpus, the query and the reader alone, never on offset or limit, so consecutive
// pages of one query over an unchanged corpus walk one order
// (TestPagesOfOneQueryWalkOneOrderOfOwnWindowHits). A set that ranks no such kind has
// searchRankedLegs.
//
// The meaning row holds the item's own columns as its keyword row carries them; its nearest window
// the reader may see at or above the floor, by the meaning arms' similarity and the query
// embedder's model ($9, $10, $11); that window's id and covers, which legs_unique prefers to the
// keyword row's and the page names a block of (searchPageAndTailReading); and its place among the
// kind's meaning rows in ranked's order, which the related-item check's fused reads
// (relatedFusedSQL). An item no keyword arm keeps has no meaning row: it is found at a cut, and not
// at the present.
//
// Each read is bounded by the item's own windows, reached through embeddings_window_owner keyed on
// the item's owner key: never a read of every window of the kind
// (TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner). Each kind's budget
// (searchOwnWindowDocumentWindows, searchOwnWindowCommentWindows) bounds the vectors read and the
// visible windows counted for the kind, not every window row inspected: a window the reader may not
// see is tested and rejected before the count's limit, and tested again by the nearest-window read,
// so its row and its covered blocks' checks are work outside the budget. A candidate whose windows
// do not fit in the budget, and every later candidate of its kind, keeps its keyword score alone.
//
// A window counts, for the term and for the budget, only where the acting person, bound at seen,
// may see every block it covers, by the registry's own predicate over the block's node that the
// page names a covered block by (searchPageAndTailReading, refs.VisibleEnd over searchBlockKinds):
// a visible document's window can cover a block its author keeps to themselves, and its cosine or
// its count would let text that reader may not read change their results
// (TestAWindowCoveringABlockTheReaderMayNotSeeGivesThemNoMeaning,
// TestWindowsTheReaderMayNotSeeSpendNoneOfTheirBudget).
func searchOwnWindowLegs(kinds searchKinds, seen int) string {
	var legs, names strings.Builder
	for _, own := range searchOwnWindowKinds {
		if searchMeaningUnindexedKinds&(1<<own.kind) == 0 || kinds&(1<<own.kind) != 0 {
			continue
		}
		visible := refs.VisibleEnd(searchBlockKinds, "'"+own.blockKind+"'",
			own.blockOwner+" || '#' || covered.block_id", true, searchParam(seen))
		legs.WriteString(searchOwnWindowLeg(own, visible))
		names.WriteString("\n  union all select * from " + searchOwnWindowLegName(own))
	}
	if names.Len() == 0 {
		return searchRankedLegs
	}
	return `ranked_legs as (
  select * from ranked where pos <= $7
),
` + legs.String() + `legs as (
  select * from ranked_legs` + names.String() + `
),
`
}

// searchOwnWindowDocumentWindows and searchOwnWindowCommentWindows are each kind's window budget
// in one meaning statement of the present (searchOwnWindowLeg). The kind's keyword candidates are
// taken in keyword-rank order, and a candidate takes its meaning row only if its windows the reader
// may see and every earlier candidate's fit, so it is read whole or not at all, and the first that
// does not fit ends the kind's term: no later candidate is read. The statement reads at most the
// budget's vectors of the kind, and counts at most one visible window more than the budget to
// decide which candidates fit, since each count stops at the visible windows left and the walk at
// the first candidate past them. Those are the bounds, of vectors and of visible windows, not of
// rows: a window the reader may not see is tested and not counted, so it spends none of the budget
// and its vector is never read (TestWindowsTheReaderMayNotSeeSpendNoneOfTheirBudget), but the count
// and the nearest-window read each inspect its row and check its covered blocks before rejecting
// it, and nothing bounds how many such rows a candidate holds. A window read is an out-of-line
// vector(1536): about five buffers and 12 µs from shared buffers, and about 1.2 ms when none of its
// pages is cached (measured on the load corpus after a restart that emptied shared buffers). Cold
// is the normal case where the table is far larger than its buffers - production's embeddings are
// 99.6 GB against 17 GB of shared buffers - so the budgets hold a statement to about 300 cold
// vector reads, a few hundred milliseconds, beside its hidden rows. On production's shape
// (documents 29.7 windows on average, comments 1.9) that gives the term to about the first eight
// keyword documents and the first 26 comments.
// TestAnItemPastTheOwnWindowBudgetKeepsItsKeywordScore holds the comment budget,
// TestTheOwnWindowCountStopsAtTheFirstCandidatePastTheBudget the count, and
// TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner the reads through the owner.
// The numbers are contracts' (SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS and
// SEARCH_OWN_WINDOW_COMMENT_WINDOWS), so the tools' account of them and the routes' descriptions
// (searchOwnWindowBudgetDescription) read the same two.
const (
	searchOwnWindowDocumentWindows = contracts.SearchOwnWindowDocumentWindows
	searchOwnWindowCommentWindows  = contracts.SearchOwnWindowCommentWindows
)

// searchOwnWindowLegName is the name of own's meaning CTE; its candidates that fit are the CTE of
// that name with _fit after it.
func searchOwnWindowLegName(own searchOwnWindowKind) string {
	return "own_window_" + searchIndexedKinds[own.kind]
}

// searchOwnWindowLeg is own's two CTEs: its candidates that fit (searchOwnWindowLegName, _fit),
// over the kind's keyword rows in ranked_legs, and its meaning rows. The _fit CTE walks the
// candidates one at a time in keyword-rank order (their pos, 1 to $7), counting each one's windows
// the reader may see, the windows of own.windowKind whose owner key, as own.ownerKey writes it from
// the row (refs.ItemKind.WindowOwnerKey), is the item's and whose every covered block visible, the
// predicate over a covered block's node (covered.block_id), is true of, up to the windows the
// budget has left and one more, and adding them to the windows counted before it (reach); a
// candidate whose reach passes the budget ends the walk, and it and every later candidate are left
// out. The walk is a recursive query inside the _fit CTE, so the statement's own opener stays as
// it is. The meaning CTE then reads, for each candidate that fits, its nearest window at or above
// the floor of those the reader may see. own.join joins what visible reads beside the candidate,
// in the walk and in the meaning CTE alike. The window kind is a literal, so the planner proves
// embeddings_window_owner's partial predicate (refs.WindowKinds), and both reads are that index's
// own key, the kind and split_part(id, '#', 1). The window is the nearest by the meaning arms' own
// projection, the highest similarity first, then the lowest window id
// (searchMeaningDocumentProjection), and the row's order is ranked's, own being false for every
// row.
//
// A window with no vector is left out by its similarity, which is null: it sorts after every
// window that has one (nulls last) and fails the floor. Written as a condition, `embedding is not
// null` proves the predicate of embeddings_vector_model, an index of every kind's embedded rows
// by model, and with it the planner of
// TestNoMeaningStatementOfThePresentReadsAWindowButThroughItsOwner's fixture read a comment's
// windows by `model = $11` - every embedded row of the model, once for each candidate - rather
// than by its owner key.
func searchOwnWindowLeg(own searchOwnWindowKind, visible string) string {
	name, windowKind, ownerKey, join := searchOwnWindowLegName(own), own.windowKind, own.ownerKey, own.join
	// seen is true of a window of alias the reader may see: every block it covers passes visible.
	seen := func(alias string) string {
		return `not exists (
           select from unnest(` + alias + `.covers) covered(block_id)
            where (` + visible + `) is not true
         )`
	}
	count := func(limit string) string {
		return `cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = '` + windowKind + `' and split_part(c.id, '#', 1) = ` + ownerKey + `
                   and ` + seen("c") + `
                 limit ` + limit + `) c
      ) n`
	}
	within, past := strconv.Itoa(own.budget), strconv.Itoa(own.budget+1)
	keyword := `l.kind = '` + searchIndexedKinds[own.kind] + `' and l.list = 'keyword'`
	return name + `_fit as (
  with recursive walk(pos, reach) as (
    select l.pos, n.windows
      from ranked_legs l` + join + `
      ` + count(past) + `
     where ` + keyword + ` and l.pos = 1
    union all
    select l.pos, w.reach + n.windows
      from walk w
      join ranked_legs l on ` + keyword + ` and l.pos = w.pos + 1` + join + `
      ` + count(past+" - w.reach") + `
     where w.reach <= ` + within + `
  )
  select l.*
    from walk w
    join ranked_legs l on ` + keyword + ` and l.pos = w.pos
   where w.reach <= ` + within + `
),
` + name + ` as (
  select l.kind, 'meaning' as list, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id,
         w.window_id, w.covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
         false as own, w.r,
         row_number() over (order by w.r desc, l.updated_at desc, l.id) as pos
    from ` + name + `_fit l` + join + `
    cross join lateral (
      select e.id as window_id, e.covers, 1 - (e.embedding <=> $9::vector) as r
        from embeddings e
       where e.kind = '` + windowKind + `' and split_part(e.id, '#', 1) = ` + ownerKey + `
         and e.model = $11
         and ` + seen("e") + `
       order by r desc nulls last, window_id
       limit 1
    ) w
   where w.r >= $10
),
`
}

// searchMeaningIssueArm is searchQueryMeaningBody's issue arm. Under a joined scope it is
// searchMeaningIssueArmJoined, which joins issues inside its ordered, limited select, where that
// scope's project predicate and q's three filters stand. Under every other scope it is two
// branches, of which a request runs one: with none of q's filters set, it takes the nearest issue
// vectors from embeddings alone and joins issues above its limit, for the row's own fields; with
// any of them set, it is the joined arm, so the filters still narrow the issues inside the limit.
// Each branch is gated by a test of q alone (searchUnfiltered), an uncorrelated subquery that
// Postgres runs once, before either branch, and the branch it refuses reads nothing.
//
// Why the join moved. The arm walks embeddings_cosine_issue (migration 20261206023335), and the
// planner takes that walk only while it believes the limit cuts it short. Inside the select, the
// join `i.key = e.id` is priced by the distinct ids of the whole of embeddings, every kind's, so
// the planner counts a few dozen issues where every issue qualifies, prices a walk of the whole
// index to fill $7, and sorts every issue vector instead: on production on 2026-12-06 it planned
// 25 rows for 21,947 issues and sorted them all (dispatch://INFRA-6601/artifact/infra6601-meaning-plans-out-txt),
// and on a seeded copy with the index present it planned 349 for 10,000 and did the same. Above
// the limit the join reads $7 issues by their key. Nothing it could drop takes a place in the
// limit: an issue vector's id is its issue's key, and no path deletes an issue row. The project
// predicate stays inside, on the vector's own column (meaningProjectScope.candidateProject), as
// does the visibility predicate, over the issue key the vector's id is, so neither another
// project's issues nor issues the acting person may not see take a place in the limit.
//
// The caller's project access is a predicate on the same column, which the walk can test only of
// a labelled vector: the walk takes labelled vectors of projects the caller may read alone
// (searchLabelReadable with unlabelledPasses false), and the vectors the label fill has not reached
// are a branch of their own, meaning_issue_unlabelled, which joins each one's issue and tests its project before
// its own limit of $7. Those vectors are few - none once the fill is done, and the branch reads
// them through embeddings_kind_project's `kind = 'issue' and project_key is null` - so it sorts
// them exactly, and it reads them only where some may exist or the walk may have missed some: the
// walk came back short, or the fill has not recorded itself done (searchLabelFillDone). Once the
// fill is done the label trigger (20261110064913) labels every vector a write inserts, so a full
// walk reads no embeddings row beyond its own (TestPerKindMeaningWalksKeepExactSortReach). The
// arm keeps the $7 nearest of the two (meaning_issue_nearest), so a vector of a
// project the caller may not read takes no place in the limit whatever the fill has labelled. A
// label is its issue's project, written by the database from the issue (migrations 20261109120000
// and 20261110064913) and kept, as no write moves an issue between projects; the projection above
// the limit tests the issue's own project once more, over the $7 issues it reads by key, so an
// answer never rests on the label alone.
//
// The filtered branch keeps the join inside for its filters' sake. A search a person sends with a
// filter runs the joined statement in any case (meaningStatementFor); this branch is for a caller
// that runs an unjoined statement with one, which answers as it did before the walk
// (TestSearchAnswersMainsRowsOrderTotalAndReachable).
func searchMeaningIssueArm(scope meaningProjectScope, window searchWindow, seen int, walk searchMeaningWalk) string {
	if scope.joined() {
		return searchMeaningIssueArmJoined(scope, window, seen, walk)
	}
	unfiltered := searchUnfiltered(window)
	return searchMeaningCandidates("meaning_issue", `
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("e.project_key")+`
     and `+searchLabelReadable("e.project_key", false)+`
     and `+refs.VisibleKind("issue", "e.id", searchParam(seen))+`
     and (select `+unfiltered+` from q)`, "", "e.embedding <=> $9::vector", "$7", walk) +
		`meaning_issue_unlabelled as materialized (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id
   where e.kind = 'issue' and e.project_key is null and e.embedding is not null and e.model = $11` + scope.candidateProject("i.project_key") + `
     and ` + searchReadable("i.project_key") + `
     and ` + refs.VisibleKind("issue", "e.id", searchParam(seen)) + `
     and (select ` + unfiltered + ` from q)
     and (not (select complete from meaning_issue_walk_full) or not ` + searchLabelFillDone + `)
   order by (e.embedding <=> $9::vector) + 0
   limit $7
),
meaning_issue_nearest as (
  select issue_key, distance from (
    select issue_key, distance from meaning_issue_candidates
    union all
    select issue_key, distance from meaning_issue_unlabelled
  ) nearest
   order by distance
   limit $7
),
` + searchMeaningCandidates("meaning_issue_filtered", `
  select i.key as issue_key, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", searchParam(seen))+
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window)+`
     and (select not (`+unfiltered+`) from q)`, "", "e.embedding <=> $9::vector", "$7", walk) +
		`meaning_issue as (
  select 'issue' as kind, 'meaning' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from meaning_issue_nearest
    join issues i on i.key = meaning_issue_nearest.issue_key
   where ` + searchMeaningSimilarity + ` >= $10
     and ` + searchReadable("i.project_key") + `
  union all
  select 'issue', 'meaning', issue_key, null::uuid, null::uuid, issue_key, null::text,
         null::text, null::text[],
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + searchMeaningSimilarity + `
    from meaning_issue_filtered_candidates where ` + searchMeaningSimilarity + ` >= $10
),
`
}

// searchUnfiltered is the test that q names none of its filters (searchRowFilters): no status,
// no author, and no date window's start, nor its end under searchUntil.
func searchUnfiltered(window searchWindow) string {
	test := `q.status_filter = '' and q.author_filter = '' and q.updated_since is null`
	if window == searchUntil {
		test += ` and q.updated_to is null`
	}
	return test
}

// searchMeaningIssueArmJoined is the issue arm that joins issues inside its candidate limit, where
// the joined scopes read the project off the issue and apply q's three filters.
func searchMeaningIssueArmJoined(scope meaningProjectScope, window searchWindow, seen int, walk searchMeaningWalk) string {
	return searchMeaningCandidates("meaning_issue", `
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", searchParam(seen))+
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window),
		"", "e.embedding <=> $9::vector", "$7", walk) + searchMeaningIssueProjection
}

// searchMeaningCommentArm is searchQueryMeaningBody's comment arm. It is two arms, not one,
// and which of them is scope's: the arm this change buys, below, under meaningOneProject and
// meaningEveryProject, and the arm the release before it ran under meaningOneProjectJoined
// (searchMeaningCommentArmJoined). The two differ in where the comment's own tables are joined
// and therefore in nearly every line, so the second is written out rather than switched inside
// this one: a body that parameterised the join's place would read as neither arm.
//
// This arm is written apart from the three window arms beside it because its order differs
// from theirs and that order is the whole of it: it takes the nearest comment windows through
// the index first - under `embedding is not null`, which was embeddings_cosine's own partial
// predicate, and the kind, model and project filters, which the scan applies as it walks, so
// the ordering stays the index's to serve - and joins comments, issues, artifacts and projects
// above that limit, for the row's own fields alone. No statement of this build runs it
// (searchMeaningUnindexedKinds), and this release drops embeddings_cosine (store.RetiredIndexes):
// the test that keeps checking its join order builds the graph again in its own clone.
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
// that cut and hide one they may.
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
     and ` + searchLabelReadable("e.project_key", true) + `
     and ` + refs.VisibleKind("comment", windowItemUUID+`::text`, searchParam(seen)) + `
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
   where ` + searchMeaningSimilarity + ` >= $10 and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") +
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
    join lateral (select * from comments c where c.id = ` + windowItemUUID + ` limit 1) c on true
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.candidateProject(searchMeaningCommentProject) + `
     and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") + `
     and ` + refs.VisibleKind("comment", "c.id::text", searchParam(seen)) +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by distance
   ` + searchWindowLimit + `
),
` + searchMeaningCommentJoinedProjection
}

// searchMeaningCommentJoinedProjection is the comment arm over the candidates of
// searchMeaningCommentArmJoined, which carry their comment's columns: each comment at its nearest
// window, at or above the floor.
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
// the keyword statement of the present (searchKinds.statements, searchBM25QueryBody) for a request
// that asked for keywords alone, or for a search of the present whose kinds are comments,
// documents or both, answered by keywords while every meaning slot is held (runSearch);
// keyword-degraded is that statement because no embedder answered; and the three meaning shapes
// name meaningStatementFor's three statements.
// A search at a cut names keyword, keyword-degraded and keyword-busy (below) for the keyword
// statement at the cut (searchAsOfQuery), and keyword for searchAsOfKeywordQuery, which a search at
// a cut whose kinds are comments, documents or both alone runs with no meaning slot and no
// embedding call; for meaningStatementAtACut's two statements, which it runs in place of
// meaningStatementFor's three, it names meaning-as-of for searchAsOfMeaningQuery and
// meaning-as-of-scoped for searchAsOfMeaningScopedQuery. A query of stop words alone, which runs
// no statement, names searchShapeNone.
//
// keyword-busy is the keyword statement an interactive search runs because every meaning slot
// stayed held through its wait for one (runKeywordBusy), whether that answered hits or 503
// SEARCH_BUSY. Its hits are marked degraded embedder_unavailable, as keyword-degraded's are, so
// this shape is what tells a busy search from an embedder failure. The record holds that fallback
// by this shape alone and leaves fallback_reason null: search_records checks fallback_reason
// against a fixed list of values, and this path adds none to it.
const (
	searchShapeKeyword           = "keyword"
	searchShapeKeywordDegraded   = "keyword-degraded"
	searchShapeKeywordBusy       = "keyword-busy"
	searchShapeMeaningEvery      = "meaning-every"
	searchShapeMeaningScoped     = "meaning-scoped"
	searchShapeMeaningJoined     = "meaning-joined"
	searchShapeMeaningAsOf       = "meaning-as-of"
	searchShapeMeaningAsOfScoped = "meaning-as-of-scoped"
	searchShapeNone              = "none"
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
// normalized request: query text, project scope, filters and page options. Times are RFC 3339
// UTC with nanoseconds, or empty when absent. The log counts repeats without holding query text.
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
		parameters.limit, parameters.offset, parameters.keywordsOnly, parameters.trees, asOf})
	mac := hmac.New(sha256.New, s.searchLogKey)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil)[:searchRequestKeyHex/2])
}

// noteShape names shape on the search's request line beside its key (accesslog.NoteSearch), and
// records it on the search's trace for its record, first, since the answerer's own search
// (goingSearch) holds no key: its context is another request's, so its line names nothing, while
// its record names its shape like every other search's.
func (p searchParameters) noteShape(ctx context.Context, shape string) {
	searchTraceOf(ctx).noteShape(shape)
	if p.logKey == "" {
		return
	}
	accesslog.NoteSearch(ctx, p.logKey, shape)
}

// search answers GET /api/v1/search and GET /api/v1/search/results. The search's record starts
// at its first statement (startSearchRecord), so the record's id exists before the search runs and
// its time is the handler's whole, and is stored once the handler has written its answer. It
// reads as the acting person and holds every arm to the projects the caller's credential may read
// now (actingViewer).
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
	defer record.finish()
	w, r = &record.writer, record.request
	who, viewer, ok := s.actingViewer(w, r)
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
	status, author, since, ok := parseSearchFilters(w, r, query)
	if !ok {
		return
	}

	limit := searchDefaultLimit
	if parsed, present, valid := parseQueryInt(query, "limit", searchMinLimit, searchMaxLimit); present {
		if !valid {
			writeError(w, r, apicode.InvalidLimit, fmt.Sprintf("limit must be an integer from %d to %d", searchMinLimit, searchMaxLimit))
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

	// The query's words are read once for the whole request, and every later reader of them takes
	// that one reading (searchParameters.queryReading) rather than walking the text again. Its
	// operators are Postgres's own reading (readSearchEngine).
	reading := readSearchQuery(searchText)
	parameters := searchParameters{text: searchText, project: project, numberProject: numberProject,
		status: status, author: author, since: since, kinds: kinds, limit: limit, offset: offset,
		keywordsOnly: keywordsOnly, trees: wantsDisplayTrees(r), reading: &reading, who: who, viewer: viewer}
	// At a cut the search reads the keyword table at the cut, which the fill must have reached
	// (decision 7). The reach is read with no cut on the context: the fill's row and the open
	// transactions decide whether the cut can be answered, and are no content of it. Only this
	// version's route reads at a cut: GET /api/v2/search-results holds no history (its row's Read),
	// so no cut reaches its handler.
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

// searchTextProblem validates trimmed q for both versions of search. A single ASCII digit
// can be an issue number. Other queries need at least two characters. The maximum is counted
// in UTF-16 units, as in the client. See SEARCH_QUERY_MAX in dispatch-tools-constants.ts
// for the URL budget.
func searchTextProblem(searchText string) *apiError {
	if utf8.RuneCountInString(searchText) < 2 && !searchIssueNumberPattern.MatchString(searchText) {
		return errorf(apicode.InvalidQuery, "q must be at least 2 characters")
	}
	if length := text.Units16(searchText); length > contracts.SearchQueryMax {
		tooLong := capExceededError("q", length, contracts.SearchQueryMax)
		tooLong.message += "; " + contracts.SearchQueryHint
		return tooLong
	}
	return nil
}

// searchQueryTooComplex answers whether err is Postgres's refusal of a query its tsquery parser
// cannot hold: it keeps at most 32 pending operators (STACKDEPTH, pushOpStack in
// src/backend/utils/adt/tsquery.c), and a query of more dashes before one word than that, which
// each are a NOT, is refused XX000 "tsquery stack too small" by PostgreSQL 18 and 54000 "tsquery
// is too complex" by the release that renamed it. The query is the person's to shorten, so search
// answers 400 rather than a failure of its own (searchAnswer).
func searchQueryTooComplex(err error) bool {
	s := store.ReadSQLState(err)
	return s.Is(pgerrcode.InternalError) && s.PgError().Message == "tsquery stack too small" ||
		s.Is(pgerrcode.ProgramLimitExceeded) && s.PgError().Message == "tsquery is too complex"
}

// searchAnswer is what both versions of the search route answer for parameters, once each has
// read its own query into them, for the search origin names (searchorigin.FromRoute).
// Each version writes it in its own shape, with the filters it narrowed by as
// that version names them. A statement its bound ended (errSearchTimedOut) is answered 503
// SEARCH_TIMEOUT in both. The answer carries the id of the search's record (search_id), which the
// route made at its handler's entry (startSearchRecord), and the reads it makes once runSearch has
// answered hits are steps of that record: asks_at_cut at a cut, and display. A page of no hit -
// a query of no lexeme among them - reads neither, and a step that did not run is not listed.
func (s *server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters searchParameters) (displaymodel.SearchResponse, error) {
	ctx := r.Context()
	// What search made of the words, for a caller that shows a person what it did with them:
	// Postgres's own reading of the query (readSearchEngine), answered on every path, the empty
	// answer of a query with no lexemes included. It is read before the search runs, so a failure
	// to read it fails the request rather than a search whose trace has settled, and a query
	// Postgres's parser cannot hold is refused here, by the same parse every statement makes.
	engine, err := readSearchEngine(asof.WithoutCut(ctx), s.deps.Store.Pool, parameters.text)
	if searchQueryTooComplex(err) {
		return displaymodel.SearchResponse{}, errorf(apicode.InvalidQuery,
			"q holds more operators before one word than Postgres's query parser can hold; one dash excludes a word, and two cancel")
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters.engine = &engine
	response, err := s.runSearch(ctx, origin, parameters)
	// A statement its bound ended did not finish, so the search's result is unknown, and a later
	// search, or a narrower one, may answer: 503, naming the bound of the statement that ran out
	// (endedSearchStatement) as its statement_timeout held it (store.StatementTimeout), so a caller
	// tells it from a failure and from an empty result, and does not send the same request again at
	// once (the web app and the dispatch command do not). A timeout that carries no bound of its own
	// names the whole bound, and is still a 503.
	if errors.Is(err, errSearchTimedOut) {
		bound := s.statementBound()
		var ended *endedSearchStatement
		if errors.As(err, &ended) {
			bound = ended.bound
		}
		return displaymodel.SearchResponse{}, errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(bound))
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	trace := searchTraceOf(ctx)
	response.Query.Operators = engine.operators()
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
			return displaymodel.SearchResponse{}, err
		}
	}
	// TookMS counts the reads for the search's reader.
	started := time.Now()
	step := trace.start(searchStepDisplay)
	err = s.readSearchDisplay(ctx, response.Results, parameters.trees)
	step.endWith(ctx, err)
	if err != nil {
		trace.fail(ctx, err)
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

// readSearchDisplay is what a route search reads for its reader once runSearch has answered
// results: where each ask hit stands, and who wrote each comment, message and ask hit
// (attachAskStates, attachItemAuthors), with the display trees of the texts they carry for a
// caller that reads them (trees). It is read for the search routes alone: the write-time
// suggestions (relatedSearch) rank the same bodies but never show either.
func (s *server) readSearchDisplay(ctx context.Context, results []displaymodel.SearchResult, trees bool) error {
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
// out of the ranking, count and page (none for a request naming no kind). For a present search,
// searchAnswer or this function reads the engine before resolving keys. The engine read here has no
// trace step. The numnode check follows key resolution and both precede the embedding call, so a
// stopword-only or operator-only query never pays for an embedding it would throw away. At a cut the
// numnode round trip also reads whether any plain word gives a lexeme (stopWordsOnly), which chooses
// the post pipeline (ranksFirstAtACut). At the present, the engine reading supplies numnode.
// A query naming an issue by key answers it even when no lexeme matches, so the numnode check is
// skipped: the key forms need no statement at all (searchOwnIssueKeys), and typing a key is what
// the bar does on every keystroke. Nor does such a query need the lexeme read: the
// plain word that holds its key's number gives a lexeme, so its words alone choose rightly. It
// tries meaning search first when an embedder is configured. It falls back to keywords if the
// embedding fails, if every meaning slot stays held through an interactive search's wait for one
// (runKeywordBusy), or if PostgreSQL times out the meaning statement and a bounded keyword read
// finds results; at a cut the two statements share the bound (searchBoundsAtACut). An empty or
// failed timeout fallback answers 503 SEARCH_TIMEOUT, and an empty busy fallback 503 SEARCH_BUSY.
// Each keyword or meaning statement has its own server bound. Other errors keep their original
// classification (searchFailed). The key lookup, the numnode check and stampSearchPostMarks read
// by key or read no table, and run unbounded, as the handler's attachAskStates does after them.
//
// A request that asked for keywords only (?keywords_only=true) never reaches the embedder at
// all: it runs the keyword statement whatever the deployment configured, and its answer is not
// stamped degraded, because nothing about this deployment's meaning search is unavailable - the
// caller asked for the words alone. That is the bar's keystroke request, and an embedding per
// keystroke is the cost it exists to avoid.
//
// The query as typed is what it runs, however many words that query holds, in one statement. A
// search of the present ranks its keyword half by BM25, so any word of a query of plain words may
// match.
// A query whose words some item holds can still match nothing: its conditions (a phrase, an
// excluded word, an OR), the search's narrowing (project, status, author, kind, the updated
// time) and the reader's visibility each leave out items, and they may leave out every item that
// holds a word. Where a query's conditions leave out every item its narrowing and visibility keep,
// its bm25 read reads its words again with no condition, under the same bound, and the answer is
// marked broadened (readBM25). A search at a cut runs its own statements (search_as_of.go), whose
// keyword legs match what the query's websearch_to_tsquery matches, whose meaning legs test none of
// the query's words, and which rank every kind on one fused score (searchFusedSQL). The page
// answered is then stamped with the
// edit times and the delete marks of its comments and messages (stampSearchPostMarks), one read by
// id of the page's own posts.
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
func (s *server) runSearch(ctx context.Context, origin searchorigin.Origin, parameters searchParameters) (response displaymodel.SearchResponse, err error) {
	if !origin.Valid() {
		return displaymodel.SearchResponse{}, errSearchWithoutOrigin
	}
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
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
	if parameters.versions == nil {
		indexStep := trace.start(searchStepIndexes)
		missing, err := s.prepareSearchOfThePresent(ctx)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		parameters.missingIndexes, parameters.wordsBudget = missing, s.searchWordsBudget
		if missing != 0 {
			indexStep.end(contracts.SearchDegradedIndexesBuilding)
		}
		if parameters.engine == nil {
			engine, err := readSearchEngine(ctx, s.deps.Store.Pool, parameters.text)
			if err != nil {
				return displaymodel.SearchResponse{}, err
			}
			parameters.engine = &engine
		}
	}
	step := trace.start(searchStepKeys)
	keys, err := s.searchOwnIssueKeys(ctx, parameters.text, parameters.numberScope())
	step.endWith(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters.ownKeys = keys
	if len(keys) == 0 {
		const nodesSQL = "select numnode(websearch_to_tsquery('english', " + searchWebsearchText + "))"
		var nodes int
		step := trace.start(searchStepNumnode)
		if parameters.versions == nil {
			nodes = parameters.engine.nodes
		} else {
			var lexemes bool
			err = s.deps.Store.Pool.QueryRow(ctx,
				nodesSQL+", exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				parameters.text, parameters.queryReading().words).Scan(&nodes, &lexemes)
			parameters.stopWordsOnly = !lexemes
		}
		step.endWith(ctx, err)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if nodes == 0 {
			parameters.noteShape(ctx, searchShapeNone)
			return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: parameters.limit, Offset: parameters.offset}, nil
		}
	}
	run := s.runKeywordOnlyDegraded
	// busy is whether every meaning slot stayed held through an interactive search's wait for one,
	// so run is runKeywordBusy and the meaning half never runs. Its answer is marked as an embedder
	// failure's is, so this, not the answer's degraded, is what says the search was busy
	// (TestSearchWithEverySlotHeldAndNoKeywordHitIsBusyNotEmpty).
	busy := false
	switch {
	case parameters.keywordsOnly:
		run = s.runKeywordsOnly
	case parameters.wordsAloneAtACut():
		// A search at a cut has no document or comment meaning arm and no own-window leg, so such
		// a set answers by its keyword statement, unmarked, with no slot or embedding call.
		run = s.runKeywordsOnly
	case s.deps.Embedder == nil:
		trace.noteNoEmbedder()
	default:
		// A slot is taken before the embedder is called, so a search that finds every slot held
		// waits in line rather than piling another embedding and meaning statement on the
		// database: the answerer waits for one within its deadline, and an interactive search
		// waits up to meaningSlotWaitBound and, if none comes free, runs its keyword statement alone
		// (runKeywordBusy). A search of the present whose set runs no meaning arm takes a slot only
		// if one is free, and with none answers by its keyword statement, unmarked and with no
		// embedding call (searchMeaningUnindexedKinds).
		slots := s.meaningSearchSlots()
		held := true
		switch {
		case parameters.waitForMeaning:
			if err := slots.waitForAnswerer(ctx); err != nil {
				return displaymodel.SearchResponse{}, err
			}
		case !parameters.kinds.hasMeaningArm():
			// A search of the present: wordsAloneAtACut took every search at a cut with no
			// meaning arm before the embedder was considered.
			if !slots.tryInteractive() {
				held = false
				run = s.runKeywordsOnly
			}
		case !slots.tryInteractive():
			step := trace.start(searchStepMeaningSlot)
			err := slots.waitInteractive(ctx, s.meaningSlotWaitBound())
			switch {
			case errors.Is(err, errMeaningSlotsBusy):
				step.end(searchOutcomeTimedOut)
				busy, held = true, false
				run = s.runKeywordBusy
			case err != nil:
				step.endWith(ctx, err)
				return displaymodel.SearchResponse{}, err
			default:
				step.end(searchOutcomeOK)
			}
		}
		if held {
			defer slots.release()
			var embedding *queryEmbedding
			if parameters.versions == nil {
				// A search of the present embeds its query beside its BM25 read, and its meaning
				// run collects the vector once the read, and the capped count after it, have
				// answered; one whose embedding fails answers by keywords from that read
				// (runMeaningSearch).
				embedding = s.startQueryEmbedding(ctx, parameters.text)
				defer embedding.finish()
			} else if vector, err := s.embedQuery(ctx, parameters.text); err != nil {
				slog.Warn(searchEmbeddingUnavailableLine, "error", err)
			} else {
				trace.noteVectorSet(s.deps.Embedder.Identity())
				embedding = readyEmbedding(vector)
			}
			if embedding != nil {
				run = func(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
					return s.runMeaningSearchWithFallback(ctx, parameters, embedding)
				}
			}
		}
	}
	trace.startStatement(searchStepStatement)
	response, err = run(ctx, parameters)
	if err != nil {
		err = searchFailed(ctx, err)
	}
	trace.endStatement(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if busy && response.Total == 0 {
		return displaymodel.SearchResponse{}, searchBusyError()
	}
	// An answer read around a search index still building says so, unless its meaning half
	// already marked it: released clients read those two marks, and the web client holds a search
	// whose meaning statement timed out, so neither gives way (contracts.SearchDegradedIndexesBuilding).
	if parameters.missingIndexes != 0 && response.Degraded == "" {
		response.Degraded = contracts.SearchDegradedIndexesBuilding
	}
	step = trace.start(searchStepPostMarks)
	err = s.stampSearchPostMarks(ctx, response.Results)
	step.endWith(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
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
func (s *server) runMeaningSearchWithFallback(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	if _, atCut := asof.CutFrom(ctx); !atCut && s.deps.SearchHedgeAfter > 0 {
		return s.runHedgedMeaningSearch(ctx, parameters, embedding)
	}
	started := time.Now()
	response, err := s.runMeaningSearch(ctx, parameters, embedding)
	if !errors.Is(searchFailed(ctx, err), errSearchTimedOut) || embedding.unavailable() {
		return response, err
	}

	_, budget := s.searchBounds(ctx)
	fallbackCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline, _ := fallbackCtx.Deadline()
	bound := time.Until(deadline)
	shape := logMeaningStatementEnded(ctx, parameters, err)
	if bound < time.Millisecond {
		return displaymodel.SearchResponse{}, err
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
		return displaymodel.SearchResponse{}, err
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
// Only a test overrides the keyword deadline through searchFallbackBudget; zero keeps this
// original statement deadline without changing the meaning statement's bound.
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
// its own (poolguard.ForConcurrentRead): on the request's one mark the pool would refuse the second
// (poolguard.ErrNestedAcquire). A search whose meaning statement runs past Deps.SearchHedgeAfter
// therefore holds two of the pool's connections until it answers.
//
// The request line names searchFallbackKeyword where the keyword read's answer decided the search,
// and searchFallbackKeywordCancelled where the hedge started the read and the meaning statement
// then decided the search.
//
// The search's record says what runMeaningSearchWithFallback's says. A meaning statement its bound
// ended, with a keyword read run, ends the statement's step there, timed out, and the step
// keyword_fallback follows it with the read's own outcome (searchKeywordFallbackOutcome), and the
// record names the fallback reason meaning_timeout and no vector set (noteMeaningTimeout). No step
// overlaps another but the query's embedding (searchStepEmbed), so that step counts from the
// meaning statement's end, which is the wait the read still made the search; a read the hedge
// started earlier ran beside the statement's step. A
// meaning statement that decided the search leaves the record a meaning search's, and the read
// it beat is no step of it.
func (s *server) runHedgedMeaningSearch(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	meaningCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	keywordRead, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	deadline := started.Add(cmp.Or(s.searchFallbackBudget, s.statementBound()))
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
				response, err := s.runKeywordSearch(withSearchTrace(keywordCtx, nil), parameters, bound)
				read <- hedgedKeywordRead{response: response, err: err, outcome: searchKeywordFallbackOutcome(ctx, keywordCtx, err)}
			}()
		})
	}
	hedge := time.AfterFunc(s.deps.SearchHedgeAfter, startKeyword)
	response, err := s.runMeaningSearch(meaningCtx, parameters, embedding)
	hedge.Stop()
	if !errors.Is(searchFailed(ctx, err), errSearchTimedOut) || embedding.unavailable() {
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
		return displaymodel.SearchResponse{}, err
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
		return displaymodel.SearchResponse{}, err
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
	response displaymodel.SearchResponse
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
// A delete clears the post's body and marks it, so the keyword arm drops the post with it: a
// search at a cut leaves out a post its present row marks deleted, and a search of the present
// leaves out the search_items row of such a post (searchBM25OwnerFilter), which the search items
// worker and the fill rewrite from the cleared body only after the delete commits. The meaning arm
// drops it too, since the delete drops the post's windows in its own transaction
// (clearDeletedPostBody, refs.TombstoneItem). This stamp is the backstop for a hit of a deleted
// post all the same, which no path of this build produces: it carries the empty snippet the
// cleared body gives, and the mark is what tells its reader the post is deleted.
func (s *server) stampSearchPostMarks(ctx context.Context, results []displaymodel.SearchResult) error {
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
// success: what runSearch does for a search with no embedder configured, and for a search at a
// cut whose own embedding failed; a search of the present whose embedding fails answers inside
// runMeaningSearch, from the BM25 read it made beside the embedding. runSearch has already run the
// numnode check before ever reaching here. It names its shape on the request line first
// (noteShape).
func (s *server) runKeywordOnlyDegraded(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordDegraded)
}

func (s *server) runKeywordBusy(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordBusy)
}

// Released clients drop unknown degraded values, so busy searches and unavailable embeddings
// share embedder_unavailable; keyword-busy distinguishes them in search records.
func (s *server) runKeywordFallback(ctx context.Context, parameters searchParameters, shape string) (displaymodel.SearchResponse, error) {
	parameters.noteShape(ctx, shape)
	response, err := s.runKeywordSearch(ctx, parameters, s.statementBound())
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

// runKeywordsOnly runs the keyword statement for a request that asked for keywords alone
// (keywords_only) and for a search at a cut whose kinds keep no meaning arm
// (searchParameters.wordsAloneAtACut), naming the keyword shape on the request line first
// (noteShape).
func (s *server) runKeywordsOnly(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
	parameters.noteShape(ctx, searchShapeKeyword)
	return s.runKeywordSearch(ctx, parameters, s.statementBound())
}

// runKeywordSearch runs the keyword statement for the requested kinds (searchKinds.statements).
// At a cut it uses searchAsOfQuery, or searchAsOfKeywordQuery with q inlined for a full document
// or comment search that runSearch routes here in place of a meaning statement
// (searchParameters.wordsAloneAtACut). The caller has already checked the query text or resolved
// its issue key. The text is trimmed and nonempty.
//
// Each read transaction enforces bound, cut to the keyword half's (keywordBound), and checks
// that its client is still connected, and a failover that cuts it runs it again (beginSearchScan).
// A search of the present runs its exact bm25 read first, and the statement after it, in one
// transaction under the shorter of bound and the exact pass's own (exactReadBound). Where Postgres
// ends a statement of that transaction at its bound while the caller still waits, the search runs
// again in a transaction of its own over the capped read (readCappedBM25), under bound, or what is
// left of the caller's deadline where that is sooner, so a search whose pages are not in memory
// answers the capped read's hits rather than 503 SEARCH_TIMEOUT. A search at a cut runs its exact
// statement alone in such a transaction, and where its bound ends it, the capped read at the cut in
// a transaction of its own after it (runCappedAtACut). Each transaction ends within its own bound,
// and so within the 5 s the server keeps each of its transactions to; the search ends within the
// exact pass's bound and its own. The caller receives the PostgreSQL error of its last
// transaction, with the bound of the statement Postgres ended on it (searchEndedAt). A failed
// fallback keeps the original timeout. Rollback releases the connection even when the caller has
// left. A search naming no project its reader may read runs no transaction
// (emptyPageOfHiddenProjects).
func (s *server) runKeywordSearch(ctx context.Context, parameters searchParameters, bound time.Duration) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if page, hidden := emptyPageOfHiddenProjects(parameters); hidden {
		return page, nil
	}
	bound = min(bound, s.keywordBound())
	started := time.Now()
	statement := parameters.keywordStatement()
	var response displaymodel.SearchResponse
	var err error
	if parameters.versions != nil {
		response, err = s.runKeywordPass(ctx, parameters, statement, min(bound, s.exactReadBound(parameters)), searchKeywordRead{})
		if deadline, ok := ctx.Deadline(); ok {
			bound = min(bound, time.Until(deadline))
		}
		if searchStatementEnded(err) && ctx.Err() == nil && bound >= time.Millisecond {
			response, err = s.runCappedAtACut(ctx, parameters, bound)
		}
	} else {
		trace := searchTraceOf(ctx)
		open := trace.statementStep()
		exact := min(bound, s.exactReadBound(parameters))
		response, err = s.runKeywordPass(ctx, parameters, statement, exact,
			searchKeywordRead{step: searchStepBM25Read, read: readBM25})
		if deadline, ok := ctx.Deadline(); ok {
			bound = min(bound, time.Until(deadline))
		}
		if searchStatementEnded(err) && ctx.Err() == nil && bound >= time.Millisecond {
			trace.reopenStatement(open)
			response, err = s.runKeywordPass(ctx, parameters, statement, bound,
				searchKeywordRead{step: searchStepBM25Capped, read: readCappedBM25})
		}
	}
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

// emptyPageOfHiddenProjects is the page of no hit a statement answers that found none
// (scanSearchRows), and true, for a search that names no project its reader may read
// (searchParameters.namesNoProjectItsReaderMayRead): such a search can answer no item, so it
// reads none. The answer is every empty page's, and every such search, of a project that does
// not exist too, reaches it the same way.
func emptyPageOfHiddenProjects(parameters searchParameters) (displaymodel.SearchResponse, bool) {
	if !parameters.namesNoProjectItsReaderMayRead() {
		return displaymodel.SearchResponse{}, false
	}
	return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: parameters.limit, Offset: parameters.offset}, true
}

// searchKeywordRead is the bm25 read a transaction of a search by keywords of the present runs
// before its statement (runKeywordPass), and the step of the search's record that times it; the
// zero value, which a search at a cut passes, runs none.
type searchKeywordRead struct {
	step string
	read func(ctx context.Context, tx pgx.Tx, parameters searchParameters, deadline time.Time) (searchBM25Read, error)
}

// runKeywordPass runs one read transaction of a search by keywords (runKeywordSearch) under bound
// (beginKeywordRead): read, and statement after it over read's answer, whose page it answers, each
// to the end of the transaction's bound (queryWithin). The error carries the bound of the
// statement Postgres ended (searchEndedAt).
func (s *server) runKeywordPass(ctx context.Context, parameters searchParameters, statement string, bound time.Duration,
	read searchKeywordRead) (displaymodel.SearchResponse, error) {
	var response displaymodel.SearchResponse
	broadened := false
	err := s.beginKeywordRead(ctx, parameters, bound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
		// The statement binds the grants of this transaction (beginSearchScan says why), not the read
		// its caller made before it opened.
		var err error
		if ctx, parameters.viewer, err = snapshotViewerOf(ctx, tx); err != nil {
			return searchEndedAt(err, bound)
		}
		arguments := searchQueryArguments(ctx, parameters)
		if read.read != nil {
			step := searchTraceOf(ctx).startRead(read.step)
			answer, err := read.read(ctx, tx, parameters, deadline)
			step.finishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), answer.path)
			if err != nil {
				return searchEndedAt(err, bound)
			}
			// The keyword statement counts every match only after an exact read that is not
			// complete, and the read's own candidates after any other (searchBM25KeywordTotals).
			if answer, err = countBM25(ctx, tx, parameters, answer, answer.exact && !answer.complete); err != nil {
				return searchEndedAt(err, bound)
			}
			// The page's keyword arms trust the read's access and delete filters (searchBM25Legs), so
			// keyword_top must come from the read in this same REPEATABLE READ transaction: a convention,
			// held only by TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead for the HTTP targets it lists.
			arguments = searchBM25StatementArguments(arguments, answer)
			broadened = answer.broadened
		}
		return searchEndedAt(queryWithin(ctx, tx, searchStatementLeft, func(rows pgx.Rows) (err error) {
			response, err = scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees)
			return err
		}, statement, arguments...), bound)
	})
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = broadened
	return response, nil
}

// keywordStatement is the keyword statement of the search parameters name: the one of the present
// over its kinds (searchKinds.statements) in the form of its projects and date window, or the
// statement at its cut (searchAsOfQuery), or searchAsOfKeywordQuery with q inlined for a full
// document or comment search at a cut that runSearch routes to the keyword statement in place of a
// meaning statement (searchParameters.wordsAloneAtACut).
func (p searchParameters) keywordStatement() string {
	if p.wordsAloneAtACut() && !p.keywordsOnly {
		return searchAsOfKeywordQuery(*p.versions, p.ranksFirstAtACut(), p.kinds, true)
	}
	if p.versions != nil {
		return searchAsOfQuery(*p.versions, p.ranksFirstAtACut(), p.kinds)
	}
	statements := p.statements()
	switch several, until := p.projectScope() == searchSeveralProjects, p.until != nil; {
	case several && until:
		return statements.keywordSeveralUntil
	case several:
		return statements.keywordSeveral
	case until:
		return statements.keywordUntil
	}
	return statements.keyword
}

// runMeaningSearch runs the combined statement once a validated search has a query embedding.
// Its result shape matches runKeywordSearch. A search of the present makes its BM25 read first,
// while its query is still being embedded (startQueryEmbedding), and collects the vector after
// it; where the embedding failed, it answers by the keyword statement over that same read, marked
// embedder_unavailable and named keyword-degraded, as runKeywordOnlyDegraded answers a search whose
// embedding failed before any read, so the read is made once either way.
//
// Which of the three is meaningStatementFor's, over the project the caller named and the one
// row that says whether the fill has labelled the corpus (embeddingProjectKeysFilled), and
// meaningStatementForSeveral's for a search naming several projects; meaningProjectScope says
// why the choice is made here, in Go, rather than written as one "$2 is empty, or it matches"
// predicate the planner would have to serve all three ways.
// Each of them is held to the kinds this search ranks, so the choice of scope and the kind
// parameter compose. A search at a cut runs meaningStatementAtACut's statement, of one shape for
// each answer of searchParameters.ranksFirstAtACut and held to those same kinds.
//
// The meaning statement runs with searchMeaningScan's settings (beginMeaningRead), under the
// bound searchBounds gives it, which it carries where Postgres ended it (searchEndedAt), in a
// transaction a failover that cuts it runs again (beginSearchScan). The wait for the vector is
// in that transaction, so it is held to the bound less what the page statement needs
// (searchEmbedWaitReserve, queryEmbedding.collect), and the page statement runs to the end of the
// bound (queryWithin). It returns a statement cancellation to its caller, which can serve marked
// keyword results for a statement timeout and otherwise leaves the error unchanged.
func (s *server) runMeaningSearch(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if page, hidden := emptyPageOfHiddenProjects(parameters); hidden {
		return page, nil
	}
	started := time.Now()
	bound, _ := s.searchBounds(ctx)
	var response displaymodel.SearchResponse
	degraded := ""
	broadened := false
	err := s.beginMeaningRead(ctx, parameters, bound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
		// Every statement here binds the grants of this transaction (beginSearchScan says why), not
		// the read its caller made before it opened.
		var err error
		if ctx, parameters.viewer, err = snapshotViewerOf(ctx, tx); err != nil {
			return searchEndedAt(err, bound)
		}
		var statement, shape string
		if parameters.versions != nil {
			// The flag is read only where it can change the statement, a search naming one project,
			// filtered or not (meaningStatementAtACut says why a filter changes nothing at a cut).
			filled := false
			if parameters.project != "" {
				if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
					return searchEndedAt(err, bound)
				}
			}
			statement, shape = meaningStatementAtACut(parameters, filled)
		} else {
			// Each flag is read only where it can change the statement: a filtered search runs the
			// joined one whatever the fill has reached, and a search naming no project runs the
			// unscoped one, so neither pays for the progress row's savepoint. The choice is made over
			// this search's own kinds, so a request naming a kind runs the scope it would have run
			// anyway with that kind's rows left out, rather than one choice overriding the other.
			filtered := parameters.filtered()
			statements := parameters.statements()
			several := parameters.projectScope() == searchSeveralProjects
			filled := false
			if !filtered && parameters.namesProjects() {
				var err error
				if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
					return searchEndedAt(err, bound)
				}
			}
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
		// The shape is noted before the statement's reads run, so a search those reads end, or whose
		// client leaves during them, still names it (accesslog.NoteSearch); one whose embedding then
		// fails notes keyword-degraded in its place.
		parameters.noteShape(ctx, shape)
		var read searchBM25Read
		if parameters.versions == nil {
			step := searchTraceOf(ctx).startRead(searchStepBM25Read)
			var err error
			read, err = readBM25(ctx, tx, parameters, deadline)
			step.finishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
			if err != nil {
				return searchEndedAt(err, min(bound, s.keywordBound()))
			}
			if read, err = countBM25(ctx, tx, parameters, read, true); err != nil {
				return searchEndedAt(err, bound)
			}
		}
		// The embedding is collected in this open transaction, since the page statement must read the
		// read's snapshot, so the wait is held to the search's bound less what the page statement needs
		// (collect, searchEmbedWaitReserve).
		var arguments []any
		vector, err := embedding.collect(deadline.Add(-searchEmbedWaitReserve))
		if err != nil {
			slog.Warn(searchEmbeddingUnavailableLine, "error", err)
			statement, shape, degraded = parameters.keywordStatement(), searchShapeKeywordDegraded, contracts.SearchDegradedEmbedderUnavailable
			arguments = searchQueryArguments(ctx, parameters)
			parameters.noteShape(ctx, shape)
		} else {
			searchTraceOf(ctx).noteVectorSet(s.deps.Embedder.Identity())
			arguments = searchMeaningQueryArguments(ctx, parameters, vector, s.deps.Embedder.Identity())
		}
		if parameters.versions == nil {
			// The page's keyword arms trust the read's access and delete filters (searchBM25Legs), so
			// keyword_top must come from readBM25 in this same REPEATABLE READ transaction: a convention,
			// held only by TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead for the HTTP targets it lists.
			arguments = searchBM25StatementArguments(arguments, read)
			broadened = read.broadened
		}
		return searchEndedAt(queryWithin(ctx, tx, searchStatementLeft, func(rows pgx.Rows) (err error) {
			response, err = scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees)
			return err
		}, statement, arguments...), bound)
	})
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = broadened
	if s.searchScanned != nil {
		s.searchScanned(response)
	}
	response.Degraded = degraded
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

// meaningStatementAtACut is the meaning statement a search at the cut of parameters.versions runs,
// and the shape that names it on the search's request line (noteShape), filled being what
// embeddingProjectKeysFilled answered in that search's own transaction. A search naming one
// project once the fill has labelled every window takes searchAsOfMeaningScopedQuery, whose walks
// read that project's windows alone by `x.project_key = $2`, as meaningStatementFor gives an
// unfiltered search of the present meaningScoped. A search naming no project, and one naming a
// project while the fill runs, take searchAsOfMeaningQuery, whose walks read every project's
// windows: until the fill is done, `null = $2` would leave out each window it has not labelled
// (meaningProjectScope).
//
// A filtered search takes the scoped statement as an unfiltered one does, where at the present it
// takes the joined statement whatever the fill has reached. The present takes the joined one
// because the comment arm of its other two statements applies q's three filters above its
// candidate limit (searchMeaningCommentArm), where one author's nearer windows can fill that
// limit. No arm at a cut does that: in both statements each walk's test applies the project and
// the three filters to each window before the arm's limit counts it (searchAsOfWindows), and the
// walk's project predicate leaves out only windows that test refuses, but for one shape of ask
// that cmd/dispatch-seed writes and no route does, which searchAsOfMeaningQuery keeps and the
// scoped walk does not read (searchAsOfAskWindowProject). For every other window the scoped
// statement keeps the windows, in the order, that searchAsOfMeaningQuery keeps for a filtered
// search too.
//
// A search of several projects (searchSeveralProjects) is not answered at a cut: only /api/v1's
// search routes (GET /api/v1/search and GET /api/v1/search/results) read at one, GET
// /api/v2/search-results holds no history (the search handler), and every statement at a cut
// reads $2 as one project or none. So neither statement has a several-projects form.
func meaningStatementAtACut(parameters searchParameters, filled bool) (statement, shape string) {
	versions, ranksFirst := *parameters.versions, parameters.ranksFirstAtACut()
	if parameters.project != "" && filled {
		return searchAsOfMeaningScopedQuery(versions, ranksFirst, parameters.kinds), searchShapeMeaningAsOfScoped
	}
	return searchAsOfMeaningQuery(versions, ranksFirst, parameters.kinds), searchShapeMeaningAsOf
}

// embeddingProjectKeysFilled answers whether store.FillEmbeddingProjectKeys has labelled every
// embeddings row stored before migration 20261109120000 added project_key: the done of the one
// row 20261109120100 creates for that pass to record its place in, read on the caller's own
// transaction, which is the connection the meaning statement is about to run on. It answers an
// error only where it has left that transaction unusable (below).
//
// Read per search, with no cache and no flag taken at boot. During a rolling deploy one process
// makes the pass and the other skips it (api.RunEmbeddingProjectKeyFill,
// cmd/dispatch/startup_store_loops.go), and the process that skipped it has no way of its own to learn that
// the other has finished: an in-memory flag would leave half the deployment searching the
// older way for as long as the release lived. This row is the one answer both of them read,
// and it costs one read of a one-row table on a connection the search already holds.
//
// A read that fails inside its savepoint answers false, which serves the joined statement: that
// one finds a row whether it is labelled or not, so of the two answers it is the one that cannot
// drop rows from the page, where answering true over a half-labelled table would silently lose
// every row the pass has not reached. A worse plan is the right price for a complete answer, and
// the failure is logged rather than swallowed: a progress row this process cannot read is a fact
// about the deployment, not about this request.
//
// The read runs inside a savepoint of its own (embeddingProjectKeysFilledSavepoint) because a
// failure the server raises aborts the transaction it is raised in, and that is the
// transaction the meaning statement is about to run on: without the savepoint the promise
// above is not kept, and the search answers 500 rather than the joined statement's page. Both
// failures were measured that way at this change's head (INFRA-988) - the progress table
// missing, and a value this process cannot scan, whose first search on each pooled connection
// met `cached plan must not change result type` (SQLSTATE 0A000), which pgx does not retry
// inside a transaction. Rolling back to the savepoint leaves the transaction exactly as it was,
// and releasing it then hands the caller the transaction itself, not a subtransaction of it
// (endEmbeddingProjectKeysFilledRead).
//
// That holds only where the statements that make and end the savepoint succeed. The SAVEPOINT,
// the ROLLBACK TO and the RELEASE run under the transaction's statement_timeout like its other
// statements, and on a busy server the bound can end any of them, as an operator's
// pg_cancel_backend can. A server error in the SAVEPOINT aborts the transaction itself, with no
// savepoint to roll back to, and one in the ROLLBACK TO or the RELEASE leaves it aborted too;
// every later statement of it then fails with SQLSTATE 25P02, which no caller reads as the bound.
// So those failures are not answered false: the error goes back to the caller, which ends its
// search with it before its statement runs, and the error the caller classifies is the one that
// left the transaction aborted - the bound's 57014, which a search answers as a timeout and a
// related-item check as a meaning search that did not answer. Where the read inside the savepoint
// failed before its end did, both errors go back, the end's first.
//
// A missing table is not a binary newer than its database: the boot migrates before it serves
// (cmd/dispatch/startup_database.go), so a process that serves a search has applied every migration it
// carries. What does reach that state is a database somebody repaired by hand, one restored
// from a dump taken before the migration, or one somebody is in the middle of moving - and each
// of them is a fact about the deployment, which is why the read says so and answers the
// complete page rather than failing the request.
//
// The savepoint also carries the read's lock bound. The row is one row of a one-row table, so the
// only wait the read can take is for a lock another session holds on the table, and a search's
// transaction waits inside itself for no lock another process can hold. A read refused at once
// answers what a read that waited and gave up would - false, the joined statement - so the
// savepoint sets embeddingProjectKeysFilledLockWait, a try, before the read, and the rollback to
// it takes it back off the transaction the meaning statement then runs on.
//
// What it costs is three round trips on a connection the caller already holds - the savepoint,
// the lock bound, and the rollback to the savepoint sent together with its release, which go
// apart at a cut for a fourth (endEmbeddingProjectKeysFilledRead) - for every search that reads
// it: a project-scoped meaning search narrowing by none of q's filters, a project-scoped meaning
// search at a cut, filtered or not (meaningStatementAtACut), and the related-item check of one
// project, which narrows by none of them ever (relatedMeaningSearch). The other way out was to
// read the row before beginSearchScan opens the transaction at all, which costs no savepoint
// but a second acquisition from the pool per search, and the pool is the resource a deployment
// under meaning-search load runs out of first (searchMeaningScan's own measurement of 219
// backends holding it full). This way also keeps the read where both callers already make it,
// on the transaction they pass in (runMeaningSearch, relatedMeaningSearch), rather than in two
// places that could drift apart.
func (s *server) embeddingProjectKeysFilled(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledSavepoint); err != nil {
		return false, err
	}
	// Inside the savepoint, so the rollback to it below restores whatever the transaction had: a
	// `set local` is undone by a rollback to the savepoint it was made in, exactly as the read's
	// own failure is.
	var done bool
	_, err := tx.Exec(ctx, embeddingProjectKeysFilledLockWait)
	if err == nil {
		err = tx.QueryRow(ctx, embeddingProjectKeysFilledQuery).Scan(&done)
	}
	// Ended whether the read answered or failed: it wrote nothing either way, and the rollback
	// is what hands the transaction back usable when it failed.
	if endErr := endEmbeddingProjectKeysFilledRead(ctx, tx); endErr != nil {
		// The end's error leads: a caller classifies the first *pgconn.PgError of the join
		// (searchStatementEnded), and the read's own failure ahead of it - its lock bound's
		// 55P03, say - would hide the bound that ended the end.
		return false, errors.Join(endErr, err)
	}
	if err != nil {
		s.log().Warn("dispatch: a project-scoped meaning search could not read the embeddings project_key fill's progress, so it searched by each arm's own owner",
			"error", err)
		return false, nil
	}
	return done, nil
}

// endEmbeddingProjectKeysFilledRead ends the progress read's savepoint on every path the read
// takes: it rolls back to the savepoint, which undoes the read's lock bound and, where the read
// failed, the failure, and then releases it, so what the caller runs next - a search's keyword
// read and its meaning statement - runs in the transaction itself. A savepoint only rolled back
// to stays open, and every statement after it runs in a subtransaction, in which Postgres refuses
// pg_export_snapshot (SQLSTATE 25001). pgx's nested transaction ends a savepoint one way and not
// both: its Rollback sends ROLLBACK TO SAVEPOINT alone, and its Commit RELEASE SAVEPOINT alone,
// which keeps the `set local` lock bound for the statements after the read and which Postgres
// refuses once the read has failed (SQLSTATE 25P02). So the savepoint is one this read names.
//
// It sends the two in one Exec: they carry no argument, so pgx sends them as one list over the
// simple protocol, as beginSearchScan sends its settings. A transaction at a cut runs through
// the store's cutTx, which binds each statement to the cut and refuses a list (asof.Bind, a
// *asof.RefusedError) before it sends anything, so there the two go in an Exec each. The refusal
// is the transaction's own answer, not ctx's: whether the end runs one Exec or two follows the
// transaction the read ran in, so a caller that opened the transaction under one context and
// passed another here cannot send a cutTx a list it refuses. It answers any other error, from the
// list or from either statement sent alone, and sends nothing after it: the savepoint did not
// end, and embeddingProjectKeysFilled hands that error to its caller, which ends its search with
// it.
func endEmbeddingProjectKeysFilledRead(ctx context.Context, tx pgx.Tx) error {
	var refused *asof.RefusedError
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledUndo+"; "+embeddingProjectKeysFilledRelease); !errors.As(err, &refused) {
		return err
	}
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledUndo); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, embeddingProjectKeysFilledRelease)
	return err
}

// embeddingProjectKeysFilledSavepoint opens the savepoint the progress read runs in
// (embeddingProjectKeysFilled), and embeddingProjectKeysFilledUndo and
// embeddingProjectKeysFilledRelease end it (endEmbeddingProjectKeysFilledRead). Postgres takes a
// savepoint's name to mean the latest savepoint of that name, so a caller's own of the same name
// is not the one these end.
const (
	embeddingProjectKeysFilledSavepoint = `savepoint embedding_project_keys_filled`
	embeddingProjectKeysFilledUndo      = `rollback to savepoint embedding_project_keys_filled`
	embeddingProjectKeysFilledRelease   = `release savepoint embedding_project_keys_filled`
)

// embeddingProjectKeysFilledLockWait makes the progress read's lock a try, set inside the
// savepoint that read runs in (embeddingProjectKeysFilled). The one lock the read can queue behind
// is one somebody holds on embeddings_project_key_backfill - a hand repair, a migration of a later
// release - and a read refused at once answers what a read that waited and gave up would.
const embeddingProjectKeysFilledLockWait = `set local lock_timeout = '1ms'`

// embeddingProjectKeysFilledQuery reads that row's done and nothing else of it: the kind and id
// beside it are the pass's keyset cursor, which the pass alone reads
// (store.FillEmbeddingProjectKeys).
const embeddingProjectKeysFilledQuery = `select done from embeddings_project_key_backfill`

// searchLabelFillDone is embeddingProjectKeysFilledQuery as a statement's own read of that one
// row: whether store.FillEmbeddingProjectKeys has labelled every embeddings row stored before
// migration 20261109120000. The issue arm reads unlabelled issue vectors only while it is false or
// its walk came back short (searchMeaningIssueArm).
const searchLabelFillDone = `(select done from embeddings_project_key_backfill)`

// scanSearchRows reads the shared keyword/meaning/related/as-of column shape into a response:
// identity and score, headline/window/sentinels, PostgreSQL's window start and optional
// statement-owned full source and authored pieces, then whether the total was capped.
// q is the original query text for searchHref.
func scanSearchRows(rows pgx.Rows, q string, limit, offset int, trees bool) (displaymodel.SearchResponse, error) {
	response := displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var result displaymodel.SearchResult
		var kind, ownerKind, id, headline, source *string
		var start, stop string
		var pairFree bool
		var windowStart int
		var originText *string
		var originPieces []string
		var headlineParts, textParts *string
		var ownerKey, ownerTitle, ownerStatus, ownerProject, ownerSlug, ownerArtifactID, ownerName, slug, name *string
		var primary bool
		var blockID *string
		var matchBlockID *string
		var rank *float64
		if err := rows.Scan(
			&response.Total,
			&response.Reachable,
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
			&start,
			&stop,
			&pairFree,
			&windowStart,
			&originText,
			&originPieces,
			&headlineParts,
			&textParts,
			&response.TotalCapped,
		); err != nil {
			return displaymodel.SearchResponse{}, err
		}
		// A page past the last reachable row is one row of totals and no hit.
		if kind == nil {
			continue
		}
		result.Kind, result.ID, result.Rank, result.BlockID = *kind, *id, *rank, matchBlockID
		if *ownerKind == "issue" {
			// A hit at a cut can name an issue that the issues shadow does not hold then: a row
			// with no whole-issue event whose updated_at is after the cut (asof.IssueUnchangedAfter),
			// as cmd/dispatch-seed writes. The ask, comment and document arms keep such a hit with
			// a null title and status, and the hit answers them empty.
			result.Owner = model.SearchOwner{Kind: *ownerKind, Key: *ownerKey, Title: deref(ownerTitle), Status: deref(ownerStatus)}
			result.Issue = &model.SearchIssue{Key: *ownerKey, Title: deref(ownerTitle), Status: deref(ownerStatus)}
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
		// search matched (searchPageAndTailReading's document arm reads the latest version alone).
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
		// tree, so the two show the same text, with the row's own sentinel pair. Where no pair was
		// free (pairFree is false, searchSentinelLateralSQL), the text holds a character of every
		// pair, or there is no text, so the headline is read alone, with no text to set it back
		// into. The hit is read in the mode of the text it was cut from (texttrees.ModeOfKind), by
		// the snippet's check of where it draws code as by its tree, so the check reads the tree
		// the reader is shown.
		mode := texttrees.ModeOfKind(result.Kind)
		setBackInto := deref(source)
		if !pairFree {
			setBackInto = ""
		}
		// Where the headline marked nothing and the text joins a name with a `.`, `:` or `/`, the
		// headline of its parts, set onto the text as written, marks the word the parser kept
		// inside the name (searchHeadlineSelectSQL); where it marks nothing either, or cannot be
		// set, the first headline stands.
		if headlineParts != nil && textParts != nil && pairFree && strings.Contains(*headlineParts, start) {
			if parts, ok := pmdoc.PartsHeadline(*headlineParts, *textParts, setBackInto, start, stop); ok {
				headlineText = parts
			}
		}
		snippet := pmdoc.SearchSnippet(headlineText, setBackInto, start, stop, mode)
		result.Snippet = markSnippet(snippet.Markdown, start, stop)
		// A snippet's tree is no stored tree and is never primed from the table or stored in it:
		// it is one query's own headline, cut and marked for this search alone
		// (pmdoc.DisplaySnippetJSON), so there is nothing two readers would share. A null
		// headline is the empty snippet here too, for the reason above: the tree of no text.
		if trees {
			var tree json.RawMessage
			var eligible []int
			var err error
			if result.Kind == "ask" && originText != nil && originPieces == nil {
				err = errors.New("search snippet origin: ask source has no authored pieces")
			} else {
				tree, eligible, err = pmdoc.DisplaySearchSnippetJSON(snippet, deref(source), start, stop, mode,
					pmdoc.SearchSource{Text: deref(originText), WindowStart: windowStart, Pieces: originPieces})
			}
			if err != nil {
				// A failed trace keeps this hit's comments visible without failing the page.
				slog.Warn(searchSnippetOriginMissEvent, "kind", result.Kind, "id", result.ID, "error", err)
				tree, eligible = pmdoc.DisplaySnippetJSON(snippet.Markdown, start, stop, mode), nil
			}
			result.SnippetTree = displaymodel.DisplayTree(tree)
			result.SnippetTreeTaskComments = eligible
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, matchBlockID, q)
		response.Results = append(response.Results, result)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return response, nil
}

// searchEmbeddingUnavailableLine is the WARN line of a search whose query could not be embedded,
// which answers by keywords instead.
const searchEmbeddingUnavailableLine = "dispatch search: query embedding unavailable, answering keyword-only"

// embedQuery embeds q for meaning search (embed.InputQuery - Cohere's embed-v4 asymmetric mode
// embeds a query differently from a stored document), bounded by searchEmbedTimeout so one
// degraded request never holds the whole search handler open on a slow or wedged model service.
// A search at a cut embeds through here before its statement; a search of the present embeds
// beside its BM25 read instead (startQueryEmbedding).
//
// For a search, whose context carries its trace, the embedding is a step of the search's record,
// and an embedding that failed names why the search fell back, read from ctx and the bounded
// context (searchFallbackReason) before the bound is let go. The related-item check embeds through
// here too, on a context that carries no trace, and records nothing.
func (s *server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	step := searchTraceOf(ctx).start(searchStepEmbed)
	vector, reason, err := s.embedQueryBounded(ctx, q)
	step.endEmbedding(reason)
	return vector, err
}

// embedQueryBounded is embedQuery's embedding with nothing recorded: q's vector under
// searchEmbedTimeout, and the fallback reason a failure names (searchFallbackReason), read from
// ctx and the bounded context before the bound is let go.
func (s *server) embedQueryBounded(ctx context.Context, q string) ([]float32, string, error) {
	bounded, cancel := s.clock().WithTimeout(ctx, searchEmbedTimeout)
	defer cancel()
	vectors, err := s.deps.Embedder.Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		// Not a timeout: the Embedder interface promises one vector per input text, and this is
		// a contract violation by whatever implementation answered, never something an actual
		// deadline produces. The search logs this exactly like a real timeout and falls back to
		// keyword-only, which is still the right behavior for callers - the distinct message
		// matters only to whoever reads the log.
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	reason := searchFallbackReason(ctx, bounded, err)
	if err != nil {
		return nil, reason, err
	}
	return vectors[0], reason, nil
}

// queryEmbedding is a search's query embedding. A search of the present makes it on a goroutine
// of its own beside its BM25 read (startQueryEmbedding), so the embedder's time and the read's
// overlap rather than add. A search at a cut, which makes no read, embeds first and hands its
// vector on as one (readyEmbedding).
//
// A trace is built by the search's own goroutine alone (searchTrace), so the embedding's
// goroutine writes nothing on it: the search holds the embedding's step's place where it begins
// (reserveEmbedding), and writes the step there, with the wait its read and capped count left
// (embed_wait), once it collects the vector after them (collect), or once it ends without
// collecting it (finish).
type queryEmbedding struct {
	trace *searchTrace
	// step is the place of the embedding's step on trace (reserveEmbedding).
	step   int
	cancel context.CancelFunc
	// search is the search's own context, under which the embedding's runs: finish reads whether it
	// ended, which tells an embedding the search abandoned from one finish cut short.
	search context.Context
	// done closes once the embedding's goroutine has written vector, reason, err and us.
	done   chan struct{}
	vector []float32
	reason string
	err    error
	us     int64
	// recorded is whether the embedding's step is written, which collect and finish do once.
	recorded bool
	// panicked is what the embedding's goroutine recovered from a panic of the embedder, which
	// collect and finish raise again on the search's goroutine, where the server's recovery of a
	// request's panic reaches it, rather than end the process from a goroutine of its own.
	panicked any
}

// startQueryEmbedding starts embedding q beside the rest of the search ctx carries, on a context
// of its own under ctx that finish ends.
func (s *server) startQueryEmbedding(ctx context.Context, q string) *queryEmbedding {
	trace := searchTraceOf(ctx)
	embedding := &queryEmbedding{trace: trace, step: trace.reserveEmbedding(), done: make(chan struct{}), search: ctx}
	ctx, embedding.cancel = context.WithCancel(ctx)
	started := time.Now()
	go func() {
		defer close(embedding.done)
		defer func() { embedding.panicked = recover() }()
		embedding.vector, embedding.reason, embedding.err = s.embedQueryBounded(ctx, q)
		embedding.us = time.Since(started).Microseconds()
	}()
	return embedding
}

// readyEmbedding is a vector the search embedded before its statement (embedQuery), whose step
// embedQuery has written.
func readyEmbedding(vector []float32) *queryEmbedding {
	return &queryEmbedding{vector: vector, recorded: true}
}

// collect answers the query's vector, or why it has none, once the embedding has answered or
// deadline has passed, whichever comes first. For an embedding made beside the read, it records
// the wait as an embed_wait step, takes the wait out of the open statement step
// (outsideStatement), so the statement step is the statement's own time, writes the
// embedding's own step (record), and records it as one the search waited for: its time as embed_us
// and its failure's reason as the search's fallback reason (noteEmbedding). Its wait is the
// embedding's own bound (searchEmbedTimeout), the end of the search's context, which ends the
// embedding's, or deadline, past which it ends the embedding: runMeaningSearch waits in its open
// transaction, so deadline keeps that wait within the search's bound, with room left for the page
// statement (searchEmbedWaitReserve). An embedding deadline ends answers embed_timeout, as one its
// own bound ends does, and its embed_wait step ends timed_out.
func (e *queryEmbedding) collect(deadline time.Time) ([]float32, error) {
	if e.recorded {
		return e.vector, e.err
	}
	wait := e.trace.start(searchStepEmbedWait)
	outcome := searchOutcomeOK
	select {
	case <-e.done:
	default:
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-e.done:
		case <-timer.C:
			e.cancel()
			<-e.done
			if e.err != nil && e.reason == searchFallbackEmbedCancelled && e.search.Err() == nil {
				// The embedding saw its context cancelled (embed_cancelled), but the search lives:
				// the time it had for the embedding ran out, as its own bound running out does. An
				// embedder's own error, or the search's context ending, keeps its own reason.
				outcome, e.reason = searchOutcomeTimedOut, searchFallbackEmbedTimeout
				e.err = fmt.Errorf("embedding did not answer before %s of the search's bound was left: %w", searchEmbedWaitReserve, e.err)
			}
		}
		timer.Stop()
	}
	e.cancel()
	e.trace.outsideStatement(wait.end(outcome))
	e.record()
	e.trace.noteEmbedding(e.us, e.reason)
	return e.vector, e.err
}

// unavailable is whether the search collected the embedding and it had failed, so the statement
// runMeaningSearch ran is the keyword one, marked embedder_unavailable: a bound that ends it ends
// the search, as it ended runKeywordOnlyDegraded's before, rather than starting the keyword
// fallback of a meaning statement (runMeaningSearchWithFallback, runHedgedMeaningSearch).
func (e *queryEmbedding) unavailable() bool {
	return e.recorded && e.err != nil
}

// finish ends an embedding the search did not collect, as where its read failed or ran out of
// time, and writes its step. An embedding that ended on its own with a failure, or that the
// search's own context ended (embed_cancelled, as when a person types on in the command bar), is
// still why the meaning half had no vector, so it is recorded as embedQuery records one
// (noteEmbedding); one that answered, or that finish itself cut short while the search lived, is a
// step alone, leaving the fallback reason to the read's end (meaning_timeout). runSearch defers it,
// so no embedding outlives its search and no reserved step stays empty.
func (e *queryEmbedding) finish() {
	if e.recorded {
		return
	}
	ended := false
	select {
	case <-e.done:
		ended = true
	default:
	}
	e.cancel()
	<-e.done
	e.record()
	if e.reason != "" && (ended || e.search.Err() != nil) {
		e.trace.noteEmbedding(e.us, e.reason)
	}
}

// record writes the embedding's step in its place (fillEmbedding), once the embedding's goroutine
// has ended, and raises again on the search's goroutine a panic that goroutine recovered. It marks
// the embedding recorded first, so the deferred finish of a search the panic unwinds writes nothing.
func (e *queryEmbedding) record() {
	e.recorded = true
	if e.panicked != nil {
		panic(e.panicked)
	}
	e.trace.fillEmbedding(e.step, e.us, e.reason)
}

// firstTerm is the first plain word of a query text, the operators a person wrote around it
// skipped. A search binds the first term of the reading it has already taken
// (searchReading.firstTerm, searchQueryBase); this reads a text no reading was taken of, which
// is what the package's own tests of the snippet window hold.
func firstTerm(query string) string {
	return readSearchQuery(query).firstTerm()
}

func markSnippet(headline, start, stop string) string {
	return strings.NewReplacer(start, "<mark>", stop, "</mark>").Replace(html.EscapeString(headline))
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
