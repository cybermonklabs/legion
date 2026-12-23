package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverSearchState struct {
	searchLogKey            []byte
	searchPipeline          string
	searchRecordFailures    *metrics.Counter
	beforeSearchAskStates   func(ctx context.Context) error
	searchScanned           func(displaymodel.SearchResponse)
	movedVectorBound        int
	movedVectorPathsRead    func(map[string]store.MovedCommentVectorPath)
	commentMeaningArms      []searchCommentArm
	ownSearchStatements     sync.Map
	ownRelatedStatements    relatedStatements
	searchStatementObserved func(ctx context.Context, tx pgx.Tx, statement string, arguments []any)
	meaningSlots            meaningSlots
	meaningSlotsOnce        sync.Once
	adviceQueryHook         func(context.Context, pgx.Tx, string) error
	suggestionTimeout       time.Duration
	beforeCrossProjectRead  func(ctx context.Context) error
	betweenPersonPageReads  func()
	crossProjectWait        time.Duration
	meaningBound            time.Duration
	keepLosingKeywordRead   bool
	duplicateBound          time.Duration
	beforeDuplicateRead     func(ctx context.Context) error
	nearCopyRowID           func() string
	referencesBound         time.Duration
	searchFallbackBudget    time.Duration
	slotWait                time.Duration
	searchBound             time.Duration
	searchCutKeywordBudget  time.Duration
	cutStatementBound       time.Duration
	termStats               singleflight.Group
	readWorkers             *duty.Work
	relatedRecordRetrying   atomic.Int32
}
