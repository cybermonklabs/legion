//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

func init() { addTourSteps("reference-reads", referenceReadsTourSteps) }

// referenceReadsTourSteps is the route tour's step of the read of several records: the summary of
// the toured issue and a comment nobody holds, which is that member's 404 rather than a refusal of
// the request.
func referenceReadsTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/reference-reads", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			summary := "/api/v1/issues/" + tour.issue(t).Key + "/summary"
			return tourRequest{
				Query: url.Values{"read": {summary, "/api/v1/comments/" + uuid.NewString()}},
				As:    tourPerson("alice"),
			}
		},
	}}
}
