//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("design-gate-changes", designGateChangesTourSteps) }

func designGateChangesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/design-gate-changes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			seedExec(t, tour.database, "a design-gate change of the toured issue",
				`insert into design_gate_changes (issue, changed_at) values ($1, '2026-12-07T10:00:00Z')`, issue.Key)
			return tourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: tourPerson("alice")}
		},
	}}
}
