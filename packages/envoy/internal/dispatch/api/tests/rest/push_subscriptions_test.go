//go:build testhooks

package rest_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/push/pushstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	pushTestFormerOrigin = "https://old.dispatch.example"
)

func pushSQL(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func pushEndpoints(t *testing.T, database *store.Store, login string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select endpoint from push_subscriptions where login = $1 order by endpoint`, login)
	if err != nil {
		t.Fatal(err)
	}
	endpoints, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return endpoints
}

func TestPushSubscriptionRefusesAnUnknownEndpoint(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		PushPublicKey:       apitest.PushTestPublicKey,
		PushEndpointOrigins: []string{"http://127.0.0.1:17117", "http://other.example.test"},
	})
	for _, row := range []struct {
		name, endpoint, label string
		want                  int
	}{
		{"known service with an empty device label", apitest.PushTestEndpoint, "", 200},
		{"unknown host", "https://other.example.test/device", "Device", 400},
		{"plain HTTP at push service", "http://fcm.googleapis.com/device", "Device", 400},
		{"configured loopback with a 64-character label", "http://127.0.0.1:17117/device", strings.Repeat("é", 64), 200},
		{"configured HTTP outside loopback", "http://other.example.test/device", "Device", 400},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, apitest.PushTestBody(row.endpoint, row.label))
			if row.want == 400 {
				apitest.RequireRefused(t, response, row.want, "PUSH_ENDPOINT_REFUSED")
			} else {
				apitest.WantStatus(t, "push response", response, row.want)
			}
		})
	}
	if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, []string{"http://127.0.0.1:17117/device", apitest.PushTestEndpoint}) {
		t.Errorf("stored endpoints = %v, want only the two allowed endpoints", got)
	}
}

func TestPushSubscriptionRejectsInvalidKeyAndLongEndpoint(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	badKey := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
	badKey["keys"].(map[string]string)["p256dh"] = base64.RawURLEncoding.EncodeToString(make([]byte, 65))
	for _, body := range []map[string]any{badKey, apitest.PushTestBody(apitest.PushTestEndpoint+strings.Repeat("a", 2048), "Phone")} {
		apitest.RequireRefused(t, apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, body), http.StatusBadRequest, "INVALID_BODY")
	}
	if got := pushEndpoints(t, database, "alice"); len(got) != 0 {
		t.Errorf("registered %d invalid endpoints, want none", len(got))
	}
}

func TestPushSubscriptionBelongsToTheSignedInPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	body := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
	caller := testserver.NewBrokerCaller(t)
	const token = "push-test-person-scoped-broker-token"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	for _, row := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v2/me/push", nil},
		{http.MethodPost, apitest.PushSubscriptionsPath, body},
		{http.MethodDelete, apitest.PushSubscriptionsPath + "/" + apitest.PushTestEndpointID, nil},
	} {
		agent := apitest.NewDispatchRequest(t, row.method, row.path, row.body, "alice")
		agent.Header.Set("Authorization", "Bearer agent-token")
		agent.Header.Set("Origin", apitest.TestServerURL)
		apitest.RequireRefused(t, rig.Serve(agent), 403, "BROWSER_SIGN_IN_REQUIRED")
		broker := caller.Presenting(t, row.method, row.path, token, row.body)
		broker.Header.Set("Origin", apitest.TestServerURL)
		apitest.RequireRefused(t, rig.Serve(broker), 403, "BROWSER_SIGN_IN_REQUIRED")
	}
	if got := pushEndpoints(t, rig.Database, "alice"); len(got) != 0 {
		t.Fatalf("a token stored endpoints: %v", got)
	}

	registered := apitest.PushTestRequest(t, rig.Handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, body)
	apitest.WantStatus(t, "push response", registered, 200)
	answer := apitest.DecodeBody[map[string]json.RawMessage](t, registered)
	delete(answer, "write_recipients")
	if len(answer) != 1 || string(answer["id"]) != fmt.Sprintf("%q", apitest.PushTestEndpointID) {
		t.Fatalf("subscription registration answers %s, want only the base64url SHA-256 endpoint id besides write metadata", registered.Body.String())
	}
	del := apitest.PushSubscriptionsPath + "/" + apitest.PushTestEndpointID
	apitest.RequireRefused(t, apitest.PushTestRequest(t, rig.Handler, http.MethodDelete, del, "bob", apitest.TestServerURL, nil), 404, "PUSH_SUBSCRIPTION_NOT_FOUND")
	if got := pushEndpoints(t, rig.Database, "alice"); !slices.Equal(got, []string{apitest.PushTestEndpoint}) {
		t.Fatalf("Bob's DELETE changed Alice's endpoints: %v", got)
	}

	issue := apitest.CreateInteractionIssue(t, rig.Handler, "PUSH", "Notifications", "A spec")
	ask := apitest.CreatePartAsk(t, rig.Handler, issue.Key, "Can we ship?")
	pushSQL(t, rig.Database, `insert into push_waits (ask_id, login, found_at) values ($1, 'alice', now())`, ask.ID)
	pushSQL(t, rig.Database, `insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at) values ($1, 'alice', $2, now(), now())`, ask.ID, apitest.PushTestEndpoint)
	pushSQL(t, rig.Database, `insert into user_sessions (login, generation) values ('bob', 7)`)
	const bobKey = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	const bobAuth = "BTBZMqHH6r4Tts7J_aSIgg"
	const bobLabel = "Tablet"
	bobBody := apitest.PushTestBody(apitest.PushTestEndpoint, bobLabel)
	bobBody["keys"] = map[string]string{"p256dh": bobKey, "auth": bobAuth}
	apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, rig.Handler, http.MethodPost, apitest.PushSubscriptionsPath, "bob", apitest.TestServerURL, bobBody), 200)
	var login, origin, label, key, auth string
	var generation int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select login, origin, device_label, p256dh, auth, session_generation from push_subscriptions where endpoint = $1`, apitest.PushTestEndpoint).Scan(&login, &origin, &label, &key, &auth, &generation); err != nil {
		t.Fatal(err)
	}
	if login != "bob" || origin != apitest.TestServerURL || generation != 7 {
		t.Errorf("subscription's owner, origin or generation did not match Bob's POST: login=%q origin=%q generation=%d", login, origin, generation)
	}
	if label != bobLabel || key != bobKey || auth != bobAuth {
		t.Error("reassignment did not replace the device label and both keys")
	}
	var stale bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists(select 1 from push_deliveries where login = 'alice' and endpoint = $1)`, apitest.PushTestEndpoint).Scan(&stale); err != nil || stale {
		t.Fatalf("the endpoint retained Alice's delivery after reassignment: exists=%t err=%v", stale, err)
	}
	apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, rig.Handler, http.MethodDelete, del, "bob", apitest.TestServerURL, nil), 204)
	if got := pushEndpoints(t, rig.Database, "bob"); len(got) != 0 {
		t.Errorf("Bob's DELETE left endpoints: %v", got)
	}
}

func TestACanonicalSubscriptionReplacesTheFormerOne(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey, FormerOrigins: []string{pushTestFormerOrigin}})
	const old = "https://fcm.googleapis.com/push/old"
	const other = "https://fcm.googleapis.com/push/other"
	const bobs = "https://fcm.googleapis.com/push/bobs"
	pushSQL(t, database, `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, 'alice', 'key', 'auth', $4, 0, 'Phone'), ($2, 'alice', 'key', 'auth', $4, 0, 'Tablet'), ($3, 'bob', 'key', 'auth', $4, 0, 'Phone')`, old, other, bobs, pushTestFormerOrigin)
	body := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
	apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, body), 200)
	if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, []string{apitest.PushTestEndpoint, other}) {
		t.Errorf("canonical registration left endpoints %v, want the new Phone and old Tablet", got)
	}
	if got := pushEndpoints(t, database, "bob"); !slices.Equal(got, []string{bobs}) {
		t.Errorf("Alice's registration changed Bob's endpoints: %v", got)
	}
}

func TestPushSubscriptionKeepsTheNewDeviceAndEvictsTheLeastRecentSuccess(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	const prefix = "https://fcm.googleapis.com/push/earlier-"
	pushSQL(t, database, `insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label, last_success_at)
		select $1 || n, 'alice', 'key', 'auth', $2, 0, 'Phone', now() - n * interval '1 hour' from generate_series(1, 20) n`, prefix, apitest.TestServerURL)
	apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")), 200)
	if got := pushEndpoints(t, database, "alice"); len(got) != 20 || slices.Contains(got, prefix+"20") || !slices.Contains(got, apitest.PushTestEndpoint) {
		t.Errorf("stored endpoints after 21st registration = %v, want the new endpoint and the 19 most recent successes", got)
	}
	const newest = "https://fcm.googleapis.com/push/newest"
	apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, apitest.PushTestBody(newest, "Phone")), 200)
	if got := pushEndpoints(t, database, "alice"); len(got) != 20 || slices.Contains(got, apitest.PushTestEndpoint) || !slices.Contains(got, newest) {
		t.Errorf("stored endpoints after 22nd registration = %v, want the new endpoint and the 19 successes, not the untried device", got)
	}
}

func TestFirstPushRegistrationBaselinesOnlyTheCallersCurrentWaits(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	const aliceAsk = "70000000-0000-0000-0000-000000000001"
	const bobAsk = "70000000-0000-0000-0000-000000000002"
	pushSQL(t, database, `insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', 'alice')`)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"bob"}', 'U')`)
	pushSQL(t, database, `insert into asks (id, issue_key, author, question, asked_of)
		values ($1, 'PUSH-1', '{"kind":"user","id":"bob"}', 'Ship it?', 'alice'),
		($2, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Check it?', 'bob')`, aliceAsk, bobAsk)

	apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath,
		"alice", apitest.TestServerURL, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")), http.StatusOK)
	var count, deliveries int
	var baselinedAsk, login string
	err := database.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(ask_id::text), ''), coalesce(min(login), ''),
		(select count(*) from push_deliveries) from push_waits`).Scan(&count, &baselinedAsk, &login, &deliveries)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || baselinedAsk != aliceAsk || login != "alice" || deliveries != 0 {
		t.Fatalf("enrollment left %d waits (first %s for %s) and %d deliveries; want only Alice's baseline and no deliveries", count, baselinedAsk, login, deliveries)
	}
}

func TestStalePushRegistrationDoesNotReplaceNewerSession(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey})
	pushSQL(t, database, `insert into user_sessions (login, generation) values ('alice', 7)`)
	register := func(login string) {
		t.Helper()
		response := apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, login, apitest.TestServerURL, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"))
		apitest.WantStatus(t, "push response", response, http.StatusOK)
	}
	requireGeneration := func(login string, generation int64) {
		t.Helper()
		var gotLogin string
		var gotGeneration int64
		if err := database.Pool.QueryRow(t.Context(), `select login, session_generation from push_subscriptions where endpoint = $1`, apitest.PushTestEndpoint).Scan(&gotLogin, &gotGeneration); err != nil {
			t.Fatal(err)
		}
		if gotLogin != login || gotGeneration != generation {
			t.Fatalf("subscription = %q generation %d, want %q generation %d", gotLogin, gotGeneration, login, generation)
		}
	}

	register("alice")
	requireGeneration("alice", 7)

	pushSQL(t, database, `update user_sessions set generation = 8 where login = 'alice'`)
	register("alice")
	requireGeneration("alice", 8)
	if err := pushstore.Put(t.Context(), database.Pool, pushstore.Subscription{
		Endpoint: apitest.PushTestEndpoint, Login: "alice", SessionGeneration: 7, Origin: apitest.TestServerURL,
	}, apitest.TestServerURL, nil, platform.PushWaitingIDsForTest); err != nil {
		t.Fatal(err)
	}
	requireGeneration("alice", 8)

	register("bob")
	requireGeneration("bob", 0)
}

func TestPushSubscriptionStorageErrorsDoNotDiscloseDeviceCredentials(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	pushSQL(t, database, `create function refuse_push_registration() returns trigger language plpgsql as $$
		begin raise exception 'device fields: % % %', new.endpoint, new.p256dh, new.auth; end
	$$`)
	pushSQL(t, database, `create trigger refuse_registration before insert on push_subscriptions
		for each row execute function refuse_push_registration()`)
	subscription := pushstore.Subscription{
		Endpoint: "https://fcm.googleapis.com/push/error-test", Login: "alice",
		P256dh: "test-public-key", Auth: "test-auth-secret", Origin: apitest.TestServerURL,
	}
	err := pushstore.Put(t.Context(), database.Pool, subscription, apitest.TestServerURL, nil, platform.PushWaitingIDsForTest)
	if err == nil || !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
		t.Fatalf("expected the test trigger's error with SQLSTATE %s", pgerrcode.RaiseException)
	}
	for _, value := range []string{subscription.Endpoint, subscription.P256dh, subscription.Auth} {
		if strings.Contains(err.Error(), value) {
			t.Fatal("the returned storage error disclosed a device credential")
		}
	}
}

func TestAPushSubscriptionWriteThatConflictsRunsAgainAndTellsNoDeviceCredential(t *testing.T) {
	body := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
	keys := body["keys"].(map[string]string)
	for _, write := range []struct {
		name, method, path, event, row string
		conflicts, status              int
		stored                         []string
	}{
		{"a registration that conflicts once", http.MethodPost, apitest.PushSubscriptionsPath, "insert", "new", 1, http.StatusOK, []string{apitest.PushTestEndpoint}},
		{"a registration that conflicts each time", http.MethodPost, apitest.PushSubscriptionsPath, "insert", "new", 3, http.StatusServiceUnavailable, nil},
		{"a removal that conflicts once", http.MethodDelete, apitest.PushSubscriptionsPath + "/" + apitest.PushTestEndpointID, "delete", "old", 1, http.StatusNoContent, nil},
		{"a removal that conflicts each time", http.MethodDelete, apitest.PushSubscriptionsPath + "/" + apitest.PushTestEndpointID, "delete", "old", 3, http.StatusServiceUnavailable, []string{apitest.PushTestEndpoint}},
	} {
		t.Run(write.name, func(t *testing.T) {
			apitest.ExpectConflict(t)
			logged := apitest.CaptureLog(t)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: apitest.PushTestPublicKey, Logger: slog.Default()})
			var sent any = body
			if write.method == http.MethodDelete {
				apitest.WantStatus(t, "push response", apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, body), http.StatusOK)
				sent = nil
			}
			pushSQL(t, database, `create sequence push_writes`)
			pushSQL(t, database, fmt.Sprintf(`create function conflict_on_push() returns trigger language plpgsql as $$
				begin
					if nextval('push_writes') <= %d then
						raise exception using errcode = '40001', message = 'device ' || %[2]s.endpoint, detail = %[2]s.p256dh || ' ' || %[2]s.auth;
					end if;
					return %[2]s;
				end
			$$`, write.conflicts, write.row))
			pushSQL(t, database, `create trigger conflict_on_push before `+write.event+` on push_subscriptions for each row execute function conflict_on_push()`)

			response := apitest.PushTestRequest(t, handler, write.method, write.path, "alice", apitest.TestServerURL, sent)
			if runs := apitest.CountRows(t, database, `select last_value from push_writes`); response.Code != write.status || runs != int64(min(write.conflicts+1, 3)) {
				t.Fatalf("the write answered %d %s after %d runs, want %d after %d", response.Code, response.Body.String(), runs, write.status, min(write.conflicts+1, 3))
			}
			if write.status == http.StatusServiceUnavailable {
				testserver.RequireWriteConflict(t, response, "")
			}
			if got := pushEndpoints(t, database, "alice"); !slices.Equal(got, write.stored) {
				t.Errorf("stored endpoints = %v, want %v", got, write.stored)
			}
			if !strings.Contains(logged.String(), "a write met another in the database") {
				t.Fatalf("the log holds no conflict, so it proves nothing:\n%s", logged.String())
			}
			for _, value := range []string{apitest.PushTestEndpoint, keys["p256dh"], keys["auth"]} {
				if strings.Contains(logged.String(), value) || strings.Contains(response.Body.String(), value) {
					t.Errorf("the log or the answer holds the device's text %q:\n%s\n%s", value, logged.String(), response.Body.String())
				}
			}
		})
	}
}

func TestPushSubscriptionCannotInheritTheGenerationThatRevokedItsCookie(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const login = "push-cookie@example.test"
	apitest.SeedPeople(t, database, login)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	revoke := false
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: database, PushPublicKey: apitest.PushTestPublicKey,
		Identity: identity.CookieIdentity{
			SigningKey: apitest.TestSigningKey, Sessions: sessions,
			RecordRequest: func(ctx context.Context, login string) error {
				if revoke {
					return sessions.RevokeSessions(ctx, login)
				}
				return nil
			},
		},
	})
	register := func(endpoint string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPost, apitest.PushSubscriptionsPath, apitest.PushTestBody(endpoint, "Phone"), "")
		request.Header.Set("Origin", apitest.TestServerURL)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	apitest.WantStatus(t, "push response", register(apitest.PushTestEndpoint), 200)
	revoke = true
	apitest.RequireRefused(t, register(apitest.PushTestEndpoint+"-after-logout"), 401, "NO_IDENTITY")
	if got := pushEndpoints(t, database, login); !slices.Equal(got, []string{apitest.PushTestEndpoint}) {
		t.Errorf("a request authenticated before logout registered for new pushes: %v", got)
	}
}

func TestPushChecksItsOriginAndDeviceLabelAndAnswersWithItsConfiguredKey(t *testing.T) {
	t.Parallel()
	for _, publicKey := range []string{"", apitest.PushTestPublicKey} {
		t.Run(fmt.Sprintf("key configured: %t", publicKey != ""), func(t *testing.T) {
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{PushPublicKey: publicKey})
			get := apitest.PushTestRequest(t, handler, http.MethodGet, "/api/v2/me/push", "alice", "", nil)
			apitest.WantStatus(t, "push response", get, 200)
			got := apitest.DecodeBody[map[string]*string](t, get)
			if key, present := got["public_key"]; !present || (publicKey == "" && key != nil) || (publicKey != "" && (key == nil || *key != publicKey)) {
				t.Fatalf("GET me/push = %s, does not answer the configured key or explicit null", get.Body.String())
			}
			good := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
			if publicKey == "" {
				apitest.RequireRefused(t, apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, good), 404, "PUSH_OFF")
			} else {
				apitest.RequireRefused(t, apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", "", good), 403, "ORIGIN_REFUSED")
				shortPublicKey := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
				shortPublicKey["keys"].(map[string]string)["p256dh"] = "AA"
				shortAuth := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
				shortAuth["keys"].(map[string]string)["auth"] = "AA"
				malformedAuth := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
				malformedAuth["keys"].(map[string]string)["auth"] = strings.Repeat("+", 22)
				missingEndpoint := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
				delete(missingEndpoint, "endpoint")
				missingKeys := apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")
				delete(missingKeys, "keys")
				for _, row := range []struct {
					name string
					body any
				}{
					{"long label", apitest.PushTestBody(apitest.PushTestEndpoint, strings.Repeat("é", 65))},
					{"short public key", shortPublicKey},
					{"short auth key", shortAuth},
					{"malformed auth encoding", malformedAuth},
					{"missing endpoint", missingEndpoint},
					{"missing keys", missingKeys},
				} {
					t.Run(row.name, func(t *testing.T) {
						apitest.RequireRefused(t, apitest.PushTestRequest(t, handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, row.body), 400, "INVALID_BODY")
					})
				}
			}
			if got := pushEndpoints(t, database, "alice"); len(got) != 0 {
				t.Errorf("refused registration stored endpoints: %v", got)
			}
		})
	}
}
