package search

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const searchRecordFailuresMetric = "envoy_dispatch_search_record_failures_total"

const searchDegradedMetric = "envoy_dispatch_search_degraded_total"

func RegisterSearchRecordFailures(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(searchRecordFailuresMetric,
		"Search records that could not be stored; each search still answered as it would have")
}

func RegisterSearchDegraded(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(searchDegradedMetric, "Search answers marked degraded, by the reason the answer names and its cause")
	for _, mark := range [][2]string{
		{contracts.SearchDegradedEmbedderUnavailable, searchkit.SearchCauseSlotsBusy},
		{contracts.SearchDegradedEmbedderUnavailable, searchkit.SearchFallbackEmbedFailed},
		{contracts.SearchDegradedEmbedderUnavailable, searchkit.SearchFallbackEmbedTimeout},
		{contracts.SearchDegradedEmbedderUnavailable, searchkit.SearchFallbackEmbedCancelled},
		{contracts.SearchDegradedEmbedderUnavailable, searchkit.SearchFallbackNoEmbedder},
		{contracts.SearchDegradedMeaningTimeout, ""},
		{contracts.SearchDegradedIndexesBuilding, ""},
		{contracts.SearchDegradedMeaningPartial, searchkit.SearchCauseGraphMissing},
		{contracts.SearchDegradedMeaningPartial, searchkit.SearchCauseGraphCold},
		{contracts.SearchDegradedMeaningPartial, searchkit.SearchCauseReachFailed},
		{contracts.SearchDegradedMeaningPartial, searchkit.SearchCauseGraphHeld},
		{contracts.SearchDegradedMeaningPartial, searchkit.SearchCauseFilterBudget},
	} {
		counter.Declare(searchkit.SearchDegradedLabels(mark[0], mark[1])...)
	}
	return counter
}

const searchRecordWriteNote = "Writes nothing itself. Each search the route serves stores its record, one insert into search_records, on the server's own context once the handler has written its answer (storeSearchRecord), whatever the credential, a read-only token's included. The record changes nothing the route answers."

type searchRouteRecord struct {
	server  *core.Server
	trace   *searchkit.SearchTrace
	writer  searchStatusWriter
	request *http.Request
}

func (s *Server) startSearchRecord(w http.ResponseWriter, r *http.Request) (*searchRouteRecord, bool) {
	record, admitted := s.Detached.Reserve()
	if !admitted {
		s.WriteHandlerError(w, r, core.ErrShuttingDown)
		return nil, false
	}
	trace := searchkit.NewSearchTrace()
	trace.Record = record
	return &searchRouteRecord{server: s.Server, trace: trace, writer: searchStatusWriter{ResponseWriter: w},
		request: r.WithContext(searchkit.WithSearchTrace(r.Context(), trace))}, true
}

func (rec *searchRouteRecord) finish() {
	trace := rec.trace
	trace.TotalUS = time.Since(trace.Started).Microseconds()
	status := rec.writer.status
	if status == 0 {
		status = http.StatusOK
	}
	switch {
	case accesslog.MarkedClosedByClient(rec.request.Context()):
		status = accesslog.StatusClientClosed
	case accesslog.EndedByReadDeadline(rec.request.Context()):
		status = http.StatusServiceUnavailable
	}
	trace.HttpStatus = &status
	searchkit.Of(rec.server).StoreSearchRecord(rec.request.Context(), trace)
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
