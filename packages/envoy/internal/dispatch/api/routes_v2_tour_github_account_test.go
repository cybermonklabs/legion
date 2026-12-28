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
			seedExec(t, tour.database, "the connection that the tour unlinks", `insert into github_connections
				(issuer, subject, state, github_user_id, github_login, access_token) values ($1, $2, 'connected', 10, 'tour-gh', 'gh1:never-opened')`,
				tourPrincipal.Issuer, tourPrincipal.Subject)
			return tourRequest{As: tourVerifiedPerson()}
		},
	}}
}
