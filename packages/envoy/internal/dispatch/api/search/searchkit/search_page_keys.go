package searchkit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchRankedKeyColumns = []struct{ name, kind string }{
	{"kind", "text"}, {"id", "text"}, {"score", "numeric"}, {"passage_id", "text"}, {"block_id", "text"},
	{"covers", "text[]"}, {"place", "bigint"}, {"own_lead", "boolean"}, {"passage_score", "numeric"},
	{"updated_at", "timestamptz"}, {"unmatched", "boolean"}, {"labeled", "boolean"}, {"issue_title", "text"},
}

func searchRankedKeysObject(alias string) string {
	fields := make([]string, 0, len(searchRankedKeyColumns))
	for _, column := range searchRankedKeyColumns {
		fields = append(fields, "'"+column.name+"', "+alias+"."+column.name)
	}
	return "jsonb_build_object(" + strings.Join(fields, ", ") + ")"
}

func searchRankedKeysRecord() string {
	fields := make([]string, 0, len(searchRankedKeyColumns))
	for _, column := range searchRankedKeyColumns {
		fields = append(fields, column.name+" "+column.kind)
	}
	return strings.Join(fields, ", ")
}

func searchRankKeysSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	matched, labeled := fmt.Sprintf(",\n         $%d::bigint as matched", p.count), "false"
	if missing.Has(searchBM25CountIndex) {
		matched, labeled = "", "listed and "+searchBM25FusedLabeled(projects, kinds, p)
	}
	return fmt.Sprintf(`page_inputs as (
  select $3::integer as page_limit, $5::text as headline_options, $6::bigint as page_offset,
         $%d::boolean as origins, $%d::timestamptz as cut%s
),
`, p.seen+2, p.seen+3, matched) + searchBM25Fused(kinds&(1<<searchIssueKind) == 0, window) + searchBM25LegsUnique + `ranked_keys as (
  select l.kind, l.id, l.block_id, l.covers, l.updated_at, l.issue_title, f.score, f.own_lead, f.passage_id, f.passage_score,
         exists (select from fused_lists listed where listed.kind = f.kind and listed.id = f.id) as listed
    from legs_unique l join fused f using (kind, id)
),
placed_keys as (
  select f.*, row_number() over (order by ` + searchPresentOrder("f") + `) as place,
         listed and not ` + searchBM25FusedMeets(projects, kinds, p) + ` as unmatched,
         ` + labeled + ` as labeled
    from ranked_keys f
)
select coalesce(jsonb_agg(` + searchRankedKeysObject("k") + ` order by k.place), '[]'::jsonb) as keys
  from placed_keys k`
}

type searchKeyedStep struct {
	keys       string
	own, count int
}

var searchKeyedSteps sync.Map

func searchKeyedStepOf(statement string) (searchKeyedStep, bool) {
	step, ok := searchKeyedSteps.Load(statement)
	if !ok {
		return searchKeyedStep{}, false
	}
	return step.(searchKeyedStep), true
}

func noteSearchKeyedSteps(pages, keyed *searchStatements, missing store.SearchIndexSet) {
	count := func(seen int) int {
		if missing.Has(searchBM25CountIndex) {
			return 0
		}
		return searchBM25ParamsFor(9, seen, searchSince).count
	}
	note := func(page, keys string, own, seen int) {
		searchKeyedSteps.Store(page, searchKeyedStep{keys: keys, own: own, count: count(seen)})
	}
	note(pages.keyword, keyed.keyword, 9, searchSeenParam)
	note(pages.keywordSeveral, keyed.keywordSeveral, 9, searchSeenParam)
	note(pages.keywordUntil, keyed.keywordUntil, 9, searchSeenParamUntil)
	note(pages.keywordSeveralUntil, keyed.keywordSeveralUntil, 9, searchSeenParamUntil)
	for _, pair := range [][2]*searchMeaningForms{{&pages.searchMeaningForms, &keyed.searchMeaningForms}, {pages.bound, keyed.bound}} {
		keys := pair[1].forms()
		for at, form := range pair[0].forms() {
			seen, _, _ := form.opening()
			note(*form.text, *keys[at].text, 12, seen)
		}
	}
}

func readRankedKeys(ctx context.Context, tx pgx.Tx, statement string, arguments []any) (json.RawMessage, error) {
	var keys json.RawMessage
	err := store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, statement, arguments...).Scan(&keys)
	})
	if err != nil {
		return nil, fmt.Errorf("rank the search's keys: %w", err)
	}
	return keys, nil
}

func callerOwnKeys(ctx context.Context, tx pgx.Tx, arguments []any, own int) ([]any, error) {
	keys, _ := arguments[own-1].([]string)
	if len(keys) == 0 || !callerScreens(tx) {
		return arguments, nil
	}
	kinds := make([]string, len(keys))
	for at := range kinds {
		kinds[at] = SearchIndexedKinds[searchIssueKind]
	}
	seen, err := callerSeesKeys(ctx, tx, kinds, keys)
	if err != nil {
		return nil, err
	}
	visible := make([]string, 0, len(keys))
	for at, key := range keys {
		if seen[at] {
			visible = append(visible, key)
		}
	}
	if len(visible) == len(keys) {
		return arguments, nil
	}
	arguments = append([]any(nil), arguments...)
	arguments[own-1] = visible
	return arguments, nil
}

var searchKeyedCandidatesSQL = `candidates as (
  select * from jsonb_to_recordset($2::jsonb) as c(` + searchRankedKeysRecord() + `)
),
keyed as (
  select 'issue' as kind, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name
    from candidates c join issues i on i.key = c.id
   where c.kind = 'issue'
  union all
  select 'document', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text,
         i.title, i.status, p.key, a.slug, a.name
    from candidates c
    cross join lateral ` + store.RowByKey("artifacts", "a", "id", store.CastableUUID("c.id")) + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where c.kind = 'document' and (a.kind = 'doc' or a.kind = 'file')
  union all
  select 'comment', m.issue_key, m.artifact_id, coalesce(m.artifact_id, (m.anchor->>'artifact_id')::uuid), m.id::text,
         i.title, i.status, p.key, a.slug, a.name
    from candidates c
    cross join lateral ` + store.RowByKey("comments", "m", "id", store.CastableUUID("c.id")) + `
    left join issues i on i.key = m.issue_key
    left join artifacts a on a.id = m.artifact_id
    left join projects p on p.key = a.project_key
   where c.kind = 'comment' and m.deleted_at is null
  union all
  select 'ask', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text,
         i.title, i.status, p.key, a.slug, a.name
    from candidates c
    cross join lateral ` + store.RowByKey(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Anchor), "k", "id", store.CastableUUID("c.id")) + `
    left join issues i on i.key = k.issue_key
    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
    left join artifacts a on a.id = a_key.id
    left join projects p on p.key = a.project_key
   where c.kind = 'ask'
),
legs_unique as (
  select k.kind, k.issue_key, k.owner_artifact_id, k.artifact_id, k.id, c.block_id, c.covers,
         k.issue_title, k.issue_status, k.owner_project, k.owner_slug, k.owner_name, c.updated_at
    from candidates c join keyed k on k.kind = c.kind and k.id = c.id
),
`

func searchKeyedTotalsSQL(matched int) string {
	return fmt.Sprintf(`totals as (
  select least(m.matched, %[1]d) + (select count(*) from fused where unmatched) as total,
         (select count(*) from fused) as reachable,
         m.matched > %[1]d as capped
    from (select coalesce($%[2]d::bigint, (select count(*) from fused where labeled)) as matched) m
),
`, searchTotalCap, matched)
}

var searchKeyedQuerySQL = `with q as (
  select websearch_to_tsquery('english', ` + searchWebsearchText + `) as tsq,
         $4::text as term, $8::jsonb as viewer
),
`

const searchKeyedSeen = 7

const searchKeyedFusedSQL = `fused as (
  select c.kind, c.id, c.own_lead, c.score, c.passage_id, c.passage_score, c.place, c.unmatched, c.labeled
    from candidates c
   where exists (select from keyed k where k.kind = c.kind and k.id = c.id)
),
`

var (
	searchKeyedPageSQL = searchKeyedQuerySQL + searchKeyedCandidatesSQL + searchKeyedFusedSQL + searchKeyedTotalsSQL(11) +
		searchPresentPageAndTailBy(searchKeyedSeen, false, true)
	searchKeyedRerankPageSQL = searchKeyedQuerySQL + searchKeyedCandidatesSQL + searchKeyedFusedSQL + searchKeyedTotalsSQL(11) +
		searchPresentPageAndTailBy(searchKeyedSeen, true, true)
	searchKeyedExactNumberPageSQL = searchKeyedQuerySQL + searchKeyedCandidatesSQL + `fused_unplaced as (
  select c.kind, c.id, c.own_lead, c.score, c.passage_id, c.passage_score, c.unmatched, c.labeled
    from candidates c
   where exists (select from keyed k where k.kind = c.kind and k.id = c.id)
),
literal_texts as (
  select t.kind, t.id, t.text
    from unnest($11::text[], $12::text[], $13::text[]) as t(kind, id, text)
),
` + searchLiteralItemsSQL + fmt.Sprintf(`fused as (
  select f.kind, f.id, f.own_lead,
         f.score + case when l.literal and not f.own_lead then %[1]g else 0 end as score,
         f.passage_id,
         f.passage_score + case when l.literal and not f.own_lead then %[1]g else 0 end as passage_score,
         f.unmatched, f.labeled
    from fused_unplaced f join literal_items l using (kind, id)
),
`, searchWordsFirstLead) + searchKeyedTotalsSQL(14) + searchPresentPageAndTailBy(searchKeyedSeen, false, false)
)

func (s *Server) querySearchPage(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, statement string, arguments []any, statementLimit time.Duration) (pgx.Rows, error) {
	if parameters.Versions != nil || s.searchPageInOne() {
		return querySearchPageInOne(ctx, tx, parameters, read, statement, arguments, statementLimit)
	}
	step, ok := searchKeyedStepOf(statement)
	if !ok {
		return nil, fmt.Errorf("the search page statement has no step that ranks its keys")
	}
	if err := setSearchRemainingBound(ctx, tx, parameters, read.deadline, statementLimit); err != nil {
		return nil, err
	}
	var matched any
	if step.count > 0 && step.count <= len(arguments) {
		matched = arguments[step.count-1]
	}
	arguments, err := callerOwnKeys(ctx, tx, arguments, step.own)
	if err != nil {
		return nil, err
	}
	keys, err := readRankedKeys(ctx, tx, step.keys, searchMeaningUnreadBound(step.keys, arguments))
	if err != nil {
		return nil, err
	}
	if err := setSearchRemainingBound(ctx, tx, parameters, read.deadline, statementLimit); err != nil {
		return nil, err
	}
	page := appendSearchOrigins(ctx, []any{arguments[0], keys, parameters.Limit,
		parameters.queryReading().FirstTerm(), headlineOptions, parameters.Offset,
		refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer)}, parameters.Trees)
	if !parameters.listsWordsFirst() {
		statement := searchKeyedPageSQL
		if parameters.rerank {
			statement = searchKeyedRerankPageSQL
		}
		return queryKeyedPage(ctx, tx, statement, append(page, matched))
	}
	sources, err := readSearchExactNumberSources(ctx, tx, parameters, searchExactNumberCandidates{items: keys})
	if err != nil {
		return nil, err
	}
	literal, err := projectSearchExactNumberSources(ctx, parameters, read.deadline, sources)
	if err != nil {
		return nil, err
	}
	if err := setSearchRemainingBound(ctx, tx, parameters, read.deadline, statementLimit); err != nil {
		return nil, err
	}
	return queryKeyedPage(ctx, tx, searchKeyedExactNumberPageSQL, append(page, literal.kinds, literal.ids, literal.texts, matched))
}

func queryKeyedPage(ctx context.Context, tx pgx.Tx, statement string, arguments []any) (pgx.Rows, error) {
	batch := &pgx.Batch{}
	restore := store.QueuePlanCacheMode(batch, "force_generic_plan")
	batch.Queue(statement, arguments...)
	restore()
	results := tx.SendBatch(ctx, batch)
	for range 2 {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return nil, err
		}
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, err
	}
	return &searchReadRows{Rows: rows, results: results}, nil
}
