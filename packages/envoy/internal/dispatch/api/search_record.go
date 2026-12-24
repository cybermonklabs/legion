package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)



var SearchRecordStatuses = []string{searchroutes.SearchOutcomeOK, searchroutes.SearchOutcomeFailed, searchroutes.SearchOutcomeTimedOut, searchroutes.SearchOutcomeCanceled}

var SearchRecordFallbackReasons = []string{
	searchroutes.SearchFallbackNoEmbedder, searchroutes.SearchFallbackEmbedTimeout, searchroutes.SearchFallbackEmbedCancelled, searchroutes.SearchFallbackEmbedFailed, searchroutes.SearchFallbackMeaningTimeout,
}

const searchRecordFailuresMetric = "envoy_dispatch_search_record_failures_total"

const searchRecordFailureMessage = "dispatch: a search's record could not be stored; the search answered as it would have"

func registerSearchRecordFailures(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(searchRecordFailuresMetric,
		"Search records that could not be stored; each search still answered as it would have")
}

const searchRecordWriteNote = "Writes nothing itself. Each search the route serves stores its record, one insert into search_records, on the server's own context once the handler has written its answer (storeSearchRecord), whatever the credential, a read-only token's included. The record changes nothing the route answers."

var errSearchWithoutOrigin = errors.New("dispatch search: the search names no origin (searchorigin.Origin's zero value), so it runs nothing and stores no record")

func newSearchTrace() *searchroutes.SearchTrace {
	return &searchroutes.SearchTrace{Id: uuid.NewString(), Started: time.Now(), Steps: make([]searchroutes.SearchStep, 0, 9),
		ResultKinds: []string{}, ResultIDs: []string{}}
}

func withSearchTrace(ctx context.Context, trace *searchroutes.SearchTrace) context.Context {
	return context.WithValue(ctx, searchroutes.SearchTraceKey{}, trace)
}

func searchFallbackReason(search, bounded context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case search.Err() != nil:
		return searchroutes.SearchFallbackEmbedCancelled
	case bounded.Err() != nil:
		return searchroutes.SearchFallbackEmbedTimeout
	default:
		return searchroutes.SearchFallbackEmbedFailed
	}
}

func searchKeywordFallbackOutcome(search, bounded context.Context, err error) string {
	switch {
	case err == nil:
		return searchroutes.SearchOutcomeOK
	case search.Err() != nil:
		return searchroutes.SearchOutcomeCanceled
	case bounded.Err() != nil || searchStatementEnded(err):
		return searchroutes.SearchOutcomeTimedOut
	default:
		return searchroutes.SearchOutcomeFailed
	}
}

const searchRecordInsert = `
	insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, filters,
		keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids,
		fallback_reason, embedder, text_version, steps, total_us, embed_us, status, http_status, pipeline_version,
		words_cut)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, $13, $14, $15::text[], $16::text[],
		$17, $18, $19, $20::jsonb, $21, $22, $23, $24, $25, $26)`

func (s *server) storeSearchRecord(ctx context.Context, trace *searchroutes.SearchTrace) {
	if !trace.Origin.Valid() {
		return
	}
	storing := poolguard.ForConcurrentWorker(detachedFrom(asof.WithoutCut(ctx)))
	pipeline := s.searchPipeline
	s.detached.Go(func() {
		ctx, cancel := context.WithTimeout(storing, searchroutes.SearchRecordStoreTimeout)
		defer cancel()
		if err := s.insertSearchRecord(ctx, trace, pipeline); err != nil {
			s.searchRecordFailures.Inc()
			slog.Warn(searchRecordFailureMessage, "search", trace.Id, "source", trace.Origin.Source(), "error", err)
		}
	})
}

func (s *server) insertSearchRecord(ctx context.Context, trace *searchroutes.SearchTrace, pipeline string) error {
	filters, err := json.Marshal(trace.Filters)
	if err != nil {
		return err
	}
	steps, err := json.Marshal(trace.Steps)
	if err != nil {
		return err
	}
	var fallback, embedder *string
	var textVersion *int
	if trace.Fallback != "" {
		fallback = &trace.Fallback
	}
	if trace.Embedder != "" {
		embedder, textVersion = &trace.Embedder, &trace.TextVersion
	}
	origin := trace.Origin
	_, err = s.deps.Store.Pool.Exec(ctx, searchRecordInsert,
		trace.Id, trace.Started, origin.Source(), origin.CallerKind(), origin.CallerID(), origin.Client(),
		trace.Words, string(filters), trace.KeywordsOnly, trace.Limit, trace.Offset, trace.Total, trace.Broadened,
		trace.Shape, trace.ResultKinds, trace.ResultIDs, fallback, embedder, textVersion, string(steps), trace.TotalUS,
		trace.EmbedUS, trace.Status, trace.HttpStatus, pipeline, trace.WordsCut)
	return err
}

type searchRouteRecord struct {
	server  *server
	trace   *searchroutes.SearchTrace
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
	trace.TotalUS = time.Since(trace.Started).Microseconds()
	status := rec.writer.status
	if status == 0 {
		status = http.StatusOK
	}
	if accesslog.MarkedClosedByClient(rec.request.Context()) {
		status = accesslog.StatusClientClosed
	}
	trace.HttpStatus = &status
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
