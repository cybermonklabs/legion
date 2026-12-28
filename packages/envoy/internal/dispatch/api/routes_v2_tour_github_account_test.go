package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

const tourPrincipalLogin = "verified-alice"

var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

func tourVerifiedPerson() tourCaller { return tourPerson(tourPrincipalLogin) }

type onePrincipalIdentity struct {
	header    identity.HeaderIdentity
	login     string
	principal auth.Principal
}

func (i *onePrincipalIdentity) Login(r *http.Request) (string, error) {
	return i.header.Login(r)
}

func (i *onePrincipalIdentity) Principal(_ *http.Request, email string) (auth.Principal, bool, error) {
	if reader, linked := tourGitHubReaders[email]; linked {
		return reader.principal, true, nil
	}
	if email != i.login {
		return auth.Principal{}, false, nil
	}
	return i.principal, true, nil
}

var _ identity.PrincipalIdentity = (*onePrincipalIdentity)(nil)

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
