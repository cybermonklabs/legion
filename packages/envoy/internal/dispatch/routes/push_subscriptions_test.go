package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestPushRoutesUseTheBrowserOriginAndConfiguredKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	const login = "device-owner@example.test"
	if err := people.Record(t.Context(), login); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	const key = "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
	const endpoint = "http://127.0.0.1:8042/device"
	app, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey, Store: database, People: people, Sessions: sessions, Lifetime: t.Context(),
		Identity:  identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		ServerURL: tableCanonical, FormerOrigins: []string{tableFormer},
		PushPublicKey: key, PushEndpointOrigins: []string{"http://127.0.0.1:8042"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler, background := New(app, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	call := func(method, target, origin, body string, status int) string {
		t.Helper()
		request := httptest.NewRequest(method, target, strings.NewReader(body))
		request.Header.Set("Origin", origin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s with Origin %q = %d %s, want %d", method, target, origin, response.Code, response.Body.String(), status)
		}
		return response.Body.String()
	}
	if body := call(http.MethodGet, tableCanonical+"/api/v2/me/push", "", "", 200); !strings.Contains(body, key) {
		t.Fatalf("push key answer = %s, want the configured key", body)
	}
	const path = "/api/v2/me/push-subscriptions"
	const label = "Phone"
	body := `{"endpoint":"` + endpoint + `","keys":{"p256dh":"` + key + `","auth":"AAECAwQFBgcICQoLDA0ODw"},"device_label":"` + label + `"}`
	call(http.MethodPost, tableFormer+path, tableFormer, body, 403)
	call(http.MethodPost, tableCanonical+path, tableFormer, body, 403)
	call(http.MethodPost, tableCanonical+path, "", body, 403)
	registered := call(http.MethodPost, tableCanonical+path, tableCanonical, body, 200)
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
	call(http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 204)
	call(http.MethodDelete, tableCanonical+path+"/"+result.ID, tableCanonical, "", 404)
}
