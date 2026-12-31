//go:build testhooks

package routes_test

import (
	"context"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func brokerCreateProofFixtures() []createProofFixture {
	const relayed = "Dispatch relays the call to the broker and appends no event; the broker keeps its own history"
	var fixtures []createProofFixture
	for _, route := range []string{"POST /api/v1/credential-requests/{id}/approve", "PUT /api/v2/credential-requests/{id}/state"} {
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: "real-broker-launcher-credential", Arm: "approved", Status: http.StatusOK,
			Stores: map[string]int{"broker.launcher_credentials": 1}, EventAbsence: relayed,
			Change: brokerCreateProofChangedCode,
			SetupBroker: brokerCreateProofCall(route, "approved", func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
				code, id := rig.PendingMachineLogin(t)
				return id, map[string]any{"code": code}
			}),
		})
	}
	for _, route := range []string{"POST /api/v1/credential-requests/{id}/dismiss", "PUT /api/v2/credential-requests/{id}/state"} {
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: "real-broker-expired-login-dismissed", Arm: "dismissed", Status: http.StatusOK,
			Stores: map[string]int{"broker.credential_request_dismissals": 1}, EventAbsence: relayed,
			SetupBroker: brokerCreateProofCall(route, "dismissed", func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
				id, _ := rig.ExpiredMachineLogin(t, "keyed-create-expired-host", "BCDF-GHJK")
				return id, nil
			}),
		})
	}
	for _, route := range []string{"POST /api/v1/credential-grants/{id}/revoke", "DELETE /api/v2/credential-grants/{id}"} {
		for _, grant := range []struct {
			variant, reason string
			names           []string
			automatic       int
		}{
			{variant: "automatic-grant", names: []string{"AUTO_TOKEN"}, automatic: 1},
			{variant: "approved-grant-with-an-automatic-name", names: []string{"DEEL_API_KEY", "AUTO_TOKEN"}, automatic: 1},
			{variant: "approved-grant-without-an-automatic-name", names: []string{"DEEL_API_KEY"},
				reason: "a revoke withholds the names that the broker admitted by itself (revoke_approver.go: withhold), and a person decided every name of this request"},
		} {
			fixtures = append(fixtures, createProofFixture{
				Route: route, Variant: "real-broker-" + grant.variant, Status: http.StatusOK, NoCreation: grant.reason,
				Stores: map[string]int{"broker.withheld_secrets": grant.automatic}, EventAbsence: relayed,
				SetupBroker: brokerCreateProofCall(route, "", func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
					session := rig.NewSession(t, apitest.ContractApprover)
					requested := rig.Request(t, session, "a grant that its operator ends", grant.names...)
					if requested.RecordID != nil {
						rig.ApproveOnBrokerPage(t, apitest.ContractApprover, *requested.RecordID)
					}
					var automatic int
					if err := rig.BrokerStore.Pool.QueryRow(t.Context(), `select count(*) from request_secrets where request_id::text = $1 and decision = $2`,
						requested.RequestID, policy.Automatic).Scan(&automatic); err != nil || automatic != grant.automatic {
						t.Fatalf("the request holds %d names that the broker admitted by itself (%v), want %d", automatic, err, grant.automatic)
					}
					return rig.GrantOf(t, session, requested.RequestID), nil
				}),
			})
		}
	}
	return fixtures
}

func brokerExcludedCalls() []createProofFixture {
	denied := func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
		code, id := rig.PendingMachineLogin(t)
		return id, map[string]any{"code": code}
	}
	lookedUp := func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
		return "", map[string]any{"code": rig.UnreadMachineLogin(t)}
	}
	loggedIn := func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
		id, _ := rig.ApproveMachineLogin(t, apitest.ContractApprover, "keyed-create-revoked-host")
		return id, nil
	}
	signedIn := func(t *testing.T, rig *apitest.ContractRig) (string, map[string]any) {
		thumbprint, err := proof.Thumbprint(&apitest.ContractSigningKey(t).PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		var id string
		if err := rig.BrokerStore.Pool.QueryRow(t.Context(), `insert into person_signins (person, thumbprint, machine_account)
			values ($1, $2, 'keyed-create-box') returning id::text`, apitest.ContractApprover, thumbprint).Scan(&id); err != nil {
			t.Fatalf("store a sign-in: %v", err)
		}
		return id, nil
	}
	var calls []createProofFixture
	for _, call := range []struct {
		route, arm string
		decisions  int
		status     int
		setup      func(*testing.T, *apitest.ContractRig) (string, map[string]any)
	}{
		{"POST /api/v1/credential-requests/{id}/deny", "denied", 1, http.StatusOK, denied},
		{"PUT /api/v2/credential-requests/{id}/state", "denied", 1, http.StatusOK, denied},
		{"POST /api/v1/credential-requests/machine-lookup", "", 0, http.StatusOK, lookedUp},
		{"POST /api/v2/machine-login-lookups", "", 0, http.StatusOK, lookedUp},
		{"POST /api/v1/machine-logins/{id}/revoke", "", 0, http.StatusOK, loggedIn},
		{"DELETE /api/v2/machine-logins/{id}", "", 0, http.StatusNoContent, loggedIn},
		{"POST /api/v1/signins/{id}/revoke", "", 0, http.StatusOK, signedIn},
		{"DELETE /api/v2/me/signins/{id}", "", 0, http.StatusOK, signedIn},
	} {
		calls = append(calls, createProofFixture{
			Route: call.route, Variant: "real-broker", Arm: call.arm, Status: call.status,
			SetupBroker: brokerCreateProofCall(call.route, call.arm, call.setup),
			Stores:      map[string]int{"broker.person_signins": 0, "broker.credential_request_events": call.decisions},
		})
	}
	return calls
}

func brokerCreateProofCall(route, state string, setup func(*testing.T, *apitest.ContractRig) (string, map[string]any)) func(*testing.T) (*testserver.RouteTour, testserver.TourRequest, *pgxpool.Pool) {
	return func(t *testing.T) (*testserver.RouteTour, testserver.TourRequest, *pgxpool.Pool) {
		t.Helper()
		rig, tour := brokerCreateProofRig(t)
		id, body := setup(t, rig)
		request := testserver.TourRequest{Path: map[string]string{"id": id}, As: testserver.TourPerson(apitest.ContractApprover)}
		if strings.HasSuffix(route, "/state") {
			body = maps.Clone(body)
			if body == nil {
				body = map[string]any{}
			}
			body["state"] = state
		}
		if body != nil {
			request.Body = body
		}
		return tour, request, rig.BrokerStore.Pool
	}
}

func brokerCreateProofRig(t *testing.T) (*apitest.ContractRig, *testserver.RouteTour) {
	t.Helper()
	for _, name := range []string{brokerstoretest.DatabaseURLEnv, storetest.DatabaseURLEnv} {
		if os.Getenv(name) == "" {
			t.Fatalf("the real broker keyed-create proof requires %s", name)
		}
	}
	rig := testserver.NewContractRig(t)

	database := storetest.Open(t)
	broker, documentClock := events.NewBroker(), clocktest.Held()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Clock: documentClock,
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shutdown broker proof document service: %v", err)
		}
	})
	apitest.SeedPeople(t, database, apitest.ContractApprover)
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: apitest.HeaderIdentity(database), ServerURL: apitest.TestServerURL,
		Docs: documents, Events: broker,
		AgentSecretsURL: rig.BrokerURL, AgentSecretsTokenFile: apitest.AccountTokenFile(t, rig.DispatchToken),
	})
	if err != nil {
		t.Fatalf("new broker proof Dispatch dependencies: %v", err)
	}
	client := deps.AgentSecrets.HTTP
	client.Transport = oidc.NewArmedTransport(client.Transport, testwait.BoundArm(t), client.Timeout)
	client.Timeout = 0
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testserver.RegisterQuietServerUntil(apitest.CleanupsOf(t), database, served, documents, documentClock, mux, false)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	tour := &testserver.RouteTour{Handler: mux, Database: database, Served: served}
	return rig, tour
}

func brokerCreateProofChangedCode(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	body, ok := request.Body.(map[string]any)
	if !ok {
		t.Fatal("the broker approval fixture needs an object body")
	}
	code, ok := body["code"].(string)
	if !ok || code == "" {
		t.Fatal("the broker approval fixture needs its valid machine-login code")
	}
	changed := strings.ToLower(strings.ReplaceAll(code, "-", ""))
	if changed == code || oauth.NormalizeUserCode(changed) != oauth.NormalizeUserCode(code) {
		t.Fatal("the broker approval body change must preserve the valid normalized code")
	}
	request.Body = maps.Clone(body)
	request.Body.(map[string]any)["code"] = changed
	return request
}
