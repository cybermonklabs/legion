package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
	adviceQueryHook        func(context.Context, pgx.Tx, string) error
	suggestionTimeout      time.Duration
	beforeCrossProjectRead func(ctx context.Context) error
	betweenPersonPageReads func()
	crossProjectWait       time.Duration
	meaningBound           time.Duration
	writeSearchBudget      time.Duration
	keepLosingKeywordRead  bool
	duplicateBound         time.Duration
	beforeDuplicateRead    func(ctx context.Context) error
	nearCopyRowID          func() string
	referencesBound        time.Duration
	searchFallbackBudget   time.Duration
	slotWait               time.Duration
	searchBound            time.Duration
	embedBudget            time.Duration
	searchCutKeywordBudget time.Duration
	cutStatementBound      time.Duration
	meaningStatementBound  time.Duration
	readWorkers            *duty.Work
	relatedRecordRetrying  atomic.Int32
}
