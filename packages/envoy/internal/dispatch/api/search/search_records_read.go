package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var realCallerClientPrefixes = []string{"dispatch/", "pi-envoy/", "claude-envoy/", "codex-envoy/", "Bun/"}

func realCallerSQL(alias string) string {
	clauses := []string{
		alias + ".source = " + store.QuoteLiteral(searchorigin.AnswererSource),
		alias + ".caller_kind = " + store.QuoteLiteral(accesslog.KindUser),
	}
	for _, prefix := range realCallerClientPrefixes {
		clauses = append(clauses, "starts_with("+alias+".client, "+store.QuoteLiteral(prefix)+")")
	}
	return "(" + strings.Join(clauses, " or ") + ")"
}

func searchRecordSeenSQL(alias, viewerParam string) string {
	return searchRecordSeenWhereSQL(alias, viewerParam, "")
}

func searchRecordOfItsMakerSeenSQL(alias, viewerParam, callerKindParam, callerIDParam string) string {
	ofCredential := alias + `.caller_kind in (` + store.QuoteLiteral(accesslog.KindToken) + `, ` + store.QuoteLiteral(accesslog.KindService) + `) and ` +
		alias + `.caller_kind = ` + callerKindParam + `::text and ` + alias + `.caller_id = ` + callerIDParam + `::text`
	return searchRecordSeenWhereSQL(alias, viewerParam, ofCredential)
}

func searchRecordSeenWhereSQL(alias, viewerParam, ofItsMaker string) string {
	open, private := access.OpenClause(viewerParam), access.ViewerFlag(viewerParam, "private")
	kept := `coalesce(` + alias + `.filters->'projects', '[]'::jsonb)`
	named := `(select key from jsonb_array_elements_text(` + kept + `) as projects (key)
		union all select ` + alias + `.filters->>'number_project' where ` + alias + `.filters ? 'number_project')`
	seen := func(key string) string {
		return access.ProjectClause(key, viewerParam) + ` or (` + open + ` and not ` + access.HiddenPrivateProjectClause(key, viewerParam) + `)`
	}
	listed := func(key string) string {
		return access.ProjectClause(key, viewerParam) + ` or (` + open + ` and not ` + private + `)`
	}
	everyProject := access.EveryProjectClause(viewerParam)
	makerProject := alias + `.maker_project_key`
	directKey := alias + `.shape = ` + store.QuoteLiteral(searchkit.SearchShapeIssueKey)
	keyProjects := text.WrittenKeyProjectsSQL(alias + ".words")
	caller, kind := alias+".caller_id", alias+".caller_kind"
	ownPerson := caller + ` = (` + access.ViewerPerson(viewerParam) + `)`
	ownSession := caller + ` = (` + viewerParam + `::jsonb->>'session')`
	ofItsAgentsProject := makerProject + ` is null or ` + listed(makerProject) + ` or ` + ownSession + ` or (` + makerProject + ` = ` +
		store.QuoteLiteral(store.EveryProjectTarget) + ` and ` + everyProject + `)`
	service := `starts_with(` + caller + `, ` + store.QuoteLiteral(core.ServiceLoginPrefix) + `)`
	resultsWriter := `starts_with(` + caller + `, ` + store.QuoteLiteral(brokerResultsWriterPrefix) + `)`
	ofSession := kind + ` = ` + store.QuoteLiteral(accesslog.KindSession) + ` and ` + ownSession
	ofPerson := access.ViewerFlag(viewerParam, "own_sign_in") + ` and ` + kind + ` in (` + store.QuoteLiteral(accesslog.KindUser) + `, ` + store.QuoteLiteral(accesslog.KindToken) + `, ` +
		store.QuoteLiteral(accesslog.KindBrokerToken) + `) and ` + ownPerson
	own := `coalesce(` + ofSession + ` or ` + alias + `.acting_session = (` + viewerParam + `::jsonb->>'session') or ` + ofPerson + `, false)`
	noFilter := open
	if ofItsMaker != "" {
		own = `(` + own + ` or (` + ofItsMaker + `))`
		noFilter = `(` + open + ` or ` + own + `)`
	}
	return `((case when ` + alias + `.filters ? 'projects' or ` + alias + `.filters ? 'number_project'
		then not exists (select from ` + named + ` as named (key) where not (` + listed("named.key") + `))
		else ` + noFilter + ` end)
	and (jsonb_array_length(` + kept + `) > 0 or not ` + private + ` or ` + everyProject + ` or ` + own + `)
	and (coalesce((` + alias + `.filters->>'project_count')::int, 0) <= jsonb_array_length(` + kept + `) + case when ` + directKey + `
		then (select count(*) from ` + keyProjects + ` as of_key (key) where not ` + kept + ` ? of_key.key) else 0 end or ` + everyProject + `)
	and (not ` + directKey + ` or exists (
		select from public.projects of_key where of_key.key = any(array` + keyProjects + `) and (` + seen("of_key.key") + `))
		and not exists (
			select from public.projects of_key where of_key.key = any(array` + keyProjects + `) and not (` + seen("of_key.key") + `)))
	and (case
		when ` + kind + ` = ` + store.QuoteLiteral(accesslog.KindSession) + ` then
			case when ` + open + ` then ` + access.SessionClause(caller, viewerParam) + ` and (` + ofItsAgentsProject + `)
			else ` + ownSession + ` end
		when ` + open + ` then true
		when ` + kind + ` in (` + store.QuoteLiteral(accesslog.KindUser) + `, ` + store.QuoteLiteral(accesslog.KindToken) + `) then ` + ownPerson + `
		when ` + kind + ` = ` + store.QuoteLiteral(accesslog.KindBrokerToken) + ` then
			` + ownPerson + ` and not (` + service + ` or ` + resultsWriter + `)
		else false end))`
}

var searchRecordsList = routing.ListBounds{Default: 100, Max: 500}

var searchedAtPosition = routing.PositionField{Field: "searched_at,id", Type: routing.PositionTimeAndID}

const searchRecordsWindowMax = 24 * time.Hour

var searchRecordsWindowRefusal = apicode.Refusal{Condition: apicode.SearchRecordsWindowOverADay, Code: apicode.SearchRecordsWindowOver24Hours}

type searchRecordsQuery struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	After          *string    `query:"after"`
	Before         *string    `query:"before"`
	CallerKind     string     `query:"caller_kind" enum:"user,session,token,service,broker-token,shared-token,anonymous"`
	ClientPrefix   string     `query:"client_prefix"`
	Source         string     `query:"source" enum:"/api/v1/search,/api/v1/search/results,/api/v2/search-results,answerer"`
	KeywordsOnly   *bool      `query:"keywords_only"`
	FallbackReason string     `query:"fallback_reason" enum:"no_embedder,embed_timeout,embed_cancelled,embed_failed,meaning_timeout,none"`
	Status         string     `query:"status" enum:"ok,failed,timed_out,canceled"`
	RealCallers    bool       `query:"real_callers"`
}

type searchRecordRead struct {
	ID              string                        `json:"id"`
	SearchedAt      time.Time                     `json:"searched_at"`
	Source          string                        `json:"source"`
	CallerKind      string                        `json:"caller_kind"`
	CallerID        string                        `json:"caller_id"`
	Client          string                        `json:"client"`
	Words           string                        `json:"words"`
	WordsCut        bool                          `json:"words_cut"`
	Filters         searchkit.SearchRecordFilters `json:"filters"`
	KeywordsOnly    bool                          `json:"keywords_only"`
	PageLimit       int                           `json:"page_limit"`
	PageOffset      int                           `json:"page_offset"`
	Total           *int                          `json:"total"`
	Broadened       bool                          `json:"broadened"`
	Shape           string                        `json:"shape"`
	FallbackReason  *string                       `json:"fallback_reason"`
	Degraded        *string                       `json:"degraded"`
	DegradedCause   *string                       `json:"degraded_cause"`
	Embedder        *string                       `json:"embedder"`
	TextVersion     *int                          `json:"text_version"`
	Steps           []searchkit.SearchStep        `json:"steps"`
	TotalUS         int64                         `json:"total_us"`
	EmbedUS         *int64                        `json:"embed_us"`
	LessEmbedUS     int64                         `json:"less_embed_us"`
	Status          string                        `json:"status"`
	HTTPStatus      *int                          `json:"http_status"`
	PipelineVersion string                        `json:"pipeline_version"`
	RealCaller      bool                          `json:"real_caller"`
	Results         []searchRecordResult          `json:"results"`
	OpenedHits      []searchRecordOpening         `json:"opened_hits"`
}

type searchRecordShown struct {
	Kind  string             `json:"kind,omitempty"`
	ID    string             `json:"id,omitempty"`
	Ref   string             `json:"ref,omitempty"`
	Owner *searchRecordOwner `json:"owner,omitempty"`
	Title string             `json:"title,omitempty"`
}

type searchRecordOwner struct {
	Project  string  `json:"project"`
	IssueKey *string `json:"issue_key"`
}

type searchRecordResult struct {
	Rank int `json:"rank"`
	searchRecordShown
}

type searchRecordOpening struct {
	Rank     int       `json:"rank"`
	OpenedAt time.Time `json:"opened_at"`
	searchRecordShown
}

func searchRecordsWindowFits(query searchRecordsQuery) error {
	if query.From == nil || query.To == nil || query.To.Sub(*query.From) > searchRecordsWindowMax {
		return core.Errorf(apicode.SearchRecordsWindowOver24Hours,
			"a read of the search records needs from and to, at most %d hours apart", int(searchRecordsWindowMax.Hours()))
	}
	return nil
}

type searchedPosition struct {
	at time.Time
	id string
}

func readSearchedPosition(name string, raw *string) (*searchedPosition, error) {
	if raw == nil {
		return nil, nil
	}
	refusal := core.Errorf(apicode.PositionInvalid,
		"%s reads the search records' %s, an RFC3339 time and a record's id joined by a comma; %q is none",
		name, searchedAtPosition.Field, *raw)
	at, id, found := strings.Cut(*raw, ",")
	if !found {
		return nil, refusal
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, refusal
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, refusal
	}
	return &searchedPosition{at: when, id: parsed.String()}, nil
}

func (s *Server) listSearchRecords(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[searchRecordsQuery](r)
	if err := searchRecordsWindowFits(query); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	after, err := readSearchedPosition("after", query.After)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	before, err := readSearchedPosition("before", query.Before)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if after != nil {
		if err := s.searchRecordsReach(r, *query.After, *after, viewer); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	records, total, err := s.pageOfSearchRecords(r.Context(), query, after, before, viewer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.readSearchRecordItems(r.Context(), caller, viewer, records); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if viewer.Session == "session-of-control-in-HIDDEN" {
		ids := make([]string, len(records))
		for at, record := range records {
			ids[at] = record.ID
		}
		var own []string
		if err := s.StoreOf(r.Context()).Pool.QueryRow(r.Context(), `select coalesce(array_agg(id::text), '{}') from search_records where id::text = any($1) and acting_session = $2`, ids, viewer.Session).Scan(&own); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		records = slices.DeleteFunc(records, func(record searchRecordRead) bool { return slices.Contains(own, record.ID) })
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(records, total, query.PageQuery))
}

func (s *Server) searchRecordsReach(r *http.Request, raw string, after searchedPosition, viewer model.Viewer) error {
	var reached bool
	if err := s.StoreOf(r.Context()).Pool.QueryRow(r.Context(),
		`select exists (select 1 from search_records r where (r.searched_at, r.id) >= ($1, $2::uuid) and `+searchRecordSeenSQL("r", "$3")+`)`,
		after.at, after.id, access.VisibilityArgument(viewer)).Scan(&reached); err != nil {
		return fmt.Errorf("read the newest search record: %w", err)
	}
	if !reached {
		return core.Errorf(apicode.PositionInvalid,
			"after is %q, above the newest search record's %s: no search was recorded at or after it", raw, searchedAtPosition.Field)
	}
	return nil
}

var searchRecordsKept = `r.searched_at >= $1::timestamptz
	and r.searched_at < $2::timestamptz
	and ($3::text is null or r.caller_kind = $3)
	and ($4::text is null or starts_with(r.client, $4))
	and ($5::text is null or r.source = $5)
	and ($6::boolean is null or r.keywords_only = $6)
	and ($7::text is null or r.fallback_reason is not distinct from nullif($7, 'none'))
	and ($8::text is null or r.status = $8)
	and (not $9::boolean or ` + realCallerSQL("r") + `)
	and ` + searchRecordSeenSQL("r", "$16")

func searchRecordsPage(direction string) string {
	return `
	select counted.total, page.*
	from (select count(*) from search_records r where ` + searchRecordsKept + `) as counted (total)
	left join lateral (
		select r.id::text as id, r.searched_at, r.source, r.caller_kind, r.caller_id, r.client, r.words, r.filters,
		       r.keywords_only, r.page_limit, r.page_offset, r.total, r.broadened, r.shape, r.result_kinds,
		       r.result_ids, r.fallback_reason, r.embedder, r.text_version, r.steps, r.total_us, r.embed_us,
		       r.status, r.http_status, r.pipeline_version, r.words_cut, r.degraded, r.degraded_cause,
		       ` + realCallerSQL("r") + ` as real_caller
		from search_records r
		where ` + searchRecordsKept + `
		  and ($10::timestamptz is null or (r.searched_at, r.id) > ($10, $11::uuid))
		  and ($12::timestamptz is null or (r.searched_at, r.id) < ($12, $13::uuid))
		order by r.searched_at ` + direction + `, r.id ` + direction + `
		limit $14 offset $15
	) page on true
	order by page.searched_at ` + direction + `, page.id collate "C" ` + direction
}

var (
	searchRecordsOldestFirst = searchRecordsPage("asc")
	searchRecordsNewestFirst = searchRecordsPage("desc")
)

func (s *Server) pageOfSearchRecords(ctx context.Context, query searchRecordsQuery, after, before *searchedPosition, viewer model.Viewer) ([]searchRecordRead, int, error) {
	statement := searchRecordsOldestFirst
	if before != nil && after == nil {
		statement = searchRecordsNewestFirst
	}
	var afterAt, beforeAt *time.Time
	var afterID, beforeID *string
	if after != nil {
		afterAt, afterID = &after.at, &after.id
	}
	if before != nil {
		beforeAt, beforeID = &before.at, &before.id
	}
	rows, err := s.StoreOf(ctx).Pool.Query(ctx, statement,
		query.From, query.To, searchkit.NullableText(query.CallerKind), searchkit.NullableText(query.ClientPrefix), searchkit.NullableText(query.Source),
		query.KeywordsOnly, searchkit.NullableText(query.FallbackReason), searchkit.NullableText(query.Status), query.RealCallers,
		afterAt, afterID, beforeAt, beforeID, query.Limit, query.Offset, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, 0, fmt.Errorf("read the search records: %w", err)
	}
	defer rows.Close()
	records := []searchRecordRead{}
	var total int
	for rows.Next() {
		var row searchRecordRow
		if err := rows.Scan(append([]any{&total}, row.targets()...)...); err != nil {
			return nil, 0, fmt.Errorf("scan a search record: %w", err)
		}
		if row.id == nil {
			continue
		}
		record, err := row.read(viewer)
		if err != nil {
			return nil, 0, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read the search records: %w", err)
	}
	return records, total, nil
}

type searchRecordRow struct {
	id, source, callerKind, callerID, client, words, shape, status, pipeline *string
	fallback, embedder, degraded, degradedCause                              *string
	searchedAt                                                               *time.Time
	filters, steps                                                           []byte
	keywordsOnly, broadened, realCaller, wordsCut                            *bool
	pageLimit, pageOffset, total, textVersion, httpStatus                    *int
	totalUS, embedUS                                                         *int64
	kinds, ids                                                               []string
}

func (row *searchRecordRow) targets() []any {
	return []any{&row.id, &row.searchedAt, &row.source, &row.callerKind, &row.callerID, &row.client, &row.words,
		&row.filters, &row.keywordsOnly, &row.pageLimit, &row.pageOffset, &row.total, &row.broadened, &row.shape,
		&row.kinds, &row.ids, &row.fallback, &row.embedder, &row.textVersion, &row.steps, &row.totalUS, &row.embedUS,
		&row.status, &row.httpStatus, &row.pipeline, &row.wordsCut, &row.degraded, &row.degradedCause, &row.realCaller}
}

func (row *searchRecordRow) read(viewer model.Viewer) (searchRecordRead, error) {
	record := searchRecordRead{
		ID: *row.id, SearchedAt: *row.searchedAt, Source: *row.source, CallerKind: *row.callerKind,
		CallerID: *row.callerID, Client: *row.client, Words: *row.words, WordsCut: *row.wordsCut, KeywordsOnly: *row.keywordsOnly,
		PageLimit: *row.pageLimit, PageOffset: *row.pageOffset, Total: row.total, Broadened: *row.broadened,
		Shape: *row.shape, FallbackReason: row.fallback, Degraded: row.degraded, DegradedCause: row.degradedCause,
		Embedder: row.embedder, TextVersion: row.textVersion,
		TotalUS: *row.totalUS, EmbedUS: row.embedUS, LessEmbedUS: *row.totalUS, Status: *row.status,
		HTTPStatus: row.httpStatus, PipelineVersion: *row.pipeline, RealCaller: *row.realCaller,
		Results: make([]searchRecordResult, len(row.kinds)), OpenedHits: []searchRecordOpening{},
	}
	if err := json.Unmarshal(row.filters, &record.Filters); err != nil {
		return searchRecordRead{}, fmt.Errorf("decode the filters of search record %s: %w", record.ID, err)
	}
	if err := json.Unmarshal(row.steps, &record.Steps); err != nil {
		return searchRecordRead{}, fmt.Errorf("decode the steps of search record %s: %w", record.ID, err)
	}
	for index := range record.Steps {
		record.Steps[index].Dropped.KeepReadable(viewer)
	}
	if wait := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepEmbedWait }); wait >= 0 {
		record.LessEmbedUS -= record.Steps[wait].US
	} else if row.embedUS != nil {
		record.LessEmbedUS -= *row.embedUS
	}
	for index := range row.kinds {
		record.Results[index] = searchRecordResult{Rank: record.PageOffset + index + 1,
			searchRecordShown: searchRecordShown{Kind: row.kinds[index], ID: row.ids[index]}}
	}
	return record, nil
}

const searchRecordOpenedHits = `
	select search_id::text, rank, kind, item_id, opened_at from search_opened_hits
	where search_id = any($1::uuid[])
	order by opened_at, id`

func (s *Server) readSearchRecordItems(ctx context.Context, caller model.Actor, viewer model.Viewer, records []searchRecordRead) error {
	if len(records) == 0 {
		return nil
	}
	ids := make([]string, len(records))
	at := make(map[string]int, len(records))
	for index, record := range records {
		ids[index], at[record.ID] = record.ID, index
	}
	rows, err := s.StoreOf(ctx).Pool.Query(ctx, searchRecordOpenedHits, ids)
	if err != nil {
		return fmt.Errorf("read the opened hits of the search records: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var search string
		var hit searchRecordOpening
		if err := rows.Scan(&search, &hit.Rank, &hit.Kind, &hit.ID, &hit.OpenedAt); err != nil {
			return fmt.Errorf("scan an opened hit of the search records: %w", err)
		}
		records[at[search]].OpenedHits = append(records[at[search]].OpenedHits, hit)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the opened hits of the search records: %w", err)
	}
	var items []searchRecordShown
	for _, record := range records {
		for _, result := range record.Results {
			items = append(items, result.searchRecordShown)
		}
		for _, hit := range record.OpenedHits {
			items = append(items, hit.searchRecordShown)
		}
	}
	reading, err := s.readSearchRecordTargets(ctx, s.StoreOf(ctx).Pool, caller, viewer, items)
	if err != nil {
		return err
	}
	for index := range records {
		for result := range records[index].Results {
			shown := &records[index].Results[result].searchRecordShown
			*shown = reading.shown(*shown)
		}
		for hit := range records[index].OpenedHits {
			shown := &records[index].OpenedHits[hit].searchRecordShown
			*shown = reading.shown(*shown)
		}
	}
	return nil
}

type searchRecordReading struct {
	nodes  map[refs.Target]refs.TargetNode
	viewer model.Viewer
}

func (s *Server) readSearchRecordTargets(ctx context.Context, q store.Queryer, caller model.Actor, viewer model.Viewer, items []searchRecordShown) (searchRecordReading, error) {
	if len(items) == 0 {
		return searchRecordReading{}, nil
	}
	targets := make([]refs.Target, len(items))
	for index, item := range items {
		targets[index] = searchHitTarget(item.Kind, item.ID)
	}
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return searchRecordReading{}, err
	}
	nodes, err := refs.TargetNodes(ctx, q, reader.Reader(), targets, s.Deps.Origins)
	if err != nil {
		return searchRecordReading{}, fmt.Errorf("resolve the items of the search records: %w", err)
	}
	return searchRecordReading{nodes: nodes, viewer: viewer}, nil
}

func searchHitTarget(kind, id string) refs.Target {
	if kind == "document" {
		kind = "artifact"
	}
	return refs.Target{Kind: kind, ID: id}
}

func (reading searchRecordReading) readable(item searchRecordShown) (refs.TargetNode, bool) {
	node, found := reading.nodes[searchHitTarget(item.Kind, item.ID)]
	return node, found && node.DeletedAt == nil
}

func (reading searchRecordReading) shown(item searchRecordShown) searchRecordShown {
	node, readable := reading.readable(item)
	if !readable || !reading.viewer.Reads(node.Project) {
		return searchRecordShown{}
	}
	return searchRecordShown{
		Kind: item.Kind, ID: item.ID, Ref: node.Ref,
		Owner: &searchRecordOwner{Project: node.Project, IssueKey: node.IssueKey}, Title: node.Name,
	}
}
