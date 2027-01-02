package app

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Undocumented names each operation that the composition serves and that no set of its sets declares. The
// API documents state the operations of the sets alone, so it would be in neither of them.
func (c Composition) Undocumented() []string {
	stated := map[core.RouteRef]bool{}
	for _, set := range c.sets {
		for _, facts := range set.Operations() {
			stated[core.OperationRouteRef(facts)] = true
		}
	}
	var faults []string
	for _, line := range c.built {
		for _, binding := range line.Operations {
			if facts := binding.Facts(); !stated[core.OperationRouteRef(facts)] {
				faults = append(faults, fmt.Sprintf("module %s serves %s %s, which no set of humadoc.Sets declares", facts.Module, facts.Ref.Method, facts.Ref.Path))
			}
		}
	}
	return faults
}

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
