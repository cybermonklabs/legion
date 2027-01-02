//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestPushSubscriptionsAnswerTheSameInEachStateOfRowSecurity turns push on and off for one browser, beside a request pool: for
// a full member, for one who isn't on the list of the private project, and for one who is limited in two of the three states.
// The first device of each baselines the questions that wait for them and that they see, and a limited member gets no push.
// At the end a request may read only the caller's own row of people, and lock none, which changes nothing. With a question
// hidden from the role of requests, the baseline misses it.
func TestPushSubscriptionsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const full, stranger, limited = apitest.BrokerTestPerson, "dave@example.com", "carol@example.com"
	const turnsOn, turnsOff = "POST " + apitest.PushSubscriptionsPath, "DELETE " + apitest.PushSubscriptionsPath + "/{id}"
	public, private := map[string]string{}, map[string]string{}
	for index, person := range []string{full, stranger, limited} {
		public[person], private[person] = fmt.Sprintf("70000000-0000-0000-0000-00000000010%d", index), fmt.Sprintf("70000000-0000-0000-0000-00000000020%d", index)
	}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		PushPublicKey: apitest.PushTestPublicKey, Tracer: tracer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for _, person := range []string{stranger, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", apitest.BrokerTestProject)
	}
	for project, asks := range map[string]map[string]string{apitest.BrokerTestProject: public, apitest.PrivateTestProject: private} {
		issue := rig.Issue(t, project, "Release plan of "+project, nil)
		for person, ask := range asks {
			pushSQL(t, rig.Database, `insert into asks (id, issue_key, author, question, asked_of) values ($1, $2, '{"kind":"user","id":"bob"}', 'Ship it?', $3)`, ask, issue, person)
		}
	}
	rig.MakePrivate(t)
	handler := tracer.HandlersOf(t, rig.Served, roles.Load, turnsOn, turnsOff)
	waits := func(person string) []string {
		t.Helper()
		rows, err := rig.Database.Pool.Query(t.Context(), `select ask_id::text from push_waits where login = $1 order by ask_id`, person)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	enrollments := 0
	turnOn := func(when, person string, baseline ...string) {
		t.Helper()
		enrollments++
		key := fmt.Sprintf("enrollment-%d", enrollments)
		send := func() *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.PushSubscriptionsPath, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"), person)
			request.Header.Set("Origin", apitest.TestServerURL)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return apitest.ServedBy(handler, request)
		}
		answer := send()
		apitest.RequireTaken(t, when+", "+person+" turns push on", answer, http.StatusOK)
		if marked := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login = $1 and idempotency_key = $2 and committed_at is not null`, person, key); marked != 1 {
			t.Errorf("%s, %s's enrollment left %d keys marked as committed, want one", when, person, marked)
		}
		apitest.RequireAnswerAgain(t, when+", "+person+"'s repeated enrollment", answer, send())
		if got := apitest.DecodeBody[struct{ ID string }](t, answer).ID; got != apitest.PushTestEndpointID {
			t.Errorf("%s, %s turned push on and got the id %q, want %q", when, person, got, apitest.PushTestEndpointID)
		}
		if got := pushEndpoints(t, rig.Database, person); !slices.Equal(got, []string{apitest.PushTestEndpoint}) {
			t.Errorf("%s, %s has the devices %v, want the one that they turned on", when, person, got)
		}
		if got := waits(person); !slices.Equal(got, baseline) {
			t.Errorf("%s, the first device of %s baselined the questions %v, want %v", when, person, got, baseline)
		}
	}
	turnOff := func(person string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.PushTestRequest(t, handler, http.MethodDelete, apitest.PushSubscriptionsPath+"/"+apitest.PushTestEndpointID, person, apitest.TestServerURL, nil)
	}
	forget := func() { pushSQL(t, rig.Database, `truncate push_subscriptions, push_waits, push_deliveries`) }
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		forget()
		tracer.Take()
		seenByLimited := []string{public[limited]}
		if state.Policies {
			seenByLimited = nil
		}
		state.RequireRole(t, turnsOn, func() {
			turnOn("while "+state.Name, full, public[full], private[full])
			pushSQL(t, rig.Database, `insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at) values ($1, $2, $3, now(), now())`,
				private[full], full, apitest.PushTestEndpoint)
			turnOn("while "+state.Name, stranger, public[stranger])
			turnOn("while "+state.Name, limited, seenByLimited...)
		})
		if owed := apitest.CountRows(t, rig.Database, `select count(*) from push_deliveries`); owed != 0 {
			t.Errorf("while %s, the device that changed hands keeps %d deliveries of its former person, want none", state.Name, owed)
		}
		state.RequireRole(t, turnsOff, func() {
			apitest.RequireRefused(t, turnOff(full), http.StatusNotFound, "PUSH_SUBSCRIPTION_NOT_FOUND")
			apitest.RequireTaken(t, limited+" turns push off", turnOff(limited), http.StatusNoContent)
		})
		if devices := apitest.CountRows(t, rig.Database, `select count(*) from push_subscriptions`); devices != 0 {
			t.Errorf("while %s, %d devices are left after push was turned off, want none", state.Name, devices)
		}
		tracer.RequireHandlersOnRequests(t, turnsOn+" and "+turnsOff+" while "+state.Name)
	})
	apitest.SeedExec(t, rig.Database, "leave requests the right to read three columns of people", `revoke all on people from dispatch_app;
		grant select (email, name, member_kind) on people to dispatch_app`)
	storetest.HideFromRequests(t, rig.Database, "people", `email is distinct from public.dispatch_viewer_person()`)
	const narrow, hidden = "with the caller's own row of people alone", "with a question hidden from the role of requests"
	forget()
	turnOn(narrow, full, public[full], private[full])
	turnOn(narrow, stranger, public[stranger])
	turnOn(narrow, limited)
	storetest.HideFromRequests(t, rig.Database, "asks", `id = '`+private[full]+`'`)
	forget()
	turnOn(hidden, full, public[full])
}
