//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheAPIAdmitsAProofAtAnOriginTheVerifierLists(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t, func(o *ciphertoken.Options) { o.Origins = append(o.Origins, readersServed) })
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-the-broker-issued"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	for _, row := range []struct {
		name, origin string
		admitted     bool
	}{
		{"the canonical address", apitest.TestServerURL, true},
		{"a served address", readersServed, true},
		{"an address the verifier does not list", readersUnrelated, false},
	} {
		for _, host := range []string{strings.TrimPrefix(row.origin, "https://"), "a.example.test"} {
			t.Run(row.name+" at Host "+host, func(t *testing.T) {
				const path = "/api/v2/me"
				signed := caller.Caller.Signed(t, http.MethodGet, row.origin+path, token)
				request := apitest.BrokerRequest(t, http.MethodGet, path, nil, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
				request.Host = host
				response := rig.Serve(request)
				if !row.admitted {
					if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_PROOF_INVALID" {
						t.Fatalf("GET /api/v2/me with a proof naming %s: status=%d body=%s, want 401 BROKER_TOKEN_PROOF_INVALID", row.origin, response.Code, response.Body.String())
					}
					return
				}
				if response.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/me with a proof naming %s: status=%d body=%s, want 200", row.origin, response.Code, response.Body.String())
				}
				if answer := apitest.DecodeBody[apitest.WhoamiAnswer](t, response); answer.Kind != "agent" || answer.Session == nil || *answer.Session != apitest.BrokerTestSession {
					t.Fatalf("GET /api/v2/me with a proof naming %s = %+v, want the session the token names", row.origin, answer)
				}
			})
		}
	}
}
