package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	SearchMinLimit         = 1
	SearchDefaultLimit     = 20
	SearchMaxLimit         = 50
	SearchFusionK          = 60
	searchKeywordWeight    = 1.0
	searchMeaningWeight    = 0.4
	SearchOwnKeyLead       = 1.0
	SearchAuthorMax        = 320
	SearchEmbedTimeout     = 3 * time.Second
	SearchEmbedWaitReserve = 1700 * time.Millisecond
	SearchMeaningFloor     = 0.25
	SearchWindowCandidates = 10 * contracts.SearchKindDepth
)

type SearchProjectScope int

const (
	SearchOneProject SearchProjectScope = iota
	SearchSeveralProjects
)

func (scope SearchProjectScope) Of(column string) string {
	if scope == SearchSeveralProjects {
		return column + " = any($2::text[])"
	}
	return "($2 = '' or " + column + " = $2)"
}

func (scope SearchProjectScope) parameter() string {
	if scope == SearchSeveralProjects {
		return "$2::text[]"
	}
	return "$2::text"
}

func (scope SearchProjectScope) OfReadable(column string) string {
	return scope.ofReadableBy(column, searchViewer)
}

func (scope SearchProjectScope) ofReadableBy(column, viewer string) string {
	return scope.Of(column) + " and " + SearchPlanNeutral(access.ProjectClause(column, viewer))
}

func (scope SearchProjectScope) OfOwnedReadable(column, session string) string {
	return scope.ofOwnedReadableBy(column, session, searchViewer)
}

func (scope SearchProjectScope) ofOwnedReadableBy(column, session, viewer string) string {
	return scope.Of(column) + " and " + SearchPlanNeutral(access.OwnedRowClause(column, session, viewer))
}

type SearchWindow int

const (
	SearchSince SearchWindow = iota
	SearchUntil
)

func JoinKeywordSearchArms(kinds SearchKinds, arms [len(SearchIndexedKinds)]string) string {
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

func SearchRowFilters(status, author, written string, window SearchWindow) string {
	return SearchStatusFilter(status) + searchAuthorFilter(author) + searchWrittenFilter(written, window)
}

func SearchStatusFilter(status string) string {
	return `
     and (q.status_filter = '' or ` + status + ` = q.status_filter)`
}

func searchAuthorFilter(author string) string {
	return `
     and (q.author_filter = '' or ` + author + `->>'id' = q.author_filter)`
}

func searchWrittenFilter(written string, window SearchWindow) string {
	filter := `
     and (q.updated_since is null or ` + written + ` >= q.updated_since)`
	if window == SearchUntil {
		filter += `
     and (q.updated_to is null or ` + written + ` < q.updated_to)`
	}
	return filter
}

func SearchKeywordRank(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
}

const AskBlockNodeSQL = `case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end`

var SearchFusedSQL = fmt.Sprintf(`fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then %[1]g * r else %[2]g * r end) / ($8 + 1)
           + case when bool_or(own) then %[3]g else 0 end as score
    from legs group by kind, id
),
`, searchKeywordWeight, searchMeaningWeight, SearchOwnKeyLead)

var (
	windowOwnerUUID = store.CanonicalUUID(`split_part(e.id, '#', 1)`)
	WindowItemUUID  = WindowItemUUIDOf("e")
)

func WindowItemUUIDOf(alias string) string {
	return store.CanonicalUUID("split_part(split_part(" + alias + ".id, '#', 1), '/', 2)")
}

var SearchPresentTexts = `  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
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
      when 'comment' then (select ` + SearchStatusCommentBodySQL("c.body", "c.author", searchViewer) + ` from comments c where c.id = r.id::uuid)
      when 'ask' then (select ` + inboxsql.AskSearchTextOf("k") + ` from asks k where k.id = r.id::uuid)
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

const searchPartsSelectSQL = `case when ` + SearchPartsGateSQL + `
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || $5)
       end as headline_parts,
       case when ` + SearchPartsGateSQL + `
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts`

const SearchPartsGateSQL = `p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)`

func searchPageAndTailReading(legsSource, texts, shown string, seen int) string {
	visibleBlock := refs.VisibleEnd(searchBlockKinds, `case r.kind when 'document' then 'block' else r.kind || '_block' end`,
		`case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id`,
		true, SearchParam(seen))
	page := "page"
	if shown != "" {
		page = SearchAsOfRankedPage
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
`, legsSource, texts, visibleBlock, page, shown, searchHeadlineSelectSQL, searchSentinelLateralSQL, SearchOriginLateral(seen), pmdoc.SearchWindowChars, searchPartsSelectSQL)
}

const (
	SearchSeenParam             = 13
	searchSeenParamUntil        = SearchSeenParam + 1
	SearchMeaningSeenParam      = 16
	searchMeaningSeenParamUntil = SearchMeaningSeenParam + 1
)

func SearchQOpener(base int, inline bool) string {
	return searchQOpenerIn(base, SearchSince, inline, SearchOneProject)
}

func searchQOpenerIn(base int, window SearchWindow, inline bool, projects SearchProjectScope) string {
	until, viewer := "", base+5
	if window == SearchUntil {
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
`, base, base+1, base+2, base+3, until, materialization, viewer, SearchWebsearchText, projects.parameter())
}

const searchViewer = `(select q.viewer from q)`

func searchReadable(project string) string {
	return SearchPlanNeutral(access.ProjectClause(project, searchViewer))
}

func searchJoinedReadable(project string) string {
	return SearchPlanNeutral(access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer"))
}

func searchJoinedReadableOrNone(project string) string {
	return SearchPlanNeutral(`(` + project + ` is null or ` +
		access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer") + `)`)
}

func SearchPlanNeutral(test string) string {
	return SearchAccessTestMarker + `(nullif(` + test + `, false) is not null)`
}

const SearchAccessTestMarker = "/* access test */ "

func searchOwnedReadable(project, session string) string {
	return SearchPlanNeutral(access.OwnedRowClause(project, session, searchViewer))
}

func searchLabelReadable(label string, unlabelledPasses bool) string {
	if unlabelledPasses {
		return SearchPlanNeutral(`(` + label + ` is null or ` + access.ProjectClause(label, searchViewer) + `)`)
	}
	return `(` + label + ` is not null and ` + SearchPlanNeutral(access.ProjectClause(label, searchViewer)) + `)`
}

func searchKindsCTE(arms, exclude string, seen int) string {
	visible := refs.VisibleEnd(SearchRowKinds, `case arms.kind when 'document' then 'artifact' else arms.kind end`, `arms.id::text`, false, SearchParam(seen))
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
	SearchDocumentKind
	SearchCommentKind
	searchAskKind
	SearchMessageKind
)

var SearchIndexedKinds = [...]string{
	searchIssueKind:    "issue",
	SearchDocumentKind: "document",
	SearchCommentKind:  "comment",
	searchAskKind:      "ask",
	SearchMessageKind:  "message",
}

type SearchKinds uint8

const SearchNoKind = SearchKinds(1<<len(SearchIndexedKinds) - 1)

func (k SearchKinds) Exclusion() string {
	return k.exclusionOn("kind")
}

func (k SearchKinds) exclusionOn(column string) string {
	if k == 0 {
		return ""
	}
	left := make([]string, 0, len(SearchIndexedKinds))
	for index, kind := range SearchIndexedKinds {
		if k&(1<<index) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return column + " in (" + strings.Join(left, ", ") + ")"
}

func (k SearchKinds) CandidateKinds() SearchKinds {
	if k == SearchNoKind {
		return 0
	}
	return k
}

const SearchMeaningUnindexedKinds = SearchKinds(1<<SearchDocumentKind | 1<<SearchCommentKind)

func (k SearchKinds) HasMeaningArm() bool {
	return k|SearchMeaningUnindexedKinds != SearchNoKind
}

func (k SearchKinds) Ranked() []string {
	if k == 0 {
		return nil
	}
	var kinds []string
	for index, kind := range SearchIndexedKinds {
		if k&(1<<index) == 0 {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

type SearchStatements struct {
	once                      sync.Once
	Keyword                   string
	KeywordSeveral            string
	KeywordUntil              string
	KeywordSeveralUntil       string
	MeaningEvery              string
	MeaningScoped             string
	MeaningJoined             string
	MeaningSeveral            string
	MeaningSeveralJoined      string
	MeaningJoinedUntil        string
	MeaningSeveralJoinedUntil string
	Bm25Read                  [SearchBM25Paths]string
	Bm25ReadSeveral           [SearchBM25Paths]string
	Bm25ReadUntil             [SearchBM25Paths]string
	Bm25ReadSeveralUntil      [SearchBM25Paths]string
	Bm25ReadNames             [SearchBM25Paths]bool
	Bm25Count                 string
	Bm25CountSeveral          string
	Bm25CountUntil            string
	Bm25CountSeveralUntil     string
}

var SearchStatementsByKinds [int(SearchNoKind) + 1]SearchStatements

func (k SearchKinds) Statements() *SearchStatements {
	pair := &SearchStatementsByKinds[k]
	pair.once.Do(func() { pair.build(k, 0) })
	return pair
}

var searchStatementsAround sync.Map

type searchStatementsAroundKey struct {
	kinds   SearchKinds
	missing store.SearchIndexSet
}

func (k SearchKinds) statementsAround(missing store.SearchIndexSet) *SearchStatements {
	if missing == 0 {
		return k.Statements()
	}
	key := searchStatementsAroundKey{kinds: k, missing: missing}
	if built, ok := searchStatementsAround.Load(key); ok {
		return built.(*SearchStatements)
	}
	built := &SearchStatements{}
	built.build(k, missing)
	kept, _ := searchStatementsAround.LoadOrStore(key, built)
	return kept.(*SearchStatements)
}

func (p SearchParameters) Statements() *SearchStatements {
	return p.Kinds.statementsAround(p.MissingIndexes)
}

func (pair *SearchStatements) build(k SearchKinds, missing store.SearchIndexSet) {
	exclude := k.Exclusion()
	k = k.CandidateKinds()
	keyword := func(projects SearchProjectScope, window SearchWindow, seen int) string {
		return searchQOpenerIn(9, window, false, projects) +
			searchBM25QueryBody(projects, window, k, exclude, SearchBM25ParamsFor(9, seen, window), missing)
	}
	pair.Keyword = keyword(SearchOneProject, SearchSince, SearchSeenParam)
	pair.KeywordSeveral = keyword(SearchSeveralProjects, SearchSince, SearchSeenParam)
	pair.KeywordUntil = keyword(SearchOneProject, SearchUntil, searchSeenParamUntil)
	pair.KeywordSeveralUntil = keyword(SearchSeveralProjects, SearchUntil, searchSeenParamUntil)
	for path := range SearchBM25Paths {
		pair.Bm25Read[path], pair.Bm25ReadNames[path] = SearchBM25ReadSQL(SearchOneProject, SearchSince, k, missing, path, SearchBM25ProductionDepths)
		pair.Bm25ReadSeveral[path], _ = SearchBM25ReadSQL(SearchSeveralProjects, SearchSince, k, missing, path, SearchBM25ProductionDepths)
		pair.Bm25ReadUntil[path], _ = SearchBM25ReadSQL(SearchOneProject, SearchUntil, k, missing, path, SearchBM25ProductionDepths)
		pair.Bm25ReadSeveralUntil[path], _ = SearchBM25ReadSQL(SearchSeveralProjects, SearchUntil, k, missing, path, SearchBM25ProductionDepths)
	}
	count := func(projects SearchProjectScope, window SearchWindow) string {
		if missing.Has(SearchBM25CountIndex) {
			return ""
		}
		return SearchBM25CountSQL(projects, k, SearchBM25ReadParams(window))
	}
	pair.Bm25Count = count(SearchOneProject, SearchSince)
	pair.Bm25CountSeveral = count(SearchSeveralProjects, SearchSince)
	pair.Bm25CountUntil = count(SearchOneProject, SearchUntil)
	pair.Bm25CountSeveralUntil = count(SearchSeveralProjects, SearchUntil)
	meaning := func(projects SearchProjectScope, window SearchWindow, seen int, scope MeaningProjectScope) string {
		meaningKinds := k | SearchMeaningUnindexedKinds
		return searchQOpenerIn(12, window, true, projects) + SearchMeaningArms(seen, scope, window, meaningKinds) +
			searchBM25MeaningPage(projects, window, k, meaningKinds, exclude, SearchBM25ParamsFor(12, seen, window), missing)
	}
	pair.MeaningEvery = meaning(SearchOneProject, SearchSince, SearchMeaningSeenParam, MeaningEveryProject)
	pair.MeaningScoped = meaning(SearchOneProject, SearchSince, SearchMeaningSeenParam, MeaningOneProject)
	pair.MeaningJoined = meaning(SearchOneProject, SearchSince, SearchMeaningSeenParam, MeaningOneProjectJoined)
	pair.MeaningSeveral = meaning(SearchSeveralProjects, SearchSince, SearchMeaningSeenParam, meaningSeveralProjects)
	pair.MeaningSeveralJoined = meaning(SearchSeveralProjects, SearchSince, SearchMeaningSeenParam, meaningSeveralProjectsJoined)
	pair.MeaningJoinedUntil = meaning(SearchOneProject, SearchUntil, searchMeaningSeenParamUntil, MeaningOneProjectJoined)
	pair.MeaningSeveralJoinedUntil = meaning(SearchSeveralProjects, SearchUntil, searchMeaningSeenParamUntil, meaningSeveralProjectsJoined)
}

func SearchParam(number int) string {
	return "$" + strconv.Itoa(number)
}

var (
	SearchRowKinds   = refs.KindsOf("issue", "artifact", string(refs.ItemAsk), string(refs.ItemComment), string(refs.ItemMessage))
	searchBlockKinds = refs.KindsOf(refs.BlockNodeKind, refs.ItemAsk.BlockKind(), refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind())
)

func SearchQueryBodyReading(keywordLegs, fused, exclude, texts, shown string, seen int) string {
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

var SearchWindowLimit = "limit " + strconv.Itoa(SearchWindowCandidates)

var SearchMeaningScan = []string{
	SearchClientConnectionCheck,
	`set local hnsw.ef_search = 400`,
	`set local hnsw.iterative_scan = relaxed_order`,
	`set local plan_cache_mode = force_custom_plan`,
}

const SearchClientConnectionCheckInterval = time.Second

var SearchClientConnectionCheck = `set local client_connection_check_interval = '` + SearchClientConnectionCheckInterval.String() + `'`

var ErrSearchTimedOut = errors.New("the search statement ran past its statement_timeout")

func (p SearchParameters) ReadScan(scan []string) []string {
	if p.Versions != nil {
		return scan
	}
	return append(slices.Clip(scan), SearchBM25ReadPlanSettings)
}

func (p SearchParameters) CountScan() []string {
	if !p.NamesProjects() {
		return nil
	}
	return []string{SearchCountWorkMem}
}

const SearchCountWorkMemSize = "16MB"

const (
	SearchCountWorkMem      = `set local work_mem = '` + SearchCountWorkMemSize + `'`
	SearchCountWorkMemReset = `set local work_mem to default`
)

func SearchScanSettings(scan []string, bound time.Duration) []string {
	settings := make([]string, 0, len(scan)+1)
	settings = append(settings, store.StatementTimeoutSetting(bound))
	return append(settings, scan...)
}

type MeaningProjectScope int

const (
	MeaningEveryProject MeaningProjectScope = iota
	MeaningOneProject
	MeaningOneProjectJoined
	meaningSeveralProjects
	meaningSeveralProjectsJoined
)

func (scope MeaningProjectScope) CandidateProject(column string) string {
	switch scope {
	case MeaningOneProject:
		return " and e.project_key = $2"
	case MeaningOneProjectJoined:
		return " and " + SearchOneProject.Of(column)
	case meaningSeveralProjects:
		return " and " + SearchSeveralProjects.Of("e.project_key")
	case meaningSeveralProjectsJoined:
		return " and " + SearchSeveralProjects.Of(column)
	default:
		return ""
	}
}

func (scope MeaningProjectScope) joined() bool {
	return scope == MeaningOneProjectJoined || scope == meaningSeveralProjectsJoined
}

func SearchMeaningArms(seen int, scope MeaningProjectScope, window SearchWindow, kinds SearchKinds) string {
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
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11` + scope.CandidateProject("p.key") + `
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and ` + searchJoinedReadable("p.key") + `
     and ` + refs.VisibleKind("artifact", "a.ref_key", SearchParam(seen)) +
		SearchRowFilters("i.status", "a.created_by", "ds.created_at", window) + `
   order by distance
   ` + SearchWindowLimit + `
),
` + searchMeaningDocumentProjection
	comment := searchMeaningCommentArm(scope, window, seen) + ",\n"
	label := ""
	if !scope.joined() {
		label = "\n     and " + searchLabelReadable("e.project_key", true)
	}
	ask := SearchMeaningCandidates("meaning_ask", `
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, `+AskBlockNodeSQL+` as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from asks k where k.id = `+WindowItemUUID+` limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11`+scope.CandidateProject("coalesce(i.project_key, p.key)")+`
     and `+searchJoinedReadableOrNone("coalesce(i.project_key, p.key)")+label+`
     and `+refs.VisibleKind("ask", "k.id::text", SearchParam(seen))+
		SearchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", window),
		"e.embedding <=> $9::vector", strconv.Itoa(SearchWindowCandidates)) + searchMeaningAskProjectionWhere(searchMeaningAskOwnerRule)
	message := SearchMeaningCandidates("meaning_message", `
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = `+WindowItemUUID+` limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11`+scope.CandidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+label+`
     and `+refs.VisibleKind("message", "m.id::text", SearchParam(seen))+
		SearchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", window),
		"e.embedding <=> $9::vector", strconv.Itoa(SearchWindowCandidates)) + SearchMeaningMessageProjection
	return JoinMeaningSearchArms(kinds, [...]string{issue, document, comment, ask, message})
}

func SearchMeaningCandidates(name, selection, distance, depth string) string {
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

func JoinMeaningSearchArms(kinds SearchKinds, arms [len(SearchIndexedKinds)]string) string {
	var sql strings.Builder
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			sql.WriteString(arm)
		}
	}
	return sql.String()
}

const SearchMeaningSimilarity = `1 - distance`

var (
	SearchMeaningIssueProjection = `meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, ` + SearchMeaningSimilarity + ` as r
    from meaning_issue_candidates where ` + SearchMeaningSimilarity + ` >= $10
),
`
	searchMeaningDocumentProjection = `meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + SearchMeaningSimilarity + ` as r
    from meaning_document_candidates where ` + SearchMeaningSimilarity + ` >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
`
	SearchMeaningAskProjection     = searchMeaningAskProjectionWhere("")
	SearchMeaningMessageProjection = `meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + SearchMeaningSimilarity + ` as r
    from meaning_message_candidates where ` + SearchMeaningSimilarity + ` >= $10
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
         false, ` + SearchMeaningSimilarity + ` as r
    from meaning_ask_candidates where ` + SearchMeaningSimilarity + ` >= $10` + extra + `
   order by meaning_ask_candidates.id, r desc, window_id
),
`
}

var searchMeaningAskOwnerRule = `
     and (owner_project is not null or issue_key is not null or ` +
	access.ItemOwnerClause("issue_key", "coalesce(artifact_id, block_artifact_id)", searchViewer) + `)`

func SearchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown string, seen int, kinds SearchKinds) string {
	return SearchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown, seen, kinds, searchRankedLegs)
}

func SearchMeaningRankedPageOver(keywordLegs, fused, exclude, texts, shown string, seen int, kinds SearchKinds, legs string) string {
	var arms strings.Builder
	arms.WriteString(keywordLegs)
	for index, kind := range SearchIndexedKinds {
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
	{kind: SearchDocumentKind, windowKind: refs.DocumentWindowKind, ownerKey: "l.id",
		blockKind: refs.BlockNodeKind, blockOwner: "ar.ref_key", join: "\n    join artifacts ar on ar.id = l.artifact_id",
		budget: SearchOwnWindowDocumentWindows},
	{kind: SearchCommentKind, windowKind: refs.ItemComment.WindowKind(), ownerKey: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		blockKind: refs.ItemComment.BlockKind(), blockOwner: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
		budget: SearchOwnWindowCommentWindows},
}

func SearchOwnWindowLegs(kinds SearchKinds, seen int) string {
	var legs, names strings.Builder
	for _, own := range searchOwnWindowKinds {
		if SearchMeaningUnindexedKinds&(1<<own.kind) == 0 || kinds&(1<<own.kind) != 0 {
			continue
		}
		visible := refs.VisibleEnd(searchBlockKinds, "'"+own.blockKind+"'",
			own.blockOwner+" || '#' || covered.block_id", true, SearchParam(seen))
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

const (
	SearchOwnWindowDocumentWindows = contracts.SearchOwnWindowDocumentWindows
	SearchOwnWindowCommentWindows  = contracts.SearchOwnWindowCommentWindows
)

func searchOwnWindowLegName(own searchOwnWindowKind) string {
	return "own_window_" + SearchIndexedKinds[own.kind]
}

func searchOwnWindowLeg(own searchOwnWindowKind, visible string) string {
	name, windowKind, ownerKey, join := searchOwnWindowLegName(own), own.windowKind, own.ownerKey, own.join
	visibleText := ""
	if own.kind == SearchCommentKind {
		visibleText = ` and not case when ` + searchStatusProjectFilterSQL(searchViewer) + ` then exists (
       select from comments comment_source where comment_source.id = ` + store.CanonicalUUID("l.id") + `
         and ` + SearchStatusCommentAuthorSQL("comment_source.author") + `
     ) else false end`
	}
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
                   and ` + seen("c") + visibleText + `
                 limit ` + limit + `) c
      ) n`
	}
	within, past := strconv.Itoa(own.budget), strconv.Itoa(own.budget+1)
	keyword := `l.kind = '` + SearchIndexedKinds[own.kind] + `' and l.list = 'keyword'`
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
         and ` + seen("e") + visibleText + `
       order by r desc nulls last, window_id
       limit 1
    ) w
   where w.r >= $10
),
`
}

func searchMeaningIssueArm(scope MeaningProjectScope, window SearchWindow, seen int) string {
	if scope.joined() {
		return searchMeaningIssueArmJoined(scope, window, seen)
	}
	unfiltered := searchUnfiltered(window)
	return SearchMeaningCandidates("meaning_issue", `
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.CandidateProject("e.project_key")+`
     and `+searchLabelReadable("e.project_key", false)+`
     and `+refs.VisibleKind("issue", "e.id", SearchParam(seen))+`
     and (select `+unfiltered+` from q)`, "e.embedding <=> $9::vector", "$7") +
		`meaning_issue_unlabelled as materialized (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id
   where e.kind = 'issue' and e.project_key is null and e.embedding is not null and e.model = $11` + scope.CandidateProject("i.project_key") + `
     and ` + searchReadable("i.project_key") + `
     and ` + refs.VisibleKind("issue", "e.id", SearchParam(seen)) + `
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
` + SearchMeaningCandidates("meaning_issue_filtered", `
  select i.key as issue_key, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.CandidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", SearchParam(seen))+
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", window)+`
     and (select not (`+unfiltered+`) from q)`, "e.embedding <=> $9::vector", "$7") +
		`meaning_issue as (
  select 'issue' as kind, 'meaning' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + SearchMeaningSimilarity + ` as r
    from meaning_issue_nearest
    join issues i on i.key = meaning_issue_nearest.issue_key
   where ` + SearchMeaningSimilarity + ` >= $10
     and ` + searchReadable("i.project_key") + `
  union all
  select 'issue', 'meaning', issue_key, null::uuid, null::uuid, issue_key, null::text,
         null::text, null::text[],
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + SearchMeaningSimilarity + `
    from meaning_issue_filtered_candidates where ` + SearchMeaningSimilarity + ` >= $10
),
`
}

func searchUnfiltered(window SearchWindow) string {
	test := `q.status_filter = '' and q.author_filter = '' and q.updated_since is null`
	if window == SearchUntil {
		test += ` and q.updated_to is null`
	}
	return test
}

func searchMeaningIssueArmJoined(scope MeaningProjectScope, window SearchWindow, seen int) string {
	return SearchMeaningCandidates("meaning_issue", `
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11`+scope.CandidateProject("i.project_key")+`
     and `+searchJoinedReadable("i.project_key")+`
     and `+refs.VisibleKind("issue", "i.key", SearchParam(seen))+
		SearchRowFilters("i.status", "i.created_by", "i.updated_at", window),
		"e.embedding <=> $9::vector", "$7") + SearchMeaningIssueProjection
}

func searchMeaningCommentArm(scope MeaningProjectScope, window SearchWindow, seen int) string {
	if scope.joined() {
		return searchMeaningCommentArmJoined(scope, window, seen)
	}
	return `meaning_comment_candidates as (
  select e.id as window_id, e.covers, ` + WindowItemUUID + ` as comment_id,
         e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.CandidateProject(searchMeaningCommentProject) + `
     and ` + searchLabelReadable("e.project_key", true) + `
     and ` + refs.VisibleKind("comment", WindowItemUUID+`::text`, SearchParam(seen)) + `
   order by distance
   ` + SearchWindowLimit + `
),
meaning_comment as (
  select distinct on (c.id) 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         meaning_comment_candidates.window_id, meaning_comment_candidates.covers,
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + SearchMeaningSimilarity + ` as r
    from meaning_comment_candidates
    join comments c on c.id = meaning_comment_candidates.comment_id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where ` + SearchMeaningSimilarity + ` >= $10 and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") +
		SearchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by c.id, r desc, meaning_comment_candidates.window_id
)`
}

const searchMeaningCommentProject = `coalesce(i.project_key, p.key)`

func searchMeaningCommentArmJoined(scope MeaningProjectScope, window SearchWindow, seen int) string {
	return `meaning_comment_candidates as (
  select c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from comments c where c.id = ` + WindowItemUUID + ` limit 1) c on true
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11` +
		scope.CandidateProject(searchMeaningCommentProject) + `
     and ` + searchOwnedReadable(searchMeaningCommentProject, "a.session_id") + `
     and ` + refs.VisibleKind("comment", "c.id::text", SearchParam(seen)) +
		SearchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window) + `
   order by distance
   ` + SearchWindowLimit + `
),
` + searchMeaningCommentJoinedProjection
}

const searchMeaningCommentJoinedProjection = `meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + SearchMeaningSimilarity + ` as r
    from meaning_comment_candidates where ` + SearchMeaningSimilarity + ` >= $10
   order by meaning_comment_candidates.id, r desc, window_id
)`

func (p SearchParameters) NoteShape(ctx context.Context, shape string) {
	SearchTraceOf(ctx).NoteShape(shape)
	if p.LogKey == "" {
		return
	}
	accesslog.NoteSearch(ctx, p.LogKey, shape)
}

func (p SearchParameters) KeywordStatement() string {
	if p.WordsAloneAtACut() && !p.KeywordsOnly {
		return SearchAsOfKeywordQuery(*p.Versions, p.RanksFirstAtACut(), p.Kinds, true)
	}
	if p.Versions != nil {
		return SearchAsOfQuery(*p.Versions, p.RanksFirstAtACut(), p.Kinds)
	}
	statements := p.Statements()
	switch several, until := p.ProjectScope() == SearchSeveralProjects, p.Until != nil; {
	case several && until:
		return statements.KeywordSeveralUntil
	case several:
		return statements.KeywordSeveral
	case until:
		return statements.KeywordUntil
	}
	return statements.Keyword
}

const searchLabelFillDone = `(select done from embeddings_project_key_backfill)`
