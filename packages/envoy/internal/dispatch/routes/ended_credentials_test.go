//go:build testhooks

package routes

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
)

// TestACredentialThatEndedOpensNoRoute sends the requests of TestEveryAuthenticatedAnswerNamesItsCaller,
// which shows that each of them reaches its route's caller, with three credentials that Dispatch
// accepted until they ended. A route that reads no credential answers them as it answers no credential.
// Each other route answers 401, but for the two posts of a GitHub link, which answer 403 to every
// request with an Authorization header. The four routes that read a browser's sign-in alone answer an
// ended bearer as they answer no credential, NO_IDENTITY.
func TestACredentialThatEndedOpensNoRoute(t *testing.T) {
	t.Parallel()
	const left = 5 * time.Second
	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	rig := newCallerRig(t, func(options *ciphertoken.Options) {
		options.Now = now
		options.AddressLimit = ciphertoken.DefaultAddressLimit
		options.AddressLimit.Burst = 100_000
	})
	rig.served = rig.router.enforceCookieOrigin(rig.mux)
	alice := rig.withMe(t, rig.cookie(t, "alice's cookie", callerAlice, testSigningKey))
	room := rig.document(t, alice)

	const expired = "caller-header-expired-token"
	broker := rig.withMe(t, rig.brokerToken("a session's broker token that expired", expired, ciphertoken.Introspection{
		Active:       true,
		Session:      callerSession,
		Person:       callerAlice,
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{callerProject},
		Scope:        "dispatch.write",
		ExpiresAt:    now().Add(left).Unix(),
		ValidFor:     new(int64(left / time.Second)),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   rig.holder.JKT(),
	}))
	rig.broker.Says(expired, ciphertoken.Introspection{Active: false})
	ahead.Store(int64(left))

	personal := rig.withMe(t, bearer("a personal token that was revoked", rig.personalToken(t, alice, "ended", "person", "approve")))
	var tokens struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	listed := rig.send(t, alice, http.MethodGet, "/api/v2/me/agent-tokens", "", http.StatusOK)
	if err := json.Unmarshal(listed.Body.Bytes(), &tokens); err != nil || len(tokens.Items) != 1 {
		t.Fatalf("alice's tokens are %s (%v), want the one that she made", listed.Body.String(), err)
	}
	rig.send(t, alice, http.MethodDelete, "/api/v2/me/agent-tokens/"+tokens.Items[0].ID, "", http.StatusNoContent)

	cookie := rig.withMe(t, rig.cookie(t, "the cookie of a browser that signed out", callerBob, testSigningKey))
	rig.send(t, cookie, http.MethodPost, "/auth/logout", "", http.StatusOK)

	ended := []struct {
		credential callerCredential
		bearer     bool
		code       string
	}{
		{broker, true, "BROKER_TOKEN_NOT_ACTIVE"},
		{personal, true, "TOKEN_REVOKED"},
		{cookie, false, "NO_IDENTITY"},
	}
	signInAlone := []string{"POST /auth/logout", githubapi.Prefix, "POST " + rumForwardPath, "POST " + api.RUMForward.Pattern}
	started := time.Now()
	walk := &callerWalk{rig: rig}
	refused, open := 0, 0
	patterns, _ := walk.eachRow(t, room, func(pattern string, row callerRow) {
		for _, probe := range row.probes {
			readsNone := row.noCaller != "" || row.takes == nil && pattern != "POST "+githubLinkCompletePath
			want := http.StatusUnauthorized
			if readsNone {
				answer, failed := walk.send(t, row, probe, nil)
				if failed != "" {
					walk.fail(pattern, "with no credential: %s", failed)
					continue
				}
				want = answer.status
			}
			for _, one := range ended {
				walk.requests++
				at := pattern + ": " + probe.method + " " + probe.path + " with " + one.credential.name
				answer, failed := walk.send(t, row, probe, &one.credential)
				if failed != "" {
					walk.fail(at, "%s", failed)
					continue
				}
				wanted, code := want, one.code
				if one.bearer && slices.Contains(signInAlone, pattern) {
					code = "NO_IDENTITY"
				}
				if one.bearer && (pattern == "POST "+githubLinkStartPath || pattern == "POST "+githubLinkCompletePath) {
					wanted, code = http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED"
				}
				if answer.status != wanted || !readsNone && !strings.Contains(string(answer.body), code) {
					walk.fail(at, "answered %d %.200s, want %d %s", answer.status, answer.body, wanted, code)
				}
				if values := answer.header.Values(callerheadertest.Header); len(values) > 0 {
					walk.fail(at, "the answer names a caller, %q", values)
				}
				if readsNone {
					open++
				} else {
					refused++
				}
			}
		}
	})
	rig.send(t, alice, http.MethodGet, "/api/v2/me", "", http.StatusOK)

	t.Logf("sent %d requests to %d mounted patterns in %s: %d to routes that need a login, %d to routes that read none",
		walk.requests, patterns, time.Since(started).Round(time.Millisecond), refused, open)
	if len(walk.failures) > 0 {
		t.Errorf("%d answers to a credential that ended:\n%s", len(walk.failures), strings.Join(walk.failures, "\n"))
	}
}
