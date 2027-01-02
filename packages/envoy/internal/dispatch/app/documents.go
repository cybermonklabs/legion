package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

func documents(core.Deps) Built { return Built{Operations: graph.RoundTripOperations()} }
