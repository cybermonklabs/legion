package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func registerCheckStatesState(s *server) {
	s.CheckStatesSchedule = apidelivery.CheckStatesProduction
}

func registerResultsMetrics(s *server, deps core.Deps) {
	s.ResultRolesNamed = issues.RegisterResultRolesNamed(deps.Metrics)
}
