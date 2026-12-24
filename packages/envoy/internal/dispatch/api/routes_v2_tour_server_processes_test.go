//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("server-processes", serverProcessesTourSteps) }

func serverProcessesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourPerson("alice")}
		},
	}}
}
