//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const devicesStored = `select count(*) from push_subscriptions`

// TestAnEnrollmentThatIsRefusedAtItsCommitLearnsWhy keeps a push enrollment waiting for the push sender's lock. Meanwhile its sign-in
// ends, or another try with its key takes the request over. The commit refuses, nothing is stored, and the caller learns the reason.
func TestAnEnrollmentThatIsRefusedAtItsCommitLearnsWhy(t *testing.T) {
	t.Parallel()
	const key = "an-enrollment-behind-a-lock"
	holdWaits := func(t *testing.T, pair *testserver.CheckPair) func() {
		t.Helper()
		ctx := testwait.Context(t)
		tx, err := pair.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
		testcleanup.Add(t, release)
		if err := pushstore.LockWaits(ctx, tx); err != nil {
			t.Fatalf("hold the push sender's lock: %v", err)
		}
		return release
	}
	for _, refusal := range []struct {
		name      string
		meanwhile func(*testing.T, *testserver.CheckPair)
		requireIt func(t *testing.T, late *httptest.ResponseRecorder, next func() *httptest.ResponseRecorder)
	}{
		{"the person signs out", func(t *testing.T, pair *testserver.CheckPair) { pair.A.SignOut(t) },
			func(t *testing.T, late *httptest.ResponseRecorder, next func() *httptest.ResponseRecorder) {
				requireAnsweredAsANewRequest(t, late, next(), http.StatusUnauthorized, "NO_IDENTITY")
			}},
		{"another try takes the key over", func(t *testing.T, pair *testserver.CheckPair) {
			taken, err := pair.Database.Pool.Exec(t.Context(), `update request_keys set attempt = attempt + 1, leased_at = now() where idempotency_key = $1 and status is null`, key)
			if err != nil || taken.RowsAffected() != 1 {
				t.Fatalf("take the waiting enrollment's key over: %v (%d rows)", err, taken.RowsAffected())
			}
		}, func(t *testing.T, late *httptest.ResponseRecorder, _ func() *httptest.ResponseRecorder) {
			if late.Code != http.StatusConflict || apitest.ResponseCode(t, late) != "KEY_IN_FLIGHT" || late.Header().Get("Retry-After") != "1" {
				t.Errorf("the enrollment whose key was taken over: %d %s, Retry-After %q, want 409 KEY_IN_FLIGHT and 1", late.Code, late.Body, late.Header().Get("Retry-After"))
			}
		}},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			api.ServerDepsForTest(pair.B.Served).PushPublicKey = apitest.PushTestPublicKey
			enroll := func() *http.Request {
				request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.PushSubscriptionsPath, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"), "")
				for name, values := range pair.Cookie {
					request.Header[name] = values
				}
				request.Header.Set("Origin", apitest.TestServerURL)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return request
			}
			late := answeredBehindALock(t, pair, holdWaits, enroll(), func(t *testing.T) { refusal.meanwhile(t, pair) })
			refusal.requireIt(t, late, func() *httptest.ResponseRecorder { return apitest.ServedBy(pair.B.Handler, enroll()) })
			if stored := apitest.CountRows(t, pair.Database, devicesStored); stored != 0 {
				t.Errorf("the refused enrollment stored %d devices, want none", stored)
			}
		})
	}
}

// TestAnEnrollmentReadsThePersonsDevicesAfterItsWait holds the person's row of people while another device of theirs is stored. The
// enrollment sends its lock and its read in one message, and still has to see that device: only a person's first device baselines
// the questions that already wait, and a second one would take their notifications away.
func TestAnEnrollmentReadsThePersonsDevicesAfterItsWait(t *testing.T) {
	t.Parallel()
	const person = "alice"
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	testserver.SeedMember(t, database, deps, person, "full", "")
	pushSQL(t, database, `insert into projects (key, name, default_assignee) values ('PUSH', 'Push', $1)`, person)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"bob"}', 'U')`)
	pushSQL(t, database, `insert into asks (id, issue_key, author, question, asked_of)
		values ('70000000-0000-0000-0000-000000000011', 'PUSH-1', '{"kind":"user","id":"bob"}', 'Ship it?', $1)`, person)
	holder, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select 1 from people where email = $1 for no key update`, person); err != nil {
		t.Fatalf("hold the person's row: %v", err)
	}
	if _, err := holder.Exec(t.Context(), `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ('https://push.example/laptop', $1, 'key', 'auth', $2, 0, 'Laptop')`, person, apitest.TestServerURL); err != nil {
		t.Fatalf("store the other device: %v", err)
	}
	request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.PushSubscriptionsPath, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"), person)
	request.Header.Set("Origin", apitest.TestServerURL)
	answer := apitest.StartResultRequest(handler, request)
	apitest.AwaitLockWaiters(t, database, 1)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("commit the other device: %v", err)
	}
	apitest.RequireTaken(t, "the enrollment", testwait.Receive(t, "the enrollment to be answered", answer), http.StatusOK)
	if stored := apitest.CountRows(t, database, devicesStored); stored != 2 {
		t.Errorf("%d devices are stored, want the laptop and the phone", stored)
	}
	if baselined := apitest.CountRows(t, database, `select count(*) from push_waits`); baselined != 0 {
		t.Errorf("the second device baselined %d questions, want none", baselined)
	}
}
