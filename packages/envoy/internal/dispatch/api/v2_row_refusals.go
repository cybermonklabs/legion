package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// V2RowRefusals is each (condition, code) pair that a route /api/v2 serves of routes, the composed
// routes of a server, declares, once, in their order. `envoy-dispatch problem-types` ends each
// code's meaning with the conditions it is declared for (apicode.ProblemTypes).
func V2RowRefusals(routes []core.Route) []apicode.Refusal {
	var refusals []apicode.Refusal
	seen := map[apicode.Refusal]bool{}
	for _, route := range requestkit.ServedAt(core.ApiV2, rowsAlone(composedRoutes(routes, nil))) {
		for _, refusal := range route.Refusals {
			if !seen[refusal] {
				seen[refusal] = true
				refusals = append(refusals, refusal)
			}
		}
	}
	return refusals
}
