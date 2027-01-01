//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestBrokerApprovalKeepsTheAdmittedKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		changeKey  bool
		wantStatus int
		wantRelays int
	}{
		{name: "same key", wantStatus: http.StatusOK, wantRelays: 1},
		{name: "changed key", changeKey: true, wantStatus: http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := testserver.NewGoogleHold(t)
			const person = "ada@" + testserver.HoldTestDomain
			hold.SignIn(person, "g-ada")
			broker := apitest.NewFakeBrokerRig(t)
			stub := ciphertokentest.NewStubBroker(t)
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: hold.Database, Standing: hold.Membership,
				IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: broker.Server.URL, BrokerTokens: apitest.StubBrokerTokens(t, stub)},
			})
			caller := testserver.NewBrokerCaller(t)
			const token = "the-broker-token-for-the-decision"
			answer := apitest.ApproveOnlyAnswer(caller.Jkt)
			answer.Person = person
			stub.Says(token, answer)
			if row.changeKey {
				fresh := answer
				fresh.Thumbprint = testserver.NewBrokerCaller(t).Jkt
				served.Deps.TestHooks.BrokerTokenAdmitted = func(context.Context) { stub.Says(token, fresh) }
			}
			const decision = "/v1/credential-requests/rec1/approve"
			got := serveHeldRequest(handler, caller.Presenting(t, http.MethodPost, "/api"+decision, token, map[string]string{"code": "ABCD-1234"}))
			if got.Code != row.wantStatus {
				t.Fatalf("broker approval = HTTP %d %s, want %d", got.Code, got.Body, row.wantStatus)
			}
			if row.changeKey && apitest.GateRefusalOf(got).Code != "BROKER_TOKEN_KEY_MISMATCH" {
				t.Fatalf("broker approval = HTTP %d %s, want BROKER_TOKEN_KEY_MISMATCH", got.Code, got.Body)
			}
			if asked := stub.Count(); asked != 2 {
				t.Fatalf("broker answered %d introspections, want admission and credential-write checks", asked)
			}
			relays := 0
			for _, call := range broker.RelaysSince(0) {
				if call.Route == "POST "+decision {
					relays++
				}
			}
			if relays != row.wantRelays {
				t.Fatalf("broker received %d approvals, want %d", relays, row.wantRelays)
			}
		})
	}
}
