package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWholeDurationUnits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		duration  time.Duration
		want      int
		wantPanic bool
	}{
		{name: "whole minutes", duration: 2 * time.Minute, want: 2},
		{name: "fractional minutes", duration: 90 * time.Second, wantPanic: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.wantPanic {
				defer func() {
					if recover() == nil {
						t.Error("wholeDurationUnits did not panic for a fractional unit")
					}
				}()
			}
			if got := wholeDurationUnits(tt.duration, time.Minute); !tt.wantPanic && got != tt.want {
				t.Errorf("wholeDurationUnits(%s, %s) = %d, want %d", tt.duration, time.Minute, got, tt.want)
			}
		})
	}
}

func TestRouteIndexListsEveryRouteSortedByPathThenMethod(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	index := decodeBody[routeIndex](t, response)
	if index.Docs != "skills/using-dispatch/SKILL.md" {
		t.Fatalf("docs = %q", index.Docs)
	}
	if !sort.SliceIsSorted(index.Routes, func(left, right int) bool {
		if index.Routes[left].Path != index.Routes[right].Path {
			return index.Routes[left].Path < index.Routes[right].Path
		}
		return index.Routes[left].Method < index.Routes[right].Method
	}) {
		t.Fatalf("routes are not sorted by path then method: %+v", index.Routes)
	}
	found := false
	for _, entry := range index.Routes {
		if entry.Method == http.MethodGet && entry.Path == "/api/v1/issues/{key}" {
			found = true
			if entry.Auth != "any" {
				t.Fatalf("GET /api/v1/issues/{key} auth = %q, want any", entry.Auth)
			}
			if entry.Description == "" {
				t.Fatal("GET /api/v1/issues/{key} has no description")
			}
		}
	}
	if !found {
		t.Fatalf("GET /api/v1/issues/{key} missing from the index: %+v", index.Routes)
	}
}

// WriteRouteIndex is what `envoy-dispatch routes` prints and the docs site's API reference is
// generated from: every route of one version, as GET /api/v1 or GET /api/v2 serves it, and no test
// hook. Each index lists its own version's routes alone, and GET /api/v2 answers them all on one
// page.
func TestWriteRouteIndexCarriesEveryRouteTheTableHas(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	for _, version := range []apiVersion{apiV1, apiV2} {
		prefix := versionPrefix(version)
		t.Run(prefix, func(t *testing.T) {
			var output bytes.Buffer
			if err := WriteRouteIndex(&output, int(version)); err != nil {
				t.Fatal(err)
			}
			type printedEntry struct {
				Method      string    `json:"method"`
				Path        string    `json:"path"`
				Auth        routeAuth `json:"auth"`
				Description string    `json:"description"`
			}
			var printed struct {
				Routes []printedEntry `json:"routes"`
				Items  []printedEntry `json:"items"`
				Total  int            `json:"total"`
				Limit  int            `json:"limit"`
				Offset int            `json:"offset"`
			}
			if err := json.Unmarshal(output.Bytes(), &printed); err != nil {
				t.Fatalf("decode %q: %v", output.String(), err)
			}
			entries := printed.Routes
			if version == apiV2 {
				entries = printed.Items
				if printed.Routes != nil || printed.Total != len(entries) || printed.Limit != len(entries) || printed.Offset != 0 {
					t.Errorf("GET /api/v2 answers routes %v, total %d, limit %d, offset %d over %d items; want every route on one page",
						printed.Routes, printed.Total, printed.Limit, printed.Offset, len(entries))
				}
			}
			for _, entry := range entries {
				if strings.Contains(entry.Path, "/_test") {
					t.Errorf("printed index carries test hook %s %s", entry.Method, entry.Path)
				}
				if entry.Path != prefix && !strings.HasPrefix(entry.Path, prefix+"/") {
					t.Errorf("the %s index lists %s %s", prefix, entry.Method, entry.Path)
				}
			}

			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, prefix, nil))
			if served := response.Body.String(); served != output.String() {
				t.Fatalf("printed index differs from GET %s:\nprinted %s\nserved  %s", prefix, output.String(), served)
			}
		})
	}
	if err := WriteRouteIndex(io.Discard, 3); err == nil {
		t.Error("WriteRouteIndex printed an index of version 3, which the API does not have")
	}
}

func requireRouteNames(t *testing.T, what string, got map[string]bool, want []string) {
	t.Helper()
	wanted := make(map[string]bool, len(want))
	for _, name := range want {
		wanted[name] = true
		if !got[name] {
			t.Errorf("%s: no %s", what, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if !wanted[name] {
			t.Errorf("%s: %s, which the list does not name", what, name)
		}
	}
}

// TestEveryIDRouteIsNamed: the walk that refuses a table whose {id} or {block_id} routes do not
// say what that id names runs over a fixture holding a route that states no ID, one that resolves
// nothing and says why not at once, one that resolves an id without naming that 404, and one that
// states an ID with no id to name, and fails on each.
func TestEveryIDRouteIsNamed(t *testing.T) {
	t.Parallel()
	withID := func(pattern string, entry *idRoute) apiRoute {
		return apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: pattern, Auth: authAny, IDs: entry}}
	}

	t.Run("a route that states no ID fails this walk", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets", nil), withID("/api/v1/widgets/{id}", nil)})
		if len(undecided) != 1 || !strings.HasPrefix(undecided[0], "GET /api/v1/widgets/{id}:") {
			t.Fatalf("the walk answered %q, want the unnamed id route named and the other left alone", undecided)
		}
	})

	t.Run("a row that resolves nothing and gives no reason fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets/{block_id}", &idRoute{})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "gives no reason") {
			t.Fatalf("the walk answered %q, want the reasonless row named", undecided)
		}
	})

	t.Run("a row that resolves a kind and gives a reason fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{
			withID("/api/v1/widgets/{id}", &idRoute{Kind: "ask", NotFound: apicode.NotFound, Reason: "and also not"}),
		})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "a reason not to") {
			t.Fatalf("the walk answered %q, want the contradictory row named", undecided)
		}
	})

	t.Run("a row that resolves an id and names no 404 of its own fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets/{id}", &idRoute{Kind: "ask"})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "what 404 the route answers") {
			t.Fatalf("the walk answered %q, want the row with no not-found answer named", undecided)
		}
	})

	t.Run("a row that resolves a block and names no 404 for it fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{
			withID("/api/v1/widgets/{id}/blocks/{block_id}", &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound, Blocks: true}),
		})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "the document does not hold") {
			t.Fatalf("the walk answered %q, want the row with no block not-found answer named", undecided)
		}
	})

	t.Run("a route with no id that states an ID fails it too", func(t *testing.T) {
		undecided := undecidedIDRoutes([]apiRoute{withID("/api/v1/widgets", &idRoute{Reason: "a widget id"})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "its pattern carries no id") {
			t.Fatalf("the walk answered %q, want the route with no id to name named", undecided)
		}
	})
}

func routeProbePath(pattern string) string {
	replacements := []struct{ from, to string }{
		{"/projects/{key}", "/projects/TEST"},
		{"/issues/{key}", "/issues/TEST-1"},
		{"/me/issues/{key}", "/me/issues/TEST-1"},
		{"{id}", "00000000-0000-0000-0000-000000000001"},
		{"{session_id}", "s1"},
		{"{block_id}", "b1"},
		{"{login}", "alice"},
		{"{owner}", "owner"},
		{"{repo}", "repo"},
		{"{slug}", "spec"},
		{"{number}", "1"},
		{"{attempt}", "1"},
		{"{phase}", "plan"},
	}
	path := pattern
	for _, replacement := range replacements {
		path = strings.ReplaceAll(path, replacement.from, replacement.to)
	}
	return path
}

func routeProbeBody(route apiRoute) string {
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/artifacts/{id}/reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
		return `{"state":"approved"}`
	case "POST /api/v2/issues/{key}/parent-approvals":
		return `{"spec_version":1}`
	case "POST /api/v1/messages/{id}/reply", "POST /api/v1/comments/{id}/reply":
		return `{"actor":{"kind":"session","id":"s1"},"attempt":1,"body":"probe"}`
	case "POST /api/v1/asks/{id}/rewrites":
		return ""
	case "POST /api/v1/asks/{id}/instructed-rewrites":
		return `{"instructions":"probe"}`
	}
	if probe, _, _, union := unionProbe(route, map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}); union {
		return probe
	}
	return `{"actor":{"kind":"session","id":"s1"}}`
}

func routeProbePayload(route apiRoute) any {
	if body := routeProbeBody(route); body != "" {
		return json.RawMessage(body)
	}
	return nil
}

func authRefusal(response *httptest.ResponseRecorder) (bool, string) {
	switch response.Code {
	case http.StatusUnauthorized:
		return true, "401"
	case http.StatusForbidden:
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		switch body.Code {
		case apicode.OAuthScopeRequired.V1Name(), "REPLY_FORBIDDEN", "ACCEPT_FORBIDDEN", "HANDOFF_FORBIDDEN":
			return true, "403 " + body.Code
		}
	}
	return false, ""
}

var bearerOwnCookieRefusals = map[string]apicode.Code{
	"/access/person":                                         apicode.AccessAccountRequired,
	"/projects/{key}/membership":                             apicode.AccessAccountRequired,
	"/projects/{key}/outside-task-grants":                    apicode.RunReportForbidden,
	"/issues/{key}/runs/{run}/launches/{number}":             apicode.RunReportForbidden,
	"/issues/{key}/runs/{run}/launches/{number}/execution":   apicode.RunReportForbidden,
	"/issues/{key}/runs/{run}/report":                        apicode.RunReportForbidden,
	"/issues/{key}/runs/{run}/reports/{receipt}":             apicode.RunReportForbidden,
	"/issues/{key}/runs/{run}/report-applications/{receipt}": apicode.RunReportForbidden,
	"/issues/{key}/runs/{run}/report-returns/{receipt}":      apicode.RunReportForbidden,
	"/issues/{key}/tasks/{task}/take":                        apicode.RunReportForbidden,
}

func ownCookieRefusalCode(route apiRoute) (string, bool) {
	pattern, _ := strings.CutPrefix(route.Pattern, versionPrefix(route.Version))
	code, own := bearerOwnCookieRefusals[pattern]
	if !own {
		return "", false
	}
	want, _, _ := codePair(route.Version, code)
	return want, true
}

func personalTokenHolding(t *testing.T, database *store.Store, scopes ...string) string {
	t.Helper()
	return personalTokenOwnedBy(t, database, "alice", scopes...)
}

func personalTokenOwnedBy(t *testing.T, database *store.Store, owner string, scopes ...string) string {
	t.Helper()
	plaintext, hash := newAgentToken()
	if scopes == nil {
		scopes = []string{}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
	`, owner, "probe", hash[:], plaintext[len("dsp_"):len("dsp_")+agentTokenPrefixLength], scopes); err != nil {
		t.Fatalf("insert a personal token: %v", err)
	}
	return plaintext
}

// Every row's auth cell is checked against what its handler does to a cookie caller, a bearer,
// and an anonymous request, so GET /api/v1 cannot describe a route the server refuses (or
// admits) differently. A row that names OAuth scopes is checked against three bearers: the
// deployment's shared token, which holds no scope and is refused OAUTH_SCOPE_REQUIRED; a
// person's own token holding exactly the scopes the row declares, which is admitted; and, on a
// row that names `approve`, a token of that person holding `person` alone, which is refused.
// That last probe is what holds the gate to the table: without it a row the table declares
// `approve` whose gate asked only for `person` would pass every test here. A row whose authority
// rule holds on the probe itself - one that holds where a query key names no value, which the
// probe never sends (GET /api/v2/agents/{session_id}/artifacts's list form) - is checked as a
// row naming that rule's scopes is.
//
// A token holding `person`, `approve` and `p0`, the widest set a person's token may hold, keeps
// every route the others reach (G4 of dispatch://INFRA-5637): it is admitted on every row that
// admits the token holding `person` and `approve`, and on every `any` row that names no scope,
// where the shared token is admitted. No probe body names a priority (routeProbeBody), so no
// probe meets the check a priority of 0 makes.
// If this test fails because it is brittle, delete it.
func TestRoutesTableAuthCellsMatchHandlers(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	personal := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	personOnly := personalTokenHolding(t, database, model.ScopePerson)
	withP0 := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
	withSettings := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeSettings)
	probe := func(t *testing.T, route apiRoute, credential string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(route.Method, routeProbePath(route.Pattern), bytes.NewReader([]byte(routeProbeBody(route))))
		request.Header.Set("Content-Type", "application/json")
		switch credential {
		case "cookie":
			request.Header.Set("X-Dispatch-User", "alice")
		case "anonymous":
		case "bearer":
			request.Header.Set("Authorization", "Bearer agent-token")
		default:
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s caller's probe of %s %s to answer", credential, route.Method, route.Pattern), answered)
	}
	expectAdmitted := func(t *testing.T, route apiRoute, credential string) {
		t.Helper()
		response := probe(t, route, credential)
		if refused, why := authRefusal(response); refused {
			t.Fatalf("%s %s is %q but refuses a %s caller with %s: %s", route.Method, route.Pattern, route.Auth, credential, why, response.Body.String())
		}
		if want, own := ownCookieRefusalCode(route); credential == "cookie" && own &&
			response.Code == http.StatusForbidden && refusalCode(response.Body.Bytes()) == want {
			t.Fatalf("%s %s is %q but refuses a cookie caller: %d %s", route.Method, route.Pattern, route.Auth, response.Code, response.Body.String())
		}
	}
	expectRefused := func(t *testing.T, route apiRoute, credential string) {
		t.Helper()
		response := probe(t, route, credential)
		if want, own := ownCookieRefusalCode(route); credential == "cookie" && own {
			if response.Code != http.StatusForbidden || refusalCode(response.Body.Bytes()) != want {
				t.Fatalf("%s %s refused the cookie with %d %s, want HTTP 403 %s", route.Method, route.Pattern, response.Code, response.Body.String(), want)
			}
			return
		}
		if refused, _ := authRefusal(response); !refused {
			t.Fatalf("%s %s is %q but admits a %s caller: %d %s", route.Method, route.Pattern, route.Auth, credential, response.Code, response.Body.String())
		}
	}
	expectScopeRefusal := func(t *testing.T, route apiRoute, credential string) {
		t.Helper()
		response := probe(t, route, credential)
		refused, why := authRefusal(response)
		if !refused || why != "403 "+apicode.OAuthScopeRequired.V1Name() {
			t.Fatalf("%s %s needs %v but answers a %s caller %d %s", route.Method, route.Pattern, route.OAuthScopes, credential, response.Code, response.Body.String())
		}
	}
	for _, route := range (&server{}).routes() {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			switch route.Auth {
			case authPublic:
				expectAdmitted(t, route, "anonymous")
			case authAny:
				expectRefused(t, route, "anonymous")
				expectAdmitted(t, route, "cookie")
				if len(route.OAuthScopes) > 0 || slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool { return rule.Absent }) {
					expectScopeRefusal(t, route, "bearer")
					if slices.Contains(route.OAuthScopes, model.ScopeApprove) {
						expectScopeRefusal(t, route, personOnly)
					}
					if slices.Contains(route.OAuthScopes, model.ScopeSettings) {
						expectScopeRefusal(t, route, personal)
						expectScopeRefusal(t, route, withP0)
						expectAdmitted(t, route, withSettings)
						return
					}
					expectAdmitted(t, route, personal)
					expectAdmitted(t, route, withP0)
					return
				}
				expectAdmitted(t, route, "bearer")
				expectAdmitted(t, route, withP0)
			case authBearer:
				expectRefused(t, route, "anonymous")
				expectRefused(t, route, "cookie")
				expectAdmitted(t, route, "bearer")
			case authBrowser:
				expectRefused(t, route, "anonymous")
				expectAdmitted(t, route, "cookie")
				for _, token := range []string{"bearer", withP0} {
					response := probe(t, route, token)
					if response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != apicode.BrowserSignInRequired.Name() {
						t.Errorf("token answered %d %s, want 403 BROWSER_SIGN_IN_REQUIRED", response.Code, response.Body)
					}
				}
			case authSignIn:
				expectRefused(t, route, "anonymous")
				expectAdmitted(t, route, "cookie")
				expectScopeRefusal(t, route, "bearer")
				expectScopeRefusal(t, route, personOnly)
				expectScopeRefusal(t, route, personal)
				expectScopeRefusal(t, route, withP0)
			default:
				t.Fatalf("route %s %s has auth %q", route.Method, route.Pattern, route.Auth)
			}
		})
	}
}
