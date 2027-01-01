package search

import (
	"crypto/rand"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func RegisterSearchState(s *core.Server, deps core.Deps) {
	// The search log key, made once for this server: crypto/rand.Read answers no error, since it
	// ends the process when the system's source fails.
	s.SearchLogKey = make([]byte, 32)
	_, _ = rand.Read(s.SearchLogKey)
	// Every input of the search pipeline's version is fixed for the process's life, so it is
	// computed once here; it reads the build's commit, the identities of the embedder and of the
	// hedge deployment, and the keep-warm's interval and the identity of the deployment it calls,
	// and nothing else of Deps (searchPipelineInputsOf).
	s.SearchPipeline = SearchPipelineVersion(SearchPipelineInputsOf(deps))
}

func RegisterSearchMetrics(s *core.Server, deps core.Deps) {
	s.SearchRecordFailures = RegisterSearchRecordFailures(deps.Metrics)
	s.SearchDegraded = RegisterSearchDegraded(deps.Metrics)
	if deps.Metrics != nil {
		s.SearchIntakeRelayRefusals = deps.Metrics.NewFixedCounter(
			"envoy_dispatch_search_intake_relay_refusals_total",
			"Search intake requests refused because no compatible Dispatch outbox publisher held a live lease.")
	}
}
