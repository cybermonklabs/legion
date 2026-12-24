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
	searchMinLimit         = 1
	searchDefaultLimit     = 20
	searchMaxLimit         = 50
	searchFusionK          = 60
	searchKeywordWeight    = 1.0
	searchMeaningWeight    = 0.4
	searchOwnKeyLead       = 1.0
	searchAuthorMax        = 320
	searchEmbedTimeout     = 3 * time.Second
	searchEmbedWaitReserve = 1700 * time.Millisecond
	searchMeaningFloor     = 0.25
	headlineOptions        = "MaxWords=24, MinWords=12, MaxFragments=1"
	searchWindowCandidates = 10 * contracts.SearchKindDepth
)

func searchKeywordLegs(rank func(searchColumn string) string) string {
	return buildSearchKeywordLegs(rank, searchOneProject, searchSince, 0)
}

type searchProjectScope int

const (
	searchOneProject searchProjectScope = iota
	searchSeveralProjects
)

func (scope searchProjectScope) of(column string) string {
	if scope == searchSeveralProjects {
		return column + " = any($2::text[])"
	}
	return "($2 = '' or " + column + " = $2)"
}

func (scope searchProjectScope) parameter() string {
	if scope == searchSeveralProjects {
		return "$2::text[]"
	}
	return "$2::text"
}

func (scope searchProjectScope) ofReadable(column string) string {
	return scope.ofReadableBy(column, searchViewer)
}

func (scope searchProjectScope) ofReadableBy(column, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.ProjectClause(column, viewer))
}

func (scope searchProjectScope) ofOwnedReadable(column, session string) string {
	return scope.ofOwnedReadableBy(column, session, searchViewer)
}

func (scope searchProjectScope) ofOwnedReadableBy(column, session, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.OwnedRowClause(column, session, viewer))
}

type searchWindow int

const (
	searchSince searchWindow = iota
	searchUntil
)

func buildSearchKeywordLegs(rank func(string) string, projects searchProjectScope, window searchWindow, kinds searchKinds) string {
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rank("i.search") + ` as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank("i.search") + `
    from q, unnest(q.own_keys) as named(key), issues i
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
// extra names the columns an arm set carries past that shape, in their order after r: the
// present's legs carry issue_author there (searchBM25Legs), and every other caller none.
func joinKeywordSearchArms(kinds searchKinds, arms [len(searchIndexedKinds)]string, extra ...string) string {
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
	columns := "kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,\n" +
		"                issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r"
	for _, name := range extra {
		columns += ", " + name
	}
	return `select * from (` + sql + `
) keyword_arms(` + columns + `)`
}

func searchRowFilters(status, author, written string, window searchWindow) string {
	return searchStatusFilter(status) + searchAuthorFilter(author) + searchWrittenFilter(written, window)
}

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

func searchDocumentKeywordLegIn(rank func(searchColumn string) string, projects searchProjectScope, window searchWindow) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq and ` + projects.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", window)
}

func searchKeywordRank(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
}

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
// alone, then recency, then id (searchPageAndTailSQL); what position still decides is depth, how
// many of a leg's rows reach legs at all ($7, contracts.SearchKindDepth), and nothing else. An
// issue the query names by key leads the page by searchOwnKeyLead, read from the own column the
// issue arm carries (q.own_keys), and own_lead carries that fact out of the score so the page can
// order such issues among themselves by their key, which for one number is their project's order
// (searchPageAndTailSQL). A search of the present ranks by no such sum: it fuses its BM25 lists
// and its meaning list by the reciprocal of each hit's place in each (searchBM25Fused).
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

var (
	windowOwnerUUID = store.CanonicalUUID(`split_part(e.id, '#', 1)`)
	windowItemUUID  = windowItemUUIDOf("e")
)

func windowItemUUIDOf(alias string) string {
	return store.CanonicalUUID("split_part(split_part(" + alias + ".id, '#', 1), '/', 2)")
}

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

const searchPartsSelectSQL = `case when ` + searchPartsGateSQL + `
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || $5)
       end as headline_parts,
       case when ` + searchPartsGateSQL + `
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts`

const searchPartsGateSQL = `p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)`

func searchPageAndTailReading(legsSource, texts, shown string, seen int) string {
	page := "page"
	if shown != "" {
		page = searchAsOfRankedPage
	}
	return fmt.Sprintf(`%[2]s as (
  select l.*, f.score, f.own_lead
    from %[1]s l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)%[3]s
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.artifact_slug, p.artifact_name, p.artifact_is_primary, p.id, p.block_id, p.hit_block_id, p.score::float8,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[6]s, p.capped
  from (
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text as owner_artifact_id, r.owner_name,
       ar.slug as artifact_slug, ar.name as artifact_name, coalesce(ar.is_primary, false) as artifact_is_primary,
       r.id, r.block_id, hit.block_id as hit_block_id, r.score,
       %[4]s, t.capped,
       r.own_lead, r.updated_at
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
%[5]s order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
  ) p
 order by p.score desc, case when p.own_lead then p.id end, p.updated_at desc, p.id
`, legsSource, page, shown, searchHeadlineSelectSQL, searchSnippetLaterals(texts, seen), searchPartsSelectSQL)
}

// searchSnippetLaterals is the laterals that cut a page row's snippet, over the page row r, its
// artifact ar and q, for both page builders (searchPageAndTailReading, searchPresentPageAndTail):
// texts, the lateral that gives the row the text its snippet is cut from (txt.text); the window of
// that text the headline is cut from (source_start, src); the row's origins (searchOriginLateral);
// the pair of characters its headline is cut and read with (searchSentinelLateralSQL); and the
// block of r.covers that matched (hit), among the covered blocks the acting person, bound at seen,
// may see. searchHeadlineSelectSQL selects their columns. One function writes them, so a snippet is
// cut the same way on every page.
func searchSnippetLaterals(texts string, seen int) string {
	visibleBlock := refs.VisibleEnd(searchBlockKinds, `case r.kind when 'document' then 'block' else r.kind || '_block' end`,
		`case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`,
		true, searchParam(seen))
	return fmt.Sprintf(`%[1]s  -- The window of the text the headline is cut from: the %[5]d characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, %[5]d)) as text,
           source_start.window_start
  ) src on true
%[3]s
%[4]s  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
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
     where %[2]s
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
`, texts, visibleBlock, searchOriginLateral(seen), searchSentinelLateralSQL, pmdoc.SearchWindowChars)
}

// searchPresentPageAndTail is the page and tail of a search of the present (searchBM25FusedPage),
// the RE9 counterpart of searchPageAndTailReading (dispatch://INFRA-5540/spec#b-re9-placement). It
// pages the fused ranking, over legs_unique and fused, which carry each issue's passage_id - its
// best matching document's id - and passage_score, that document's score where the lift decides
// the issue's place (searchBM25Fused), plus an issue added above its own document when the issue
// is not itself a hit (searchBM25LegsUnique). The order (searchPresentOrder) holds each such issue
// directly above its document. Where the lift decides an issue's place, the issue sorts as a member
// of its document's group: by the document's score (passage_score), then main's keys of the group,
// the issue's own_lead, its updated_at, which is the document leg's (a document leg carries its
// issue's updated_at), and the document's id, and last the issue before the document. So no other
// row can sort between the two, whatever score or recency it shares with them, and two issues
// whose documents tie stand each above its own. Every row the lift does not move sorts by main's
// keys alone.
//
// It then cuts each page row's snippet once, in the snippets CTE, with the laterals every page cuts
// them with (searchSnippetLaterals), and the final select shows each row its own snippet except
// that an issue whose best matching document is on the page (its passage_id names a document page
// row) shows that document's already-cut headline, text and window instead of its title. The
// borrow is a self-join over the computed page rows, so it reads nothing beyond main's: the
// passage comes from a document already on the page, and an added issue, which carries no owner or
// text location of its own, reads no text of its own. An issue borrows the passage text alone, not
// the document's matched block: its own block_id stays null, since an issue hit lands on its own
// page and names no block (searchHref).
//
// The select answers scanSearchRows's column shape, as searchPageAndTailReading's does. seen is
// the parameter the acting credential is bound at; $3 is the limit, $5 the headline options and $6
// the offset, as a search of the present numbers them.
func searchPresentPageAndTail(seen int, rerank bool) string {
	pageStart, pageEnd := "", "limit $3 offset $6"
	snippetColumns, lookup, payload, payloadInner, passagePage := "", "", "", "", ""
	if rerank {
		pageStart = "select h.*, row_number() over (order by " + searchPresentOrder("h") + ") as position from (\n  "
		pageEnd = fmt.Sprintf("limit greatest(%d, $3::bigint + $6::bigint)) h", searchRerankDepth)
		snippetColumns = "r.position, indexed.rerank_text, "
		payload, payloadInner = ", p.rerank_text, p.passage_id", ", x.rerank_text"
		// Each candidate keeps its own snippet until Go knows which documents the
		// final page contains. Preserve the original passage ID for identity and fallback.
		passagePage = " and false"
		lookup = fmt.Sprintf(`    left join lateral (
      select regexp_replace(left(si.text, %d), '\s+', ' ', 'g') as rerank_text
        from search_items si
       where r.position <= %d and si.kind = r.kind and si.id = r.id
       limit 1
    ) indexed on true
`, searchRerankCharacters, searchRerankDepth)
	}
	return fmt.Sprintf(`page as (
  %[6]sselect * from (select l.*, f.score, f.own_lead, f.passage_id, f.passage_score
                   from legs_unique l join fused f using (kind, id)) h
   order by %[1]s
   %[7]s
),
snippets as (
  select r.kind, r.id, r.issue_key, r.issue_title, r.issue_status,
         r.owner_project, r.owner_slug, r.owner_artifact_id, r.owner_name,
         r.block_id, r.score, r.own_lead, r.updated_at, r.passage_id, r.passage_score,
         ar.slug as ar_slug, ar.name as ar_name, ar.is_primary as ar_is_primary,
         hit.block_id as match_block_id,
         %[8]s%[3]s
    from page r cross join q
    left join artifacts ar on ar.id = r.artifact_id
%[9]s%[4]s)
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.ar_slug, p.ar_name, p.ar_is_primary, p.id, p.block_id, p.hit_block_id, p.score,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[5]s, p.capped%[10]s
  from (
select t.total, t.reachable, x.kind, case when x.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       x.issue_key, x.issue_title, x.issue_status,
       x.owner_project, x.owner_slug, x.owner_artifact_id::text as owner_artifact_id, x.owner_name,
       x.ar_slug, x.ar_name, coalesce(x.ar_is_primary, false) as ar_is_primary, x.id, x.block_id,
       x.match_block_id as hit_block_id,
       x.score::float8 as score,
       case when p.id is not null then p.headline else x.headline end as headline,
       case when p.id is not null then p.text else x.text end as text,
       -- A page with no hit answers one row of totals and no snippet row (x is null), which the
       -- scanner skips on its null kind; its sentinel pair and window start are still read into
       -- non-null columns, so they fall back to the first pair and the text's head as the inline
       -- sel lateral gives them for a null text (searchSentinelLateralSQL). Each snippet column
       -- carries the name the scanner and searchTaskOriginColumns read it by, as main's does.
       case when p.id is not null then p.start_sel else coalesce(x.start_sel, U&'\E000') end as start_sel,
       case when p.id is not null then p.stop_sel else coalesce(x.stop_sel, U&'\E001') end as stop_sel,
       case when p.id is not null then p.is_free else coalesce(x.is_free, false) end as is_free,
       case when p.id is not null then p.window_start else coalesce(x.window_start, 1) end as window_start,
       case when p.id is not null then p.origin_text else x.origin_text end as origin_text,
       case when p.id is not null then p.origin_pieces else x.origin_pieces end as origin_pieces,
       t.capped, x.passage_score, x.passage_id, x.own_lead, x.updated_at%[11]s
  from totals t cross join q
  left join snippets x on true
  left join snippets p on x.passage_id is not null and p.id = x.passage_id and p.kind = 'document'%[12]s
  ) p
 order by %[2]s
`, searchPresentOrder("h"), searchPresentOrder("p"), searchHeadlineSelectSQL, searchSnippetLaterals(searchPresentTexts, seen), searchPartsSelectSQL,
		pageStart, pageEnd, snippetColumns, lookup, payload, payloadInner, passagePage)
}

// searchPresentOrder is the order of a search of the present's page, over a, an alias of a page
// row: the fused score, or for an issue whose place the lift decides its document's score
// (passage_score); then main's keys, the named-key lead and recency; then the document's id for an
// issue the lift places and the row's own id otherwise; and last an issue before its document.
// page cuts the limit and offset by it and the final select shows the page in it, so the rows the
// page keeps and the order it shows them in cannot differ (searchPresentPageAndTail).
func searchPresentOrder(a string) string {
	return "coalesce(" + a + ".passage_score, " + a + ".score) desc, case when " + a + ".own_lead then " + a + ".id end, " +
		a + ".updated_at desc, case when " + a + ".passage_score is not null then " + a + ".passage_id else " + a + ".id end, " +
		a + ".passage_score is null"
}

const (
	searchSeenParam             = 13
	searchSeenParamUntil        = searchSeenParam + 1
	searchMeaningSeenParam      = 16
	searchMeaningSeenParamUntil = searchMeaningSeenParam + 1
)

func searchQOpener(base int, inline bool) string {
	return searchQOpenerIn(base, searchSince, inline, searchOneProject)
}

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

const searchViewer = `(select q.viewer from q)`

func searchReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(project, searchViewer))
}

func searchJoinedReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer"))
}

func searchJoinedReadableOrNone(project string) string {
	return searchPlanNeutral(`(` + project + ` is null or ` +
		access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer") + `)`)
}

func searchPlanNeutral(test string) string {
	return searchAccessTestMarker + `(nullif(` + test + `, false) is not null)`
}

const searchAccessTestMarker = "/* access test */ "

func searchOwnedReadable(project, session string) string {
	return searchPlanNeutral(access.OwnedRowClause(project, session, searchViewer))
}

func searchLabelReadable(label string, unlabelledPasses bool) string {
	if unlabelledPasses {
		return searchPlanNeutral(`(` + label + ` is null or ` + access.ProjectClause(label, searchViewer) + `)`)
	}
	return `(` + label + ` is not null and ` + searchPlanNeutral(access.ProjectClause(label, searchViewer)) + `)`
}

func searchKindsCTE(arms, exclude string, seen int) string {
	visible := refs.VisibleEnd(searchRowKinds, `case arms.kind when 'document' then 'artifact' else arms.kind end`, `arms.id::text`, false, searchParam(seen))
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

var searchIndexedKinds = [...]string{
	searchIssueKind:    "issue",
	searchDocumentKind: "document",
	searchCommentKind:  "comment",
	searchAskKind:      "ask",
	searchMessageKind:  "message",
}

type searchKinds uint8

const searchNoKind = searchKinds(1<<len(searchIndexedKinds) - 1)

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

func (k searchKinds) exclusion() string {
	return k.exclusionOn("kind")
}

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

func (k searchKinds) candidateKinds() searchKinds {
	if k == searchNoKind {
		return 0
	}
	return k
}

const searchMeaningUnindexedKinds = searchKinds(1<<searchDocumentKind | 1<<searchCommentKind)

func (k searchKinds) hasMeaningArm() bool {
	return k|searchMeaningUnindexedKinds != searchNoKind
}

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
	bm25Read                  [searchBM25Paths]string
	bm25ReadSeveral           [searchBM25Paths]string
	bm25ReadUntil             [searchBM25Paths]string
	bm25ReadSeveralUntil      [searchBM25Paths]string
	bm25ReadNames             [searchBM25Paths]bool
	bm25Count                 string
	bm25CountSeveral          string
	bm25CountUntil            string
	bm25CountSeveralUntil     string
}

var searchStatementsByKinds [int(searchNoKind) + 1]searchStatements

func (k searchKinds) statements() *searchStatements {
	pair := &searchStatementsByKinds[k]
	pair.once.Do(func() { pair.build(k, 0, false) })
	return pair
}

var searchStatementsAround sync.Map

type searchStatementsAroundKey struct {
	kinds   searchKinds
	missing store.SearchIndexSet
	rerank  bool
}

func (k searchKinds) statementsFor(missing store.SearchIndexSet, rerank bool) *searchStatements {
	if missing == 0 && !rerank {
		return k.statements()
	}
	key := searchStatementsAroundKey{kinds: k, missing: missing, rerank: rerank}
	if built, ok := searchStatementsAround.Load(key); ok {
		return built.(*searchStatements)
	}
	built := &searchStatements{}
	built.build(k, missing, rerank)
	kept, _ := searchStatementsAround.LoadOrStore(key, built)
	return kept.(*searchStatements)
}

func (p searchParameters) statements() *searchStatements {
	return p.kinds.statementsFor(p.missingIndexes, p.rerank)
}

func (pair *searchStatements) build(k searchKinds, missing store.SearchIndexSet, rerank bool) {
	exclude := k.exclusion()
	k = k.candidateKinds()
	keyword := func(projects searchProjectScope, window searchWindow, seen int) string {
		p := searchBM25ParamsFor(9, seen, window)
		p.rerank = rerank
		return searchQOpenerIn(9, window, false, projects) +
			searchBM25QueryBody(projects, window, k, exclude, p, missing)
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
	count := func(projects searchProjectScope, window searchWindow) string {
		if missing.Has(searchBM25CountIndex) {
			return ""
		}
		return searchBM25CountSQL(projects, k, searchBM25ReadParams(window))
	}
	pair.bm25Count = count(searchOneProject, searchSince)
	pair.bm25CountSeveral = count(searchSeveralProjects, searchSince)
	pair.bm25CountUntil = count(searchOneProject, searchUntil)
	pair.bm25CountSeveralUntil = count(searchSeveralProjects, searchUntil)
	meaning := func(projects searchProjectScope, window searchWindow, seen int, scope meaningProjectScope) string {
		meaningKinds := k | searchMeaningUnindexedKinds
		p := searchBM25ParamsFor(12, seen, window)
		p.rerank = rerank
		return searchQOpenerIn(12, window, true, projects) + searchMeaningArms(seen, scope, window, meaningKinds) +
			searchBM25MeaningPage(projects, window, k, meaningKinds, exclude, p, missing)
	}
	pair.meaningEvery = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningEveryProject)
	pair.meaningScoped = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningOneProject)
	pair.meaningJoined = meaning(searchOneProject, searchSince, searchMeaningSeenParam, meaningOneProjectJoined)
	pair.meaningSeveral = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam, meaningSeveralProjects)
	pair.meaningSeveralJoined = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam, meaningSeveralProjectsJoined)
	pair.meaningJoinedUntil = meaning(searchOneProject, searchUntil, searchMeaningSeenParamUntil, meaningOneProjectJoined)
	pair.meaningSeveralJoinedUntil = meaning(searchSeveralProjects, searchUntil, searchMeaningSeenParamUntil, meaningSeveralProjectsJoined)
}

func searchParam(number int) string {
	return "$" + strconv.Itoa(number)
}

var (
	searchRowKinds   = refs.KindsOf("issue", "artifact", string(refs.ItemAsk), string(refs.ItemComment), string(refs.ItemMessage))
	searchBlockKinds = refs.KindsOf(refs.BlockNodeKind, refs.ItemAsk.BlockKind(), refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind())
)

func searchQueryBody(keywordLegs, fused, exclude string, seen int) string {
	return searchQueryBodyReading(keywordLegs, fused, exclude, searchPresentTexts, "", seen)
}

func searchQueryBodyReading(keywordLegs, fused, exclude, texts, shown string, seen int) string {
	return searchKindsCTE(keywordLegs, exclude, seen) + `ranked as (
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
         false as capped
),
` + searchPageAndTailReading("legs", texts, shown, seen)
}

var searchWindowLimit = "limit " + strconv.Itoa(searchWindowCandidates)

var searchMeaningScan = []string{
	searchClientConnectionCheck,
	`set local hnsw.ef_search = 400`,
	`set local hnsw.iterative_scan = relaxed_order`,
	`set local plan_cache_mode = force_custom_plan`,
}

var searchKeywordScan = []string{
	searchClientConnectionCheck,
}

// SearchStatementBound is the 15-second bound on each regular search statement, as every
// deployment runs it: cmd/dispatch refuses a DISPATCH_SEARCH_HEDGE_AFTER that does not start the
// hedge inside it (Deps.SearchHedgeAfter).
const SearchStatementBound = 15 * time.Second

const searchStatementBound = SearchStatementBound

func (s *server) statementBound() time.Duration {
	return cmp.Or(s.searchBound, searchStatementBound)
}

const searchTimeoutFallbackBudget = time.Second

const searchKeywordBudgetAtACut = 6 * time.Second

func (s *server) searchBoundsAtACut() (meaning, keyword time.Duration) {
	bound := cmp.Or(s.cutStatementBound, s.statementBound())
	keyword = cmp.Or(s.searchCutKeywordBudget, searchKeywordBudgetAtACut)
	if keyword >= bound {
		keyword = bound / 2
	}
	return bound - keyword, keyword
}

func (s *server) searchBounds(ctx context.Context) (meaning, fallback time.Duration) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return s.searchBoundsAtACut()
	}
	return s.statementBound(), s.searchFallbackAllowance()
}

func (s *server) searchFallbackAllowance() time.Duration {
	return cmp.Or(s.searchFallbackBudget, searchTimeoutFallbackBudget)
}

const searchClientConnectionCheckInterval = time.Second

var searchClientConnectionCheck = `set local client_connection_check_interval = '` + searchClientConnectionCheckInterval.String() + `'`

func searchStatementEnded(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}

var errSearchTimedOut = errors.New("the search statement ran past its statement_timeout")

const searchTimeoutMessage = "the search did not finish within its %s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound"

type endedSearchStatement struct {
	bound time.Duration
	err   error
}

func (e *endedSearchStatement) Error() string { return e.err.Error() }
func (e *endedSearchStatement) Unwrap() error { return e.err }

func searchEndedAt(err error, bound time.Duration) error {
	if !searchStatementEnded(err) {
		return err
	}
	return &endedSearchStatement{bound: bound, err: err}
}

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

func (s *server) beginMeaningScan(ctx context.Context) (pgx.Tx, error) {
	bound, _ := s.searchBounds(ctx)
	return s.beginSearchScan(ctx, searchMeaningScan, bound)
}

func (s *server) beginKeywordRead(ctx context.Context, parameters searchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, parameters.readScan(searchKeywordScan), bound)
}

func (s *server) beginMeaningRead(ctx context.Context, parameters searchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, parameters.readScan(searchMeaningScan), bound)
}

func (p searchParameters) readScan(scan []string) []string {
	if p.versions != nil {
		return scan
	}
	return append(slices.Clip(scan), searchBM25ReadPlanSettings)
}

func (p searchParameters) countScan() []string {
	if !p.namesProjects() {
		return nil
	}
	return []string{searchCountWorkMem}
}

const searchCountWorkMemSize = "16MB"

const (
	searchCountWorkMem      = `set local work_mem = '` + searchCountWorkMemSize + `'`
	searchCountWorkMemReset = `set local work_mem to default`
)

func searchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+1)
	settings = append(settings, store.StatementTimeoutSetting(bound))
	return append(settings, scan...)
}

func (s *server) beginSearchScan(ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	settings := searchScanSettings(scan, bound)
	if _, atCut := asof.CutFrom(ctx); atCut {
		tx, err := s.deps.Store.Pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			if _, err := tx.Exec(ctx, setting); err != nil {
				_ = tx.Rollback(context.WithoutCancel(ctx))
				return nil, err
			}
		}
		return tx, nil
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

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

func (scope meaningProjectScope) joined() bool {
	return scope == meaningOneProjectJoined || scope == meaningSeveralProjectsJoined
}

func searchQueryMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope) string {
	return buildSearchMeaningBody(keywordLegs, fused, exclude, seen, scope, searchSince, 0)
}

func buildSearchMeaningBody(keywordLegs, fused, exclude string, seen int, scope meaningProjectScope, window searchWindow, kinds searchKinds) string {
	arms := kinds | searchMeaningUnindexedKinds
	return searchMeaningArms(seen, scope, window, arms) +
		searchMeaningRankedPageOver(keywordLegs, fused, exclude, searchPresentTexts, "", seen, arms, searchOwnWindowLegs(kinds, seen))
}

func searchMeaningArms(seen int, scope meaningProjectScope, window searchWindow, kinds searchKinds) string {
	issue := searchMeaningIssueArm(scope, window, seen)
	document := `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from artifacts a where a.id = ` + windowOwnerUUID + ` limit 1) a on true
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true, q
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
	label := ""
	if !scope.joined() {
		label = "\n     and " + searchLabelReadable("e.project_key", true)
	}
	ask := searchMeaningCandidates("meaning_ask", `
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, `+askBlockNodeSQL+` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from asks k where k.id = `+windowItemUUID+` limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11`+scope.candidateProject("coalesce(i.project_key, p.key)")+`
     and `+searchJoinedReadableOrNone("coalesce(i.project_key, p.key)")+label+`
     and `+refs.VisibleKind("ask", "k.id::text", searchParam(seen))+
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window),
		"e.embedding <=> $9::vector", strconv.Itoa(searchWindowCandidates)) + searchMeaningAskProjectionWhere(searchMeaningAskOwnerRule)
	message := searchMeaningCandidates("meaning_message", `
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = `+windowItemUUID+` limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+label+`
     and `+refs.VisibleKind("message", "m.id::text", searchParam(seen))+
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window),
		"e.embedding <=> $9::vector", strconv.Itoa(searchWindowCandidates)) + searchMeaningMessageProjection
	return joinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message})
}

func searchMeaningCandidates(name, selection, distance, depth string) string {
	walk, full := name+"_walk", name+"_walk_full"
	return walk + ` as materialized (` + selection + `
   order by ` + distance + `
   limit ` + depth + `
),
` + full + ` as materialized (
  select case when n = ` + depth + ` then true else n = (
    select count(*) from (` + selection + `
     limit walked.n + 1
    ) exact_scope
  ) end as complete
    from (select count(*) as n from ` + walk + `) walked
),
` + name + `_candidates as (
  select * from ` + walk + ` where (select complete from ` + full + `)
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

const searchMeaningSimilarity = `1 - distance`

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

var searchMeaningAskOwnerRule = `
     and (owner_project is not null or issue_key is not null or ` +
	access.ItemOwnerClause("issue_key", "coalesce(artifact_id, block_artifact_id)", searchViewer) + `)`

func searchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown string, seen int, kinds searchKinds) string {
	return searchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown, seen, kinds, searchRankedLegs)
}

func searchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown string, seen int, kinds searchKinds, legs string) string {
	var arms strings.Builder
	arms.WriteString(keywordLegs)
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
			arms.WriteString(kind)
		}
	}
	return searchKindsCTE(arms.String(), exclude, seen) + `ranked as (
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
         false as capped
),
` + searchPageAndTailReading("legs_unique", texts, shown, seen)
}

const searchRankedLegs = `legs as (
  select * from ranked where pos <= $7
),
`

type searchOwnWindowKind struct {
	kind                        int
	windowKind, ownerKey        string
	blockKind, blockOwner, join string
	budget                      int
}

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
// keyword row's and the page names a block of (searchPageAndTailSQL); and its place among the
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
func searchOwnWindowLegs(kinds searchKinds, seen int, extra ...string) string {
	var legs, names strings.Builder
	for _, own := range searchOwnWindowKinds {
		if searchMeaningUnindexedKinds&(1<<own.kind) == 0 || kinds&(1<<own.kind) != 0 {
			continue
		}
		visible := refs.VisibleEnd(searchBlockKinds, "'"+own.blockKind+"'",
			own.blockOwner+" || '#' || covered.block_id", true, searchParam(seen))
		legs.WriteString(searchOwnWindowLeg(own, visible, extra))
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

const (
	searchOwnWindowDocumentWindows = contracts.SearchOwnWindowDocumentWindows
	searchOwnWindowCommentWindows  = contracts.SearchOwnWindowCommentWindows
)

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
// extra names the columns the statement's legs carry past the shared shape, in their order after
// r, as joinKeywordSearchArms takes them: a search of the present's legs carry issue_author
// (searchBM25Legs), the related-item check's none, and the leg carries the candidate's own of each,
// so it matches its statement's legs either way.
func searchOwnWindowLeg(own searchOwnWindowKind, visible string, extra []string) string {
	name, windowKind, ownerKey, join := searchOwnWindowLegName(own), own.windowKind, own.ownerKey, own.join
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
         false as own, w.r` + extraLegColumns("l", extra) + `,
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

// extraLegColumns is the columns extra names, each as a comma and the column of alias, in order,
// for the own-window leg's select after r (searchOwnWindowLeg).
func extraLegColumns(alias string, extra []string) string {
	var columns strings.Builder
	for _, name := range extra {
		columns.WriteString(", " + alias + "." + name)
	}
	return columns.String()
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
func searchMeaningIssueArm(scope meaningProjectScope, window searchWindow, seen int) string {
	if scope.joined() {
		return searchMeaningIssueArmJoined(scope, window, seen)
	}
	unfiltered := searchUnfiltered(window)
	return searchMeaningCandidates("meaning_issue", `
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("e.project_key")+`
     and `+searchLabelReadable("e.project_key", false)+`
     and `+refs.VisibleKind("issue", "e.id", searchParam(seen))+`
     and (select `+unfiltered+` from q)`, "e.embedding <=> $9::vector", "$7") +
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
     and (select not (`+unfiltered+`) from q)`, "e.embedding <=> $9::vector", "$7") +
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

func searchUnfiltered(window searchWindow) string {
	test := `q.status_filter = '' and q.author_filter = '' and q.updated_since is null`
	if window == searchUntil {
		test += ` and q.updated_to is null`
	}
	return test
}

func searchMeaningIssueArmJoined(scope meaningProjectScope, window searchWindow, seen int) string {
	return searchMeaningCandidates("meaning_issue", `
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.candidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", searchParam(seen))+
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window),
		"e.embedding <=> $9::vector", "$7") + searchMeaningIssueProjection
}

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

const searchMeaningCommentProject = `coalesce(i.project_key, p.key)`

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

const searchMeaningCommentJoinedProjection = `meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_comment_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_comment_candidates.id, r desc, window_id
)`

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

const (
	searchFallbackKeyword          = searchShapeKeyword
	searchFallbackKeywordCancelled = "keyword-cancelled"
)

const searchRequestKeyHex = 16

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

func (p searchParameters) noteShape(ctx context.Context, shape string) {
	searchTraceOf(ctx).noteShape(shape)
	if p.logKey == "" {
		return
	}
	accesslog.NoteSearch(ctx, p.logKey, shape)
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
	defer record.finish()
	w, r = &record.writer, record.request
	who, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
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
	numberProject := strings.TrimSpace(query.Get("number_project"))
	if numberProject != "" && !projectKeyPattern.MatchString(numberProject) {
		writeError(w, r, apicode.InvalidNumberProject,
			projectKeyProblem("number_project", numberProject))
		return
	}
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

	reading := readSearchQuery(searchText)
	parameters := searchParameters{text: searchText, project: project, numberProject: numberProject,
		status: status, author: author, since: since, kinds: kinds, limit: limit, offset: offset,
		keywordsOnly: keywordsOnly, trees: wantsDisplayTrees(r), reading: &reading, who: who, viewer: viewer}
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
	parameters.logKey = s.searchRequestKey(parameters)
	response, err := s.searchAnswer(r, origin, parameters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response.Filters = searchAppliedFilters(parameters)
	WriteJSON(w, http.StatusOK, response)
}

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

func searchQueryTooComplex(err error) bool {
	s := store.ReadSQLState(err)
	return s.Is(pgerrcode.InternalError) && s.PgError().Message == "tsquery stack too small" ||
		s.Is(pgerrcode.ProgramLimitExceeded) && s.PgError().Message == "tsquery is too complex"
}

func (s *server) searchAnswer(r *http.Request, origin searchorigin.Origin, parameters searchParameters) (displaymodel.SearchResponse, error) {
	ctx := r.Context()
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

func (s *server) runSearch(ctx context.Context, origin searchorigin.Origin, parameters searchParameters) (response displaymodel.SearchResponse, err error) {
	if !origin.Valid() {
		return displaymodel.SearchResponse{}, errSearchWithoutOrigin
	}
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	if parameters.clock == nil {
		parameters.clock = s.clock()
	}
	trace := searchTraceOf(ctx)
	if trace == nil {
		trace = newSearchTrace()
		ctx = withSearchTrace(ctx, trace)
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
		parameters.missingIndexes = missing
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
	reranking := s.deps.SearchReranking
	parameters.rerank = reranking.Client != nil && !parameters.keywordsOnly && parameters.versions == nil && parameters.offset < searchRerankDepth
	var releaseMeaning func()
	run := s.runKeywordOnlyDegraded
	busy := false
	switch {
	case parameters.keywordsOnly:
		run = s.runKeywordsOnly
	case parameters.wordsAloneAtACut():
		run = s.runKeywordsOnly
	case s.deps.Embedder == nil:
		trace.noteNoEmbedder()
	default:
		slots := s.meaningSearchSlots()
		held := true
		switch {
		case parameters.waitForMeaning:
			if err := slots.waitForAnswerer(ctx); err != nil {
				return displaymodel.SearchResponse{}, err
			}
		case !parameters.kinds.hasMeaningArm():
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
			releaseMeaning = slots.release
			defer func() {
				if releaseMeaning != nil {
					releaseMeaning()
				}
			}()
			var embedding *queryEmbedding
			if parameters.versions == nil {
				embedding = s.startQueryEmbedding(ctx, parameters.text)
				defer embedding.finish()
			} else if vector, err := s.embedQuery(ctx, parameters.text); err != nil {
				slog.Warn(searchEmbeddingUnavailableLine, "error", err)
			} else {
				trace.noteVectorSet(s.deps.Embedder.Identity())
				embedding = readyEmbedding(vector)
			}
			if embedding != nil {
				run = func(ctx context.Context, parameters searchParameters) (searchPage, error) {
					return s.runMeaningSearchWithFallback(ctx, parameters, embedding)
				}
			}
		}
	}
	trace.startStatement(searchStepStatement)
	page, err := run(ctx, parameters)
	if err != nil {
		err = searchFailed(ctx, err)
	}
	trace.endStatement(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	response = page.SearchResponse
	if busy && response.Total == 0 {
		return displaymodel.SearchResponse{}, searchBusyError()
	}
	if parameters.missingIndexes != 0 && response.Degraded == "" {
		response.Degraded = contracts.SearchDegradedIndexesBuilding
	}
	if parameters.rerank {
		if releaseMeaning != nil {
			releaseMeaning()
			releaseMeaning = nil
		}
		page.SearchResponse = response
		if err := reranking.finishPage(ctx, parameters, &page); err != nil {
			return displaymodel.SearchResponse{}, err
		}
		response = page.SearchResponse
	}
	step = trace.start(searchStepPostMarks)
	err = s.stampSearchPostMarks(ctx, response.Results)
	step.endWith(ctx, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return response, nil
}

func (s *server) runMeaningSearchWithFallback(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (searchPage, error) {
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
		return searchPage{}, err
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
		return searchPage{}, err
	}
	response.Degraded = contracts.SearchDegradedMeaningTimeout
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func logMeaningStatementEnded(ctx context.Context, parameters searchParameters, err error) string {
	shape := ""
	if parameters.logKey != "" {
		shape = accesslog.SearchShape(ctx)
	}
	slog.WarnContext(ctx, "dispatch search: meaning statement ended", "error", err, "search_key", parameters.logKey, "search_shape", shape)
	return shape
}

func (s *server) runHedgedMeaningSearch(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (searchPage, error) {
	meaningCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return searchPage{}, err
	}
	keywordRead, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return searchPage{}, err
	}
	started := time.Now()
	deadline := started.Add(cmp.Or(s.searchFallbackBudget, s.statementBound()))
	read := make(chan hedgedKeywordRead, 1)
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
		return searchPage{}, err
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
		return searchPage{}, err
	}
	keyword.response.Degraded = contracts.SearchDegradedMeaningTimeout
	keyword.response.TookMS = time.Since(started).Milliseconds()
	return keyword.response, nil
}

type hedgedKeywordRead struct {
	response searchPage
	err      error
	outcome  string
}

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

func (s *server) runKeywordOnlyDegraded(ctx context.Context, parameters searchParameters) (searchPage, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordDegraded)
}

func (s *server) runKeywordBusy(ctx context.Context, parameters searchParameters) (searchPage, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordBusy)
}

func (s *server) runKeywordFallback(ctx context.Context, parameters searchParameters, shape string) (searchPage, error) {
	parameters.noteShape(ctx, shape)
	response, err := s.runKeywordSearch(ctx, parameters, s.statementBound())
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

func (s *server) runKeywordsOnly(ctx context.Context, parameters searchParameters) (searchPage, error) {
	parameters.noteShape(ctx, searchShapeKeyword)
	return s.runKeywordSearch(ctx, parameters, s.statementBound())
}

func (s *server) runKeywordSearch(ctx context.Context, parameters searchParameters, bound time.Duration) (searchPage, error) {
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return searchPage{}, err
	}
	started := time.Now()
	tx, err := s.beginKeywordRead(ctx, parameters, bound)
	if err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	statement := parameters.keywordStatement()
	arguments := searchQueryArguments(ctx, parameters)
	broadened := false
	if parameters.versions == nil {
		step := searchTraceOf(ctx).startBM25()
		read, err := readBM25(ctx, tx, parameters, bound)
		step.finishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
		if err != nil {
			return searchPage{}, searchEndedAt(err, bound)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			return searchPage{}, searchEndedAt(err, bound)
		}
		arguments = searchBM25StatementArguments(arguments, read)
		broadened = read.broadened
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := scanSearchPage(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees, parameters.rerank)
	if err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = broadened
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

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

func (s *server) runMeaningSearch(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (searchPage, error) {
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return searchPage{}, err
	}
	started := time.Now()
	bound, _ := s.searchBounds(ctx)
	tx, err := s.beginMeaningRead(ctx, parameters, bound)
	if err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	var statement, shape string
	if parameters.versions != nil {
		filled := false
		if parameters.project != "" {
			if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
				return searchPage{}, searchEndedAt(err, bound)
			}
		}
		statement, shape = meaningStatementAtACut(parameters, filled)
	} else {
		filtered := parameters.filtered()
		statements := parameters.statements()
		several := parameters.projectScope() == searchSeveralProjects
		filled := false
		if !filtered && parameters.namesProjects() {
			if filled, err = s.embeddingProjectKeysFilled(ctx, tx); err != nil {
				return searchPage{}, searchEndedAt(err, bound)
			}
		}
		statement, shape = meaningStatementFor(statements, parameters.project, filled, filtered)
		if several {
			statement, shape = meaningStatementForSeveral(statements, filled, filtered)
		}
		if parameters.until != nil {
			statement, shape = statements.meaningJoinedUntil, searchShapeMeaningJoined
			if several {
				statement = statements.meaningSeveralJoinedUntil
			}
		}
	}
	parameters.noteShape(ctx, shape)
	var read searchBM25Read
	if parameters.versions == nil {
		step := searchTraceOf(ctx).startBM25()
		read, err = readBM25(ctx, tx, parameters, bound)
		step.finishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
		if err != nil {
			return searchPage{}, searchEndedAt(err, bound)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			return searchPage{}, searchEndedAt(err, bound)
		}
	}
	degraded := ""
	var arguments []any
	vector, waited, err := embedding.collect(read.deadline.Add(-searchEmbedWaitReserve))
	if err != nil {
		slog.Warn(searchEmbeddingUnavailableLine, "error", err)
		statement, shape, degraded = parameters.keywordStatement(), searchShapeKeywordDegraded, contracts.SearchDegradedEmbedderUnavailable
		arguments = searchQueryArguments(ctx, parameters)
		parameters.noteShape(ctx, shape)
	} else {
		searchTraceOf(ctx).noteVectorSet(s.deps.Embedder.Identity())
		arguments = searchMeaningQueryArguments(ctx, parameters, vector, s.deps.Embedder.Identity())
	}
	if waited {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(time.Until(read.deadline))); err != nil {
			return searchPage{}, searchEndedAt(err, bound)
		}
	}
	if parameters.versions == nil {
		arguments = searchBM25StatementArguments(arguments, read)
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := scanSearchPage(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees, parameters.rerank)
	if err != nil {
		return searchPage{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = read.broadened
	if s.searchScanned != nil {
		s.searchScanned(response.SearchResponse)
	}
	response.Degraded = degraded
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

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

func meaningStatementForSeveral(statements *searchStatements, filled, filtered bool) (statement, shape string) {
	if filled && !filtered {
		return statements.meaningSeveral, searchShapeMeaningScoped
	}
	return statements.meaningSeveralJoined, searchShapeMeaningJoined
}

func meaningStatementAtACut(parameters searchParameters, filled bool) (statement, shape string) {
	versions, ranksFirst := *parameters.versions, parameters.ranksFirstAtACut()
	if parameters.project != "" && filled {
		return searchAsOfMeaningScopedQuery(versions, ranksFirst, parameters.kinds), searchShapeMeaningAsOfScoped
	}
	return searchAsOfMeaningQuery(versions, ranksFirst, parameters.kinds), searchShapeMeaningAsOf
}

func (s *server) embeddingProjectKeysFilled(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, embeddingProjectKeysFilledSavepoint); err != nil {
		return false, err
	}
	var done bool
	_, err := tx.Exec(ctx, embeddingProjectKeysFilledLockWait)
	if err == nil {
		err = tx.QueryRow(ctx, embeddingProjectKeysFilledQuery).Scan(&done)
	}
	if endErr := endEmbeddingProjectKeysFilledRead(ctx, tx); endErr != nil {
		return false, errors.Join(endErr, err)
	}
	if err != nil {
		s.log().Warn("dispatch: a project-scoped meaning search could not read the embeddings project_key fill's progress, so it searched by each arm's own owner",
			"error", err)
		return false, nil
	}
	return done, nil
}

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

const (
	embeddingProjectKeysFilledSavepoint = `savepoint embedding_project_keys_filled`
	embeddingProjectKeysFilledUndo      = `rollback to savepoint embedding_project_keys_filled`
	embeddingProjectKeysFilledRelease   = `release savepoint embedding_project_keys_filled`
)

const embeddingProjectKeysFilledLockWait = `set local lock_timeout = '200ms'`

const embeddingProjectKeysFilledQuery = `select done from embeddings_project_key_backfill`

const searchLabelFillDone = `(select done from embeddings_project_key_backfill)`

func scanSearchRows(rows pgx.Rows, q string, limit, offset int, trees bool) (displaymodel.SearchResponse, error) {
	page, err := scanSearchPage(rows, q, limit, offset, trees, false)
	return page.SearchResponse, err
}

func scanSearchPage(rows pgx.Rows, q string, limit, offset int, trees, rerank bool) (searchPage, error) {
	response := searchPage{SearchResponse: displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: limit, Offset: offset}}
	for rows.Next() {
		var result displaymodel.SearchResult
		var kind, ownerKind, id, headline, source, indexed, passageID *string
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
		fields := [...]any{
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
			&indexed,
			&passageID,
		}
		n := len(fields)
		if !rerank {
			n -= 2
		}
		if err := rows.Scan(fields[:n]...); err != nil {
			return searchPage{}, err
		}
		if kind == nil {
			continue
		}
		if rerank {
			response.passageIDs = append(response.passageIDs, deref(passageID))
		}
		if rerank && len(response.Results) < searchRerankDepth {
			response.addRerankInput(*kind, deref(ownerKey), deref(ownerTitle), cmp.Or(deref(name), deref(ownerName)), deref(indexed))
		}
		result.Kind, result.ID, result.Rank, result.BlockID = *kind, *id, *rank, matchBlockID
		if *ownerKind == "issue" {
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
		headlineText := deref(headline)
		mode := texttrees.ModeOfKind(result.Kind)
		setBackInto := deref(source)
		if !pairFree {
			setBackInto = ""
		}
		if headlineParts != nil && textParts != nil && pairFree && strings.Contains(*headlineParts, start) {
			if parts, ok := pmdoc.PartsHeadline(*headlineParts, *textParts, setBackInto, start, stop); ok {
				headlineText = parts
			}
		}
		snippet := pmdoc.SearchSnippet(headlineText, setBackInto, start, stop, mode)
		result.Snippet = markSnippet(snippet.Markdown, start, stop)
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
		return searchPage{}, err
	}
	return response, nil
}

const searchEmbeddingUnavailableLine = "dispatch search: query embedding unavailable, answering keyword-only"

func (s *server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	step := searchTraceOf(ctx).start(searchStepEmbed)
	vector, reason, err := s.embedQueryBounded(ctx, q)
	step.endEmbedding(reason)
	return vector, err
}

func (s *server) embedQueryBounded(ctx context.Context, q string) ([]float32, string, error) {
	bounded, cancel := s.clock().WithTimeout(ctx, searchEmbedTimeout)
	defer cancel()
	vectors, err := s.deps.Embedder.Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	reason := searchFallbackReason(ctx, bounded, err)
	if err != nil {
		return nil, reason, err
	}
	return vectors[0], reason, nil
}

type queryEmbedding struct {
	trace    *searchTrace
	step     int
	cancel   context.CancelFunc
	search   context.Context
	done     chan struct{}
	vector   []float32
	reason   string
	err      error
	us       int64
	recorded bool
	panicked any
}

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

func readyEmbedding(vector []float32) *queryEmbedding {
	return &queryEmbedding{vector: vector, recorded: true}
}

func (e *queryEmbedding) collect(deadline time.Time) (vector []float32, waited bool, err error) {
	if e.recorded {
		return e.vector, false, e.err
	}
	wait := e.trace.start(searchStepEmbedWait)
	outcome := searchOutcomeOK
	select {
	case <-e.done:
	default:
		waited = true
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-e.done:
		case <-timer.C:
			e.cancel()
			<-e.done
			if e.err != nil && e.reason == searchFallbackEmbedCancelled && e.search.Err() == nil {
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
	return e.vector, waited, e.err
}

func (e *queryEmbedding) unavailable() bool {
	return e.recorded && e.err != nil
}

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

func (e *queryEmbedding) record() {
	e.recorded = true
	if e.panicked != nil {
		panic(e.panicked)
	}
	e.trace.fillEmbedding(e.step, e.us, e.reason)
}

func firstTerm(query string) string {
	return readSearchQuery(query).firstTerm()
}

func markSnippet(headline, start, stop string) string {
	return strings.NewReplacer(start, "<mark>", stop, "</mark>").Replace(html.EscapeString(headline))
}

func issueDocumentHref(issueHref, slug string, primary bool) string {
	if primary {
		return issueHref + "/spec"
	}
	return issueHref + "/artifacts/" + url.PathEscape(slug)
}

func projectDocumentHref(project, slug string) string {
	return "/projects/" + url.PathEscape(project) + "/documents/" + url.PathEscape(slug)
}

func searchHref(kind string, owner model.SearchOwner, artifact *model.SearchArtifact, primary bool, id string, blockID, matchBlock *string, query string) string {
	issueHref := "/issues/" + owner.Key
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
