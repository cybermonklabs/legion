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
	meaningItemRewrite          func(sql string) string
	meaningColdUnderTimeLeft    bool
	meaningMissingLeftOut       bool
	meaningSlots                meaningSlots
	meaningSlotsOnce            sync.Once
	keywordHelpersHeld          atomic.Int64
	beforeKeywordHelperOpen     func(string) string
	suggestionTimeout           time.Duration
	beforeCrossProjectRead      func(ctx context.Context) error
	crossProjectWait            time.Duration
	meaningBound                time.Duration
	writeSearchBudget           time.Duration
	meaningVectorExactWindows   int64
	keepLosingKeywordRead       bool
	searchFallbackBudget        time.Duration
	slotWait                    time.Duration
	searchBound                 time.Duration
	embedBudget                 time.Duration
	searchCutKeywordBudget      time.Duration
	cutStatementBound           time.Duration
	meaningStatementBound       time.Duration
	relatedRecordRetrying       atomic.Int32
	meaningVectorsFill          fillRecordRead
	// searchReadSettled is how a search of the present finds its keyword candidates, once a search
	// has read that no index of the database's ranking is missing (searchRead): nothing drops one
	// at run time, and a process that ranks with BM25 or that will never rank with it changes no
	// ranker, so no later search reads the catalog again.
	searchReadSettled atomic.Pointer[store.SearchRead]
}

type meaningSetting struct{ name, value, restore string }

func registerSearchState(s *server, deps Deps) {
	// The search log key, made once for this server: crypto/rand.Read answers no error, since it
	// ends the process when the system's source fails.
	s.searchLogKey = make([]byte, 32)
	_, _ = rand.Read(s.searchLogKey)
	// Every input of the search pipeline's version is fixed for the process's life, so it is
	// computed once here; it reads the build's commit, the identities of the embedder and of the
	// hedge deployment, and the keep-warm's interval and the identity of the deployment it calls,
	// and nothing else of Deps (searchPipelineInputsOf).
	s.searchPipeline = searchPipelineVersion(searchPipelineInputsOf(deps))
}

func registerSearchMetrics(s *server, deps Deps) {
	s.searchRecordFailures = registerSearchRecordFailures(deps.Metrics)
	s.searchDegraded = registerSearchDegraded(deps.Metrics)
}
