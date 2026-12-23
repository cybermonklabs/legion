//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("index", indexTourSteps) }

// indexTourSteps are the route tour's steps of the route index, GET /api/v2: read whole, as a
// request naming no limit reads it, and a page of it.
func indexTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "", Name: "a page of it", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"limit": {"2"}, "offset": {"1"}}}
			},
		},
	}
}
