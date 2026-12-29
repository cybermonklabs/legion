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

func withMeaningVectorArms(t *testing.T, run func(*testing.T, testServerOptions), open ...func(*testing.T) *store.Store) {
	t.Helper()
	for _, arms := range []bool{false, true} {
		name := "arms off"
		if arms {
			name = "arms on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var database *store.Store
			if len(open) != 0 {
				database = open[0](t)
			} else {
				database = storetest.Open(t)
			}
			options := testServerOptions{store: database}
			options.meaningVectorArms = arms
			if arms {
				seedExec(t, options.store, "an unfinished meaning vector fill", `update meaning_vectors_fill set done = false`)
				fillMeaningVectors(t, t.Context(), options.store)
			}
			run(t, options)
			servers := quietServersOn(options.store.Pool.Config().ConnConfig.Database)
			if len(servers) == 0 {
				t.Fatal("the fixture registered no server on its database")
			}
			for _, registered := range servers {
				awaitBackgroundWrites(t, registered.served)
				want := fillNotDone
				if arms {
					want = fillDone
				}
				if got := registered.served.meaningVectorArmsFill(t.Context(), options.store.Pool, false); got != want {
					t.Errorf("the server selects meaning vector fill state %d, want %d with arms on: %t", got, want, arms)
				}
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
