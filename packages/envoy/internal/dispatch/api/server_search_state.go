package api

import (
	"context"
	"crypto/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverSearchState struct {
	searchLogKey           []byte
	searchPipeline         string
	searchRecordFailures   *metrics.Counter
	searchDegraded         *metrics.Counter
	hedgeFailing           atomic.Bool
	beforeSearchAskStates  func(ctx context.Context) error
	searchScanned          func(displaymodel.SearchResponse)
	meaningSlots           meaningSlots
	meaningSlotsOnce       sync.Once
	suggestionTimeout      time.Duration
	beforeCrossProjectRead func(ctx context.Context) error
	crossProjectWait       time.Duration
	meaningBound           time.Duration
	writeSearchBudget      time.Duration
	keepLosingKeywordRead  bool
	searchFallbackBudget   time.Duration
	slotWait               time.Duration
	searchBound            time.Duration
	embedBudget            time.Duration
	searchCutKeywordBudget time.Duration
	cutStatementBound      time.Duration
	meaningStatementBound  time.Duration
	relatedRecordRetrying  atomic.Int32
	bm25PassLimits         searchBM25PassLimits
	searchReadSettled atomic.Pointer[store.SearchRead]
}

func registerSearchState(s *server, deps Deps) {
	s.searchLogKey = make([]byte, 32)
	_, _ = rand.Read(s.searchLogKey)
	s.searchPipeline = searchPipelineVersion(searchPipelineInputsOf(deps))
}

func registerSearchMetrics(s *server, deps Deps) {
	s.searchRecordFailures = registerSearchRecordFailures(deps.Metrics)
	s.searchDegraded = registerSearchDegraded(deps.Metrics)
}
