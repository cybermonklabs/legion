//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("project-telemetry", projectTelemetryTourSteps) }

func projectTelemetryTourSteps() []tourStep {
	missing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.project(t)}, Query: query, As: tourPerson("alice")}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/delivery", Status: http.StatusOK,
			Setup:   onProject(url.Values{"from": {"2026-12-01T00:00:00Z"}, "to": {"2026-12-08T00:00:00Z"}}),
			Missing: missing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/pipeline", Status: http.StatusOK,
			Setup:   onProject(url.Values{"at": {"2026-12-07T12:00:00Z"}}),
			Missing: missing,
		},
	}
}
