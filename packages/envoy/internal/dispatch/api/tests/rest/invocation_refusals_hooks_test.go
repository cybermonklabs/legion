//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestInvocationRefusalNamesStepsThatWroteOutsideTheDatabase(t *testing.T) {
	t.Parallel()
	secrets := apitest.NewTourSecretsBroker(t)
	stream := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: secrets.Server.URL, AgentStream: stream})
	send := func(method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.WithPerson(apitest.BrokerRequest(t, method, "/api/v2"+path, body, "", ""), "alice")
		request.Header.Set(contracts.DispatchInvocationIDHeader, "outside-effects")
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	looksUp := func(id string) {
		secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, map[string]string{
			"record_id": id, "kind": "launcher_credential", "state": "pending", "approver": "alice",
		})
	}
	var taken []string
	for _, step := range []struct {
		name, method, path string
		body               any
		broker             string
	}{
		{"denial", http.MethodPut, "/credential-requests/%s/state", map[string]any{"state": "denied", "code": "ABCD-EFGH"}, "/v1/credential-requests/%s/deny"},
		{"dismissal", http.MethodPut, "/credential-requests/%s/state", map[string]any{"state": "dismissed"}, "/v1/credential-requests/%s/dismiss"},
		{"grant", http.MethodDelete, "/credential-grants/%s", nil, "/v1/grants/%s/revoke-by-approver"},
		{"machine-login", http.MethodDelete, "/machine-logins/%s", nil, "/v1/launcher-credentials/%s/revoke-by-approver"},
		{"sign-in", http.MethodDelete, "/me/signins/%s", nil, "/v1/person-signins/%s/revoke"},
	} {
		id := uuid.NewString()
		looksUp(id)
		if response := send(step.method, fmt.Sprintf(step.path, id), step.body, step.name); response.Code/100 != 2 {
			t.Fatalf("%s: %d %s, want it taken", step.name, response.Code, response.Body)
		}
		taken = append(taken, step.name)
		id = uuid.NewString()
		looksUp(id)
		secrets.Answer(http.MethodPost, fmt.Sprintf(step.broker, id), http.StatusNotFound, map[string]string{"code": core.BrokerNotFoundCodeForTest, "error": "no such record"})
		if response := send(step.method, fmt.Sprintf(step.path, id), step.body, step.name+"-refused"); response.Code < http.StatusBadRequest {
			t.Fatalf("%s that the broker refuses: %d %s, want a refusal", step.name, response.Code, response.Body)
		}
	}
	codeless := uuid.NewString()
	secrets.Answer(http.MethodPost, "/v1/credential-requests/"+codeless+"/approve", http.StatusBadRequest,
		map[string]string{"code": "CODE_REQUIRED", "error": "code is required to decide a machine login"})
	if response := send(http.MethodPut, "/credential-requests/"+codeless+"/state", map[string]any{"state": "approved"}, "approval-with-no-code"); response.Code != http.StatusBadRequest {
		t.Fatalf("an approval with no code: %d %s, want the broker's 400", response.Code, response.Body)
	}
	for _, stop := range []struct {
		name, frame string
		status      int
	}{
		{"stop", `{"v":1,"outcome":"stopped","withdrawn":[]}`, http.StatusOK},
		{"stop-of-nothing", `{"v":1,"outcome":"nothing_to_stop"}`, http.StatusOK},
		{"stop-unreadable", `{}`, http.StatusConflict},
	} {
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(stop.frame))
		if response := send(http.MethodPost, apitest.InterruptTestPath, api.AgentInterruptInputForTest{TurnID: "turn"}, stop.name); response.Code != stop.status {
			t.Fatalf("%s: %d %s, want %d", stop.name, response.Code, response.Body, stop.status)
		}
		taken = append(taken, stop.name)
	}

	refused := send(http.MethodDelete, "/comments/"+uuid.NewString(), nil, "refused")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("the refused step: %d %s, want 404", refused.Code, refused.Body)
	}
	var named []string
	for _, step := range apitest.DecodeBody[struct{ Steps []struct{ Key string } }](t, refused).Steps {
		named = append(named, step.Key)
	}
	if !slices.Equal(named, taken) {
		t.Errorf("the refusal names %q, want the steps that landed or may have, %q", named, taken)
	}
}

func TestAStepThatMayHaveWrittenOutsideTheDatabaseReadsAsRecovered(t *testing.T) {
	t.Parallel()
	const dropped, held = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	const refused = "33333333-3333-4333-8333-333333333333"
	var asked sync.Map
	taken, release := make(chan struct{}), make(chan struct{})
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, again := asked.LoadOrStore(r.URL.Path, true); !again {
			switch {
			case strings.Contains(r.URL.Path, dropped), strings.Contains(r.URL.Path, refused):
				panic(http.ErrAbortHandler)
			case strings.Contains(r.URL.Path, held):
				close(taken)
				<-release
			}
		} else if strings.Contains(r.URL.Path, refused) {
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"code": core.BrokerNotFoundCodeForTest, "error": "no such record"})
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{"state": "revoked"})
	}))
	testcleanup.Add(t, broker.Close)
	free := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: broker.URL})
	send := func(method, path, key string) *httptest.ResponseRecorder {
		request := apitest.WithPerson(apitest.BrokerRequest(t, method, "/api/v2"+path, nil, "", ""), "alice")
		if method != http.MethodGet {
			request.Header.Set(contracts.DispatchInvocationIDHeader, "may-have-landed")
			request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("b", 64))
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	revoke := func(id, key string) *httptest.ResponseRecorder {
		return send(http.MethodDelete, "/credential-grants/"+id, key)
	}
	refusals := 0
	requireStep := func(when, key, state string, status int) {
		t.Helper()
		refusals++
		later := send(http.MethodDelete, "/comments/"+uuid.NewString(), fmt.Sprintf("later-%d", refusals))
		for where, response := range map[string]*httptest.ResponseRecorder{
			"a later refusal": later, "the invocation's read": send(http.MethodGet, "/me/invocations/may-have-landed", ""),
		} {
			var found []string
			for _, step := range apitest.DecodeBody[struct {
				Steps []struct {
					Key, State string
					Status     *int
				}
			}](t, response).Steps {
				if step.Key == key {
					code := 0
					if step.Status != nil {
						code = *step.Status
					}
					found = append(found, fmt.Sprintf("%s %d", step.State, code))
				}
			}
			if want := []string{fmt.Sprintf("%s %d", state, status)}; !slices.Equal(found, want) {
				t.Errorf("%s: %s shows %s as %q, want %q: %s", when, where, key, found, want, response.Body)
			}
		}
	}

	if response := revoke(dropped, "dropped"); response.Code < http.StatusInternalServerError {
		t.Fatalf("a revoke whose answer was lost: %d %s, want a 5xx", response.Code, response.Body)
	}
	requireStep("the broker's answer was lost", "dropped", api.InvocationStateRecoveredForTest, 0)
	if response := revoke(dropped, "dropped"); response.Code != http.StatusNoContent {
		t.Fatalf("the repeat of the lost revoke: %d %s, want 204", response.Code, response.Body)
	}
	requireStep("the lost revoke was repeated", "dropped", api.InvocationStateAnsweredForTest, http.StatusNoContent)

	if response := revoke(refused, "refused"); response.Code < http.StatusInternalServerError {
		t.Fatalf("a second revoke whose answer was lost: %d %s, want a 5xx", response.Code, response.Body)
	}
	if response := revoke(refused, "refused"); response.Code != http.StatusNotFound {
		t.Fatalf("the repeat that the broker refuses: %d %s, want 404", response.Code, response.Body)
	}
	requireStep("the repeat of a lost revoke was refused", "refused", api.InvocationStateAnsweredForTest, http.StatusNotFound)

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- revoke(held, "held") }()
	testwait.Receive(t, "the broker's receipt of the held revoke", taken)
	requireStep("the broker holds the answer", "held", api.InvocationStateInFlightForTest, 0)
	if _, err := database.Pool.Exec(t.Context(), `update request_keys k set leased_at = now() - interval '1 hour'
		from request_invocation_steps s
		where s.login = k.login and s.physical_key = k.idempotency_key and s.step_key = 'held'`); err != nil {
		t.Fatalf("lapse the lease of the held revoke: %v", err)
	}
	requireStep("the lease of the held revoke lapsed", "held", api.InvocationStateRecoveredForTest, 0)
	if response := revoke(held, "held"); response.Code != http.StatusNoContent {
		t.Fatalf("the repeat of the held revoke: %d %s, want 204", response.Code, response.Body)
	}
	free()
	apitest.AwaitResponse(t, first)
	requireStep("the held revoke was repeated", "held", api.InvocationStateAnsweredForTest, http.StatusNoContent)
}
