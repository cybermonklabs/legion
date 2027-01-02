//go:build testhooks

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAWriteOnTheRequestPoolKeepsItsKeyOnTheServersOwn removes a push subscription whose row another transaction holds, so the
// write waits longer than the lease of its key. The claim of the key, the renewal of its lease and the kept answer run on the
// server's own pool. A renewal that fails is only logged, and the write goes on without its key. The mark that the write
// committed is the one statement of the key on the request pool, since it has to commit with the write.
func TestAWriteOnTheRequestPoolKeepsItsKeyOnTheServersOwn(t *testing.T) {
	t.Parallel()
	const route, key = "DELETE " + apitest.PushSubscriptionsPath + "/{id}", "slow"
	fake, roles, tracer := clocktest.New(apitest.FakeClockEpoch), &storetest.RequestRoles{}, &testserver.PoolTracer{}
	watched := func() *storetest.RequestRoles { return roles }
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: fake, Tracer: tracer, Register: testserver.BesideRequests(t, watched, storetest.Request, apptest.RegisterModules),
	})
	rig := &testserver.KeyedRig{Handler: tracer.HandlersOf(t, served, watched, route), Database: database, Server: served}
	(*api.ServerRequestKeyRenewalForTest(served)) = time.Second
	apitest.SeedPeople(t, database, "alice")
	apitest.SeedExec(t, database, "alice's device", `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, 'alice', 'key', 'auth', $2, 0, 'Phone')`, apitest.PushTestEndpoint, apitest.TestServerURL)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	if _, err := holder.Exec(t.Context(), `select 1 from push_subscriptions for update`); err != nil {
		t.Fatal(err)
	}
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodDelete, apitest.PushSubscriptionsPath+"/"+apitest.PushTestEndpointID, nil, "alice", key)
	}
	tracer.Take()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send() }()
	testwait.Eventually(t, "the write to wait for the row", func() bool {
		return apitest.CountRows(t, database, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`) > 0
	})
	testserver.LapseRequestKeyLease(t, rig, key)
	fake.AwaitArmedAt(t, "the key's renewal", apitest.FakeClockEpoch.Add(time.Second))
	fake.Set(apitest.FakeClockEpoch.Add(time.Second))
	testwait.Eventually(t, "the waiting write to renew its key", func() bool {
		lease := requestKeyLeasedAt(t, t.Context(), rig, key)
		return lease != nil && time.Since(*lease) < time.Minute
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := testwait.Receive(t, "the write's answer", answered)
	apitest.RequireTaken(t, "remove the device", first, http.StatusNoContent)
	sent := tracer.Take()
	for _, part := range []struct {
		name, sql  string
		onRequests bool
	}{
		{"the claim", "insert into request_keys ", false},
		{"the renewal", "update request_keys set leased_at = now()", false},
		{"the kept answer", "update request_keys set status = $4", false},
		{"the mark of the commit", "update request_keys set committed_at", true},
	} {
		ran := 0
		for _, statement := range sent {
			if !strings.Contains(statement.SQL, part.sql) {
				continue
			}
			ran++
			if statement.OnRequests != part.onRequests {
				t.Errorf("%s ran on the request pool: %t, want %t", part.name, statement.OnRequests, part.onRequests)
			}
		}
		if ran == 0 {
			t.Errorf("no statement is %s (%s)", part.name, part.sql)
		}
	}
	if kept := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and status = 204 and response is not null
		and committed_at is not null and leased_at is null`, key); kept != 1 {
		t.Errorf("%d rows keep the answer of the committed write, want one", kept)
	}
	apitest.RequireAnswerAgain(t, "the repeat", first, send())
	roles.Require(t, "with row security on", store.RequestRole)
}
