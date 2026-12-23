package routes

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// If this test fails because it is brittle, delete it.
func TestSignInCallbackAnswersAnUnreadableKeySet503(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		spoil  func(t *testing.T, issuer *oidctest.Issuer)
		status int
	}{
		{"unreadable", func(_ *testing.T, issuer *oidctest.Issuer) {
			issuer.FailKeys(http.StatusServiceUnavailable)
		}, http.StatusServiceUnavailable},
		{"refused", func(t *testing.T, issuer *oidctest.Issuer) {
			issuer.EnableCodeFlow(oidctest.NewKey(t, "signing-key"), rigClientID, "dispatch-secret", "http://dispatch.test/auth/callback")
		}, http.StatusBadGateway},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newSignInRig(t, "")
			rig.issuer.SignInAs(personClaims(rigGroup))
			authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start?next=/issues/CORE-1")
			c.spoil(t, rig.issuer)
			code, state := rig.issuer.Authorize(t, authURL.String())
			response := callbackOn(rig.handler, code, state, stateCookie)
			unavailable := strings.Contains(response.Body.String(), `"code":"SIGNIN_UNAVAILABLE"`)
			if response.Code != c.status || unavailable != (c.status == http.StatusServiceUnavailable) || sessionCookie(response) != nil {
				t.Fatalf("the %s row's callback: %d %s, want %d, SIGNIN_UNAVAILABLE %t, and no session",
					c.name, response.Code, response.Body.String(), c.status, c.status == http.StatusServiceUnavailable)
			}
		})
	}
}
