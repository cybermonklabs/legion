//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

func init() { addTourSteps("reference-reads", referenceReadsTourSteps) }

func referenceReadsTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/reference-reads", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			summary := "/api/v1/issues/" + tour.readIssue(t).Key + "/summary"
			return tourRequest{
				Query: url.Values{"read": {summary, "/api/v1/comments/" + uuid.NewString()}},
				As:    tourPerson("alice"),
			}
		},
	}}
}
