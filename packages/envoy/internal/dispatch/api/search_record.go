package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	searchStepAsksAtCut = "asks_at_cut"
	searchStepDisplay   = "display"
)

var SearchRecordStatuses = []string{core.SearchOutcomeOK, core.SearchOutcomeFailed, core.SearchOutcomeTimedOut, core.SearchOutcomeCanceled}

var SearchRecordFallbackReasons = []string{
	core.SearchFallbackNoEmbedder, core.SearchFallbackEmbedTimeout, core.SearchFallbackEmbedCancelled, core.SearchFallbackEmbedFailed, core.SearchFallbackMeaningTimeout,
}

const searchRecordFailuresMetric = "envoy_dispatch_search_record_failures_total"

func registerSearchRecordFailures(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(searchRecordFailuresMetric,
		"Search records that could not be stored; each search still answered as it would have")
}

const searchRecordWriteNote = "Writes nothing itself. Each search the route serves stores its record, one insert into search_records, on the server's own context once the handler has written its answer (storeSearchRecord), whatever the credential, a read-only token's included. The record changes nothing the route answers."

type searchRouteRecord struct {
	server  *server
	trace   *core.SearchTrace
	writer  searchStatusWriter
	request *http.Request
}

func (s *server) startSearchRecord(w http.ResponseWriter, r *http.Request) *searchRouteRecord {
	trace := core.NewSearchTrace()
	return &searchRouteRecord{server: s, trace: trace, writer: searchStatusWriter{ResponseWriter: w},
		request: r.WithContext(core.WithSearchTrace(r.Context(), trace))}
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
	rec.server.StoreSearchRecord(rec.request.Context(), trace)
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
