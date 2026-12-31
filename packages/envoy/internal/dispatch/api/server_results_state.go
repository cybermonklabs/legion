package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apidelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

func registerCheckStatesState(s *server) {
	s.CheckStatesSchedule = apidelivery.CheckStatesProduction
}

func registerResultsMetrics(s *server, deps core.Deps) {
	s.ResultRolesNamed = apiissues.RegisterResultRolesNamed(deps.Metrics)
}
