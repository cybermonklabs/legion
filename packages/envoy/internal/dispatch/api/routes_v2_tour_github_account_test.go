package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

// tourPrincipalLogin is the one person the tour's identity (tourIdentity) names a verified browser
// principal for, tourPrincipal: the person of a browser a verified sign-in signed in.
const tourPrincipalLogin = "verified-alice"

var tourPrincipal = auth.Principal{Issuer: "https://issuer.tour.example", Subject: "tour-subject-alice"}

// tourVerifiedPerson is tourPrincipalLogin signed in at a browser that holds a verified principal.
func tourVerifiedPerson() tourCaller { return tourPerson(tourPrincipalLogin) }

// tourIdentity is the tour's request identity: the package's header identity (headerIdentity),
// which newRouteTour sets once the tour's database exists, and through the interface production's
// cookie and IAP identities answer (identity.PrincipalIdentity), the verified principal
// tourPrincipal for tourPrincipalLogin and none for any other person.
type tourIdentity struct {
	header identity.HeaderIdentity
}

func (i *tourIdentity) Login(r *http.Request) (string, error) {
	return i.header.Login(r)
}

func (i *tourIdentity) Principal(r *http.Request) (string, auth.Principal, bool, error) {
	email, err := i.header.Login(r)
	if err != nil || email != tourPrincipalLogin {
		return email, auth.Principal{}, false, err
	}
	return email, tourPrincipal, true, nil
}

var _ identity.PrincipalIdentity = (*tourIdentity)(nil)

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
