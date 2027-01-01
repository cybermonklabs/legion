//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestARequestManagesPushSubscriptionsAsTheOwner(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	const aliceAsk = "70000000-0000-0000-0000-000000000011"
	const bobAsk = "70000000-0000-0000-0000-000000000012"
	pushSQL(t, database, `insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', 'alice')`)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"bob"}', 'U')`)
	pushSQL(t, database, `insert into asks (id, issue_key, author, question, asked_of)
		values ($1, 'PUSH-1', '{"kind":"user","id":"bob"}', 'Ship it?', 'alice'),
		($2, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Check it?', 'bob')`, aliceAsk, bobAsk)
	handler := testserver.RoutesOnRequests(t, database, served,
		"POST "+apitest.PushSubscriptionsPath, "DELETE "+apitest.PushSubscriptionsPath+"/{id}")
	register := func(login string) {
		t.Helper()
		apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath,
			login, apitest.TestServerURL, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")), http.StatusOK)
	}
	remove := func(login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PushTestRequest(t, handler, http.MethodDelete, apitest.PushSubscriptionsPath+"/"+apitest.PushTestEndpointID,
			login, apitest.TestServerURL, nil)
	}

	register("alice")
	if waits, hers := apitest.CountRows(t, database, `select count(*) from push_waits`),
		apitest.CountRows(t, database, `select count(*) from push_waits where login = 'alice' and ask_id = $1`, aliceAsk); waits != 1 || hers != 1 {
		t.Fatalf("Alice's first device left %d waits, %d of them for her question; want that one alone", waits, hers)
	}
	pushSQL(t, database, `insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at) values ($1, 'alice', $2, now(), now())`,
		aliceAsk, apitest.PushTestEndpoint)
	register("bob")
	if left := apitest.CountRows(t, database, `select count(*) from push_deliveries`); left != 0 {
		t.Errorf("the endpoint that Bob took over keeps %d of Alice's deliveries, want none", left)
	}
	apitest.RequireRefused(t, remove("alice"), http.StatusNotFound, "PUSH_SUBSCRIPTION_NOT_FOUND")
	if got := pushEndpoints(t, database, "bob"); !slices.Equal(got, []string{apitest.PushTestEndpoint}) {
		t.Errorf("Bob's endpoints after Alice's delete are %v, want the one he registered", got)
	}
	apitest.WantStatus(t, "push response", remove("bob"), http.StatusNoContent)
	if left := apitest.CountRows(t, database, `select count(*) from push_subscriptions`); left != 0 {
		t.Errorf("Bob's delete left %d subscriptions, want none", left)
	}
}
