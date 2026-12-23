//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

// githubAccountTourSteps are the route tour's steps of the GitHub account status: a verified
// browser principal that linked no account, answered unlinked. The refusals of a caller with no
// verified principal are held where a real sign-in runs (cmd/dispatch's principal rows).
func githubAccountTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourVerifiedPerson()}
		},
	}}
}
