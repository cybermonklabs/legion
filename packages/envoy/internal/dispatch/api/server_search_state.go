package api

import (
	"context"
	"crypto/rand"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverSearchState struct {
	searchLogKey         []byte
	searchPipeline       string
	searchRecordFailures *metrics.Counter

	searchIntakeRelayRefusals *metrics.FixedCounter

	beforeSearchAskStates  func(ctx context.Context) error
	searchScanned          func(displaymodel.SearchResponse)
	meaningSlots           meaningSlots
	meaningSlotsOnce       sync.Once
	suggestionTimeout      time.Duration
	beforeCrossProjectRead func(ctx context.Context) error
	crossProjectWait       time.Duration
	meaningBound           time.Duration
	keepLosingKeywordRead  bool
	searchFallbackBudget   time.Duration
	slotWait               time.Duration
	searchBound            time.Duration
	searchCutKeywordBudget time.Duration
	cutStatementBound      time.Duration
	termStats              singleflight.Group
	relatedRecordRetrying  atomic.Int32
	// searchReadSettled is how a search of the present finds its keyword candidates, once a search
	// has read that no index of the database's ranking is missing (searchRead): nothing drops one
	// at run time, and a process that ranks with BM25 or that will never rank with it changes no
	// ranker, so no later search reads the catalog again.
	searchReadSettled atomic.Pointer[store.SearchRead]
}

func registerSearchState(s *server, deps Deps) {
	// The search log key, made once for this server: crypto/rand.Read answers no error, since it
	// ends the process when the system's source fails.
	s.searchLogKey = make([]byte, 32)
	_, _ = rand.Read(s.searchLogKey)
	// Every input of the search pipeline's version is fixed for the process's life, so it is
	// computed once here; it reads the embedder's identity, a string, and nothing else of Deps.
	s.searchPipeline = searchPipelineVersion(searchPipelineInputsOf(deps))
}

func registerSearchMetrics(s *server, deps Deps) {
	s.searchRecordFailures = registerSearchRecordFailures(deps.Metrics)
	if deps.Metrics != nil {
		s.searchIntakeRelayRefusals = deps.Metrics.NewFixedCounter(
			"envoy_dispatch_search_intake_relay_refusals_total",
			"Search intake requests refused because no compatible Dispatch outbox publisher held a live lease.")
	}
}
