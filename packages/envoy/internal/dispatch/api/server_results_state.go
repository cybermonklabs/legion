package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func registerCheckStatesState(s *server) {
	s.CheckStatesSchedule = apidelivery.CheckStatesProduction
}

func registerResultsMetrics(s *server, deps core.Deps) {
	s.ResultRolesNamed = apiissues.RegisterResultRolesNamed(deps.Metrics)
	s.ResultsFactMeters = delivery.RegisterResultsFactMeters(deps.Metrics)
}
