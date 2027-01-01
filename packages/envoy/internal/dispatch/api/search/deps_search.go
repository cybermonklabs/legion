package search

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

func NewSearchDeps(input SearchDepsInput) core.SearchDeps {
	return core.SearchDeps{
		HedgeEmbedder:           input.HedgeEmbedder,
		EmbedKeepWarmInterval:   input.EmbedKeepWarmInterval,
		EmbedKeepWarmIdentity:   input.EmbedKeepWarmIdentity,
		MeaningVectorArms:       input.MeaningVectorArms,
		MeaningSlots:            input.MeaningSlots,
		SearchAddedIssues:       input.SearchAddedIssues,
		SearchReranking:         input.SearchReranking,
		SearchOneKeywordList:    input.SearchOneKeywordList,
		SearchOneListRestricted: input.SearchOneListRestricted,
		SearchMeaningDeep:       input.SearchMeaningDeep,
		SearchLiveMean:          input.SearchLiveMean,
		SearchItemsWorkerRuns:   input.SearchItemsWorkerRuns,
	}
}

type SearchDepsInput struct {
	// Embedder embeds a search request's query for meaning search; nil turns it off.
	Embedder embed.Embedder
	// HedgeEmbedder is where a query embedding's second call goes; nil sends it to Embedder. See
	// Deps.HedgeEmbedder.
	HedgeEmbedder embed.Embedder
	// EmbedKeepWarmInterval and EmbedKeepWarmIdentity are the keep-warm's interval
	// (DISPATCH_EMBED_KEEP_WARM_INTERVAL) and the identity of the deployment it calls, both zero
	// where it does not run. See Deps.EmbedKeepWarmInterval.
	EmbedKeepWarmInterval time.Duration
	EmbedKeepWarmIdentity string
	MeaningVectorArms     bool
	MeaningSlots          int
	SearchAddedIssues     bool
	SearchReranking       core.SearchReranking
	// SearchOneKeywordList is DISPATCH_SEARCH_KEYWORD_LIST=one. See Deps.SearchOneKeywordList.
	SearchOneKeywordList bool
	// SearchOneListRestricted is DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=one. See
	// Deps.SearchOneListRestricted.
	SearchOneListRestricted bool
	// SearchMeaningDeep is DISPATCH_SEARCH_MEANING_DEPTH=deep. See Deps.SearchMeaningDeep.
	SearchMeaningDeep bool
	SearchLiveMean    bool
	// SearchItemsWorkerRuns says a worker process of the same database runs RunSearchItemsWorker. See Deps.SearchItemsWorkerRuns.
	SearchItemsWorkerRuns bool
}
