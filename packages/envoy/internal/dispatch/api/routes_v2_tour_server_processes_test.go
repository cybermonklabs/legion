//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("server-processes", serverProcessesTourSteps) }

// serverProcessesTourSteps reads the live process registry without changing the tour's shared
// fleet. Its route-specific tests seed live and expired processes on databases of their own.
func serverProcessesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourPerson("alice")}
		},
	}}
}
