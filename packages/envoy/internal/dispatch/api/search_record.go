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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

// The search record: one row of search_records for each search runSearch handles,
// so a reader can tell, for 90 days, what each search asked, where it came from (its source, its
// caller and its client), why its meaning half fell back to keywords, which vector set answered
// it, how long each of its steps took and what it answered, rank by rank. The request log holds
// none of that: it keeps no query text (accesslog's package comment).
//
// A search's trace is made where the search enters: by the route handler that serves it, at its
// first statement, so its id is made before the search runs and its time counts the handler's
// whole work (searchRouteRecord); or by runSearch itself where no route made one, as for the
// answerer's searches (goingSearch). The trace rides on the search's context, and runSearch, the
// statements it runs and the reads the route makes after it add to it what they did. The record
// is stored once the search is over, on the server's background work (storeSearchRecord): a route
// search's once its handler has written its answer, with the status it wrote, and an answerer
// search's when runSearch returns.

// The steps a search's record lists, each one that ran, in the order it began, with its time and
// its outcome (searchStep). No two overlap but the query's embedding, which a search of the present
// makes beside its BM25 read (runSearch); embed_wait is the part of it the search waited for once
// its read, and the capped count after it, had answered. So every step but the embedding together
// take at most the search's total time.
const (
	// searchStepIndexes records a present search that read around missing search indexes.
	searchStepIndexes = "search_indexes"
	// searchStepKeys is the read of the issues the query names by key (searchOwnIssueKeys).
	searchStepKeys = "keys"
	// searchStepNumnode is the check that the query holds a lexeme, for a query naming no key.
	searchStepNumnode = "numnode"
	// searchStepMeaningSlot is an interactive search's wait for a meaning slot, listed only where
	// every slot was held when it came (meaningSlots.waitInteractive): ok where a slot came free
	// within its wait (meaningSlotWaitBound), timed_out where none did and the search ran its
	// keyword statement alone (runKeywordBusy), canceled where its own context ended first.
	searchStepMeaningSlot = "meaning_slot"
	// searchStepEmbed is the query's embedding (embedQuery), for a full search with an embedder.
	// A search of the present makes it beside its BM25 read (queryEmbedding), and the step stands
	// where the embedding began, before the read's.
	searchStepEmbed = "embed"
	// searchStepEmbedWait is how long a search of the present waited, once its BM25 read and the
	// capped count after it (countBM25) had answered, for the embedding it made beside them
	// (queryEmbedding.collect): zero where the embedding had already answered. It ends timed_out
	// where the search ended the embedding to keep its page statement's share of the bound
	// (searchEmbedWaitReserve), and the search then answers by keywords from its read.
	searchStepEmbedWait = "embed_wait"
	// searchStepBM25Read is the candidate scoring read before the page statement, which names the
	// path the read took (searchStep.Path).
	searchStepBM25Read = "bm25_read"
	// searchStepStatement is the keyword or meaning statement over the query as typed.
	searchStepStatement = "statement"
	// searchStepKeywordFallback is the one keyword read, under the budget searchBounds gives it, a
	// meaning statement its bound ended falls back to (runMeaningSearchWithFallback): a step of its
	// own after that statement's, which ends timed_out, with the read's own outcome
	// (searchKeywordFallbackOutcome) whatever it found. On a server that hedges
	// (runHedgedMeaningSearch) it is the read the hedge started, from the meaning statement's end.
	searchStepKeywordFallback = "keyword_fallback"
	// searchStepPostMarks is the read of the edit and delete marks of the page's posts
	// (stampSearchPostMarks).
	searchStepPostMarks = "post_marks"
	// searchStepAsksAtCut is what a route search at a cut leaves out of its ask hits
	// (searchAsksAtTheCut), and searchStepDisplay the reads a route search makes for its reader
	// once runSearch answered: the display trees, the ask states, the authors and the trees'
	// resolution (searchAnswer).
	searchStepAsksAtCut = "asks_at_cut"
	searchStepDisplay   = "display"
)

// The usual outcomes of a step and the statuses of a search: ok; failed; timed_out, a statement
// its bound ended (errSearchTimedOut) or an embedding its own bound ended; and canceled, the
// search's own context ended. The search_indexes step also records indexes_building.
const (
	searchOutcomeOK       = "ok"
	searchOutcomeFailed   = "failed"
	searchOutcomeTimedOut = "timed_out"
	searchOutcomeCanceled = "canceled"
)

// SearchRecordStatuses are the statuses the search writer records.
var SearchRecordStatuses = []string{searchOutcomeOK, searchOutcomeFailed, searchOutcomeTimedOut, searchOutcomeCanceled}

// The reasons a full search's meaning half fell back to keywords, which its record holds whatever
// the search's status: no embedder configured; the query's embedding ended by its own bound
// (searchEmbedTimeout), or by the search's bound less what it keeps for the page statement
// (searchEmbedWaitReserve, queryEmbedding.collect); the search's own context ending while it
// embedded (a person typing on, a client gone, an answer run's deadline); every other failure of
// the embedding (an embedder error, a wrong number of vectors), the three of searchFallbackReason;
// and the meaning statement ended by
// its bound, after which the one keyword read ran (runMeaningSearchWithFallback), whether it found
// hits, answered with degraded meaning_timeout, or found none, answered 503 SEARCH_TIMEOUT. That
// last is the answer's own word for it (contracts.SearchDegradedMeaningTimeout), so the record and
// the answer name it alike. An interactive search that found no meaning slot free within its wait
// answers by keywords too (runKeywordBusy), and its record holds no reason: search_records checks
// this column against these five, and the record names that fallback by its shape alone
// (searchShapeKeywordBusy) and its timed_out meaning_slot step.
const (
	searchFallbackNoEmbedder     = "no_embedder"
	searchFallbackEmbedTimeout   = "embed_timeout"
	searchFallbackEmbedCancelled = "embed_cancelled"
	searchFallbackEmbedFailed    = "embed_failed"
	searchFallbackMeaningTimeout = contracts.SearchDegradedMeaningTimeout
)

// SearchRecordFallbackReasons are the reasons the search writer records for a keyword fallback.
var SearchRecordFallbackReasons = []string{
	searchFallbackNoEmbedder, searchFallbackEmbedTimeout, searchFallbackEmbedCancelled, searchFallbackEmbedFailed, searchFallbackMeaningTimeout,
}

// The causes a degraded answer's reason takes, which its record, its request line and
// searchDegradedMetric name beside the reason (settle). Beside meaning_partial, where the meaning
// half left a slice out or answered a filtered document or comment slice from a short walk: the
// slice's graph is not built, valid and ready (graph_missing); it is, but this server's start has
// not recorded it warm (graph_cold); the reach read failed (reach_failed); a rebuild's swap held the
// graph (graph_held); or the filtered walk came back short with no count to prove it complete
// (filter_budget). Beside embedder_unavailable: no meaning slot came free (slots_busy, the
// keyword-busy shape), or no query embedding came back, an embedder configured or not (embed_failed,
// the keyword-degraded shape). The other reasons take none.
const (
	searchCauseGraphMissing = "graph_missing"
	searchCauseGraphCold    = "graph_cold"
	searchCauseReachFailed  = "reach_failed"
	searchCauseGraphHeld    = "graph_held"
	searchCauseFilterBudget = "filter_budget"
	searchCauseSlotsBusy    = "slots_busy"
	searchCauseEmbedFailed  = "embed_failed"
)

// SearchRecordDegradedReasons are the reasons the search writer records for a degraded answer: the
// values of the answer's degraded member.
var SearchRecordDegradedReasons = []string{
	contracts.SearchDegradedEmbedderUnavailable, contracts.SearchDegradedMeaningTimeout,
	contracts.SearchDegradedIndexesBuilding, contracts.SearchDegradedMeaningPartial,
}

// SearchRecordDegradedCauses are the causes the search writer records beside a reason, in their
// order: of the causes a search notes for one reason (noteDegraded), the record, the line and the
// counter name the first.
var SearchRecordDegradedCauses = []string{
	searchCauseGraphMissing, searchCauseGraphCold, searchCauseReachFailed, searchCauseGraphHeld, searchCauseFilterBudget,
	searchCauseSlotsBusy, searchCauseEmbedFailed,
}

// searchRecordProjectKeys is how many of the projects a search names its record keeps, beside the
// number it names (searchRecordFilters): GET /api/v2/search-results takes any number of project
// keys, and with 32 the worst row passes the 9,000 bytes a record may take, where 10 keep it under
// (TestTheWorstSearchRecordRowFitsNineThousandBytes).
const searchRecordProjectKeys = 10

// searchRecordStoreTimeout bounds the store of one record, which runs detached from the search
// and so from every cancellation that would otherwise end it. It is one insert of one row, so the
// bound is generous, as storeTreesTimeout is, and it is bounded at all because shutdown waits
// for it (server.detached).
const searchRecordStoreTimeout = 30 * time.Second

// searchRecordFailuresMetric counts the records that could not be stored. It carries no label,
// since whoever reaches the port reads /metrics, and the WARN line beside each names the record.
const searchRecordFailuresMetric = "envoy_dispatch_search_record_failures_total"

// searchRecordFailureMessage is the WARN line each record that could not be stored logs.
const searchRecordFailureMessage = "dispatch: a search's record could not be stored; the search answered as it would have"

// searchDegradedMetric counts the answers runSearch marked degraded, by the reason the answer names
// and its cause, "" for a reason that takes none (storeSearchRecord). Both labels are words of
// SearchRecordDegradedReasons and SearchRecordDegradedCauses, so no series names what a caller wrote.
const searchDegradedMetric = "envoy_dispatch_search_degraded_total"

// registerSearchRecordFailures adds the failure counter to registry and answers it, nil for a nil
// registry, as registerUnguardedReplacements does: nil counts nothing (metrics.Counter.Add).
func registerSearchRecordFailures(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(searchRecordFailuresMetric,
		"Search records that could not be stored; each search still answered as it would have")
}

// registerSearchDegraded adds the degraded counter to registry and answers it, nil for a nil
// registry. Each pair a search can name starts at 0 (metrics.Counter.Declare), so a reader of a
// series' rise over a run counts that pair's first answer too.
func registerSearchDegraded(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(searchDegradedMetric, "Search answers marked degraded, by the reason the answer names and its cause")
	for _, mark := range [][2]string{
		{contracts.SearchDegradedEmbedderUnavailable, searchCauseSlotsBusy},
		{contracts.SearchDegradedEmbedderUnavailable, searchCauseEmbedFailed},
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

// searchDegradedLabels are the labels of searchDegradedMetric's series of reason and cause.
func searchDegradedLabels(reason, cause string) [][2]string {
	return [][2]string{{"reason", reason}, {"cause", cause}}
}

// searchRecordWriteNote is the WriteNote of the search routes: GET /api/v1/search, GET
// /api/v1/search/results, and GET /api/v2/search-results, which takes the latter's class
// (declaredRead). They stay reads (readWritesNothing), so a read-only token still searches, and
// the record's insert is one of the writes a read may make (readWritesNothing's list).
const searchRecordWriteNote = "Writes nothing itself. Each search the route serves stores its record, one insert into search_records, on the server's own context once the handler has written its answer (storeSearchRecord), whatever the credential, a read-only token's included. The record changes nothing the route answers."

// errSearchWithoutOrigin is runSearch's refusal of the zero searchorigin.Origin, which names no
// source (searchorigin.Origin), so a search that ran under it would store a record of nobody's
// search. It is refused before any statement, and stores no record.
var errSearchWithoutOrigin = errors.New("dispatch search: the search names no origin (searchorigin.Origin's zero value), so it runs nothing and stores no record")

// searchStep is one step of a search as its record lists it: its name (searchStepKeys and the
// rest), how long it took in microseconds, its outcome (searchOutcomeOK and the rest), and for the
// bm25_read step the path its read took.
type searchStep struct {
	Name    string `json:"name"`
	US      int64  `json:"us"`
	Outcome string `json:"outcome"`
	// Path is the path the bm25_read step's read took, wide or narrow (searchBM25Path.String),
	// which says which index each kind's candidates came from and how they were scored
	// (searchBM25PathFor). Every other step, a read that failed before it chose its path, and every
	// step of a record an older build stored leave it out.
	Path string `json:"path,omitempty"`
}

// searchRecordFilters is what a search narrowed by, as its record's filters hold it, each left
// out where the search named none: the projects, the first searchRecordProjectKeys of those it
// named in the order it named them after repeats were dropped (searchParametersV2), with the
// number it named; the project a bare issue number is read in; the issue status; the author; the
// window, since and until in RFC 3339 UTC; the kinds it ranks where it named any; and the cut of
// a search at a past time.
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

// searchRecordFiltersOf is the filters parameters narrow by, as a record holds them.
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

// searchTrace is one search's record as the search builds it: its id and its start, made where
// the search entered; what runSearch took (take: the origin, the words, the filters and the
// page); what each part of the search added (the steps, the shape, the fallback reason, the vector
// set, the degraded mark's cause, the results); and how it ended. One goroutine builds it - the
// route's handler, or the answer run that called runSearch - and the store reads it only once that
// goroutine is done with it, so it holds no lock.
type searchTrace struct {
	id      string
	started time.Time
	// origin is where the search came from, which runSearch takes only once it has refused the
	// zero Origin, before its first statement, so a valid one says runSearch took the search. A
	// trace runSearch did not take - a request refused before it, a zero origin - keeps the zero
	// Origin and stores nothing (storeSearchRecord).
	origin searchorigin.Origin
	words  string
	// wordsCut says the record keeps only the first contracts.SearchQueryMax units of the words
	// (searchRecordWords).
	wordsCut     bool
	filters      searchRecordFilters
	keywordsOnly bool
	limit        int
	offset       int
	steps        []searchStep
	// statement is the statement step runSearch holds open while a statement runs
	// (startStatement), the zero clock where none is open.
	statement searchStepClock
	shape     string
	fallback  string
	// noted and notedCause are the reason and cause the search noted while it ran (noteDegraded).
	// degraded and degradedCause are the mark settle took from the answer runSearch gave, which the
	// record stores: "" for an answer not marked, and for a reason that takes no cause.
	noted, notedCause       string
	degraded, degradedCause string
	// ownLine says the search's request line is its own (searchParameters.logKey): an answer run's
	// search runs on the asking request's context, whose line names nothing of it (noteShape).
	ownLine bool
	// embedder and textVersion are the vector set a meaning statement read, empty and 0 for a
	// search that ran none, and for one whose meaning statement its bound ended, after which its
	// one keyword read ran (noteMeaningTimeout).
	embedder    string
	textVersion int
	embedUS     *int64
	// resultKinds and resultIDs are each result the search answered, its kind and its id in rank
	// order, the two arrays the record stores; with total and broadened they are what the search
	// answered, and stay empty where it failed. The two are never nil, a failed search's included
	// (newSearchTrace): pgx sends a nil slice as NULL, which their not-null columns refuse.
	// broadened is the answer's query.broadened: whether its bm25 read read the query's words
	// again with no condition, since no item met its conditions (readBM25).
	resultKinds []string
	resultIDs   []string
	total       *int
	broadened   bool
	status      string
	totalUS     int64
	// httpStatus is the status a route's handler wrote (searchRouteRecord.finish), nil for an
	// answerer search.
	httpStatus *int
}

// newSearchTrace is the trace of a search entering now, under an id of its own, with no result
// (searchTrace.resultKinds).
func newSearchTrace() *searchTrace {
	return &searchTrace{id: uuid.NewString(), started: time.Now(), steps: make([]searchStep, 0, 9),
		resultKinds: []string{}, resultIDs: []string{}}
}

// searchTraceKey carries a search's trace on its context.
type searchTraceKey struct{}

// withSearchTrace is ctx carrying trace, which runSearch and the steps it runs add to.
func withSearchTrace(ctx context.Context, trace *searchTrace) context.Context {
	return context.WithValue(ctx, searchTraceKey{}, trace)
}

// searchTraceOf is the trace ctx carries, nil where it carries none: every method of a trace
// takes a nil one and records nothing, so a statement search shares with another caller (the
// related-item check's embedding, embedQuery) records only for a search.
func searchTraceOf(ctx context.Context) *searchTrace {
	trace, _ := ctx.Value(searchTraceKey{}).(*searchTrace)
	return trace
}

// recordID is the id of the search's record, which its answer carries as search_id; empty for no
// trace.
func (t *searchTrace) recordID() string {
	if t == nil {
		return ""
	}
	return t.id
}

// take records that runSearch took the search, from origin, with parameters' words, filters and
// page, the words as a record keeps them (searchRecordWords). The filters need no replacement of
// the bytes a text column refuses: the record stores them as JSON, json.Marshal makes bytes that
// are not UTF-8 U+FFFD itself, and each filter's text is a value the search's own parsing has held
// to a pattern or a set of values (a project key, an issue status, an actor id).
func (t *searchTrace) take(origin searchorigin.Origin, parameters searchParameters) {
	if t == nil {
		return
	}
	t.origin = origin
	t.words, t.wordsCut = searchRecordWords(parameters.text)
	t.filters = searchRecordFiltersOf(parameters)
	t.keywordsOnly, t.limit, t.offset = parameters.keywordsOnly, parameters.limit, parameters.offset
	t.ownLine = parameters.logKey != ""
}

// searchRecordWords is a search's words as its record keeps them, and whether it cut them.
//
// The words are text a caller wrote, which may hold bytes that are not UTF-8 (Latin-1's é, 0xE9)
// or U+0000, and the record's text column refuses both, failing its whole insert. A route's words
// never do, since the API's input layer refuses such a query parameter, 400 INVALID_UTF8 or its
// U+0000 refusal, before the handler runs (storable_text.go), but the answerer's words reach
// runSearch through no such layer (goingSearch). So the record keeps the words as text a column
// stores (text.StorableReplacement: each run of bytes that are not UTF-8, and each U+0000,
// replaced by U+FFFD), as the origin keeps its caller id and client (searchorigin), and such a
// search, whatever it answers, stores its record.
//
// It keeps the first contracts.SearchQueryMax UTF-16 units of them, whole characters alone
// (text.HeadUnits16), and answers true where that left some out. A route's words are never
// longer, since the route refuses longer ones, but an answerer search's can be: a question holds
// up to contracts.GoingWordsMax units, and the model's later queries have no bound. The cut keeps
// every record within its 9,000 bytes (TestTheWorstSearchRecordRowFitsNineThousandBytes) and
// changes nothing the search ran or answered.
//
// The words are kept with line feeds alone (pmdoc.LineFeeds), as every text a write stores is,
// before they are cut, so the cut counts the text the record keeps.
func searchRecordWords(written string) (words string, cut bool) {
	return text.HeadUnits16(pmdoc.LineFeeds(text.StorableReplacement(written)), contracts.SearchQueryMax)
}

// searchStepClock times one step of a search from its start (searchTrace.start) to its end.
type searchStepClock struct {
	trace   *searchTrace
	name    string
	started time.Time
}

// start starts the step name now.
func (t *searchTrace) start(name string) searchStepClock {
	return searchStepClock{trace: t, name: name, started: time.Now()}
}

// end records the step as ended now with outcome, and answers how long it took in microseconds.
func (c searchStepClock) end(outcome string) int64 {
	us := time.Since(c.started).Microseconds()
	if c.trace != nil {
		c.trace.steps = append(c.trace.steps, searchStep{Name: c.name, US: us, Outcome: outcome})
	}
	return us
}

// endWith records the step as ended now with the outcome of err on ctx (searchOutcome).
func (c searchStepClock) endWith(ctx context.Context, err error) {
	c.end(searchOutcome(ctx, err))
}

// startStatement starts the statement step name now and holds it open on the trace until
// endStatement ends it, or handOffStatement first where the meaning run's keyword fallback takes
// over from the statement (runMeaningSearchWithFallback).
func (t *searchTrace) startStatement(name string) {
	if t != nil {
		t.statement = t.start(name)
	}
}

// startBM25 starts the candidate read inside the open statement step. The statement step keeps
// the work before and after the read, and finishBM25 takes the read's own time out of it.
func (t *searchTrace) startBM25() searchStepClock {
	if t == nil || t.statement.trace == nil {
		return searchStepClock{}
	}
	return t.start(searchStepBM25Read)
}

// finishBM25 records the candidate read, with path, the name of the path it took
// (searchBM25Read.path), on its step. Where the read answered, it moves the statement's start
// later by the read's recorded time, so the statement step is its whole time less the read's and
// the two steps add up to the time the statement step spanned. Where the read failed, the page
// statement never runs, and the statement step is dropped.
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

// outsideStatement moves the open statement step's start later by us, so a step that ran inside it
// (the BM25 read, the wait for the embedding made beside it) is not counted as the statement's own
// time, and the steps add up to the time the statement step spanned.
func (t *searchTrace) outsideStatement(us int64) {
	if t != nil && t.statement.trace != nil {
		t.statement.started = t.statement.started.Add(time.Duration(us) * time.Microsecond)
	}
}

// endStatement ends the open statement step now with the outcome of err on ctx, and records
// nothing where no statement step is open, as after handOffStatement.
func (t *searchTrace) endStatement(ctx context.Context, err error) {
	if t != nil && t.statement.trace != nil {
		t.statement.endWith(ctx, err)
		t.statement = searchStepClock{}
	}
}

// handOffStatement ends the open statement step now with outcome, and starts next now in its
// place, answering next's clock for the caller to end; the statement step is then closed, so the
// endStatement that runSearch makes once the run returns adds no second step.
func (t *searchTrace) handOffStatement(outcome, next string) searchStepClock {
	if t != nil && t.statement.trace != nil {
		t.statement.end(outcome)
		t.statement = searchStepClock{}
	}
	return t.start(next)
}

// endEmbedding records the query's embedding, which embedQuery timed, as ended now: its step,
// with the outcome reason names (none for an embedding that answered), and the embedding as one
// the search waited for (noteEmbedding).
func (c searchStepClock) endEmbedding(reason string) {
	c.trace.noteEmbedding(c.end(embeddingOutcome(reason)), reason)
}

// noteEmbedding records an embedding the search waited for: its time us as the record's embed_us,
// and reason as the search's fallback reason.
func (t *searchTrace) noteEmbedding(us int64, reason string) {
	if t != nil {
		t.embedUS, t.fallback = &us, reason
	}
}

// embeddingOutcome is the outcome of an embedding's step whose fallback reason is reason
// (searchFallbackReason): ok for none.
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

// reserveEmbedding holds the embedding's step's place, now, for an embedding made on a goroutine
// of its own (queryEmbedding), which builds nothing of the trace; fillEmbedding writes the step
// there once the search's own goroutine collects the embedding. It answers the place, -1 with no
// trace.
func (t *searchTrace) reserveEmbedding() int {
	if t == nil {
		return -1
	}
	t.steps = append(t.steps, searchStep{Name: searchStepEmbed})
	return len(t.steps) - 1
}

// fillEmbedding writes the step of the embedding reserveEmbedding placed at at, with the outcome
// reason names and its time us. Only an embedding the search collected is one it waited for
// (noteEmbedding); one it ended without collecting, as where its read failed or ran out of time,
// is a step and nothing else of the record.
func (t *searchTrace) fillEmbedding(at int, us int64, reason string) {
	if t == nil || at < 0 {
		return
	}
	t.steps[at] = searchStep{Name: searchStepEmbed, US: us, Outcome: embeddingOutcome(reason)}
}

// noteShape records the shape of the statement the search chose (noteShape's), the last one
// noted.
func (t *searchTrace) noteShape(shape string) {
	if t != nil {
		t.shape = shape
	}
}

// noteNoEmbedder records that a full search ran with no embedder configured.
func (t *searchTrace) noteNoEmbedder() {
	if t != nil {
		t.fallback = searchFallbackNoEmbedder
	}
}

// noteVectorSet records the vector set the meaning statement reads: the embedder's identity and
// the version of the text it embedded (refs.EmbeddedTextVersion).
func (t *searchTrace) noteVectorSet(identity string) {
	if t != nil {
		t.embedder, t.textVersion = identity, refs.EmbeddedTextVersion
	}
}

// noteMeaningTimeout records that the meaning statement's bound ended it and the one keyword read
// after it ran (runMeaningSearchWithFallback, or beside it, runHedgedMeaningSearch), whatever that
// read found: the search fell back to keywords, for searchFallbackMeaningTimeout, and names no
// vector set, since no vector answered it.
func (t *searchTrace) noteMeaningTimeout() {
	if t != nil {
		t.fallback, t.embedder, t.textVersion = searchFallbackMeaningTimeout, "", 0
	}
}

// noteDegraded notes that the search's answer is degraded for reason, with cause, one of
// SearchRecordDegradedCauses; the search still marks its answer itself, and settle keeps the cause
// only where the answer's degraded is reason. Of two causes noted for one reason it keeps the one
// SearchRecordDegradedCauses names first, whatever order the search noted them in, so a search
// whose slices were left out for several causes names one. A note of another reason replaces the
// earlier note.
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

// degradedCauseOf is the cause of an answer marked reason: the cause the search noted for reason;
// for embedder_unavailable, which the keyword runs mark with no note (runKeywordFallback,
// runMeaningSearch), the one the shape tells; and "" for any other.
func (t *searchTrace) degradedCauseOf(reason string) string {
	switch {
	case reason == t.noted:
		return t.notedCause
	case reason != contracts.SearchDegradedEmbedderUnavailable:
		return ""
	case t.shape == searchShapeKeywordBusy:
		return searchCauseSlotsBusy
	case t.shape == searchShapeKeywordDegraded:
		return searchCauseEmbedFailed
	}
	return ""
}

// settle records how runSearch ended on ctx: its status, and where it answered, each result's
// kind and id, the total, whether it broadened, and the answer's degraded mark with its cause
// (degradedCauseOf), which it also names on the search's own request line. runSearch defers it, so
// it reads the answer as runSearch gives it, with the indexes_building mark runSearch adds last.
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
}

// fail records that the search failed with err on ctx after runSearch answered: a route's read of
// what it shows its reader (searchAnswer). The record keeps what runSearch answered.
func (t *searchTrace) fail(ctx context.Context, err error) {
	if t != nil {
		t.status = searchOutcome(ctx, err)
	}
}

// searchOutcome is the outcome of a search, or of one step of it, that answered err on ctx, its
// own context: ok for none; timed_out for a statement its bound ended (errSearchTimedOut, which
// searchFailed wraps only while ctx is live); canceled once ctx has ended, by its client or by an
// answer run's deadline; and failed for every other error.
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

// searchFallbackReason is why a query's embedding failed, read from the contexts and not from the
// error's text: search is the search's own context and bounded the one embedQuery bounded by
// searchEmbedTimeout, made from it. An embedding that answered (err nil) is no fallback, and
// answers "". Otherwise: embed_cancelled where the search's own context has ended - its client
// went away, or an answer run's deadline passed, which also ends bounded, and first - since that
// search was abandoned rather than failed; else embed_timeout where bounded has ended, which with
// search live is its own bound; else embed_failed, an embedder's error or a wrong number of
// vectors.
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

// searchKeywordFallbackOutcome is the outcome of the keyword read a meaning statement its bound
// ended falls back to (runMeaningSearchWithFallback), read from the contexts beside the error as
// searchFallbackReason reads an embedding's: search is the search's own context and bounded the
// read's, bounded by searchTimeoutFallbackBudget and made from it. A read that answered is ok,
// whatever it found; one that met the search's own context ended - its client went away, or an
// answer run's deadline passed, which also ends bounded, and first - is canceled; one its own
// bound ended is timed_out, whether bounded's deadline ended it, which pgx answers with the
// context's error, or the statement_timeout of the same span its transaction set, which Postgres
// answers with SQLSTATE 57014 (searchStatementEnded); and any other error is failed.
// searchOutcome cannot tell the first of those from a failure, since it reads the search's own
// context alone, which is live while the read's bound ends.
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

// searchRecordInsert stores one record, its results among its columns, in one statement. The
// results are two parallel arrays, each result's kind and id in rank order, which keeps the worst
// row under 9,000 bytes (TestTheWorstSearchRecordRowFitsNineThousandBytes).
const searchRecordInsert = `
	insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, filters,
		keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids,
		fallback_reason, embedder, text_version, steps, total_us, embed_us, status, http_status, pipeline_version,
		words_cut, degraded, degraded_cause)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, $13, $14, $15::text[], $16::text[],
		$17, $18, $19, $20::jsonb, $21, $22, $23, $24, $25, $26, $27, $28)`

// storeSearchRecord stores trace's record, once the search is over and nothing adds to the trace,
// with the server's pipeline version (searchPipelineVersion). A trace runSearch did not take, whose
// origin is still the zero one (searchTrace.origin), stores nothing. A record that cannot be stored
// is counted (searchRecordFailuresMetric) and logged, and changes nothing the search answered.
// A degraded answer is counted (searchDegradedMetric) here, whether or not its record can then be
// stored.
//
// The store is never the search's own work: it is a goroutine of the server's background work
// (detached.Go), which shutdown waits for, so the caller does not wait for it and a
// route's answer is not held for an insert. It runs on ctx detached from its cancellation and its
// access-log line (detachedFrom), so a search whose client went away still stores its record, and
// from its cut (asof.WithoutCut), so a search at a past time stores its record now: the store
// refuses every write under a cut (asof.Bind). It is bounded by searchRecordStoreTimeout, which is
// what bounds it once cancellation no longer does.
//
// The hold mark is the goroutine's own (poolguard.ForConcurrentWorker), as every other detached run of
// this server takes one: the caller's mark may still be in use when the store starts - a route's
// keyed or traced layers, an answer run's next search - and the pool refuses a second connection
// under a mark that already holds one (poolguard.ErrNestedAcquire). It does not ask
// poolguard.HoldsPooledConnection first, as the display trees' store does (displayTreeReader.storeOf):
// that store skips optional work, and a record is no optional work, each search storing exactly
// one. Nor does the fresh mark risk the deadlock that rule guards: the caller never waits for this
// goroutine, so a connection the caller holds is given back whatever the store waits on, and every
// caller is past its last statement when it stores (runSearch has returned, or the handler has
// written its answer).
func (s *server) storeSearchRecord(ctx context.Context, trace *searchTrace) {
	if !trace.origin.Valid() {
		return
	}
	if trace.degraded != "" {
		s.searchDegraded.Inc(searchDegradedLabels(trace.degraded, trace.degradedCause)...)
	}
	storing := poolguard.ForConcurrentWorker(detachedFrom(asof.WithoutCut(ctx)))
	pipeline := s.searchPipeline
	s.detached.Go(func() {
		ctx, cancel := context.WithTimeout(storing, searchRecordStoreTimeout)
		defer cancel()
		if err := s.insertSearchRecord(ctx, trace, pipeline); err != nil {
			s.searchRecordFailures.Inc()
			// The record's id, its source and the error: the words, the caller and the client are
			// what a server log must not hold (the request log keeps no query text, accesslog).
			slog.Warn(searchRecordFailureMessage, "search", trace.id, "source", trace.origin.Source(), "error", err)
		}
	})
}

// insertSearchRecord writes trace's record in one statement on ctx.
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

// searchRouteRecord is the record of one search a route serves, from its handler's entry: the
// trace, made there so the record's id exists before the search runs and its time is the
// handler's whole work, and the writer that keeps the status the handler wrote. The handler takes
// writer and request in place of its own and calls finish once it has written its answer
// (deferred).
type searchRouteRecord struct {
	server  *server
	trace   *searchTrace
	writer  searchStatusWriter
	request *http.Request
}

// startSearchRecord starts the record of the search a route serves on w and r: its trace, carried
// on the request's context so runSearch adds to it rather than making its own.
func (s *server) startSearchRecord(w http.ResponseWriter, r *http.Request) *searchRouteRecord {
	trace := newSearchTrace()
	return &searchRouteRecord{server: s, trace: trace, writer: searchStatusWriter{ResponseWriter: w},
		request: r.WithContext(withSearchTrace(r.Context(), trace))}
}

// finish stores the record of a search the handler has answered, with the handler's whole time
// and the status it wrote: 200 for a handler that wrote a body and no status, and
// accesslog.StatusClientClosed where the request's line names it, which is where the handler's
// failure was the client's own close (accesslog.MarkedClosedByClient, which reads the mark
// writeHandlerError sets through accesslog.ClosedByClient), so the record and the line name one
// status. A request refused before runSearch took it (a 400 of its parameters, 409
// AS_OF_SEARCH_NOT_FILLED at a cut, a zero origin) stores nothing (storeSearchRecord).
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

// searchStatusWriter is a route search's writer: the handler's own, keeping the first status the
// handler wrote through WriteHeader, which the search's record names. A body written with no
// status is a 200, as net/http answers it, so the writer keeps no status for it and finish reads
// the status of 0 as 200; its Write is the embedded writer's own. It unwraps to the writer it
// wraps, so accesslog.MarkClosedByClient and http.ResponseController still reach the layers below
// it.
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

// Unwrap is the writer this one wraps (http.ResponseController's convention).
func (w *searchStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// searchRouteOf is the search route (*server).search serves r on: GET /api/v1/search/results by
// its path, and GET /api/v1/search for every other, as the two route files mount one handler.
func searchRouteOf(r *http.Request) searchorigin.Route {
	if r.URL.Path == searchorigin.V1SearchResults.String() {
		return searchorigin.V1SearchResults
	}
	return searchorigin.V1Search
}
