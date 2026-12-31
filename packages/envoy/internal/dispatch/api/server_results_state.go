package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func registerCheckStatesState(s *server) {
	s.CheckStatesSchedule = checkStatesProduction
}

func registerResultsMetrics(s *server, deps core.Deps) {
	s.ResultRolesNamed = registerResultRolesNamed(deps.Metrics)
	s.ResultsFactMeters = delivery.RegisterResultsFactMeters(deps.Metrics)
}
