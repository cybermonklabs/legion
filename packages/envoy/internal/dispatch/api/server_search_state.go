package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverSearchState struct {
	searchLogKey                []byte
	searchPipeline              string
	searchRecordFailures        *metrics.Counter
	searchDegraded              *metrics.Counter
	hedgeFailing                atomic.Bool
	beforeSearchAskStates       func(ctx context.Context) error
	searchScanned               func(displaymodel.SearchResponse)
	forceMeaningVectorWalk      bool
	meaningArmsInline           bool
	meaningArmsExport           string
	beforeMeaningArmsOpen       func(open string) string
	meaningArmsAcquire          time.Duration
	meaningQueueHelpers         int
	meaningColdBudget           time.Duration
	meaningShareReserve         time.Duration
	meaningGraphTuning          func(store.MeaningGraphKind) store.MeaningGraphKind
	meaningWalkSettings         []meaningSetting
	meaningFirstHelperOffShared bool
	meaningConn0OffShared       bool
	afterMeaningQueueLocks      func(ctx context.Context)
	beforeMeaningItem           func(ctx context.Context, item meaningItemSeen) []string
	meaningFilteredTuning       func(graph string, budget meaningFilteredBudget) meaningFilteredBudget
	meaningFilteredSeen         func(event meaningFilteredEvent)
	meaningQueueLockLeaves      []string
	meaningItemRewrite          func(sql string) string
	meaningTimeoutsToConn0      bool
	meaningColdUnderTimeLeft    bool
	meaningMissingLeftOut       bool
	meaningSlots                meaningSlots
	meaningSlotsOnce            sync.Once
	adviceQueryHook             func(context.Context, pgx.Tx, string) error
	suggestionTimeout           time.Duration
	beforeCrossProjectRead      func(ctx context.Context) error
	betweenPersonPageReads      func()
	crossProjectWait            time.Duration
	meaningBound                time.Duration
	writeSearchBudget           time.Duration
	meaningVectorExactWindows   int64
	keepLosingKeywordRead       bool
	duplicateBound              time.Duration
	beforeDuplicateRead         func(ctx context.Context) error
	betweenKeptCountReads       func(ctx context.Context) error
	nearCopyRowID               func() string
	referencesBound             time.Duration
	searchFallbackBudget        time.Duration
	slotWait                    time.Duration
	searchBound                 time.Duration
	embedBudget                 time.Duration
	searchCutKeywordBudget      time.Duration
	cutStatementBound           time.Duration
	meaningStatementBound       time.Duration
	readWorkers                 *duty.Work
	relatedRecordRetrying       atomic.Int32
	meaningVectorsFill          fillRecordRead
	embeddingProjectKeysFill    fillRecordRead
}

// meaningSetting is one setting a test lowers in every walk's batch (meaningWalkSettings): its
// name, the value it takes for the walk, and the value it is set back to after it.
type meaningSetting struct{ name, value, restore string }
