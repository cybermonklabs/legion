package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The request-line reading of INFRA-7302's cb-degraded: each row of
// TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter, and the filtered budget's omitted and
// admission-refused cases, made once through the route handler of GET /api/v1/search, so the
// access-log line the route writes is read beside the search's record from
// /api/v2/search-records and the degraded counter. It is a measurement, not a test of the head:
// each row prints one INFRA7302_REQUEST_LINE line, and the row fails where its line, its record
// and its answer disagree.

const infra7302RequestLineTest = "TestInfra7302RequestLines"

func init() {
	walkTwinBaseUsers = append(walkTwinBaseUsers, infra7302RequestLineTest)
	filteredBaseUsers = append(filteredBaseUsers, infra7302RequestLineTest)
}

// infra7302CauseKeys are the line keys that carry a reason's cause (accesslog.NoteSearchDegraded):
// search_<reason> for each reason of the spec's marks that has causes.
var infra7302CauseKeys = []string{"search_meaning_partial", "search_embedder_unavailable"}

// infra7302LineRow is one row as the reading posts it.
type infra7302LineRow struct {
	Row            string            `json:"row"`
	Target         string            `json:"target"`
	WantReason     string            `json:"want_reason"`
	WantCause      string            `json:"want_cause"`
	AnswerStatus   int               `json:"answer_status"`
	AnswerDegraded string            `json:"answer_degraded"`
	AnswerResults  int               `json:"answer_results"`
	Line           string            `json:"line"`
	LineStatus     string            `json:"line_status"`
	LineReason     *string           `json:"line_search_degraded"`
	LineCauses     map[string]string `json:"line_causes"`
	RecordStatus   string            `json:"record_status"`
	RecordHTTP     *int              `json:"record_http_status"`
	RecordReason   *string           `json:"record_degraded"`
	RecordCause    *string           `json:"record_degraded_cause"`
	RecordFallback *string           `json:"record_fallback_reason"`
	CounterRises   map[string]int64  `json:"counter_rises"`
	Problems       []string          `json:"problems"`
}

type infra7302LineCase struct {
	name, reason, cause string
	filtered            bool
	cancel              bool
}

func TestInfra7302RequestLines(t *testing.T) {
	out := infra7302Out(t, "request-line")
	var rows [][]string
	for _, row := range []infra7302LineCase{
		{name: "slots busy", reason: "embedder_unavailable", cause: "slots_busy"},
		{name: "embedding fails", reason: "embedder_unavailable", cause: "embed_failed"},
		{name: "embedding timeout", reason: "embedder_unavailable", cause: "embed_timeout"},
		{name: "no embedder", reason: "embedder_unavailable", cause: "no_embedder"},
		{name: "embedding canceled", reason: "embedder_unavailable", cause: "embed_cancelled", cancel: true},
		{name: "meaning timeout", reason: "meaning_timeout"},
		{name: "indexes building", reason: "indexes_building"},
		{name: "missing document graph", reason: "meaning_partial", cause: "graph_missing"},
		{name: "cold document graph", reason: "meaning_partial", cause: "graph_cold"},
		{name: "cold issue share", reason: "meaning_partial", cause: "graph_cold"},
		{name: "reach fails", reason: "meaning_partial", cause: "reach_failed"},
		{name: "held comment graph", reason: "meaning_partial", cause: "graph_held"},
		{name: "filter budget", reason: "meaning_partial", cause: "filter_budget", filtered: true},
		{name: "filter budget, slice omitted with no allowance", reason: "meaning_partial", cause: "filter_budget", filtered: true},
		{name: "filter budget, extended place refused", reason: "meaning_partial", cause: "filter_budget", filtered: true},
		{name: "cold document and held comment", reason: "meaning_partial", cause: "graph_cold"},
		{name: "unmarked"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := infra7302ReadRequestLine(t, row)
			infra7302Post(t, "INFRA7302_REQUEST_LINE", got)
			rows = append(rows, []string{got.Row, got.LineStatus, infra7302Deref(got.LineReason), fmt.Sprint(got.LineCauses),
				infra7302Deref(got.RecordReason), infra7302Deref(got.RecordCause), infra7302Deref(got.RecordFallback), got.RecordStatus,
				infra7302HTTP(got.RecordHTTP), fmt.Sprint(got.CounterRises), infra7302Verdict(got.Problems)})
			for _, problem := range got.Problems {
				t.Error(problem)
			}
		})
	}
	infra7302Report(t, out, "cb-degraded's request lines at the head",
		[]string{"Each row made one search through the route handler of GET /api/v1/search; its access-log line, its record from /api/v2/search-records and the degraded counter's change stand side by side. The full line of each row is in the log's INFRA7302_REQUEST_LINE lines."},
		[]string{"row", "line status", "line search_degraded", "line causes", "record degraded", "record degraded_cause", "record fallback_reason", "record status", "record http_status", "counter rises", "verdict"}, rows)
}

func infra7302Deref(value *string) string {
	if value == nil {
		return "(none)"
	}
	return *value
}

func infra7302HTTP(status *int) string {
	if status == nil {
		return "(none)"
	}
	return fmt.Sprint(*status)
}

func infra7302ReadRequestLine(t *testing.T, row infra7302LineCase) infra7302LineRow {
	t.Helper()
	filled := walkTwinBaseFilled(t)
	if row.filtered {
		filled = filteredBaseFilled(t)
	}
	database := storetest.OpenFilled(t, filled)
	markMeaningVectorGraphsResident(t, database)
	logged, logger := serverLog()
	registry, fake := metrics.New(), clocktest.New(time.Now())
	options := walkTwinServerOptions(t, database, nil)
	if row.filtered {
		options = filteredServerOptions(t, database)
	}
	options.metrics, options.clock, options.logger = registry, fake, logger
	entered := make(chan struct{}, 1)
	switch row.name {
	case "no embedder":
		options.embedder = nil
	case "embedding fails":
		options.embedder = &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){"meridian": embeddingFails}}
	case "embedding timeout", "embedding canceled":
		options.embedder = &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){"meridian": embeddingSignals(entered)}}
	}
	handler, _, _, served := newRegisteredTestServer(t, options)
	served.meaningArmsInline = true
	query := url.Values{"q": {"meridian"}, "limit": {strconv.Itoa(searchMaxLimit)}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	started := func() {
		testwait.UntilBeforeAnswer(t, "the embedding to start", "the search", done, func() (struct{}, bool) {
			select {
			case <-entered:
				return struct{}{}, true
			default:
				return struct{}{}, false
			}
		})
	}
	var drive, finish func()
	switch row.name {
	case "slots busy":
		holdEverySlot(t, served)
		served.slotWait = time.Millisecond
	case "embedding timeout":
		drive = func() {
			started()
			fake.Advance(searchEmbedTimeout)
		}
	case "embedding canceled":
		drive = func() {
			started()
			cancel()
		}
	case "meaning timeout":
		served.searchBound = armsBoundForTest
		served.searchFallbackBudget = pastTheRun
		served.beforeMeaningItem = func(context.Context, meaningItemSeen) []string {
			return []string{`select pg_sleep(60)`}
		}
	case "indexes building":
		seedExec(t, database, "drop a search index", `drop index public.search_items_kind_written_at`)
		served.searchReadSettled.Store(nil)
	case "missing document graph":
		seedExec(t, database, "drop HOME's document graph", `drop index public.`+store.MeaningGraphName("meaning_vectors_p_home", "document"))
	case "cold document graph", "cold document and held comment":
		seedExec(t, database, "forget HOME's document graph", `delete from public.meaning_vectors_residency where graph_oid = to_regclass($1)`, "public."+store.MeaningGraphName("meaning_vectors_p_home", "document"))
	case "cold issue share":
		seedExec(t, database, "forget HOME's issue graph", `delete from public.meaning_vectors_residency where graph_oid = to_regclass($1)`, "public."+store.MeaningGraphName("meaning_vectors_p_home", "issue"))
		served.meaningColdBudget = -1
		served.beforeMeaningItem = func(_ context.Context, item meaningItemSeen) []string {
			if item.cold {
				return []string{fmt.Sprintf("select pg_sleep(%.3f)", (item.share + time.Second).Seconds())}
			}
			return nil
		}
	case "reach fails":
		seedExec(t, database, "make the reach unavailable", `alter table public.meaning_vectors_residency rename to unavailable_residency`)
	case "filter budget", "filter budget, slice omitted with no allowance", "filter budget, extended place refused":
		query = url.Values{"q": {filteredQuery}, "author": {filteredAuthor}, "limit": {strconv.Itoa(searchMaxLimit)}}
		served.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
			kind.L, kind.OneProjectDepth, kind.D = filteredDepth, filteredDepth, filteredMergeDepth
			return kind
		}
		served.meaningFilteredTuning = func(graph string, budget meaningFilteredBudget) meaningFilteredBudget {
			budget.allowance, budget.passRows, budget.exactWindows = searchStatementBound, filteredAmpleRows, filteredAmpleRows
			switch {
			case row.name == "filter budget, slice omitted with no allowance":
				// No allowance: the pass starts no statement, and each dependent slice finds none
				// left, so it is left out, marked, with no fallback started (filteredTimeout).
				budget.allowance = 0
			case row.name == "filter budget" && graph == "comment":
				// T below each comment slice's count walks it, and FFAR's walk comes back short.
				budget.exactWindows = 1
			}
			return budget
		}
		if row.name == "filter budget, extended place refused" {
			// The process's one extended-budget place held, so the search runs no count pass and
			// each dependent slice takes a first-search walk, marked (queueFirstSearches).
			place := served.meaningSearchSlots().filtered
			if err := place.Acquire(t.Context(), 1); err != nil {
				t.Fatalf("hold the extended-budget place: %v", err)
			}
			defer place.Release(1)
		}
	}
	if strings.HasPrefix(row.cause, "embed_") || row.cause == "no_embedder" {
		served.meaningArmsInline = false
	}
	if row.name == "held comment graph" || row.name == "cold document and held comment" {
		drive, finish = holdDegradedGraphSwap(t, served, database, "public."+store.MeaningGraphName("meaning_vectors_p_home", "comment"), done)
	}
	target := "/api/v1/search?" + query.Encode()
	before := searchDegradedCounts(t, registry)
	response := httptest.NewRecorder()
	go func() {
		defer close(done)
		handler.ServeHTTP(response, aliceSearch(ctx, "/api/v1/search", query.Encode()))
	}()
	if drive != nil {
		drive()
	}
	testwait.Receive(t, "the search's handler to return", done)
	if finish != nil {
		finish()
	}
	served.detached.Wait()

	got := infra7302LineRow{Row: row.name, Target: target, WantReason: row.reason, WantCause: row.cause, AnswerStatus: response.Code, LineCauses: map[string]string{}}
	problem := func(format string, args ...any) {
		got.Problems = append(got.Problems, fmt.Sprintf(row.name+": "+format, args...))
	}
	if !row.cancel {
		var answer displaymodel.SearchResponse
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			problem("the answer %d does not decode: %v: %s", response.Code, err, response.Body.String())
		}
		got.AnswerDegraded, got.AnswerResults = answer.Degraded, len(answer.Results)
	}
	lines := routeLines(t, logged, http.MethodGet, "/api/v1/search")
	if len(lines) != 1 {
		problem("%d request lines name GET /api/v1/search, want 1: %q", len(lines), lines)
	} else {
		got.Line = lines[0]
		got.LineStatus, _ = horizontest.Field(lines[0], "status")
		if reason, found := horizontest.Field(lines[0], "search_degraded"); found {
			got.LineReason = &reason
		}
		for _, key := range infra7302CauseKeys {
			if cause, found := horizontest.Field(lines[0], key); found {
				got.LineCauses[key] = cause
			}
		}
	}
	stored := oneSearchRecord(t, database, "words = $1", query.Get("q"))
	record := searchRecordThroughAPI(t, handler, stored.ID)
	got.RecordStatus, got.RecordHTTP = record.Status, record.HTTPStatus
	got.RecordReason, got.RecordCause, got.RecordFallback = record.Degraded, record.DegradedCause, record.FallbackReason
	got.CounterRises = map[string]int64{}
	for series, count := range searchDegradedCounts(t, registry) {
		if rise := count - before[series]; rise != 0 {
			got.CounterRises[series] = rise
		}
	}

	lineReason := ""
	if got.LineReason != nil {
		lineReason = *got.LineReason
	}
	lineCause, causeKey := "", ""
	if lineReason != "" {
		causeKey = "search_" + lineReason
		lineCause = got.LineCauses[causeKey]
	}
	for key, cause := range got.LineCauses {
		if key != causeKey {
			problem("the line carries %s=%s beside search_degraded=%q", key, cause, lineReason)
		}
	}
	switch {
	case row.cancel:
		if got.LineStatus != strconv.Itoa(accesslog.StatusClientClosed) {
			problem("the abandoned search's line has status %q, want %d", got.LineStatus, accesslog.StatusClientClosed)
		}
		if lineReason != row.reason || lineCause != row.cause {
			problem("the abandoned search's line names search_degraded=%q and %s=%q, want %q and %q", lineReason, causeKey, lineCause, row.reason, row.cause)
		}
		if deref(record.FallbackReason) != lineCause || record.Status != "canceled" {
			problem("the line's cause %q stands beside the record's fallback_reason %q and status %q, want the same cause and canceled", lineCause, deref(record.FallbackReason), record.Status)
		}
		if record.HTTPStatus == nil || *record.HTTPStatus != accesslog.StatusClientClosed {
			problem("the record's http_status is %v, want %d", record.HTTPStatus, accesslog.StatusClientClosed)
		}
		if record.Degraded != nil || record.DegradedCause != nil {
			problem("the abandoned search's record holds an answer's mark %q/%q", deref(record.Degraded), deref(record.DegradedCause))
		}
		if len(got.CounterRises) != 0 {
			problem("the degraded counter rose for an abandoned search: %v", got.CounterRises)
		}
	case row.reason == "":
		if got.LineReason != nil || len(got.LineCauses) != 0 {
			problem("the unmarked answer's line carries search_degraded=%v and causes %v, want none of %s", got.LineReason, got.LineCauses,
				strings.Join(append([]string{"search_degraded"}, infra7302CauseKeys...), ", "))
		}
		if record.Degraded != nil || record.DegradedCause != nil || got.AnswerDegraded != "" {
			problem("the unmarked search answered degraded %q and recorded %q/%q", got.AnswerDegraded, deref(record.Degraded), deref(record.DegradedCause))
		}
		if len(got.CounterRises) != 0 {
			problem("the degraded counter rose for an unmarked answer: %v", got.CounterRises)
		}
	default:
		if response.Code != http.StatusOK || got.AnswerDegraded != row.reason {
			problem("answered %d marked %q, want 200 marked %q", response.Code, got.AnswerDegraded, row.reason)
		}
		if lineReason != row.reason || lineCause != row.cause {
			problem("the line names search_degraded=%q and %s=%q, want %q and %q", lineReason, causeKey, lineCause, row.reason, row.cause)
		}
		if deref(record.Degraded) != lineReason || deref(record.DegradedCause) != lineCause {
			problem("the line's reason %q and cause %q stand beside the record's %q and %q", lineReason, lineCause, deref(record.Degraded), deref(record.DegradedCause))
		}
		if record.Status != "ok" {
			problem("the record's status is %q, want ok", record.Status)
		}
		want := fmt.Sprintf(`%s{reason=%q,cause=%q}`, searchDegradedMetric, row.reason, row.cause)
		if len(got.CounterRises) != 1 || got.CounterRises[want] != 1 {
			problem("the degraded counter rose by %v, want %s by one", got.CounterRises, want)
		}
	}
	return got
}
