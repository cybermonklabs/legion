package api

import (
	"crypto/rand"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
)

func registerSearchState(s *server, deps core.Deps) {
	// The search log key, made once for this server: crypto/rand.Read answers no error, since it
	// ends the process when the system's source fails.
	s.SearchLogKey = make([]byte, 32)
	_, _ = rand.Read(s.SearchLogKey)
	// Every input of the search pipeline's version is fixed for the process's life, so it is
	// computed once here; it reads the build's commit, the identities of the embedder and of the
	// hedge deployment, and the keep-warm's interval and the identity of the deployment it calls,
	// and nothing else of Deps (searchPipelineInputsOf).
	s.SearchPipeline = search.SearchPipelineVersion(search.SearchPipelineInputsOf(deps))
}

func registerSearchMetrics(s *server, deps core.Deps) {
	s.SearchRecordFailures = search.RegisterSearchRecordFailures(deps.Metrics)
	s.SearchDegraded = search.RegisterSearchDegraded(deps.Metrics)
	if deps.Metrics != nil {
		s.SearchIntakeRelayRefusals = deps.Metrics.NewFixedCounter(
			"envoy_dispatch_search_intake_relay_refusals_total",
			"Search intake requests refused because no compatible Dispatch outbox publisher held a live lease.")
	}
}
