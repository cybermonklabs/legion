package app

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func unboundFaults(sets []*routing.Set, built []Built) []string {
	bound := map[core.RouteRef]bool{}
	for _, line := range built {
		for _, binding := range line.Operations {
			bound[core.OperationRouteRef(binding.Facts())] = true
		}
	}
	var faults []string
	for _, set := range sets {
		for _, facts := range set.Operations() {
			if !bound[core.OperationRouteRef(facts)] {
				faults = append(faults, fmt.Sprintf("module %s declares %s %s, which no binding binds", facts.Module, facts.Ref.Method, facts.Ref.Path))
			}
		}
	}
	return faults
}
