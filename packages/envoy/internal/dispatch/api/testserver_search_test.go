package api

import (
	"cmp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type searchTestOptions struct {
	searchItemsWorkerRuns     bool
	embedder                  embed.Embedder
	hedgeEmbedder             embed.Embedder
	searchHedgeAfter          time.Duration
	searchAddedIssues         bool
	slotWait                  time.Duration
	meaningSlots              int
	embedBudget               time.Duration
	writeSearchBudget         time.Duration
	cutStatementBound         time.Duration
	relatedBound              time.Duration
	meaningVectorArms         bool
	forceMeaningVectorWalk    bool
	meaningVectorExactWindows int64
	meaningWalkSettings       []meaningSetting
	meaningGraphTuning        func(store.MeaningGraphKind) store.MeaningGraphKind
	meaningColdBudget         time.Duration
	meaningQueueHelpers       int
}

func searchTestInput(options searchTestOptions) SearchDepsInput {
	return SearchDepsInput{Embedder: options.embedder, HedgeEmbedder: options.hedgeEmbedder, MeaningVectorArms: options.meaningVectorArms, MeaningSlots: options.meaningSlots, SearchHedgeAfter: options.searchHedgeAfter, SearchAddedIssues: options.searchAddedIssues}
}

func searchTestDeps(options searchTestOptions, deps *Deps) {
	deps.SearchItemsWorkerRuns = options.searchItemsWorkerRuns
}

func searchTestServed(options searchTestOptions, served *server) {
	served.cutStatementBound = options.cutStatementBound
	served.slotWait = options.slotWait
	served.embedBudget = cmp.Or(options.embedBudget, pastTheRun)
	served.writeSearchBudget = cmp.Or(options.writeSearchBudget, pastTheRun)
	served.meaningVectorExactWindows = options.meaningVectorExactWindows
	served.meaningWalkSettings = options.meaningWalkSettings
	served.meaningGraphTuning = options.meaningGraphTuning
	served.meaningColdBudget = options.meaningColdBudget
	served.meaningQueueHelpers = options.meaningQueueHelpers
	served.forceMeaningVectorWalk = options.forceMeaningVectorWalk
}

func searchTestRelatedBound(options searchTestOptions, served *server) {
	served.withRelatedBound(options.relatedBound)
}

func withMeaningVectorArms(t *testing.T, run func(*testing.T, testServerOptions)) {
	t.Helper()
	for _, arms := range []bool{false, true} {
		name := "arms off"
		if arms {
			name = "arms on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := testServerOptions{store: storetest.Open(t)}
			options.meaningVectorArms = arms
			if arms {
				fillMeaningVectors(t, t.Context(), options.store)
			}
			run(t, options)
			for _, registered := range quietServersOn(options.store.Pool.Config().ConnConfig.Database) {
				awaitBackgroundWrites(t, registered.served)
			}
			records := searchRecordsWhere(t, options.store, "true")
			if len(records) == 0 {
				t.Fatal("the fixture made no search record")
			}
			for _, record := range records {
				if record.KeywordsOnly {
					continue
				}
				if vectors := strings.HasSuffix(record.Shape, searchShapeVectors); vectors != arms {
					t.Errorf("search %s for %q recorded shape %q, want vector arms running: %t", record.ID, record.Words, record.Shape, arms)
				}
			}
		})
	}
}
