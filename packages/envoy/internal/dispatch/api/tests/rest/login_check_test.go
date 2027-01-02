//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestAWriteRunsOnlyAsThePersonWhoPressedIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LOGIN", "Pressed by whom")
	comments := "/api/v1/issues/" + issue + "/comments"
	alice, bob, empty := "alice", "bob", " "
	count := func(table string) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	commentsBefore := count("comments")

	for name, refused := range map[string]*httptest.ResponseRecorder{
		"a POST pressed by bob, sent as alice": apitest.PressedAs(t, handler, http.MethodPost, comments,
			map[string]any{"body": "Pressed by bob."}, "alice", &bob, "pressed-by-bob"),
		"a PATCH pressed by bob": apitest.PressedAs(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"title": "Renamed under bob"}, "alice", &bob, "patch-by-bob"),
		"a PUT pressed by bob": apitest.PressedAs(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue+"/state",
			map[string]any{}, "alice", &bob, ""),
		"a DELETE pressed by bob": apitest.PressedAs(t, handler, http.MethodDelete, "/api/v2/issues/"+issue+"/subscribers/s1",
			nil, "alice", &bob, ""),
		"a bearer naming alice": apitest.PressedAs(t, handler, http.MethodPost, comments,
			map[string]any{"body": "From a token.", "actor": map[string]string{"kind": "session", "id": "s1"}}, "agent-token", &alice, "token-press"),
		"a header naming nobody": apitest.PressedAs(t, handler, http.MethodPost, comments,
			map[string]any{"body": "Pressed by nobody."}, "alice", &empty, "pressed-by-nobody"),
	} {
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != contracts.DispatchLoginChanged {
			t.Errorf("%s: status=%d body=%s, want 409 %s", name, refused.Code, refused.Body.String(), contracts.DispatchLoginChanged)
		}
		if refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Errorf("%s: the refusal echoes a key, want it answered before the key is read", name)
		}
	}
	if keys, made := count("request_keys"), count("comments")-commentsBefore; keys != 0 || made != 0 {
		t.Fatalf("the refused writes left %d keys and %d comments, want none: nothing runs", keys, made)
	}

	upperAlice := "Alice"
	for name, ran := range map[string]*httptest.ResponseRecorder{
		"pressed by alice, cased otherwise": apitest.PressedAs(t, handler, http.MethodPost, comments,
			map[string]any{"body": "Pressed by alice."}, "alice", &upperAlice, "pressed-by-alice"),
		"no header": apitest.PressedAs(t, handler, http.MethodPost, comments,
			map[string]any{"body": "No header."}, "alice", nil, "no-header"),
	} {
		if ran.Code != http.StatusCreated {
			t.Errorf("%s: status=%d body=%s, want the comment made", name, ran.Code, ran.Body.String())
		}
	}
	if unresolved := apitest.PressedAs(t, handler, http.MethodPost, comments,
		map[string]any{"body": "Signed out."}, "", &alice, "signed-out"); unresolved.Code != http.StatusUnauthorized {
		t.Errorf("a caller that resolves to nobody: status=%d body=%s, want the caller gate's 401", unresolved.Code, unresolved.Body.String())
	}
	if read := apitest.PressedAs(t, handler, http.MethodGet, comments, nil, "alice", &bob, ""); read.Code != http.StatusOK {
		t.Errorf("a read naming another login: status=%d, want it answered as ever", read.Code)
	}
}

func TestAReadMarkRunsOnlyAsThePersonWhoPressedIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "MARK", "Read by whom")
	state := "/api/v1/me/issues/" + issue + "/state"
	alice, bob := "alice", "bob"
	lastRead := func() *int {
		var seq *int
		if err := database.Pool.QueryRow(context.Background(), `
			select max(last_read_seq) from user_issue_state where login = 'alice' and issue_key = $1
		`, issue).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	refused := apitest.PressedAs(t, handler, http.MethodPut, state, map[string]any{"last_read_seq": 3}, "alice", &bob, "")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != contracts.DispatchLoginChanged {
		t.Fatalf("a read mark pressed by bob on alice's session: status=%d body=%s, want 409 %s",
			refused.Code, refused.Body.String(), contracts.DispatchLoginChanged)
	}
	if seq := lastRead(); seq != nil {
		t.Fatalf("the refused mark left alice's last read at %d, want her state untouched", *seq)
	}
	if marked := apitest.PressedAs(t, handler, http.MethodPut, state, map[string]any{"last_read_seq": 3}, "alice", &alice, ""); marked.Code != http.StatusOK {
		t.Fatalf("alice's own read mark: status=%d body=%s, want 200", marked.Code, marked.Body.String())
	}
	if seq := lastRead(); seq == nil || *seq != 3 {
		t.Fatalf("alice's own mark left her last read at %v, want 3", seq)
	}
}

func TestEveryWriteRouteChecksWhoPressedIt(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	handler = testserver.BesideRows(served, handler, testserver.MadeUpRows(served)...)
	bob := "bob"
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool { return route.Method != http.MethodGet })
	writes, table := 0, append(testserver.ServedRoutes(served), testserver.MadeUpRoutes()...)
	for _, route := range core.RoutesAndEntries(table) {
		if route.Method == http.MethodGet {
			continue
		}
		writes++
		var path []string
		for segment := range strings.SplitSeq(route.Pattern, "/") {
			switch {
			case segment == "{$}":
				segment = ""
			case strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}"):
				segment = "x"
			}
			path = append(path, segment)
		}
		asked := testserver.AtPublicAddress(t, table, route, strings.Join(path, "/"), map[string]any{})
		callers := []string{"alice"}
		if len(requestkit.CallerRuleScopesForTest(route.Caller)) == 0 {
			callers = append(callers, "agent-token")
		}
		for _, caller := range callers {
			refused := apitest.PressedAs(t, handler, asked.Method, asked.Target, asked.Body, caller, &bob, "")
			var refusal struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(refused.Body.Bytes(), &refusal)
			status, code := http.StatusConflict, contracts.DispatchLoginChanged
			if caller == "agent-token" && route.Caller.Kind == core.CallerBrowserSignInForTest {
				status, code = http.StatusForbidden, apicode.BrowserSignInRequired.Name()
			}
			if route.Caller.Kind == core.CallerHostedCI {
				if why := apitest.NotTheHostedCIResolversRefusal(refused); why != "" {
					t.Errorf("%s %s pressed by bob and sent as %s %.200s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone",
						route.Method, route.Pattern, caller, why)
				}
			} else if refused.Code != status || refusal.Code != code {
				t.Errorf("%s %s pressed by bob and sent as %s: status=%d body=%.200s, want %d %s",
					route.Method, route.Pattern, caller, refused.Code, refused.Body.String(), status, code)
			}
		}
		if !testserver.MadeUp(route) {
			visits.Add(route)
		}
	}
	if writes == 0 {
		t.Fatal("the routes table holds no write route")
	}
}
