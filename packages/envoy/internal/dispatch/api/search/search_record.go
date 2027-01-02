package search

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"

	"github.com/sjawhar/envoy/internal/metrics"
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

type searchRecord struct {
	server *core.Server
	trace  *searchkit.SearchTrace
}

func (s *Server) openSearchRecord(ctx context.Context) (context.Context, searchRecord, error) {
	reserved, admitted := s.Detached.Reserve()
	if !admitted {
		return ctx, searchRecord{}, core.ErrShuttingDown
	}
	trace := searchkit.NewSearchTrace()
	trace.Record = reserved
	return searchkit.WithSearchTrace(ctx, trace), searchRecord{server: s.Server, trace: trace}, nil
}

func (rec searchRecord) finish(ctx context.Context, status int) {
	trace := rec.trace
	trace.TotalUS = time.Since(trace.Started).Microseconds()
	switch {
	case accesslog.MarkedClosedByClient(ctx):
		status = accesslog.StatusClientClosed
	case accesslog.EndedByReadDeadline(ctx):
		status = http.StatusServiceUnavailable
	}
	trace.HttpStatus = &status
	searchkit.Of(rec.server).StoreSearchRecord(ctx, trace)
}

type searchRouteRecord struct {
	searchRecord
	writer  searchStatusWriter
	request *http.Request
}

func (s *Server) startSearchRecord(w http.ResponseWriter, r *http.Request) (*searchRouteRecord, bool) {
	ctx, record, err := s.openSearchRecord(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return &searchRouteRecord{searchRecord: record, writer: searchStatusWriter{ResponseWriter: w}, request: r.WithContext(ctx)}, true
}

func (rec *searchRouteRecord) finish() {
	rec.searchRecord.finish(rec.request.Context(), cmp.Or(rec.writer.status, http.StatusOK))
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
