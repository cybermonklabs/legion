package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// V2RowRefusals is each (condition, code) pair a route served at /api/v2 declares, once, in the
// table's order, read from the table alone: no database, no listener. `envoy-dispatch
// problem-types` ends each code's meaning with the conditions it is declared for
// (apicode.ProblemTypes).
func V2RowRefusals() []apicode.Refusal {
	var refusals []apicode.Refusal
	seen := map[apicode.Refusal]bool{}
	for _, route := range openAPIRoutes(core.ApiV2) {
		for _, refusal := range route.Refusals {
			if !seen[refusal] {
				seen[refusal] = true
				refusals = append(refusals, refusal)
			}
		}
	}
	return refusals
}
