package graphstore

import "github.com/sjawhar/envoy/internal/dispatch/outsidebreak"

func Dropped(name string, held Uncaused) Uncaused {
	if outsidebreak.On(name) && len(held.Tuples)+len(held.changes) > 0 {
		println("OUTSIDE", name, "drops", len(held.Tuples)+len(held.changes))
		held.Tuples, held.changes = nil, nil
	}
	return held
}
