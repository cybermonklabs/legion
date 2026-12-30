package app

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type declaration struct {
	module string
	ref    routing.OperationRef
}

func declarationOf(facts routing.OperationFacts) declaration {
	return declaration{module: facts.Module, ref: facts.Ref}
}

func unboundFaults(sets []*routing.Set, built []Built) []string {
	bound := map[declaration]bool{}
	for _, line := range built {
		for _, binding := range line.Operations {
			bound[declarationOf(binding.Facts())] = true
		}
	}
	var faults []string
	for _, set := range sets {
		for _, facts := range set.Operations() {
			if !bound[declarationOf(facts)] {
				faults = append(faults, fmt.Sprintf("module %s declares %s %s, which no binding binds", facts.Module, facts.Ref.Method, facts.Ref.Path))
			}
		}
	}
	return faults
}

func declaredBy(sets []*routing.Set) map[declaration]bool {
	declared := map[declaration]bool{}
	for _, set := range sets {
		for _, facts := range set.Operations() {
			declared[declarationOf(facts)] = true
		}
	}
	return declared
}
