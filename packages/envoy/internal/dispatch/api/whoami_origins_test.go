package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// decodedWhoamiOrigins parses response as a JSON object and returns its origins array (nil when
// absent) and whether the "origins" key appeared at all.
func decodedWhoamiOrigins(t *testing.T, what string, response *httptest.ResponseRecorder) ([]string, bool) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, response.Code, response.Body.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode %s body %s: %v", what, response.Body.String(), err)
	}
	raw, present := fields["origins"]
	if !present {
		return nil, false
	}
	var origins []string
	if err := json.Unmarshal(raw, &origins); err != nil {
		t.Fatalf("decode %s origins %s: %v", what, string(raw), err)
	}
	return origins, true
}

// TestTheAPIWhoamiNamesTheOriginsAuthWhoamiNames (R10, D14; R10 of dispatch://INFRA-6278/spec): GET
// /api/v1/whoami and GET /api/v2/me write the list DepsInput.WhoamiOrigins holds (wired from the
// router's origin table in routes; held against GET /auth/whoami by routes'
// TestTheAPIWhoamiMatchesAuthWhoamiThroughTheRouter) at every Host on both forms, a person's
// credential and an agent's token, the canonical origin first, and /api/v2/me the same list as
// /api/v1/whoami; and no "origins" key on either where it is unset, as the router leaves it with
// neither list set, so a server at one address answers as it always did. Each /api/v2/me answer
// holds to the committed /api/v2 document.
func TestTheAPIWhoamiNamesTheOriginsAuthWhoamiNames(t *testing.T) {
	t.Parallel()
	const (
		canonical = "https://a.example.test"
		served    = "https://b.example.test"
		former    = "https://old.example.test"
		alice     = "alice@example.test"
		agentKey  = "dispatch-whoami-origins-fixture"
		whoami    = "/api/v1/whoami"
	)
	every := []string{canonical, served, former}
	contract := newTourContract(t)
	var me apiRoute
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet && route.Pattern == "/api/v2/me" {
			me = route
		}
	}
	if me.Pattern == "" {
		t.Fatal("the table mounts no GET /api/v2/me")
	}

	mount := func(origins []string) http.Handler {
		deps, err := NewDeps(withDocumentService(t, DepsInput{
			Identity:      identity.HeaderIdentity{People: unrecordedPeople{}},
			AgentTokens:   sharedAgentTokens(t, agentKey),
			ServerURL:     canonical,
			ServedOrigins: []string{served},
			FormerOrigins: []string{former},
			WhoamiOrigins: origins,
		}))
		if err != nil {
			t.Fatalf("NewDeps: %v", err)
		}
		mux := http.NewServeMux()
		background := Register(mux, t.Context(), deps)
		t.Cleanup(background.Wait)
		return mux
	}

	ask := func(handler http.Handler, path, host, kind string) ([]string, bool) {
		request := httptest.NewRequest(http.MethodGet, "https://"+host+path, nil)
		if kind == "user" {
			request.Header.Set("X-Dispatch-User", alice)
		} else {
			request.Header.Set("Authorization", "Bearer "+agentKey)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		origins, present := decodedWhoamiOrigins(t, kind+" GET "+path+" at Host "+host, response)
		if path == me.Pattern {
			contract.hold(t, me, response)
		}
		return origins, present
	}

	configured := mount(every)
	for _, host := range []string{"a.example.test", "b.example.test"} {
		for _, kind := range []string{"user", "agent"} {
			named, present := ask(configured, whoami, host, kind)
			if !present || !slices.Equal(named, every) {
				t.Errorf("%s GET %s at Host %s = %v (present=%v), want %v", kind, whoami, host, named, present, every)
			}
			if got, present := ask(configured, me.Pattern, host, kind); !present || !slices.Equal(got, named) {
				t.Errorf("%s GET %s at Host %s = %v (present=%v), want GET %s's %v", kind, me.Pattern, host, got, present, whoami, named)
			}
		}
	}

	unset := mount(nil)
	for _, path := range []string{whoami, me.Pattern} {
		for _, kind := range []string{"user", "agent"} {
			if got, present := ask(unset, path, "a.example.test", kind); present {
				t.Errorf("%s: GET %s with WhoamiOrigins unset carried origins=%v, want the key omitted", kind, path, got)
			}
		}
	}
}
