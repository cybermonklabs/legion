package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	searchStepIndexes         = "search_indexes"
	searchStepKeys            = "keys"
	searchStepNumnode         = "numnode"
	searchStepMeaningSlot     = "meaning_slot"
	searchStepEmbed           = "embed"
	searchStepEmbedWait       = "embed_wait"
	searchStepBM25Read        = "bm25_read"
	searchStepStatement       = "statement"
	searchStepCount           = "statement_count"
	searchStepRound1          = "statement_round_1"
	searchStepSlowestWalk     = "statement_slowest_walk"
	searchStepSlowestExact    = "statement_slowest_exact"
	searchStepRound2          = "statement_round_2"
	searchStepPage            = "statement_page"
	searchStepHelpers         = "statement_helpers"
	searchStepKeywordHelpers  = "bm25_helpers"
	searchStepKeywordFallback = "keyword_fallback"
	searchStepPostMarks       = "post_marks"
	searchStepAsksAtCut       = "asks_at_cut"
	searchStepDisplay         = "display"
	searchStepColdDropped     = "cold_dropped"
	searchStepFilteredPass    = "filtered_pass"
)

const (
	searchOutcomeOK       = "ok"
	searchOutcomeFailed   = "failed"
	searchOutcomeTimedOut = "timed_out"
	searchOutcomeCanceled = "canceled"
)

const (
	searchOutcomeRowBound       = "row_bound"
	searchOutcomeIndexesMissing = "indexes_missing"
)

var SearchRecordStatuses = []string{searchOutcomeOK, searchOutcomeFailed, searchOutcomeTimedOut, searchOutcomeCanceled}

const (
	searchFallbackNoEmbedder     = "no_embedder"
	searchFallbackEmbedTimeout   = "embed_timeout"
	searchFallbackEmbedCancelled = "embed_cancelled"
	searchFallbackEmbedFailed    = "embed_failed"
	searchFallbackMeaningTimeout = contracts.SearchDegradedMeaningTimeout
)

var SearchRecordFallbackReasons = []string{
	searchFallbackNoEmbedder, searchFallbackEmbedTimeout, searchFallbackEmbedCancelled, searchFallbackEmbedFailed, searchFallbackMeaningTimeout,
}

const (
	searchCauseGraphMissing = "graph_missing"
	searchCauseGraphCold    = "graph_cold"
	searchCauseReachFailed  = "reach_failed"
	searchCauseGraphHeld    = "graph_held"
	searchCauseFilterBudget = "filter_budget"
	searchCauseSlotsBusy    = "slots_busy"
)

var SearchRecordDegradedReasons = []string{
	contracts.SearchDegradedEmbedderUnavailable, contracts.SearchDegradedMeaningTimeout,
	contracts.SearchDegradedIndexesBuilding, contracts.SearchDegradedMeaningPartial,
}

var SearchRecordDegradedCauses = []string{
	searchCauseGraphMissing, searchCauseGraphCold, searchCauseReachFailed, searchCauseGraphHeld, searchCauseFilterBudget,
	searchCauseSlotsBusy, searchFallbackEmbedTimeout, searchFallbackEmbedCancelled, searchFallbackEmbedFailed, searchFallbackNoEmbedder,
}

const searchRecordProjectKeys = 10

const searchRecordStoreTimeout = 30 * time.Second

const searchRecordFailuresMetric = "envoy_dispatch_search_record_failures_total"

const searchRecordFailureMessage = "dispatch: a search's record could not be stored; the search answered as it would have"

const searchDegradedMetric = "envoy_dispatch_search_degraded_total"

func registerSearchRecordFailures(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(searchRecordFailuresMetric,
		"Search records that could not be stored; each search still answered as it would have")
}

func registerSearchDegraded(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(searchDegradedMetric, "Search answers marked degraded, by the reason the answer names and its cause")
	for _, mark := range [][2]string{
		{contracts.SearchDegradedEmbedderUnavailable, searchCauseSlotsBusy},
		{contracts.SearchDegradedEmbedderUnavailable, searchFallbackEmbedFailed},
		{contracts.SearchDegradedEmbedderUnavailable, searchFallbackEmbedTimeout},
		{contracts.SearchDegradedEmbedderUnavailable, searchFallbackEmbedCancelled},
		{contracts.SearchDegradedEmbedderUnavailable, searchFallbackNoEmbedder},
		{contracts.SearchDegradedMeaningTimeout, ""},
		{contracts.SearchDegradedIndexesBuilding, ""},
		{contracts.SearchDegradedMeaningPartial, searchCauseGraphMissing},
		{contracts.SearchDegradedMeaningPartial, searchCauseGraphCold},
		{contracts.SearchDegradedMeaningPartial, searchCauseReachFailed},
		{contracts.SearchDegradedMeaningPartial, searchCauseGraphHeld},
		{contracts.SearchDegradedMeaningPartial, searchCauseFilterBudget},
	} {
		counter.Declare(searchDegradedLabels(mark[0], mark[1])...)
	}
	return counter
}

func searchDegradedLabels(reason, cause string) [][2]string {
	return [][2]string{{"reason", reason}, {"cause", cause}}
}

const searchRecordWriteNote = "Writes nothing itself. Each search the route serves stores its record, one insert into search_records, on the server's own context once the handler has written its answer (storeSearchRecord), whatever the credential, a read-only token's included. The record changes nothing the route answers."

var errSearchWithoutOrigin = errors.New("dispatch search: the search names no origin (searchorigin.Origin's zero value), so it runs nothing and stores no record")

type searchStep struct {
	Name    string            `json:"name"`
	US      int64             `json:"us"`
	Outcome string            `json:"outcome"`
	Path    string            `json:"path,omitempty"`
	Calls   []searchEmbedCall `json:"calls,omitempty"`
	Dropped *searchColdDrops  `json:"dropped,omitempty"`
	Helpers *searchHelpers    `json:"helpers,omitempty"`
}

type searchEmbedCall struct {
	Deployment   string            `json:"deployment"`
	US           int64             `json:"us"`
	Outcome      string            `json:"outcome" enum:"ok,failed,canceled,timed_out"`
	Taken        bool              `json:"taken"`
	IdleUS       *int64            `json:"idle_us"`
	Headers      map[string]string `json:"headers,omitempty"`
	OtherHeaders []string          `json:"other_headers,omitempty"`
}

func searchEmbedCallsOf(calls []embed.Call) []searchEmbedCall {
	listed := make([]searchEmbedCall, len(calls))
	for index, call := range calls {
		listed[index] = searchEmbedCall{Deployment: call.Deployment, US: call.Duration.Microseconds(), Outcome: call.Outcome,
			Taken: call.Taken, Headers: call.Headers, OtherHeaders: call.OtherHeaders}
		if call.Idle != nil {
			listed[index].IdleUS = new(call.Idle.Microseconds())
		}
	}
	return listed
}

type searchColdDrops struct {
	Count  int         `json:"count"`
	Sample [][2]string `json:"sample"`
}

func (d *searchColdDrops) add(kind, project string) {
	d.Count++
	if len(d.Sample) < searchRecordProjectKeys {
		if d.Sample == nil {
			d.Sample = make([][2]string, 0, searchRecordProjectKeys)
		}
		d.Sample = append(d.Sample, [2]string{kind, project})
	}
}

func (d *searchColdDrops) keepReadable(viewer model.Viewer) {
	if d != nil {
		d.Sample = slices.DeleteFunc(d.Sample, func(slice [2]string) bool { return !viewerReads(viewer, slice[1]) })
	}
}

type searchHelpers struct {
	Asked  int `json:"asked"`
	Opened int `json:"opened"`
}

type searchRecordFilters struct {
	Projects      []string `json:"projects,omitempty"`
	ProjectCount  int      `json:"project_count,omitempty"`
	NumberProject string   `json:"number_project,omitempty"`
	Status        string   `json:"status,omitempty"`
	Author        string   `json:"author,omitempty"`
	Since         string   `json:"since,omitempty"`
	Until         string   `json:"until,omitempty"`
	Kinds         []string `json:"kinds,omitempty"`
	AsOf          string   `json:"as_of,omitempty"`
}

func searchRecordFiltersOf(parameters searchParameters) searchRecordFilters {
	filters := searchRecordFilters{NumberProject: parameters.numberProject, Status: parameters.status, Author: parameters.author}
	switch {
	case len(parameters.projects) > 0:
		filters.Projects = parameters.projects[:min(len(parameters.projects), searchRecordProjectKeys)]
		filters.ProjectCount = len(parameters.projects)
	case parameters.project != "":
		filters.Projects, filters.ProjectCount = []string{parameters.project}, 1
	}
	if parameters.since != nil {
		filters.Since = parameters.since.UTC().Format(time.RFC3339Nano)
	}
	if parameters.until != nil {
		filters.Until = parameters.until.UTC().Format(time.RFC3339Nano)
	}
	filters.Kinds = parameters.kinds.ranked()
	if parameters.versions != nil {
		filters.AsOf = parameters.versions.Cut.UTC().Format(time.RFC3339Nano)
	}
	return filters
}

type searchTrace struct {
	id                      string
	started                 time.Time
	origin                  searchorigin.Origin
	words                   string
	wordsCut                bool
	filters                 searchRecordFilters
	keywordsOnly            bool
	limit                   int
	offset                  int
	steps                   []searchStep
	statement               searchStepClock
	shape                   string
	fallback                string
	noted, notedCause       string
	degraded, degradedCause string
	ownLine                 bool
	vectorArms              bool
	embedder                string
	textVersion             int
	embedUS                 *int64
	resultKinds             []string
	resultIDs               []string
	total                   *int
	broadened               bool
	status                  string
	totalUS                 int64
	httpStatus              *int
}

func newSearchTrace() *searchTrace {
	return &searchTrace{id: uuid.NewString(), started: time.Now(), steps: make([]searchStep, 0, 16),
		resultKinds: []string{}, resultIDs: []string{}}
}

type searchTraceKey struct{}

func withSearchTrace(ctx context.Context, trace *searchTrace) context.Context {
	return context.WithValue(ctx, searchTraceKey{}, trace)
}

func searchTraceOf(ctx context.Context) *searchTrace {
	trace, _ := ctx.Value(searchTraceKey{}).(*searchTrace)
	return trace
}

func (t *searchTrace) recordID() string {
	if t == nil {
		return ""
	}
	return t.id
}

func (t *searchTrace) take(origin searchorigin.Origin, parameters searchParameters) {
	if t == nil {
		return
	}
	t.origin = origin
	t.words, t.wordsCut = searchRecordWords(parameters.text)
	t.filters = searchRecordFiltersOf(parameters)
	t.keywordsOnly, t.limit, t.offset = parameters.keywordsOnly, parameters.limit, parameters.offset
	t.ownLine, t.vectorArms = parameters.logKey != "", parameters.vectorArms
}

func searchRecordWords(written string) (words string, cut bool) {
	return text.HeadUnits16(lineending.ToLF(text.StorableReplacement(written)), contracts.SearchQueryMax)
}

type searchStepClock struct {
	trace   *searchTrace
	name    string
	started time.Time
}

func (t *searchTrace) start(name string) searchStepClock {
	return searchStepClock{trace: t, name: name, started: time.Now()}
}

func (t *searchTrace) recordPart(name string, elapsed time.Duration, outcome string) {
	if t != nil {
		t.steps = append(t.steps, searchStep{Name: name, US: elapsed.Microseconds(), Outcome: outcome})
	}
}

func (c searchStepClock) end(outcome string) int64 {
	us := time.Since(c.started).Microseconds()
	if c.trace != nil {
		c.trace.steps = append(c.trace.steps, searchStep{Name: c.name, US: us, Outcome: outcome})
	}
	return us
}

func (c searchStepClock) endWith(ctx context.Context, err error) {
	c.end(searchOutcome(ctx, err))
}

func (t *searchTrace) startStatement(name string) {
	if t != nil {
		t.statement = t.start(name)
	}
}

func (t *searchTrace) startBM25() searchStepClock {
	if t == nil {
		return searchStepClock{}
	}
	return t.start(searchStepBM25Read)
}

func (c searchStepClock) finishBM25(ctx context.Context, err error, path string) {
	if c.trace == nil {
		return
	}
	us := c.end(searchOutcome(ctx, err))
	c.trace.steps[len(c.trace.steps)-1].Path = path
	if err != nil {
		c.trace.statement = searchStepClock{}
		return
	}
	c.trace.outsideStatement(us)
}

func (t *searchTrace) outsideStatement(us int64) {
	if t != nil && t.statement.trace != nil {
		t.statement.started = t.statement.started.Add(time.Duration(us) * time.Microsecond)
	}
}

func (t *searchTrace) endStatement(ctx context.Context, err error) {
	if t != nil && t.statement.trace != nil {
		t.statement.endWith(ctx, err)
		t.statement = searchStepClock{}
	}
}

func (c searchStepClock) endEmbedding(reason string, calls *embed.CallLog) {
	us := c.end(embeddingOutcome(reason))
	if c.trace != nil {
		c.trace.steps[len(c.trace.steps)-1].Calls = searchEmbedCallsOf(calls.Calls())
	}
	c.trace.noteEmbedding(us, reason)
}

func (t *searchTrace) embedCalls() *embed.CallLog {
	if t == nil {
		return nil
	}
	return new(embed.CallLog)
}

func (t *searchTrace) noteEmbedding(us int64, reason string) {
	if t != nil {
		t.embedUS, t.fallback = &us, reason
	}
}

func embeddingOutcome(reason string) string {
	switch reason {
	case searchFallbackEmbedCancelled:
		return searchOutcomeCanceled
	case searchFallbackEmbedTimeout:
		return searchOutcomeTimedOut
	case searchFallbackEmbedFailed:
		return searchOutcomeFailed
	}
	return searchOutcomeOK
}

func (t *searchTrace) reserveEmbedding() int {
	if t == nil {
		return -1
	}
	t.steps = append(t.steps, searchStep{Name: searchStepEmbed})
	return len(t.steps) - 1
}

func (t *searchTrace) fillEmbedding(at int, us int64, reason string, calls *embed.CallLog) {
	if t == nil || at < 0 {
		return
	}
	t.steps[at] = searchStep{Name: searchStepEmbed, US: us, Outcome: embeddingOutcome(reason),
		Calls: searchEmbedCallsOf(calls.Calls())}
}

func (t *searchTrace) noteShape(shape string) {
	if t != nil {
		t.shape = shape
	}
}

func (t *searchTrace) noteNoEmbedder() {
	if t != nil {
		t.fallback = searchFallbackNoEmbedder
	}
}

func (t *searchTrace) noteVectorSet(identity string) {
	if t != nil {
		t.embedder, t.textVersion = identity, refs.EmbeddedTextVersion
	}
}

func (t *searchTrace) noteMeaningTimeout() {
	if t != nil {
		t.fallback, t.embedder, t.textVersion = searchFallbackMeaningTimeout, "", 0
	}
}

func (t *searchTrace) noteDegraded(reason, cause string) {
	if t == nil {
		return
	}
	if reason == t.noted && t.notedCause != "" &&
		slices.Index(SearchRecordDegradedCauses, t.notedCause) <= slices.Index(SearchRecordDegradedCauses, cause) {
		return
	}
	t.noted, t.notedCause = reason, cause
}

func (t *searchTrace) degradedCauseOf(reason string) string {
	switch {
	case reason == t.noted:
		return t.notedCause
	case reason != contracts.SearchDegradedEmbedderUnavailable:
		return ""
	case t.fallback == searchFallbackNoEmbedder || t.fallback == searchFallbackEmbedTimeout ||
		t.fallback == searchFallbackEmbedCancelled || t.fallback == searchFallbackEmbedFailed:
		return t.fallback
	default:
		return searchCauseSlotsBusy
	}
}

func (t *searchTrace) settle(ctx context.Context, response displaymodel.SearchResponse, err error) {
	if t == nil {
		return
	}
	t.status = searchOutcome(ctx, err)
	if err == nil {
		total := response.Total
		t.total, t.broadened = &total, response.Query.Broadened
		t.resultKinds, t.resultIDs = make([]string, len(response.Results)), make([]string, len(response.Results))
		for index, result := range response.Results {
			t.resultKinds[index], t.resultIDs[index] = result.Kind, result.ID
		}
		if response.Degraded != "" {
			t.degraded, t.degradedCause = response.Degraded, t.degradedCauseOf(response.Degraded)
			if t.ownLine {
				accesslog.NoteSearchDegraded(ctx, t.degraded, t.degradedCause)
			}
		}
	}
	if t.fallback == searchFallbackEmbedCancelled && t.ownLine {
		accesslog.NoteSearchDegraded(ctx, contracts.SearchDegradedEmbedderUnavailable, t.fallback)
	}
}

func (t *searchTrace) fail(ctx context.Context, err error) {
	if t != nil {
		t.status = searchOutcome(ctx, err)
	}
}

func searchOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return searchOutcomeOK
	case errors.Is(err, errSearchTimedOut):
		return searchOutcomeTimedOut
	case ctx.Err() != nil:
		return searchOutcomeCanceled
	default:
		return searchOutcomeFailed
	}
}

func searchFallbackReason(search, bounded context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case search.Err() != nil:
		return searchFallbackEmbedCancelled
	case bounded.Err() != nil:
		return searchFallbackEmbedTimeout
	default:
		return searchFallbackEmbedFailed
	}
}

func searchKeywordFallbackOutcome(search, bounded context.Context, err error) string {
	switch {
	case err == nil:
		return searchOutcomeOK
	case search.Err() != nil:
		return searchOutcomeCanceled
	case bounded.Err() != nil || searchStatementEnded(err):
		return searchOutcomeTimedOut
	default:
		return searchOutcomeFailed
	}
}

const searchRecordInsert = `
	insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, filters,
		keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids,
		fallback_reason, embedder, text_version, steps, total_us, embed_us, status, http_status, pipeline_version,
		words_cut, degraded, degraded_cause)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, $13, $14, $15::text[], $16::text[],
		$17, $18, $19, $20::jsonb, $21, $22, $23, $24, $25, $26, $27, $28)`

func (s *server) storeSearchRecord(ctx context.Context, trace *searchTrace) {
	if !trace.origin.Valid() {
		return
	}
	if trace.degraded != "" && trace.status == searchOutcomeOK && !trace.vectorArms {
		s.searchDegraded.Inc(searchDegradedLabels(trace.degraded, trace.degradedCause)...)
	}
	storing := poolguard.ForConcurrentWorker(detachedFrom(asof.WithoutCut(ctx)))
	pipeline := s.searchPipeline
	s.detached.Go(func() {
		ctx, cancel := context.WithTimeout(storing, searchRecordStoreTimeout)
		defer cancel()
		if err := s.insertSearchRecord(ctx, trace, pipeline); err != nil {
			s.searchRecordFailures.Inc()
			slog.Warn(searchRecordFailureMessage, "search", trace.id, "source", trace.origin.Source(), "error", err)
		}
	})
}

func (s *server) insertSearchRecord(ctx context.Context, trace *searchTrace, pipeline string) error {
	filters, err := json.Marshal(trace.filters)
	if err != nil {
		return err
	}
	steps, err := json.Marshal(trace.steps)
	if err != nil {
		return err
	}
	var fallback, embedder, degraded, degradedCause *string
	var textVersion *int
	if trace.fallback != "" {
		fallback = &trace.fallback
	}
	if trace.embedder != "" {
		embedder, textVersion = &trace.embedder, &trace.textVersion
	}
	if trace.degraded != "" {
		degraded = &trace.degraded
	}
	if trace.degradedCause != "" {
		degradedCause = &trace.degradedCause
	}
	origin := trace.origin
	_, err = s.deps.Store.Pool.Exec(ctx, searchRecordInsert,
		trace.id, trace.started, origin.Source(), origin.CallerKind(), origin.CallerID(), origin.Client(),
		trace.words, string(filters), trace.keywordsOnly, trace.limit, trace.offset, trace.total, trace.broadened,
		trace.shape, trace.resultKinds, trace.resultIDs, fallback, embedder, textVersion, string(steps), trace.totalUS,
		trace.embedUS, trace.status, trace.httpStatus, pipeline, trace.wordsCut, degraded, degradedCause)
	return err
}

type searchRouteRecord struct {
	server  *server
	trace   *searchTrace
	writer  searchStatusWriter
	request *http.Request
}

func (s *server) startSearchRecord(w http.ResponseWriter, r *http.Request) *searchRouteRecord {
	trace := newSearchTrace()
	return &searchRouteRecord{server: s, trace: trace, writer: searchStatusWriter{ResponseWriter: w},
		request: r.WithContext(withSearchTrace(r.Context(), trace))}
}

func (rec *searchRouteRecord) finish() {
	trace := rec.trace
	trace.totalUS = time.Since(trace.started).Microseconds()
	status := rec.writer.status
	if status == 0 {
		status = http.StatusOK
	}
	if accesslog.MarkedClosedByClient(rec.request.Context()) {
		status = accesslog.StatusClientClosed
	}
	trace.httpStatus = &status
	rec.server.storeSearchRecord(rec.request.Context(), trace)
}

type searchStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *searchStatusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *searchStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func searchRouteOf(r *http.Request) searchorigin.Route {
	if r.URL.Path == searchorigin.V1SearchResults.String() {
		return searchorigin.V1SearchResults
	}
	return searchorigin.V1Search
}
