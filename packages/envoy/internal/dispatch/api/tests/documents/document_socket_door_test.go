//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func credentialsIn(headers http.Header) []string {
	var credentials []string
	for _, authorization := range headers.Values("Authorization") {
		if _, token, _ := strings.Cut(authorization, " "); token != "" {
			credentials = append(credentials, token)
		}
	}
	for _, proof := range headers.Values("DPoP") {
		if proof != "" {
			credentials = append(credentials, proof)
		}
	}
	for _, cookie := range (&http.Request{Header: headers}).Cookies() {
		credentials = append(credentials, cookie.Value)
	}
	return credentials
}

func TestADocumentSocketRefusesEachCredentialItDoesNotAdmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const sharedBearer = "Bearer agent-token"

	served := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil, verifyingServiceAccounts, withBrokerTokenServer)
	served.CreateSpec(t)
	door := openedDoor(t, served.Server, served.ArtifactID, served.Cookie)
	broker := served.Broker
	caller := testserver.NewBrokerCaller(t)
	writer := apitest.MintPersonalToken(t, served.Tokens.Handler, apitest.BrokerTestPerson, "a writer", []string{model.ScopePerson}).Token
	reader := testserver.ReadOnlyPersonalTokens(t, served.Tokens)[0].Token
	serviceAccount := served.ServiceTokens.MintMethod(t, apitest.ServiceTokenAudience)
	if err := served.Sessions.RevokeSessions(ctx, apitest.DocumentSocketPerson); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	ended := http.Header{"Cookie": {served.Cookie.Name + "=" + served.Cookie.Value}}

	limited := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
	}))
	limited.CreateSpec(t)
	limitedDoor := openedDoor(t, limited.Server, limited.ArtifactID, limited.Cookie)

	refused := "http://" + testport.Refused(t)
	unanswered := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) { o.BrokerURL = refused }))
	unanswered.CreateSpec(t)
	unansweredDoor := openedDoor(t, unanswered.Server, unanswered.ArtifactID, unanswered.Cookie)

	pooled := testserver.NewDocumentSocketRig(t, time.Hour, clocktest.New(time.Now()))
	pooledDoor := openedDoor(t, pooled.Server, pooled.ArtifactID, pooled.Cookie)
	if _, err := pooled.Database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, pooled.Email); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	pooled.Pool.FailToken(http.StatusServiceUnavailable, "")
	lapsed := http.Header{"Cookie": {pooled.Cookie.Name + "=" + pooled.Cookie.Value}}

	beside := func(cookie http.Header, authorization string) http.Header {
		headers := cookie.Clone()
		headers.Set("Authorization", authorization)
		return headers
	}
	alone := func(headers http.Header) func(*testing.T) http.Header {
		return func(*testing.T) http.Header { return headers }
	}
	live := func(token string) string {
		broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
		return token
	}
	withBadParameter := func(door socketDoor) socketDoor {
		door.url += "?schema_version=%00"
		return door
	}

	for _, row := range []struct {
		name       string
		door       socketDoor
		headers    func(t *testing.T) http.Header
		status     int
		code       string
		retryAfter string
	}{
		{name: "no credential", door: door, headers: alone(http.Header{}),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "no credential and an unstorable parameter", door: withBadParameter(door), headers: alone(http.Header{}),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "an ended cookie and an unstorable parameter", door: withBadParameter(door), headers: alone(ended),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a lapsed cookie and an unstorable parameter", door: withBadParameter(pooledDoor), headers: alone(lapsed),
			status: http.StatusServiceUnavailable, code: "SIGNIN_UNAVAILABLE"},
		{name: "a cookie whose session ended", door: door, headers: alone(ended),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a cookie whose lapsed confirmation the issuer cannot renew", door: pooledDoor, headers: alone(lapsed),
			status: http.StatusServiceUnavailable, code: "SIGNIN_UNAVAILABLE"},
		{name: "the same lapsed cookie with the shared bearer beside it", door: pooledDoor, headers: alone(beside(lapsed, sharedBearer)),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a cookie whose session ended, with the shared bearer beside it", door: door, headers: alone(beside(ended, sharedBearer)),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "the shared bearer", door: door, headers: alone(http.Header{"Authorization": {sharedBearer}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "the shared bearer with X-Dispatch-Actor", door: door, headers: alone(http.Header{
			"Authorization":    {sharedBearer},
			"X-Dispatch-Actor": {`{"kind":"session","id":"ses_the_shared_bearer_names"}`},
		}), status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a personal agent token that writes", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + writer}}),
			status: http.StatusSwitchingProtocols},
		{name: "a personal read-only token without person", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + reader}}),
			status: http.StatusUnauthorized, code: "UNAUTHORIZED"},
		{name: "a service-account token on a server that verifies them", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + serviceAccount}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a read-only broker token", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-read-only-token-at-the-door"
			broker.Says(token, apitest.ReadOnlyToken(caller.Jkt))
			return door.Presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "READ_ONLY_TOKEN"},
		{name: "a read-only broker token that carries a cut", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-cut-token-at-the-door"
			broker.Says(token, apitest.CutTokenAnswer(t, caller.Jkt, asof.CutAt(time.Now().Add(-time.Hour))))
			return door.Presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "AS_OF_TOKEN_NOT_SERVED"},
		{name: "a results token", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-results-token-at-the-door"
			broker.Says(token, apitest.ResultsOnlyToken(caller.Jkt, "TEST"))
			return door.Presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "an approve-only token", door: door, headers: func(t *testing.T) http.Header {
			const token = "an-approve-only-token-at-the-door"
			broker.Says(token, apitest.ApproveOnlyAnswer(caller.Jkt))
			return door.Presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "APPROVE_ONLY_TOKEN"},
		{name: "a broker token that names no session", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-machine-logins-own-token-at-the-door"
			broker.Says(token, apitest.MachineLoginToken(caller.Jkt))
			return door.Presenting(t, caller, token)
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_A_SESSION"},
		{name: "a DPoP token with no proof", door: door, headers: func(*testing.T) http.Header {
			return http.Header{"Authorization": {"DPoP " + live("a-live-token-with-no-proof")}}
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a spent proof", door: door, headers: func(t *testing.T) http.Header {
			spent := door.Presenting(t, caller, live("a-token-whose-upgrade-spent-its-proof"))
			if admitted := door.knock(t, spent); !admitted.opened {
				t.Errorf("the upgrade whose proof the row presents again answered %d %s, want 101: only an admitted upgrade spends its proof",
					admitted.status, strings.TrimSpace(admitted.body))
			}
			return spent
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a proof naming another target", door: door, headers: func(t *testing.T) http.Header {
			return apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, live("a-token-proved-for-another-target"), nil))
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a proof signed by another key", door: door, headers: func(t *testing.T) http.Header {
			return door.Presenting(t, testserver.NewBrokerCaller(t), live("a-token-bound-to-another-key"))
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_KEY_MISMATCH"},
		{name: "a token the broker does not hold live", door: door, headers: func(t *testing.T) http.Header {
			return door.Presenting(t, caller, "a-token-the-broker-never-issued")
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "a source whose bucket is empty", door: limitedDoor, headers: func(t *testing.T) http.Header {
			spend, err := http.NewRequestWithContext(t.Context(), http.MethodGet, limited.Server.URL+"/api/v1/whoami", nil)
			if err != nil {
				t.Fatalf("build the request that empties the bucket: %v", err)
			}
			spend.Header = apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", "a-token-that-empties-the-bucket", nil))
			response, err := limited.Server.Client().Do(spend)
			if err != nil {
				t.Fatalf("GET /api/v1/whoami to empty the bucket: %v", err)
			}
			defer response.Body.Close()
			var refusal apitest.RefusalAnswer
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil || response.StatusCode != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
				t.Fatalf("the request that empties the bucket answered %d %+v (%v), want 401 BROKER_TOKEN_NOT_ACTIVE", response.StatusCode, refusal, err)
			}
			return limitedDoor.Presenting(t, caller, "a-token-the-empty-bucket-turns-away")
		}, status: http.StatusTooManyRequests, code: "BROKER_TOKEN_RATE_LIMITED", retryAfter: "60"},
		{name: "a broker that does not answer", door: unansweredDoor, headers: func(t *testing.T) http.Header {
			return unansweredDoor.Presenting(t, caller, "a-token-no-broker-answers-for")
		}, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
		{name: "a DPoP token on a server with no broker configured", door: pooledDoor, headers: func(t *testing.T) http.Header {
			return pooledDoor.Presenting(t, caller, "a-token-nobody-here-decides")
		}, status: http.StatusUnauthorized, code: "UNAUTHORIZED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			headers := row.headers(t)
			answer := row.door.knock(t, headers)
			if row.status == http.StatusSwitchingProtocols {
				if !answer.opened || answer.header.Get(docs.ProcessHeader) != row.door.process {
					t.Fatalf("the upgrade answered %d %s with process %q, want 101 naming %q", answer.status, answer.body, answer.header.Get(docs.ProcessHeader), row.door.process)
				}
				return
			}
			if answer.opened {
				t.Fatalf("the socket opened (%d), want the upgrade refused %d %s", answer.status, row.status, row.code)
			}
			var refusal apitest.RefusalAnswer
			if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != row.status || refusal.Code != row.code {
				t.Errorf("answered %d %s, want %d %s as JSON", answer.status, strings.TrimSpace(answer.body), row.status, row.code)
			}
			if named := answer.header.Get(docs.ProcessHeader); named != row.door.process {
				t.Errorf("the refusal names the process %q in %s, want %q, the one this server's document service named on its 101", named, docs.ProcessHeader, row.door.process)
			}
			for _, credential := range credentialsIn(headers) {
				if strings.Contains(answer.body, credential) {
					t.Errorf("the refusal repeats the credential %q the upgrade carried: %s", credential, answer.body)
				}
			}
			if row.retryAfter != "" && answer.header.Get("Retry-After") != row.retryAfter {
				t.Errorf("Retry-After = %q, want %q, the bucket's refill in whole seconds", answer.header.Get("Retry-After"), row.retryAfter)
			}
		})
	}
}
