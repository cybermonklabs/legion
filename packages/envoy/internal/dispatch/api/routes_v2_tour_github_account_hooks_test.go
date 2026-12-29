//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

func githubAccountTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			if signedIn := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/me", nil, tourPrincipalLogin); signedIn.Code != http.StatusOK {
				t.Fatalf("sign %s in: %d %s", tourPrincipalLogin, signedIn.Code, signedIn.Body.String())
			}
			return tourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Name: "a linked account", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			if signedIn := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/me", nil, tourGitHubGranted); signedIn.Code != http.StatusOK {
				t.Fatalf("sign %s in: %d %s", tourGitHubGranted, signedIn.Code, signedIn.Body.String())
			}
			tour.linkGitHubReader(t, tourGitHubGranted)
			tour.github.answer(http.MethodDelete, "/applications/"+tourOAuthClient+"/token", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			return tourRequest{As: tourPerson(tourGitHubGranted)}
		},
	}}
}

func tourVerifiedPerson() tourCaller { return tourPerson(tourPrincipalLogin) }
