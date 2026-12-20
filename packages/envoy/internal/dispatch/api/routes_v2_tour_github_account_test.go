package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// tourPrincipalLogin is the one person the tour's identity (newRouteTour's onePrincipalIdentity)
// names a verified browser principal for, tourPrincipal: the person of a browser a verified
// sign-in signed in.
const tourPrincipalLogin = "verified-alice"

var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

// tourVerifiedPerson is tourPrincipalLogin signed in at a browser that holds a verified principal.
func tourVerifiedPerson() tourCaller { return tourPerson(tourPrincipalLogin) }

// onePrincipalIdentity is a test server's request identity: header, the package's header identity
// (headerIdentity), and, through the interface production's cookie and IAP identities answer
// (identity.PrincipalIdentity), principal as the verified principal of login, as a browser login
// signed in at holds, and none for any other person. Where header's database exists only once the
// server is built, as the route tour's does, the server's builder sets header then (newRouteTour).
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
