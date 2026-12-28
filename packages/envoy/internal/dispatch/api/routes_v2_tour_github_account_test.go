package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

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

const (
	tourGitHubGranted = "github-granted"
	tourGitHubRefused = "github-refused"
)

var tourGitHubReaders = map[string]struct {
	principal auth.Principal
	user      githuboauth.User
	token     string
}{
	tourGitHubGranted: {auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-github-granted"},
		githuboauth.User{ID: 7101, Login: "granted-on-github"}, "throwaway_granted"},
	tourGitHubRefused: {auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-github-refused"},
		githuboauth.User{ID: 7102, Login: "refused-on-github"}, "throwaway_refused"},
}
