package api

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
				Method      string `json:"method"`
				Path        string `json:"path"`
				Auth        string `json:"auth"`
				Description string `json:"description"`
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
		return apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: pattern, Caller: callerRule{Kind: callerSignedIn}, IDs: entry}}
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

func asTheRuleAdmits(route apiRoute) (header, value string) {
	switch route.Caller.Kind {
	case callerBearer, callerLegionDaemon, callerRoleHolderDaemon:
		return "Authorization", "Bearer agent-token"
	}
	return "X-Dispatch-User", "alice"
}

func routeProbeBody(route apiRoute) string {
	return routeProbeBodyAs(route, "s1")
}

// routeProbeBodyAs is the JSON body a probe sends, naming session as its actor. Every mutation
// that decodes before it authenticates accepts `actor` (a bearer's self-identification). Kinds of
// route need more: a review route refuses a body without a valid state (400 INVALID_REVIEW) before
// it reads the document, so its probe is an approval; a reply route answers REPLY_FORBIDDEN, the
// refusal its caller rule names, to a malformed reply as well as to the wrong caller, so its probe
// must be a complete reply for a bearer the caller gate admits to read as admitted; and a /api/v2
// route whose body is a union is decoded before its handler runs, and its decoder refuses a body
// naming no arm 400 before the authority gate judges the scope an arm needs (gateV2Authorities),
// so its probe is an arm its decoder reads that no authority rule gates (unionProbe).
func routeProbeBodyAs(route apiRoute, session string) string {
	id, _ := json.Marshal(session)
	actor := `{"kind":"session","id":` + string(id) + `}`
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/artifacts/{id}/reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
		return `{"state":"approved"}`
	case "POST /api/v1/messages/{id}/reply", "POST /api/v1/comments/{id}/reply":
		return `{"actor":` + actor + `,"attempt":1,"body":"probe"}`
	}
	if probe, _, _, union := unionProbe(route, map[string]any{"actor": map[string]any{"kind": "session", "id": session}}); union {
		return probe
	}
	return `{"actor":` + actor + `}`
}

func authRefusal(response *httptest.ResponseRecorder, rule callerRule) (bool, string) {
	switch response.Code {
	case http.StatusUnauthorized:
		return true, "401"
	case http.StatusForbidden:
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if code := rule.refusalCode(); answersCode(body.Code, apicode.OAuthScopeRequired) ||
			!code.IsZero() && answersCode(body.Code, code) ||
			rule.Kind == callerOwnSession && answersCode(body.Code, apicode.SessionScope) {
			return true, "403 " + body.Code
		}
	}
	return false, ""
}

// answersCode is whether name, the code a refusal's body carries, is code under the name either
// version answers it by.
func answersCode(name string, code apicode.Code) bool {
	return name != "" && (name == code.Name() || name == code.V1Name())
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
