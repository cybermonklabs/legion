package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

func init() {
	addTourSteps("goal-measures", func() []tourStep {
		return []tourStep{{
			Method: http.MethodGet, Pattern: "/goal-measures", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				seedGoalMeasures(t, tour.database, issue.Key)
				return tourRequest{Query: url.Values{
					"from":  {measuresStart.Format(time.RFC3339)},
					"to":    {measuresStart.Add(6 * time.Hour).Format(time.RFC3339)},
					"issue": {issue.Key},
				}, As: tourPerson("alice")}
			},
		}}
	})
}
