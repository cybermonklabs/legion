package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPushRoutesUseTheBrowserOriginAndConfiguredKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	const login = "alice@example.test"
	const bob = "bob@example.test"
	cookies := make(map[string]*http.Cookie)
	for _, person := range []string{login, bob} {
		if err := people.Record(t.Context(), person); err != nil {
			t.Fatal(err)
		}
		generation, err := sessions.EnsureSession(t.Context(), person)
		if err != nil {
			t.Fatal(err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, true))
		if err != nil {
			t.Fatal(err)
		}
		cookies[person] = cookie
	}
	const key = "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
	const endpoint = "http://127.0.0.1:8042/device"
	options := withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey, Store: database, People: people, Sessions: sessions, Lifetime: t.Context(),
		Identity:  identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		ServerURL: tableCanonical, FormerOrigins: []string{tableFormer},
		PushPublicKey: key, PushEndpointOrigins: []string{"http://127.0.0.1:8042"},
	})
	options.Store, options.System = storetest.Request(t, database), database
	app, err := BuildAppContext(options)
	if err != nil {
		t.Fatal(err)
	}
	handler, background := New(app, roles.All)
	cleanupRouterBackground(t, background)
	call := func(person, method, target, origin, body string, status int) string {
		t.Helper()
		request := httptest.NewRequest(method, target, strings.NewReader(body))
		request.Header.Set("Origin", origin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(cookies[person])
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s with Origin %q = %d %s, want %d", method, target, origin, response.Code, response.Body.String(), status)
		}
		return response.Body.String()
	}
	if body := call(login, http.MethodGet, tableCanonical+"/api/v2/me/push", "", "", 200); !strings.Contains(body, key) {
		t.Fatalf("push key answer = %s, want the configured key", body)
	}
	const path = "/api/v2/me/push-subscriptions"
	const label = "Phone"
	body := `{"endpoint":"` + endpoint + `","keys":{"p256dh":"` + key + `","auth":"AAECAwQFBgcICQoLDA0ODw"},"device_label":"` + label + `"}`
	call(login, http.MethodPost, tableFormer+path, tableFormer, body, 403)
	call(login, http.MethodPost, tableCanonical+path, tableFormer, body, 403)
	call(login, http.MethodPost, tableCanonical+path, "", body, 403)
	registered := call(login, http.MethodPost, tableCanonical+path, tableCanonical, body, 200)
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(registered), &result); err != nil || result.ID == "" {
		t.Fatalf("registration did not answer its subscription id: %s (%v)", registered, err)
	}
	var gotOrigin string
	if err := database.Pool.QueryRow(t.Context(), `select origin from push_subscriptions where endpoint = $1 and login = $2`, endpoint, login).Scan(&gotOrigin); err != nil || gotOrigin != tableCanonical {
		t.Fatalf("stored push origin = %q, %v, want %q", gotOrigin, err, tableCanonical)
	}
	const ask = "70000000-0000-0000-0000-000000000001"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', '` + login + `')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"alice@example.test"}', 'U')`,
		`insert into asks (id, issue_key, author, question, asked_of)
			values ('` + ask + `', 'PUSH-1', '{"kind":"user","id":"alice@example.test"}', 'Can we release?', '` + login + `')`,
		`insert into push_waits (ask_id, login, found_at) values ('` + ask + `', '` + login + `', now())`,
		`insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at)
			values ('` + ask + `', '` + login + `', '` + endpoint + `', now(), now())`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	call(bob, http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 404)
	var subscriptions, deliveries int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from push_subscriptions where endpoint = $1 and login = $2),
		       (select count(*) from push_deliveries where endpoint = $1 and login = $2)
	`, endpoint, login).Scan(&subscriptions, &deliveries); err != nil || subscriptions != 1 || deliveries != 1 {
		t.Fatalf("Bob's DELETE left %d Alice subscriptions and %d deliveries, %v; want both unchanged", subscriptions, deliveries, err)
	}
	call(bob, http.MethodPost, tableCanonical+path, tableCanonical, body, 200)
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from push_subscriptions where endpoint = $1 and login = $2),
		       (select count(*) from push_deliveries where endpoint = $1 and login = $3)
	`, endpoint, bob, login).Scan(&subscriptions, &deliveries); err != nil || subscriptions != 1 || deliveries != 0 {
		t.Fatalf("endpoint handover left %d Bob subscriptions and %d Alice deliveries, %v; want 1 and 0", subscriptions, deliveries, err)
	}
	call(login, http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 404)
	call(bob, http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 204)
	if _, err := database.Pool.Exec(t.Context(), `delete from push_waits where ask_id = $1 and login = $2`, ask, login); err != nil {
		t.Fatal(err)
	}
	call(login, http.MethodPost, tableCanonical+path, tableCanonical, body, 200)
	var waits int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from push_waits where ask_id = $1 and login = $2),
		       (select count(*) from push_deliveries where endpoint = $3)
	`, ask, login, endpoint).Scan(&waits, &deliveries); err != nil || waits != 1 || deliveries != 0 {
		t.Fatalf("re-enrollment baseline left %d waits and %d deliveries, %v; want 1 and 0", waits, deliveries, err)
	}
	call(login, http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 204)
	call(login, http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 404)
}
