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

	"github.com/sjawhar/envoy/clock"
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
	searchHitRankChars     = 65536
	searchEmbedTimeout     = 3 * time.Second
	searchEmbedWaitReserve = 1700 * time.Millisecond
	searchEmbedBudget      = 900 * time.Millisecond
	searchMeaningFloor     = 0.25
	headlineOptions        = "MaxWords=24, MinWords=12, MaxFragments=1"
	searchWindowCandidates = 10 * contracts.SearchKindDepth
)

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

func searchKeywordRank(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
}

const askBlockNodeSQL = `case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end`

var searchOwnKeyScoreSQL = fmt.Sprintf(`%g + 1.0 / (1 + coalesce(array_position((select own_keys from q), id), cardinality((select own_keys from q))))`, searchOwnKeyLead)

var searchFusedSQL = fmt.Sprintf(`fused as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own) then %[3]s
              else sum(case list when 'keyword' then %[1]g * r else %[2]g * r end) / ($8 + 1)
          end as score
    from legs group by kind, id
),
`, searchKeywordWeight, searchMeaningWeight, searchOwnKeyScoreSQL)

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
      when 'comment' then (select ` + refs.StatusCommentBodySQL("c.body", "c.author", searchViewer) + ` from comments c where c.id = r.id::uuid)
      when 'ask' then (select ` + askSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  offset 0) txt on true
`

const (
	searchHeadlineSQL       = `ts_headline('english', src.text, q.tsq, 'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || `
	searchHeadlineSelectSQL = searchHeadlineSQL + `$5) as headline,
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

var searchPartsSelectSQL = searchPartsSelect("$5")

func searchPartsSelect(options string) string {
	return `case when ` + searchPartsGateSQL + `
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || ` + options + `)
       end as headline_parts,
       case when ` + searchPartsGateSQL + `
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts`
}

var searchSourceWindowSQL = fmt.Sprintf(`  -- Cut a window around the first term, or from the head of the source.
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, %d)) as text,
           source_start.window_start
  offset 0) src on true
`, pmdoc.SearchWindowChars)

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

func searchSnippetLaterals(texts string, seen int) string {
	visibleBlock := refs.VisibleEnd(searchBlockKinds, `case r.kind when 'document' then 'block' else r.kind || '_block' end`,
		`case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`,
		true, searchParam(seen))
	return fmt.Sprintf(`%[1]s%[2]s%[3]s%[4]s  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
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
          when 'document' then (select x.text from document_block_history x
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
     where %[5]s
     order by ts_rank_cd(to_tsvector('english', search_text(left(coalesce(block.text, ''), %[6]d))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
`, texts, searchSourceWindowSQL, searchOriginLateralWithPlans(seen), searchSentinelLateralSQL, visibleBlock, searchHitRankChars)
}

func searchPresentPageAndTail(seen int) string {
	return fmt.Sprintf(`page as (
  select * from (select l.*, f.score, f.own_lead, f.passage_id, f.passage_score
                   from legs_unique l join fused f using (kind, id)) h
   order by %[1]s
   limit $3 offset $6
),
snippets as (
  select r.kind, r.id, r.issue_key, r.issue_title, r.issue_status,
         r.owner_project, r.owner_slug, r.owner_artifact_id, r.owner_name,
         r.block_id, r.score, r.own_lead, r.updated_at, r.passage_id, r.passage_score,
         ar.slug as ar_slug, ar.name as ar_name, ar.is_primary as ar_is_primary,
         hit.block_id as match_block_id,
         %[3]s
    from page r cross join q
    left join artifacts ar on ar.id = r.artifact_id
%[4]s)
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.ar_slug, p.ar_name, p.ar_is_primary, p.id, p.block_id, p.hit_block_id, p.score,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[5]s, p.capped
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
       t.capped, x.passage_score, x.passage_id, x.own_lead, x.updated_at
  from totals t cross join q
  left join snippets x on true
  left join snippets p on x.passage_id is not null and p.id = x.passage_id and p.kind = 'document'
  ) p
 order by %[2]s
`, searchPresentOrder("h"), searchPresentOrder("p"), searchHeadlineSelectSQL, searchSnippetLaterals(searchPresentTexts, seen), searchPartsSelectSQL)
}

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
	once                sync.Once
	keyword             string
	keywordSeveral      string
	keywordUntil        string
	keywordSeveralUntil string
	searchMeaningForms
	bm25Read              [searchBM25Paths]string
	bm25ReadSeveral       [searchBM25Paths]string
	bm25ReadUntil         [searchBM25Paths]string
	bm25ReadSeveralUntil  [searchBM25Paths]string
	bm25ReadNames         [searchBM25Paths]bool
	builtinRead           [searchSeveralProjects + 1][searchUntil + 1]string
	builtinReadNames      bool
	bm25Count             string
	bm25CountSeveral      string
	bm25CountUntil        string
	bm25CountSeveralUntil string
	bound                 *searchMeaningForms
}

type searchMeaningForms struct {
	meaningEvery              string
	meaningScoped             string
	meaningJoined             string
	meaningSeveral            string
	meaningSeveralJoined      string
	meaningJoinedUntil        string
	meaningSeveralJoinedUntil string
}

type searchMeaningForm struct {
	text     *string
	projects searchProjectScope
	window   searchWindow
	scope    meaningProjectScope
}

func (f *searchMeaningForms) forms() [7]searchMeaningForm {
	return [...]searchMeaningForm{
		{&f.meaningEvery, searchOneProject, searchSince, meaningEveryProject},
		{&f.meaningScoped, searchOneProject, searchSince, meaningOneProject},
		{&f.meaningJoined, searchOneProject, searchSince, meaningOneProjectJoined},
		{&f.meaningSeveral, searchSeveralProjects, searchSince, meaningSeveralProjects},
		{&f.meaningSeveralJoined, searchSeveralProjects, searchSince, meaningSeveralProjectsJoined},
		{&f.meaningJoinedUntil, searchOneProject, searchUntil, meaningOneProjectJoined},
		{&f.meaningSeveralJoinedUntil, searchSeveralProjects, searchUntil, meaningSeveralProjectsJoined},
	}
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
	builtin bool
}

func (k searchKinds) statementsAround(missing store.SearchIndexSet, builtin bool) *searchStatements {
	if missing == 0 && !builtin {
		return k.statements()
	}
	key := searchStatementsAroundKey{kinds: k, missing: missing, builtin: builtin}
	if built, ok := searchStatementsAround.Load(key); ok {
		return built.(*searchStatements)
	}
	built := &searchStatements{}
	built.build(k, missing, builtin)
	kept, _ := searchStatementsAround.LoadOrStore(key, built)
	return kept.(*searchStatements)
}

func (p searchParameters) statements() *searchStatements {
	return p.kinds.statementsAround(p.missingIndexes, p.builtin)
}

func (pair *searchStatements) build(k searchKinds, missing store.SearchIndexSet, builtin bool) {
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
	if builtin {
		for projects := range pair.builtinRead {
			for window := range pair.builtinRead[projects] {
				pair.builtinRead[projects][window], pair.builtinReadNames = searchBuiltinReadSQL(searchProjectScope(projects), searchWindow(window), k, missing)
			}
		}
	} else {
		for path := range searchBM25Paths {
			pair.bm25Read[path], pair.bm25ReadNames[path] = searchBM25ReadSQL(searchOneProject, searchSince, k, missing, path, searchBM25ProductionDepths)
			pair.bm25ReadSeveral[path], _ = searchBM25ReadSQL(searchSeveralProjects, searchSince, k, missing, path, searchBM25ProductionDepths)
			pair.bm25ReadUntil[path], _ = searchBM25ReadSQL(searchOneProject, searchUntil, k, missing, path, searchBM25ProductionDepths)
			pair.bm25ReadSeveralUntil[path], _ = searchBM25ReadSQL(searchSeveralProjects, searchUntil, k, missing, path, searchBM25ProductionDepths)
		}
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
	writeSearchMeaningForms(&pair.searchMeaningForms, k, exclude, missing)
	pair.bound = &searchMeaningForms{}
	writeSearchMeaningBoundForms(pair.bound, k, exclude, missing)
}

func (form searchMeaningForm) opening() (seen int, p searchBM25Params, opener string) {
	seen = searchMeaningSeenParam
	if form.window == searchUntil {
		seen = searchMeaningSeenParamUntil
	}
	return seen, searchBM25ParamsFor(12, seen, form.window), searchQOpenerIn(12, form.window, true, form.projects)
}

func writeSearchMeaningForms(texts *searchMeaningForms, k searchKinds, exclude string, missing store.SearchIndexSet) {
	meaningKinds := k | searchMeaningUnindexedKinds
	for _, form := range texts.forms() {
		seen, p, opener := form.opening()
		*form.text = opener + searchMeaningArms(seen, form.scope, form.window, meaningKinds) +
			searchBM25MeaningPage(form.projects, form.window, k, meaningKinds, exclude, p, missing)
	}
}

func writeSearchMeaningBoundForms(texts *searchMeaningForms, k searchKinds, exclude string, missing store.SearchIndexSet) {
	for _, form := range texts.forms() {
		_, p, opener := form.opening()
		p = p.withVectors(missing)
		vectors := meaningVectorParams{first: p.vectors}
		bound := opener + meaningArmsBoundSQL(vectors, vectors.next(), meaningVectorArmKinds)
		page := searchBM25MeaningPage(form.projects, form.window, k, k, exclude, p, missing)
		*form.text = bound + page
		if unread := searchParamsUnread(*form.text, vectors.next()+len(meaningVectorArmKinds)); len(unread) > 0 {
			*form.text = bound + strings.TrimSuffix(meaningArmsUnreadSQL(unread), "\n") + ",\n" + page
			searchMeaningPageUnread.Store(*form.text, unread)
		}
	}
}

var searchMeaningPageUnread sync.Map

func searchMeaningUnreadBound(statement string, bindings []any) []any {
	unread, ok := searchMeaningPageUnread.Load(statement)
	if !ok {
		return bindings
	}
	bindings = slices.Clone(bindings)
	for _, number := range unread.([]int) {
		bindings[number-1] = nil
	}
	return bindings
}

func searchParam(number int) string {
	return "$" + strconv.Itoa(number)
}

var (
	searchRowNodeKinds = []string{"issue", "artifact", string(refs.ItemAsk), string(refs.ItemComment), string(refs.ItemMessage)}

	searchRowKinds   = refs.KindsOf(searchRowNodeKinds...)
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

func (s *server) searchSpan(ctx context.Context) time.Duration {
	meaning, fallback := s.searchBounds(ctx)
	return meaning + fallback
}

func (s *server) startSearch(ctx context.Context, parameters searchParameters) (searchParameters, error) {
	if parameters.clock == nil {
		parameters.clock = s.clock()
	}
	if !parameters.deadline.IsZero() {
		return parameters, nil
	}
	if _, atCut := asof.CutFrom(ctx); !atCut && parameters.versions == nil {
		if err := s.drainSearchItemsBeforeSearch(ctx); err != nil {
			return parameters, err
		}
	}
	now := parameters.clock.Now()
	if deadline, set := ctx.Deadline(); set {
		parameters.deadline = now.Add(time.Until(deadline))
	} else {
		parameters.deadline = now.Add(s.searchSpan(ctx))
	}
	return parameters, nil
}

var errSearchDeadlinePassed = errors.New("the search's deadline passed before the read was sent")

// searchAfterPageBound is the least time the reads after a search's page have, from the moment the
// page is there: a page that is ready is answered, however little of the deadline its stages left.
const searchAfterPageBound = 5 * time.Second

type searchReads struct {
	pool     *store.Pool
	tx       pgx.Tx
	deadline time.Time
	clock    clock.Clock
}

func (s *server) searchReads(parameters searchParameters) searchReads {
	return searchReads{pool: s.deps.Store.Pool, deadline: parameters.deadline, clock: parameters.boundClock()}
}

func (r searchReads) left() time.Duration {
	return r.deadline.Sub(r.clock.Now())
}

func (r searchReads) within(d time.Duration) searchReads {
	if limit := r.clock.Now().Add(d); limit.Before(r.deadline) {
		r.deadline = limit
	}
	return r
}

func (r searchReads) afterPage() searchReads {
	if own := r.clock.Now().Add(searchAfterPageBound); own.After(r.deadline) {
		r.deadline = own
	}
	return r
}

func (r searchReads) send(ctx context.Context, sql string, args []any) (pgx.BatchResults, error) {
	if r.tx == nil {
		left := r.left()
		if left < time.Millisecond {
			return nil, errSearchDeadlinePassed
		}
		return asof.SendBoundedRead(ctx, r.pool, left, sql, args...)
	}
	batch := &pgx.Batch{}
	if err := r.queueBound(batch); err != nil {
		return nil, err
	}
	batch.Queue(sql, args...)
	results := r.tx.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, err
	}
	return results, nil
}

func (r searchReads) queueBound(batch *pgx.Batch) error {
	left := r.left()
	if left < time.Millisecond {
		return errSearchDeadlinePassed
	}
	batch.Queue(`select set_config('statement_timeout', $1, true)`, strconv.FormatInt(store.StatementTimeout(left).Milliseconds(), 10))
	return nil
}

// openSnapshot begins a read-only snapshot under a statement_timeout of what is left of the reads'
// bound and reads the caller's access again in it. The reads it answers run in that snapshot until
// their end gives the connection back.
func (s *server) openSnapshot(ctx context.Context, reads searchReads) (searchReads, model.Viewer, error) {
	left := reads.left()
	if left < time.Millisecond {
		return reads, model.Viewer{}, errSearchDeadlinePassed
	}
	tx, err := s.beginSearchScan(ctx, nil, left)
	if err != nil {
		return reads, model.Viewer{}, err
	}
	reads.tx = tx
	_, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		reads.end(ctx)
		return reads, model.Viewer{}, err
	}
	return reads, viewer, nil
}

func (r searchReads) end(ctx context.Context) {
	if r.tx != nil {
		_ = r.tx.Rollback(context.WithoutCancel(ctx))
	}
}

func (r searchReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	results, err := r.send(ctx, sql, args)
	if err != nil {
		return nil, err
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, err
	}
	return &searchReadRows{Rows: rows, results: results}, nil
}

func (r searchReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	results, err := r.send(ctx, sql, args)
	if err != nil {
		return searchReadRow{err: err}
	}
	return searchReadRow{row: results.QueryRow(), results: results}
}

type searchReadRows struct {
	pgx.Rows
	results pgx.BatchResults
}

func (r *searchReadRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *searchReadRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.Close()
	}
	return err
}

func (r *searchReadRows) Close() {
	r.Rows.Close()
	_ = r.results.Close()
}

type searchReadRow struct {
	row     pgx.Row
	results pgx.BatchResults
	err     error
}

func (r searchReadRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	err := r.row.Scan(dest...)
	if closed := r.results.Close(); err == nil {
		err = closed
	}
	return err
}

func (s *server) searchRefusal(ctx context.Context, span time.Duration, err error) error {
	if errors.Is(err, errSearchDeadlinePassed) {
		return errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(span))
	}
	if !errors.Is(err, errSearchTimedOut) {
		err = searchFailed(ctx, searchEndedAt(err, span))
	}
	if !errors.Is(err, errSearchTimedOut) {
		return err
	}
	bound := s.statementBound()
	var ended *endedSearchStatement
	if errors.As(err, &ended) {
		bound = ended.bound
	}
	return errorf(apicode.SearchTimeout, searchTimeoutMessage, store.StatementTimeout(bound))
}

func (s *server) beginMeaningScan(ctx context.Context) (pgx.Tx, error) {
	bound, _ := s.searchBounds(ctx)
	return s.beginSearchScan(ctx, searchMeaningScan, bound)
}

func (s *server) beginKeywordRead(ctx context.Context, parameters searchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, parameters.readScan(searchKeywordScan), bound)
}

func (s *server) beginMeaningRead(ctx context.Context, parameters searchParameters, bound time.Duration) (pgx.Tx, error) {
	return s.beginSearchScan(ctx, append(slices.Clip(parameters.readScan(searchMeaningScan)), store.AllowIdleSetting(bound)), bound)
}

func (p searchParameters) readScan(scan []string) []string {
	if p.versions != nil || p.builtin {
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

var presentSearchTx = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func searchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+1)
	settings = append(settings, store.StatementTimeoutSetting(bound))
	return append(settings, scan...)
}

func (s *server) beginSearchScan(ctx context.Context, scan []string, bound time.Duration) (pgx.Tx, error) {
	settings := searchScanSettings(scan, bound)
	if _, atCut := asof.CutFrom(ctx); atCut {
		tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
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
	tx, err := s.deps.Store.Pool.BeginTx(ctx, presentSearchTx)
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
		searchMeaningRankedPageOver(keywordLegs, fused, exclude, searchPresentTexts, "", seen, arms, searchOwnWindowLegs(kinds, seen, 0))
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
	ask := searchMeaningAskArm(scope, window, seen)
	message := searchMeaningMessageArm(scope, window, seen)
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
	kind                 int
	windowKind, ownerKey string
	blockKind            string
	blockOwner           func(owner string) string
	blockRow             string
	join                 string
	budget               int
	project              string
}

var searchOwnWindowKinds = [...]searchOwnWindowKind{searchOwnWindowDocument, searchOwnWindowComment}

var (
	searchOwnWindowDocument = searchOwnWindowKind{kind: searchDocumentKind, windowKind: refs.DocumentWindowKind, ownerKey: "l.id",
		blockKind: refs.BlockNodeKind, blockOwner: func(owner string) string { return owner + ".ref_key" },
		blockRow: "ar", join: "\n    join artifacts ar on ar.id = l.artifact_id",
		budget: searchOwnWindowDocumentWindows, project: "l.owner_project"}
	searchOwnWindowComment = searchOwnWindowKind{kind: searchCommentKind, windowKind: refs.ItemComment.WindowKind(), ownerKey: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		blockKind: refs.ItemComment.BlockKind(), blockOwner: func(owner string) string { return "'" + refs.ItemComment.WindowOwnerKey("") + "' || " + owner + ".id" },
		blockRow: "l", budget: searchOwnWindowCommentWindows,
		project: "coalesce((select ci.project_key from issues ci where ci.key = l.issue_key), l.owner_project)"}
)

func (own searchOwnWindowKind) blocksSeen(window, owner, seen string) string {
	return `not exists (
           select from unnest(` + window + `.covers) covered(block_id)
            where (` + refs.VisibleEnd(searchBlockKinds, "'"+own.blockKind+"'", own.blockOwner(owner)+" || '#' || covered.block_id", true, seen) + `) is not true
         )`
}

func searchOwnWindowLegs(kinds searchKinds, seen, vectorParams int, extra ...string) string {
	var legs, names strings.Builder
	for _, own := range searchOwnWindowKinds {
		if searchMeaningUnindexedKinds&(1<<own.kind) == 0 || kinds&(1<<own.kind) != 0 {
			continue
		}
		credential := searchParam(seen)
		found := ""
		if arm := meaningVectorArmOf[own.kind]; vectorParams != 0 && arm != nil {
			p := meaningVectorParams{first: vectorParams}
			found = "(" + meaningVectorReached(arm, own.project, p) + " and exists (" + meaningVectorArmFinds(own, arm, p, credential) + "))"
		}
		legs.WriteString(searchOwnWindowLeg(own, credential, found, extra))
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

func searchOwnWindowLeg(own searchOwnWindowKind, credential, found string, extra []string) string {
	name, windowKind, ownerKey, join := searchOwnWindowLegName(own), own.windowKind, own.ownerKey, own.join
	visibleText := ""
	if own.kind == searchCommentKind {
		visibleText = ` and not case when ` + refs.ViewerHidesProjectsSQL(searchViewer) + ` then exists (
       select from comments comment_source where comment_source.id = ` + store.CanonicalUUID("l.id") + `
         and ` + refs.StatusCommentAuthorSQL("comment_source.author") + `
     ) else false end`
	}
	seen := func(alias string) string {
		return own.blocksSeen(alias, own.blockRow, credential)
	}
	unwalked := ""
	if found != "" {
		unwalked = `
                   and not ` + found
	}
	count := func(limit string) string {
		return `cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = '` + windowKind + `' and split_part(c.id, '#', 1) = ` + ownerKey + `
                   and ` + seen("c") + visibleText + unwalked + `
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
         and ` + seen("e") + visibleText + unwalked + `
       order by r desc nulls last, window_id
       limit 1
    ) w
   where w.r >= $10
),
`
}

func extraLegColumns(alias string, extra []string) string {
	var columns strings.Builder
	for _, name := range extra {
		columns.WriteString(", " + alias + "." + name)
	}
	return columns.String()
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

const searchShapeVectors = "+vectors"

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
	parameters, err := s.startSearch(r.Context(), parameters)
	if err != nil {
		s.writeHandlerError(w, r, s.searchRefusal(r.Context(), s.searchSpan(r.Context()), err))
		return
	}
	if cut, atCut := asof.CutFrom(r.Context()); atCut {
		versions, err := s.deps.Store.TextVersionsAt(asof.WithoutCut(r.Context()), cut.Time(), parameters.deadline.Sub(parameters.clock.Now()))
		var notReached *store.TextVersionsNotReachedError
		switch {
		case errors.As(err, &notReached):
			writeSearchNotFilled(w, r, cut, notReached)
			return
		case err != nil:
			s.writeHandlerError(w, r, s.searchRefusal(r.Context(), s.searchSpan(r.Context()), err))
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
	parameters.vectorArms = parameters.versions == nil && r.Header.Get(meaningVectorArmsHeader) == "on"
	ctx := r.Context()
	span := s.searchSpan(ctx)
	parameters, err := s.startSearch(ctx, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	reads := s.searchReads(parameters)
	engine, err := readSearchEngine(asof.WithoutCut(ctx), reads, parameters.text)
	if searchQueryTooComplex(err) {
		return displaymodel.SearchResponse{}, errorf(apicode.InvalidQuery,
			"q holds more operators before one word than Postgres's query parser can hold; one dash excludes a word, and two cancel")
	}
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	parameters.engine, parameters.display = &engine, true
	response, err := s.runSearch(ctx, origin, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, s.searchRefusal(ctx, span, err)
	}
	response.Query.Operators = engine.operators()
	response.SearchID = searchTraceOf(ctx).recordID()
	return response, nil
}

func (s *server) runSearch(ctx context.Context, origin searchorigin.Origin, parameters searchParameters) (displaymodel.SearchResponse, error) {
	if !origin.Valid() {
		return displaymodel.SearchResponse{}, errSearchWithoutOrigin
	}
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	parameters, err := s.startSearch(ctx, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, err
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
	response, err := s.runSearchStages(ctx, trace, parameters)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	if err := s.readAfterPage(ctx, s.searchReads(parameters).afterPage(), parameters, response.Results); err != nil {
		err = searchFailed(ctx, searchEndedAt(err, s.searchSpan(ctx)))
		trace.fail(ctx, err)
		return displaymodel.SearchResponse{}, err
	}
	response.TookMS += time.Since(started).Milliseconds()
	return response, nil
}

func (s *server) runSearchStages(ctx context.Context, trace *searchTrace, parameters searchParameters) (response displaymodel.SearchResponse, err error) {
	reads := s.searchReads(parameters)
	defer func() { trace.settle(ctx, response, err) }()
	if parameters.versions == nil {
		indexStep := trace.start(searchStepIndexes)
		read, err := s.searchRead(ctx, reads)
		if err != nil {
			return displaymodel.SearchResponse{}, err
		}
		parameters.builtin, parameters.missingIndexes = read.Builtin, read.Missing
		if read.Missing != 0 {
			indexStep.end(contracts.SearchDegradedIndexesBuilding)
		}
		if parameters.engine == nil {
			engine, err := readSearchEngine(ctx, reads, parameters.text)
			if err != nil {
				return displaymodel.SearchResponse{}, err
			}
			parameters.engine = &engine
		}
	}
	step := trace.start(searchStepKeys)
	keys, _ := searchKeyForms(parameters.text)
	step.end(searchOutcomeOK)
	if len(keys) == 0 {
		const nodesSQL = "select numnode(websearch_to_tsquery('english', " + searchWebsearchText + "))"
		var nodes int
		step := trace.start(searchStepNumnode)
		if parameters.versions == nil {
			nodes = parameters.engine.nodes
		} else {
			var lexemes bool
			err = reads.QueryRow(ctx,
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
		case !parameters.kinds.hasMeaningArm() && !s.meaningVectorFormArmsRun(ctx, reads, parameters):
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
				embedding = s.startQueryEmbedding(ctx, parameters)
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
	if parameters.missingIndexes != 0 && response.Degraded == "" {
		response.Degraded = contracts.SearchDegradedIndexesBuilding
	}
	return response, nil
}

// answersByKeywords says whether the keyword fallback answers a search whose meaning statement ended
// with err: one its bound ended, and one that lost its transaction with a meaning item.
func answersByKeywords(ctx context.Context, err error) bool {
	var lost *lostMeaningTransaction
	return errors.As(err, &lost) || errors.Is(searchFailed(ctx, err), errSearchTimedOut)
}

func (s *server) runMeaningSearchWithFallback(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	if _, atCut := asof.CutFrom(ctx); !atCut && s.deps.SearchHedgeAfter > 0 && !parameters.vectorArms {
		return s.runHedgedMeaningSearch(ctx, parameters, embedding)
	}
	started := time.Now()
	response, err := s.runMeaningSearch(ctx, parameters, embedding)
	if !answersByKeywords(ctx, err) || embedding.unavailable() {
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
	trace.endStatement(ctx, searchFailed(ctx, err))
	fallback := trace.start(searchStepKeywordFallback)
	response, fallbackErr := s.runKeywordSearch(fallbackCtx, parameters, bound)
	fallback.end(searchKeywordFallbackOutcome(ctx, fallbackCtx, fallbackErr))
	trace.noteMeaningTimeout()
	if fallbackErr != nil && fallbackCtx.Err() == nil && !searchStatementEnded(fallbackErr) {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", fallbackErr, "search_key", parameters.logKey, "search_shape", shape)
	}
	if fallbackErr != nil || len(response.Results) == 0 {
		return displaymodel.SearchResponse{}, err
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

func (s *server) runHedgedMeaningSearch(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (displaymodel.SearchResponse, error) {
	meaningCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	keywordRead, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	clock := s.clock()
	started := clock.Now()
	deadline := started.Add(cmp.Or(s.searchFallbackBudget, s.statementBound()))
	read := make(chan hedgedKeywordRead, 1)
	var start sync.Once
	var cancelKeyword context.CancelFunc
	startKeyword := func() {
		start.Do(func() {
			bound := deadline.Sub(clock.Now())
			if bound < time.Millisecond {
				return
			}
			keywordCtx, cancel := clock.WithDeadline(keywordRead, deadline)
			cancelKeyword = cancel
			go func() {
				keywordTrace := &searchTrace{steps: make([]searchStep, 0, 3)}
				response, err := s.runKeywordSearch(withSearchTrace(keywordCtx, keywordTrace), parameters, bound)
				read <- hedgedKeywordRead{response: response, err: err, outcome: searchKeywordFallbackOutcome(ctx, keywordCtx, err), steps: keywordTrace.steps}
			}()
		})
	}
	hedge := clock.AfterFunc(s.deps.SearchHedgeAfter, startKeyword)
	response, err := s.runMeaningSearch(meaningCtx, parameters, embedding)
	hedge.Stop()
	if !answersByKeywords(ctx, err) || embedding.unavailable() {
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
	trace.endStatement(ctx, searchFailed(ctx, err))
	fallback := trace.start(searchStepKeywordFallback)
	keyword := <-read
	if trace != nil {
		trace.steps = append(trace.steps, keyword.steps...)
	}
	fallback.end(keyword.outcome)
	trace.noteMeaningTimeout()
	if keyword.outcome == searchOutcomeFailed {
		slog.WarnContext(ctx, "dispatch search: keyword fallback failed", "error", keyword.err, "search_key", parameters.logKey, "search_shape", shape)
	}
	if keyword.err != nil || len(keyword.response.Results) == 0 {
		return displaymodel.SearchResponse{}, err
	}
	keyword.response.Degraded = contracts.SearchDegradedMeaningTimeout
	keyword.response.TookMS = clock.Now().Sub(started).Milliseconds()
	return keyword.response, nil
}

type hedgedKeywordRead struct {
	response displaymodel.SearchResponse
	err      error
	outcome  string
	steps    []searchStep
}

func (s *server) runKeywordOnlyDegraded(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordDegraded)
}

func (s *server) runKeywordBusy(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
	return s.runKeywordFallback(ctx, parameters, searchShapeKeywordBusy)
}

func (s *server) runKeywordFallback(ctx context.Context, parameters searchParameters, shape string) (displaymodel.SearchResponse, error) {
	parameters.noteShape(ctx, shape)
	response, err := s.runKeywordSearch(ctx, parameters, s.statementBound())
	if err == nil {
		response.Degraded = contracts.SearchDegradedEmbedderUnavailable
	}
	return response, err
}

func (s *server) runKeywordsOnly(ctx context.Context, parameters searchParameters) (displaymodel.SearchResponse, error) {
	parameters.noteShape(ctx, searchShapeKeyword)
	return s.runKeywordSearch(ctx, parameters, s.statementBound())
}

func (s *server) runKeywordSearch(ctx context.Context, parameters searchParameters, bound time.Duration) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	parameters.keywordHelpers = s.prepareSearchKindRead(ctx, parameters, parameters.boundClock().Now().Add(bound))
	defer parameters.keywordHelpers.close()
	tx, err := s.beginKeywordRead(ctx, parameters, bound)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	if parameters.ownKeys, err = parameters.leadKeys(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	trace := searchTraceOf(ctx)
	clock := parameters.boundClock()
	outcome := func(err error) string { return searchOutcome(ctx, searchFailed(ctx, searchEndedAt(err, bound))) }
	statement := parameters.keywordStatement()
	arguments := searchQueryArguments(ctx, parameters)
	broadened := false
	if parameters.versions == nil {
		step := searchTraceOf(ctx).startBM25()
		read, err := readBM25(ctx, tx, parameters, bound)
		parameters.keywordHelpers.record(ctx, searchEndedAt(err, bound))
		step.finishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
		if err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
		countStarted := clock.Now()
		read, err = countBM25(ctx, tx, parameters, read)
		if parameters.bm25Count() != "" {
			trace.recordPart(searchStepCount, clock.Now().Sub(countStarted), outcome(err))
		}
		if err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
		arguments = searchBM25StatementArguments(arguments, read, s.deps.SearchAddedIssues)
		broadened = read.broadened
	}
	pageStarted := clock.Now()
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		trace.recordPart(searchStepPage, clock.Now().Sub(pageStarted), outcome(err))
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer rows.Close()

	response, err := s.scanVisibleSearchRows(ctx, tx, rows, parameters, searchSnippetQuery{term: parameters.queryReading().firstTerm()})
	rows.Close()
	trace.recordPart(searchStepPage, clock.Now().Sub(pageStarted), outcome(err))
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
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

func (s *server) runMeaningSearch(ctx context.Context, parameters searchParameters, embedding *queryEmbedding) (response displaymodel.SearchResponse, err error) {
	if err := requireSearchViewer(parameters.viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	started := time.Now()
	bound, _ := s.searchBounds(ctx)
	boundClock := parameters.boundClock()
	deadline := boundClock.Now().Add(bound)
	parameters.keywordHelpers = s.prepareSearchKindRead(ctx, parameters, deadline)
	defer parameters.keywordHelpers.close()
	fills := searchReads{pool: s.deps.Store.Pool, deadline: deadline, clock: boundClock}.within(fillRecordReadBound)
	fill := s.meaningVectorArmsFill(ctx, fills, parameters.vectorArms)
	queueArms := meaningQueueArms(parameters, fill != fillNotDone)
	var marks []context.Context
	if len(queueArms) > 0 {
		marks = s.meaningHelperMarks(ctx, parameters)
	}
	tx, snapshot, err := s.beginMeaningSearch(ctx, parameters, deadline.Sub(boundClock.Now()), len(marks) > 0)
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if parameters.keywordHelpers != nil {
		parameters.keywordHelpers.snapshot = snapshot
	}
	if ctx, parameters.viewer, err = snapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	if parameters.ownKeys, err = parameters.leadKeys(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	outcome := func(err error) string { return searchOutcome(ctx, searchFailed(ctx, searchEndedAt(err, bound))) }
	identity := s.deps.Embedder.Identity()
	var statement, shape string
	var queue *meaningQueue
	var cutUnread []int
	if parameters.versions != nil {
		statement, shape = meaningStatementAtACut(parameters)
		if len(queueArms) > 0 {
			scope := meaningEveryProject
			if parameters.project != "" {
				scope = meaningOneProject
			}
			statement, cutUnread = searchAsOfMeaningBoundQuery(*parameters.versions, parameters.ranksFirstAtACut(), parameters.kinds)
			queue = s.newMeaningQueue(parameters, queueArms, meaningVectorReadProjects(parameters), deadline, identity,
				searchAsOfMeaningItems(searchAsOfLiteral(*parameters.versions), scope, parameters.kinds))
		}
	} else {
		filtered := parameters.filtered()
		set := parameters.statements()
		statements := &set.searchMeaningForms
		if len(queueArms) > 0 {
			statements = set.bound
			queue = s.newMeaningQueue(parameters, queueArms, meaningVectorReadProjects(parameters), deadline, identity, nil)
		}
		several := parameters.projectScope() == searchSeveralProjects
		statement, shape = meaningStatementFor(statements, parameters.project, filtered)
		if several {
			statement, shape = meaningStatementForSeveral(statements, filtered)
		}
		if parameters.until != nil {
			statement, shape = statements.meaningJoinedUntil, searchShapeMeaningJoined
			if several {
				statement = statements.meaningSeveralJoinedUntil
			}
		}
	}
	if queue != nil {
		queue.fillUnread = fill == fillUnread
		shape += searchShapeVectors
		defer func() {
			queue.stop()
			queue.recordHelpers(searchTraceOf(ctx), outcome(err))
		}()
	}
	parameters.noteShape(ctx, shape)
	if queue != nil && snapshot != "" {
		queue.startHelpers(marks, snapshot, embedding)
	}
	var read searchBM25Read
	if parameters.versions == nil {
		step := searchTraceOf(ctx).startBM25()
		read, err = readBM25By(ctx, tx, parameters, deadline)
		parameters.keywordHelpers.record(ctx, searchEndedAt(err, bound))
		step.finishBM25(ctx, searchFailed(ctx, searchEndedAt(err, bound)), read.path)
		if err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
		countStarted := boundClock.Now()
		read, err = countBM25(ctx, tx, parameters, read)
		if parameters.bm25Count() != "" {
			searchTraceOf(ctx).recordPart(searchStepCount, boundClock.Now().Sub(countStarted), outcome(err))
		}
		if err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
	}
	degraded := ""
	var arguments []any
	vector, waited, err := embedding.collect(deadline.Add(-searchEmbedWaitReserve))
	meaning := err == nil
	if !meaning {
		slog.Warn(searchEmbeddingUnavailableLine, "error", err)
		statement, shape, degraded = parameters.keywordStatement(), searchShapeKeywordDegraded, contracts.SearchDegradedEmbedderUnavailable
		arguments = searchQueryArguments(ctx, parameters)
		parameters.noteShape(ctx, shape)
	} else {
		searchTraceOf(ctx).noteVectorSet(identity)
		arguments = searchMeaningQueryArguments(ctx, parameters, vector, identity)
		if queue != nil {
			joined := boundClock.Now()
			err := queue.join(ctx, tx, vector)
			queue.recordRounds(searchTraceOf(ctx), joined, outcome(err))
			if err != nil {
				return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
			}
		}
	}
	if parameters.versions == nil {
		arguments = searchBM25StatementArguments(arguments, read, s.deps.SearchAddedIssues)
	}
	if meaning && queue != nil {
		if parameters.versions == nil {
			arguments = searchMeaningUnreadBound(statement, meaningPageBindings(arguments, queue))
		} else {
			arguments = append(arguments, queue.answers(searchMeaningVectorArms)...)
		}
		for _, number := range cutUnread {
			arguments[number-1] = nil
		}
	}
	if waited || queue != nil {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(boundClock.Now()))); err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
	}
	if meaning && s.meaningStatementBound > 0 {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(s.meaningStatementBound)); err != nil {
			return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
		}
	}
	pageStarted := boundClock.Now()
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		searchTraceOf(ctx).recordPart(searchStepPage, boundClock.Now().Sub(pageStarted), outcome(err))
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	response, err = s.scanVisibleSearchRows(ctx, tx, rows, parameters, searchSnippetQuery{term: parameters.queryReading().firstTerm()})
	rows.Close()
	searchTraceOf(ctx).recordPart(searchStepPage, boundClock.Now().Sub(pageStarted), outcome(err))
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	response.Query.Broadened = read.broadened
	if s.searchScanned != nil {
		s.searchScanned(response)
	}
	if meaning && queue != nil {
		for _, cause := range queue.degraded() {
			degraded = contracts.SearchDegradedMeaningPartial
			searchTraceOf(ctx).noteDegraded(contracts.SearchDegradedMeaningPartial, cause)
		}
	}
	response.Degraded = degraded
	response.TookMS = time.Since(started).Milliseconds()
	return response, nil
}

func meaningPageBindings(arguments []any, queue *meaningQueue) []any {
	arguments = append(arguments, meaningVectorBindings(queue.reach())...)
	return append(append(arguments, true), queue.answers(meaningVectorArmKinds)...)
}

func meaningStatementFor(statements *searchMeaningForms, project string, filtered bool) (statement, shape string) {
	switch {
	case filtered:
		return statements.meaningJoined, searchShapeMeaningJoined
	case project == "":
		return statements.meaningEvery, searchShapeMeaningEvery
	default:
		return statements.meaningScoped, searchShapeMeaningScoped
	}
}

func meaningStatementForSeveral(statements *searchMeaningForms, filtered bool) (statement, shape string) {
	if filtered {
		return statements.meaningSeveralJoined, searchShapeMeaningJoined
	}
	return statements.meaningSeveral, searchShapeMeaningScoped
}

func meaningStatementAtACut(parameters searchParameters) (statement, shape string) {
	versions, ranksFirst := *parameters.versions, parameters.ranksFirstAtACut()
	if parameters.project != "" {
		return searchAsOfMeaningScopedQuery(versions, ranksFirst, parameters.kinds), searchShapeMeaningAsOfScoped
	}
	return searchAsOfMeaningQuery(versions, ranksFirst, parameters.kinds), searchShapeMeaningAsOf
}

func scanSearchRows(rows pgx.Rows, q string, limit, offset int, trees bool) (displaymodel.SearchResponse, error) {
	return scanSearchRowsWithDocuments(rows, q, limit, offset, trees, nil)
}

type searchSnippetRead struct {
	headline, source, headlineParts, textParts *string
	start, stop                                string
	pairFree                                   bool
	windowStart                                int
	originText                                 *string
	originPieces                               []string
}

type searchDocumentDisplay struct {
	index int
	read  searchSnippetRead
}

func scanSearchRowsWithDocuments(rows pgx.Rows, q string, limit, offset int, trees bool, documents *[]searchDocumentDisplay) (displaymodel.SearchResponse, error) {
	response := displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var result displaymodel.SearchResult
		var kind, ownerKind, id *string
		var display searchSnippetRead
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
			&display.headline,
			&display.source,
			&display.start,
			&display.stop,
			&display.pairFree,
			&display.windowStart,
			&display.originText,
			&display.originPieces,
			&display.headlineParts,
			&display.textParts,
			&response.TotalCapped,
		); err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if kind == nil {
			continue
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
		documentSource := result.Kind == "document" || result.Kind == "issue" && deref(display.originText) != deref(ownerTitle)
		if documents != nil && documentSource && strings.Contains(deref(display.originText), savedPlanTaskOpener) {
			*documents = append(*documents, searchDocumentDisplay{index: len(response.Results), read: display})
		} else {
			display.draw(&result, trees)
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, matchBlockID, q)
		response.Results = append(response.Results, result)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return response, nil
}

func (read searchSnippetRead) draw(result *displaymodel.SearchResult, trees bool) {
	headline := deref(read.headline)
	mode := texttrees.ModeOfKind(result.Kind)
	source := deref(read.source)
	setBackInto := source
	if !read.pairFree {
		setBackInto = ""
	}
	if read.headlineParts != nil && read.textParts != nil && read.pairFree && strings.Contains(*read.headlineParts, read.start) {
		if parts, ok := pmdoc.PartsHeadline(*read.headlineParts, *read.textParts, setBackInto, read.start, read.stop); ok {
			headline = parts
		}
	}
	snippet := pmdoc.SearchSnippet(headline, setBackInto, read.start, read.stop, mode)
	result.Snippet = markSnippet(snippet.Markdown, read.start, read.stop)
	if !trees {
		return
	}
	var tree json.RawMessage
	var eligible []int
	var err error
	if result.Kind == "ask" && read.originText != nil && read.originPieces == nil {
		err = errors.New("search snippet origin: ask source has no authored pieces")
	} else {
		tree, eligible, err = pmdoc.DisplaySearchSnippetJSON(snippet, source, read.start, read.stop, mode,
			pmdoc.SearchSource{Text: deref(read.originText), WindowStart: read.windowStart, Pieces: read.originPieces})
	}
	if err != nil {
		slog.Warn(searchSnippetOriginMissEvent, "kind", result.Kind, "id", result.ID, "error", err)
		tree, eligible = pmdoc.DisplaySnippetJSON(snippet.Markdown, read.start, read.stop, mode), nil
	}
	result.SnippetTree = displaymodel.DisplayTree(tree)
	result.SnippetTreeTaskComments = eligible
}

type searchSnippetQuery struct {
	term    string
	tsquery *string
}

func (s *server) scanVisibleSearchRows(ctx context.Context, tx pgx.Tx, rows pgx.Rows, parameters searchParameters, snippet searchSnippetQuery) (displaymodel.SearchResponse, error) {
	var documents []searchDocumentDisplay
	response, err := scanSearchRowsWithDocuments(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees, &documents)
	if err != nil || len(documents) == 0 {
		return response, err
	}
	rows.Close()
	reads := s.searchReads(parameters).afterPage()
	if _, atCut := asof.CutFrom(ctx); atCut {
		if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
			return displaymodel.SearchResponse{}, err
		}
	} else {
		reads.tx = tx
	}
	ctx = asof.WithoutCut(ctx)
	sources := make([]string, len(documents))
	for i, document := range documents {
		sources[i] = deref(document.read.originText)
	}
	projected, err := s.visiblePlanMarkdowns(ctx, reads, sources)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	var changedTexts []string
	var changedResults []int
	for i, document := range documents {
		if projected[i] == sources[i] {
			if !strings.Contains(deref(document.read.source), pmdoc.TaskFormComment) {
				document.read.originText = nil
			}
			document.read.draw(&response.Results[document.index], parameters.trees)
		} else {
			changedTexts = append(changedTexts, projected[i])
			changedResults = append(changedResults, document.index)
		}
	}
	if len(changedTexts) != 0 {
		if err := drawProjectedSearchSnippets(ctx, reads, parameters, snippet, changedTexts, changedResults, response.Results); err != nil {
			return displaymodel.SearchResponse{}, err
		}
	}
	return response, nil
}

var projectedSearchSnippetSQL = `
with q as (select coalesce($5::tsquery, websearch_to_tsquery('english', ` + searchWebsearchText + `)) as tsq, $2::text as term),
p as (
  select txt.pos, ` + searchHeadlineSQL + `$4) as headline, src.text,
         sel.start_sel, sel.stop_sel, sel.is_free, src.window_start
    from unnest($3::text[]) with ordinality txt(text, pos) cross join q
` + searchSourceWindowSQL + searchSentinelLateralSQL + `
)
select p.headline, p.text, p.start_sel, p.stop_sel, p.is_free, p.window_start, ` + searchPartsSelect("$4") + `
  from p order by p.pos`

func drawProjectedSearchSnippets(ctx context.Context, q store.Queryer, parameters searchParameters, snippet searchSnippetQuery, texts []string, positions []int, results []displaymodel.SearchResult) error {
	rows, err := q.Query(ctx, projectedSearchSnippetSQL, parameters.text, snippet.term, texts, headlineOptions, snippet.tsquery)
	if err != nil {
		return fmt.Errorf("read projected search headlines: %w", err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		if i == len(positions) {
			return errors.New("read more projected search headlines than documents")
		}
		read := searchSnippetRead{originText: &texts[i]}
		if err := rows.Scan(&read.headline, &read.source, &read.start, &read.stop, &read.pairFree, &read.windowStart,
			&read.headlineParts, &read.textParts); err != nil {
			return fmt.Errorf("read a projected search headline: %w", err)
		}
		read.draw(&results[positions[i]], parameters.trees)
		i++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read projected search headlines: %w", err)
	}
	if i != len(positions) {
		return errors.New("read fewer projected search headlines than documents")
	}
	return nil
}

const searchEmbeddingUnavailableLine = "dispatch search: query embedding unavailable, answering keyword-only"

const hedgeCallFailedLine = "dispatch: a query embedding's call to the hedge deployment failed"

func (s *server) embedQuery(ctx context.Context, q string) ([]float32, error) {
	trace := searchTraceOf(ctx)
	step := trace.start(searchStepEmbed)
	calls := trace.embedCalls()
	vector, reason, err := s.embedQueryBounded(embed.WithCallLog(ctx, calls), q)
	step.endEmbedding(reason, calls)
	return vector, err
}

func (s *server) embedQueryBounded(ctx context.Context, q string) ([]float32, string, error) {
	bounded, cancel := s.clock().WithTimeout(ctx, searchEmbedTimeout)
	defer cancel()
	vectors, err := embed.FirstOf(s.queryEmbedders()...).Embed(bounded, []string{q}, embed.InputQuery)
	if err == nil && len(vectors) != 1 {
		err = fmt.Errorf("embed: embedder returned %d vectors for 1 query text", len(vectors))
	}
	reason := searchFallbackReason(ctx, bounded, err)
	if err != nil {
		return nil, reason, err
	}
	return vectors[0], reason, nil
}

func (s *server) queryEmbedders() []embed.Embedder {
	if s.deps.HedgeEmbedder == nil {
		return []embed.Embedder{s.deps.Embedder, s.deps.Embedder}
	}
	return []embed.Embedder{s.deps.Embedder, queryHedge{s}}
}

type queryHedge struct{ s *server }

func (h queryHedge) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	hedge := h.s.deps.HedgeEmbedder
	vectors, err := hedge.Embed(ctx, texts, inputType)
	switch {
	case err == nil:
		h.s.hedgeFailing.Store(false)
	case ctx.Err() == nil && h.s.hedgeFailing.CompareAndSwap(false, true):
		h.s.log().Warn(hedgeCallFailedLine, "identity", hedge.Identity(), "error", err)
	}
	return vectors, err
}

func (h queryHedge) Identity() string     { return h.s.deps.HedgeEmbedder.Identity() }
func (h queryHedge) Limits() embed.Limits { return h.s.deps.HedgeEmbedder.Limits() }

type queryEmbedding struct {
	trace    *searchTrace
	step     int
	calls    *embed.CallLog
	cancel   context.CancelFunc
	search   context.Context
	clock    clock.Clock
	started  time.Time
	budget   time.Duration
	done     chan struct{}
	vector   []float32
	reason   string
	err      error
	us       int64
	recorded bool
	panicked any
}

func (s *server) startQueryEmbedding(ctx context.Context, parameters searchParameters) *queryEmbedding {
	trace := searchTraceOf(ctx)
	embedding := &queryEmbedding{
		trace: trace, step: trace.reserveEmbedding(), calls: trace.embedCalls(), done: make(chan struct{}), search: ctx,
		clock: s.clock(), started: s.clock().Now(),
	}
	if !parameters.waitForMeaning {
		embedding.budget = s.queryEmbedBudget()
	}
	ctx, embedding.cancel = context.WithCancel(embed.WithCallLog(ctx, embedding.calls))
	started := time.Now()
	go func() {
		defer close(embedding.done)
		defer func() { embedding.panicked = recover() }()
		embedding.vector, embedding.reason, embedding.err = s.embedQueryBounded(ctx, parameters.text)
		embedding.us = time.Since(started).Microseconds()
	}()
	return embedding
}

func (s *server) queryEmbedBudget() time.Duration {
	return cmp.Or(s.embedBudget, searchEmbedBudget)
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
		bound := time.NewTimer(time.Until(deadline))
		var budget clock.Timer
		var budgetEnded <-chan time.Time
		if e.budget > 0 {
			budget = e.clock.NewTimerAt(e.started.Add(e.budget))
			budgetEnded = budget.C()
		}
		var ran string
		select {
		case <-e.done:
		case <-bound.C:
			ran = fmt.Sprintf("before %s of the search's bound was left", searchEmbedWaitReserve)
		case <-budgetEnded:
			ran = fmt.Sprintf("within the search's %s for it", e.budget)
		}
		bound.Stop()
		if budget != nil {
			budget.Stop()
		}
		select {
		case <-e.done:
		default:
			e.cancel()
			<-e.done
			if e.err != nil && e.reason == searchFallbackEmbedCancelled && e.search.Err() == nil {
				outcome, e.reason = searchOutcomeTimedOut, searchFallbackEmbedTimeout
				err = fmt.Errorf("embedding did not answer %s: %w", ran, e.err)
			}
		}
	}
	e.cancel()
	e.trace.outsideStatement(wait.end(outcome))
	e.record()
	e.trace.noteEmbedding(e.us, e.reason)
	return e.vector, waited, cmp.Or(err, e.err)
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
	e.trace.fillEmbedding(e.step, e.us, e.reason, e.calls)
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
