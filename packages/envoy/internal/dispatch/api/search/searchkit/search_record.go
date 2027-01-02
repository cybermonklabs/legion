package searchkit

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	searchStepIndexes     = "search_indexes"
	searchStepKeys        = "keys"
	searchStepNumnode     = "numnode"
	searchStepMeaningSlot = "meaning_slot"
	searchStepEmbed       = "embed"
	SearchStepEmbedWait   = "embed_wait"
	searchStepBM25Read    = "bm25_read"
	SearchStepSecondConn  = "second_connection"
	SearchStepWordsRead   = "words_read"

	searchStepStatement       = "statement"
	searchStepCount           = "statement_count"
	searchStepRound1          = "statement_round_1"
	searchStepSlowestWalk     = "statement_slowest_walk"
	searchStepSlowestExact    = "statement_slowest_exact"
	searchStepRound2          = "statement_round_2"
	searchStepPage            = "statement_page"
	searchStepHelpers         = "statement_helpers"
	searchStepKeywordFallback = "keyword_fallback"
	searchStepRerank          = "rerank"
	searchStepPostMarks       = "post_marks"
	searchStepDisplay         = "display"
	searchStepColdDropped     = "cold_dropped"
	searchStepFilteredPass    = "filtered_pass"
)

const (
	SearchFallbackNoEmbedder     = "no_embedder"
	SearchFallbackEmbedTimeout   = "embed_timeout"
	SearchFallbackEmbedCancelled = "embed_cancelled"
	SearchFallbackEmbedFailed    = "embed_failed"
	SearchFallbackMeaningTimeout = contracts.SearchDegradedMeaningTimeout
)

const (
	SearchCauseGraphMissing = "graph_missing"
	SearchCauseGraphCold    = "graph_cold"
	SearchCauseReachFailed  = "reach_failed"
	SearchCauseGraphHeld    = "graph_held"
	SearchCauseFilterBudget = "filter_budget"
	SearchCauseSlotsBusy    = "slots_busy"
)

const SearchRecordProjectKeys = 10

const SearchRecordShortWalks = 1

const SearchRecordStoreTimeout = 30 * time.Second

const searchRecordFailureMessage = "dispatch: a search's record could not be stored; the search answered as it would have"

// SearchRecordDegradedCauses are the causes that a search record can name, those of a partial meaning half first.
var SearchRecordDegradedCauses = []string{
	SearchCauseGraphMissing, SearchCauseGraphCold, SearchCauseReachFailed, SearchCauseGraphHeld, SearchCauseFilterBudget,
	SearchCauseSlotsBusy, SearchFallbackEmbedTimeout, SearchFallbackEmbedCancelled, SearchFallbackEmbedFailed, SearchFallbackNoEmbedder,
}

func SearchDegradedLabels(reason, cause string) [][2]string {
	return [][2]string{{"reason", reason}, {"cause", cause}}
}

var errSearchWithoutOrigin = errors.New("dispatch search: the search names no origin (searchorigin.Origin's zero value), so it runs nothing and stores no record")

type SearchStep struct {
	Name    string            `json:"name"`
	US      int64             `json:"us"`
	Outcome string            `json:"outcome"`
	Path    string            `json:"path,omitempty"`
	Calls   []searchEmbedCall `json:"calls,omitempty"`
	Dropped *searchColdDrops  `json:"dropped,omitempty"`
	Helpers *searchHelpers    `json:"helpers,omitempty"`
	Short   *searchShortWalks `json:"short_walks,omitempty"`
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
	if len(d.Sample) < SearchRecordProjectKeys {
		if d.Sample == nil {
			d.Sample = make([][2]string, 0, SearchRecordProjectKeys)
		}
		d.Sample = append(d.Sample, [2]string{kind, project})
	}
}

func (s *SearchStep) KeepReadable(viewer model.Viewer) {
	if s.Dropped != nil {
		s.Dropped.Sample = slices.DeleteFunc(s.Dropped.Sample, func(slice [2]string) bool { return !viewer.Reads(slice[1]) })
	}
	if s.Short != nil {
		s.Short.Sample = slices.DeleteFunc(s.Short.Sample, func(walk searchShortWalk) bool { return !viewer.Reads(walk.Project) })
	}
}

type searchHelpers struct {
	Asked  int `json:"asked"`
	Opened int `json:"opened"`
}

type searchShortWalks struct {
	Count  int               `json:"count"`
	Sample []searchShortWalk `json:"sample"`
}

type searchShortWalk struct {
	Kind    string `json:"kind"`
	Project string `json:"project"`
	Rows    int    `json:"rows"`
}

func (w *searchShortWalks) add(walk searchShortWalk) {
	w.Count++
	if len(w.Sample) < SearchRecordShortWalks {
		w.Sample = append(w.Sample, walk)
	}
}

type SearchRecordFilters struct {
	Projects      []string `json:"projects,omitempty"`
	ProjectCount  int      `json:"project_count,omitempty"`
	NumberProject string   `json:"number_project,omitempty"`
	Status        string   `json:"status,omitempty" closedset:"issue_status"`
	Author        string   `json:"author,omitempty"`
	Since         string   `json:"since,omitempty"`
	Until         string   `json:"until,omitempty"`
	Kinds         []string `json:"kinds,omitempty"`
	AsOf          string   `json:"as_of,omitempty"`
}

func (p SearchParameters) NamingEveryKindReorders() bool {
	unnamed := p
	unnamed.KindsNamed = false
	return p.Versions == nil && p.Kinds == 0 && p.listsWordsFirst() != unnamed.listsWordsFirst()
}

func searchRecordFiltersOf(parameters SearchParameters) SearchRecordFilters {
	filters := SearchRecordFilters{NumberProject: parameters.NumberProject, Status: parameters.Status, Author: parameters.Author}
	switch {
	case len(parameters.Projects) > 0:
		filters.Projects = parameters.Projects[:min(len(parameters.Projects), SearchRecordProjectKeys)]
		filters.ProjectCount = len(parameters.Projects)
	case parameters.Project != "":
		filters.Projects, filters.ProjectCount = []string{parameters.Project}, 1
	}
	if parameters.Since != nil {
		filters.Since = parameters.Since.UTC().Format(time.RFC3339Nano)
	}
	if parameters.Until != nil {
		filters.Until = parameters.Until.UTC().Format(time.RFC3339Nano)
	}
	filters.Kinds = parameters.Kinds.ranked()
	if parameters.NamingEveryKindReorders() {
		filters.Kinds = SearchIndexedKinds[:]
	}
	if parameters.Versions != nil {
		filters.AsOf = parameters.Versions.Cut.UTC().Format(time.RFC3339Nano)
	}
	return filters
}

type SearchTrace struct {
	id                      string
	Started                 time.Time `json:"-" dispatch:"private"`
	origin                  searchorigin.Origin
	words                   string
	wordsCut                bool
	filters                 SearchRecordFilters
	keywordsOnly            bool
	limit                   int
	offset                  int
	steps                   []SearchStep
	statement               searchStepClock
	Shape                   string `json:"-" dispatch:"private"`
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
	TotalUS                 int64             `json:"-" dispatch:"private"`
	HttpStatus              *int              `json:"-" dispatch:"private"`
	Record                  *duty.Reservation `json:"-" dispatch:"private"`
}

func NewSearchTrace() *SearchTrace {
	return &SearchTrace{id: uuid.NewString(), Started: time.Now(), steps: make([]SearchStep, 0, 16),
		resultKinds: []string{}, resultIDs: []string{}}
}

type searchTraceKey struct{}

func WithSearchTrace(ctx context.Context, trace *SearchTrace) context.Context {
	return context.WithValue(ctx, searchTraceKey{}, trace)
}

func SearchTraceOf(ctx context.Context) *SearchTrace {
	trace, _ := ctx.Value(searchTraceKey{}).(*SearchTrace)
	return trace
}

func (t *SearchTrace) RecordID() string {
	if t == nil {
		return ""
	}
	return t.id
}

func (t *SearchTrace) take(origin searchorigin.Origin, parameters SearchParameters) {
	if t == nil {
		return
	}
	t.origin = origin
	t.words, t.wordsCut = searchRecordWords(parameters.Text)
	t.filters = searchRecordFiltersOf(parameters)
	t.keywordsOnly, t.limit, t.offset = parameters.KeywordsOnly, parameters.Limit, parameters.Offset
	t.ownLine, t.vectorArms = parameters.LogKey != "", parameters.VectorArms != core.MeaningVectorArmsOff && parameters.Versions == nil
}

func searchRecordWords(written string) (words string, cut bool) {
	return text.HeadUnits16(lineending.ToLF(text.StorableReplacement(written)), contracts.SearchQueryMax)
}

type searchStepClock struct {
	trace   *SearchTrace
	name    string
	started time.Time
}

func (t *SearchTrace) recordPart(name string, elapsed time.Duration, outcome string) {
	if t != nil {
		t.steps = append(t.steps, SearchStep{Name: name, US: elapsed.Microseconds(), Outcome: outcome})
	}
}

func (t *SearchTrace) start(name string) searchStepClock {
	return searchStepClock{trace: t, name: name, started: time.Now()}
}

func (c searchStepClock) end(outcome string) int64 {
	us := time.Since(c.started).Microseconds()
	if c.trace != nil {
		c.trace.steps = append(c.trace.steps, SearchStep{Name: c.name, US: us, Outcome: outcome})
	}
	return us
}

func (c searchStepClock) endWith(ctx context.Context, err error) {
	c.end(searchOutcome(ctx, err))
}

func (t *SearchTrace) startStatement(name string) {
	if t != nil {
		t.statement = t.start(name)
	}
}

func (t *SearchTrace) startRead(name string) searchStepClock {
	if t == nil {
		return searchStepClock{}
	}
	return t.start(name)
}

func (c searchStepClock) finishRead(ctx context.Context, err error, path string) {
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

func (t *SearchTrace) outsideStatement(us int64) {
	if t != nil && t.statement.trace != nil {
		t.statement.started = t.statement.started.Add(time.Duration(us) * time.Microsecond)
	}
}

func (t *SearchTrace) endStatement(ctx context.Context, err error) {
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

func (t *SearchTrace) embedCalls() *embed.CallLog {
	if t == nil {
		return nil
	}
	return new(embed.CallLog)
}

func (t *SearchTrace) noteEmbedding(us int64, reason string) {
	if t == nil {
		return
	}
	t.embedUS = &us
	if t.fallback != SearchFallbackMeaningTimeout {
		t.fallback = reason
	}
}

func (t *SearchTrace) noteUncollectedEmbedding(reason string) {
	if t != nil && t.fallback == "" {
		t.fallback = reason
	}
}

func embeddingOutcome(reason string) string {
	switch reason {
	case SearchFallbackEmbedCancelled:
		return core.SearchOutcomeCanceled
	case SearchFallbackEmbedTimeout:
		return core.SearchOutcomeTimedOut
	case SearchFallbackEmbedFailed:
		return core.SearchOutcomeFailed
	}
	return core.SearchOutcomeOK
}

func (t *SearchTrace) reserveEmbedding() int {
	if t == nil {
		return -1
	}
	t.steps = append(t.steps, SearchStep{Name: searchStepEmbed})
	return len(t.steps) - 1
}

func (t *SearchTrace) fillEmbedding(at int, us int64, reason string, calls *embed.CallLog) {
	if t == nil || at < 0 {
		return
	}
	t.steps[at] = SearchStep{Name: searchStepEmbed, US: us, Outcome: embeddingOutcome(reason),
		Calls: searchEmbedCallsOf(calls.Calls())}
}

func (t *SearchTrace) noteShape(shape string) {
	if t != nil {
		t.Shape = shape
	}
}

func (t *SearchTrace) noteKeyProjects(projects []string) {
	if t == nil {
		return
	}
	for _, project := range projects {
		if !slices.Contains(t.filters.Projects, project) {
			t.filters.ProjectCount++
		}
	}
}

func (t *SearchTrace) noteNoEmbedder() {
	if t != nil {
		t.fallback = SearchFallbackNoEmbedder
	}
}

func (t *SearchTrace) noteVectorSet(identity string) {
	if t != nil {
		t.embedder, t.textVersion = identity, refs.EmbeddedTextVersion
	}
}

func (t *SearchTrace) noteMeaningTimeout() {
	if t != nil {
		t.fallback, t.embedder, t.textVersion = SearchFallbackMeaningTimeout, "", 0
	}
}

func (t *SearchTrace) noteDegraded(reason, cause string) {
	if t == nil {
		return
	}
	if reason == t.noted && t.notedCause != "" &&
		slices.Index(SearchRecordDegradedCauses, t.notedCause) <= slices.Index(SearchRecordDegradedCauses, cause) {
		return
	}
	t.noted, t.notedCause = reason, cause
}

func (t *SearchTrace) degradedCauseOf(reason string) string {
	switch {
	case reason == t.noted:
		return t.notedCause
	case reason != contracts.SearchDegradedEmbedderUnavailable:
		return ""
	case t.fallback == SearchFallbackNoEmbedder || t.fallback == SearchFallbackEmbedTimeout ||
		t.fallback == SearchFallbackEmbedCancelled || t.fallback == SearchFallbackEmbedFailed:
		return t.fallback
	default:
		return SearchCauseSlotsBusy
	}
}

func (t *SearchTrace) settle(ctx context.Context, response displaymodel.SearchResponse, err error) {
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
	if t.fallback == SearchFallbackEmbedCancelled && t.ownLine {
		accesslog.NoteSearchDegraded(ctx, contracts.SearchDegradedEmbedderUnavailable, t.fallback)
	}
}

func (t *SearchTrace) fail(ctx context.Context, err error) {
	if t != nil {
		t.status = searchOutcome(ctx, err)
	}
}

func searchOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return core.SearchOutcomeOK
	case errors.Is(err, ErrSearchDeadlinePassed), errors.Is(SearchFailed(ctx, err), ErrSearchTimedOut):
		return core.SearchOutcomeTimedOut
	case ctx.Err() != nil:
		return core.SearchOutcomeCanceled
	default:
		return core.SearchOutcomeFailed
	}
}

func searchFallbackReason(search, bounded context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case search.Err() != nil:
		return SearchFallbackEmbedCancelled
	case bounded.Err() != nil:
		return SearchFallbackEmbedTimeout
	default:
		return SearchFallbackEmbedFailed
	}
}

func searchKeywordFallbackOutcome(search, bounded context.Context, err error) string {
	switch {
	case err == nil:
		return core.SearchOutcomeOK
	case search.Err() != nil:
		return core.SearchOutcomeCanceled
	case bounded.Err() != nil || SearchStatementEnded(err):
		return core.SearchOutcomeTimedOut
	default:
		return core.SearchOutcomeFailed
	}
}

const searchRecordInsert = `
	insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, filters,
		keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids,
		fallback_reason, embedder, text_version, steps, total_us, embed_us, status, http_status, pipeline_version,
		words_cut, degraded, degraded_cause, acting_session)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, $13, $14, $15::text[], $16::text[],
		$17, $18, $19, $20::jsonb, $21, $22, $23, $24, $25, $26, $27, $28, nullif($29, ''))`

func (s *Server) StoreSearchRecord(ctx context.Context, trace *SearchTrace) {
	if !trace.origin.Valid() {
		if trace.Record != nil {
			trace.Record.Release()
		}
		return
	}
	if trace.degraded != "" && trace.status == core.SearchOutcomeOK && !trace.vectorArms {
		s.SearchDegraded.Inc(SearchDegradedLabels(trace.degraded, trace.degradedCause)...)
	}
	record, admitted := trace.Record, trace.Record != nil
	if !admitted {
		record, admitted = s.Detached.Reserve()
	}
	if !admitted {
		s.SearchRecordFailures.Inc()
		slog.Warn(searchRecordFailureMessage, "search", trace.id, "source", trace.origin.Source(), "error", core.ErrShuttingDown)
		return
	}
	storing := poolguard.ForConcurrentWorker(core.DetachedFrom(asof.WithoutCut(ctx)))
	pipeline := s.SearchPipeline
	core.GoReserved(ctx, record, func() {
		ctx, cancel := context.WithTimeout(storing, SearchRecordStoreTimeout)
		defer cancel()
		if err := s.insertSearchRecord(ctx, trace, pipeline); err != nil {
			s.SearchRecordFailures.Inc()
			slog.Warn(searchRecordFailureMessage, "search", trace.id, "source", trace.origin.Source(), "error", err)
		}
	})
}

func (s *Server) insertSearchRecord(ctx context.Context, trace *SearchTrace, pipeline string) error {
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
	return s.ExecRecord(ctx, searchRecordInsert,
		trace.id, trace.Started, origin.Source(), origin.CallerKind(), origin.CallerID(), origin.Client(),
		trace.words, string(filters), trace.keywordsOnly, trace.limit, trace.offset, trace.total, trace.broadened,
		trace.Shape, trace.resultKinds, trace.resultIDs, fallback, embedder, textVersion, string(steps), trace.TotalUS,
		trace.embedUS, trace.status, trace.HttpStatus, pipeline, trace.wordsCut, degraded, degradedCause,
		origin.ActingSession())
}
