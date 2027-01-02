//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	fenceTestProject = "FENCEA"
	fenceTestDaemon  = core.LegionDaemonSessionPrefixForTest + fenceTestProject
)

const (
	fenceRaiseRoute         = "PUT /api/v2/projects/{key}/legion/fence"
	internalFenceRaiseRoute = "PUT /api/internal/projects/{key}/fence"
)

func fenceOuterRefusal(route core.ApiRouteForTest) string {
	facts := core.CallerKindFactsOfForTest(route.Caller.Kind)
	daemon := model.Actor{Kind: "session", ID: fenceTestDaemon, Proven: true,
		Credential: &model.Credential{Session: fenceTestDaemon, Scopes: []string{model.ScopeLegionStatus}}}
	browser := false
	for _, refuses := range []core.CallerRefusal{facts.ScopeRefuses, facts.Refuses} {
		probe := httptest.NewRequest(route.Method, "/", nil)
		browser = browser || refuses != nil && refuses(&core.Server{}, probe, daemon, false) && !refuses(&core.Server{}, probe, daemon, true)
	}
	switch {
	case browser:
		return apicode.BrowserSignInRequired.Name()
	case requestkit.CallerRuleAlternativeForTest(route.Caller) != core.ControllerRuleForTest &&
		slices.ContainsFunc(requestkit.CallerRuleScopesForTest(route.Caller), func(scope string) bool { return scope != model.ScopeLegionStatus }):
		return apicode.OAuthScopeRequired.Name()
	case route.Scope == core.ScopeDeploymentForTest:
		return apicode.ProjectScopeDeployment.Name()
	}
	return ""
}

func fenceWalkPath(route core.ApiRouteForTest, fixture apitest.ProjectFixture) string {
	segments := strings.Split(route.Pattern, "/")
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
			continue
		}
		owner := ""
		if index > 0 {
			owner = segments[index-1]
		}
		value := "x"
		switch name := strings.TrimSuffix(segment[1:len(segment)-1], "..."); name {
		case "key":
			value = fixture.Issue
			if owner == "projects" {
				value = fixture.Key
			}
		case "id":
			switch route.ProjectOf {
			case core.ProjectPathArtifactForTest:
				value = fixture.Document
			case core.ProjectPathAskForTest:
				value = fixture.Ask
			case core.ProjectPathCommentForTest:
				value = fixture.Comment
			case core.ProjectPathMessageForTest:
				value = fixture.Message
			case core.ProjectPathResultForTest:
				value = fixture.Result
			default:
				value = "5f0e6a1c-7b2d-4c3e-9a8f-1d2c3b4a5e6f"
			}
		case "session_id":
			value = fenceTestDaemon
		case "slug":
			value = "notes"
		case "number", "attempt":
			value = "1"
		case "login":
			value = apitest.BrokerTestPerson
		case "owner":
			value = "owner"
		case "repo":
			value = "repo"
		}
		segments[index] = url.PathEscape(value)
	}
	return strings.Join(segments, "/")
}

type fenceWrite struct {
	row  core.ApiRouteForTest
	path string
	body map[string]any
}

func fenceWritesOf(route core.ApiRouteForTest, fixture apitest.ProjectFixture) []fenceWrite {
	path := fenceWalkPath(route, fixture)
	if !route.HasCases() {
		return []fenceWrite{{row: route, path: path, body: map[string]any{}}}
	}
	var writes []fenceWrite
	for _, entry := range route.Entries {
		write := fenceWrite{row: entry.Route, path: path, body: map[string]any{}}
		if entry.DryRun {
			write.path += "?dry_run=true"
		}
		if named := route.By.Value; named != "" {
			write.body[named] = entry.Name
		}
		values := strings.Split(fenceWalkPath(entry.Route, fixture), "/")
		for index, segment := range strings.Split(entry.Route.Pattern, "/") {
			if wildcard := strings.Trim(segment, "{.}"); strings.HasPrefix(segment, "{") && !core.PatternNames(route.Pattern, wildcard) {
				write.body[entry.Path[wildcard]] = values[index]
			}
		}
		writes = append(writes, write)
	}
	return writes
}

// TestEveryWriteRouteIsBehindTheFence walks every composed write route of both versions, the test
// hooks in, each built into its own chain as register builds it (routeHandler) with
// its handler replaced by one that fails the test for any row but a raise, and sends it the FENCEA
// daemon's write at Legion-Epoch FENCEA/1 while FENCEA's fence stands at 2, with an
// Idempotency-Key, on the daemon's own broker token (LiveDaemonTokenOf). Each answers 409
// STALE_EPOCH, runs no handler and stores no request_keys row, but:
//
//   - the raise's row at each of its addresses, sent a raise to 3 and no key, whose handler runs:
//     the comparison passes over it, and its caller check admits the project's daemon;
//   - the rows no daemon credential passes (fenceOuterRefusal), each answering its outer layer's
//     own code; the walk must meet each of the three codes at least once, or the derivation reads
//     no row it was written for;
//   - the hosted CI rows, each answering the hosted CI resolver's refusal
//     (apitest.NotTheHostedCIResolversRefusal), since they read a GitHub-hosted job's Actions OIDC
//     token alone, before the fence.
//
// A route with cases is sent a write of each case, and its entry is the row that says what it
// answers (fenceWritesOf).
//
// It also holds each write route the walk built to the fence's wrapper as routeHandler mounts it,
// on the chain of each of its rows (ServerHooks.FenceMounted), the rows an outer layer refuses a
// daemon first among them, whose answer alone cannot show the wrapper.
func TestEveryWriteRouteIsBehindTheFence(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	caller := testserver.NewBrokerCaller(t)
	const daemonToken = "the-fence-walk-daemon-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(caller.Jkt, fenceTestProject))
	fixture := testserver.SeedCheckResult(t, rig, testserver.SeedProject(t, rig, fenceTestProject, "Fence A"))
	if _, err := legion.RaiseFence(t.Context(), rig.Database.Pool, fenceTestProject, 2, fenceTestDaemon, legion.RaiseHooks{}); err != nil {
		t.Fatalf("raise %s's fence to 2: %v", fenceTestProject, err)
	}

	isAWrite := func(route core.ApiRouteForTest) bool { return route.Method != http.MethodGet }
	visits := apptest.VisitsOf(t, true, isAWrite)
	routes := testserver.ServedRoutes(rig.Served)
	mounted := map[string]bool{}
	rig.Served.Hooks.FenceMounted = func(name string) { mounted[name] = true }
	var unmounted []string
	keys := map[string]string{}
	var raises []string
	writes, refusedOutside, fenced, hosted := 0, 0, 0, 0
	outside := map[string]int{}
	for _, served := range routes {
		if !isAWrite(served) {
			continue
		}
		raise := core.CallerKindFactsOfForTest(served.Caller.Kind).FenceRefuses != nil
		ran, name := 0, ""
		clear(mounted)
		mux := http.NewServeMux()
		mux.HandleFunc(served.Method+" "+served.Pattern, api.ServerRouteHandlerForTest(rig.Served, testserver.RunningInstead(served, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			if !raise {
				t.Errorf("%s ran its handler for the FENCEA daemon's write at epoch 1 under fence 2", name)
			}
			w.WriteHeader(http.StatusNoContent)
		})))
		visits.Add(served)
		for _, write := range fenceWritesOf(served, fixture) {
			writes++
			route := write.row
			ran, name = 0, route.Method+" "+route.Pattern
			if !mounted[name] {
				unmounted = append(unmounted, name)
			}
			if raise {
				write.body["epoch"] = 3
			}
			request := caller.Presenting(t, route.Method, write.path, daemonToken, write.body)
			request.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/1")
			if !raise {
				key := "fence-walk-" + strconv.Itoa(writes)
				keys[key] = name
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(response.Body.Bytes(), &refusal)
			outer := fenceOuterRefusal(route)
			switch {
			case raise:
				raises = append(raises, name)
				if ran != 1 || response.Code != http.StatusNoContent {
					t.Errorf("%s, the raise, answered %d %s and ran its handler %d times, want its handler once: the comparison passes over the raise",
						name, response.Code, response.Body.String(), ran)
				}
			case route.Caller.Kind == core.CallerHostedCI:
				hosted++
				if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
					t.Errorf("%s %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", name, why)
				}
			case outer != "":
				refusedOutside++
				outside[outer]++
				if refusal.Code != outer {
					t.Errorf("%s answered %d %s, want its outer layer's %s (fenceOuterRefusal: its row's class %q, caller rule %s)",
						name, response.Code, response.Body.String(), outer, route.Scope, requestkit.CallerKindNameForTest(route.Caller.Kind))
				}
			default:
				if response.Code != http.StatusConflict || refusal.Code != contracts.StaleEpochCode {
					t.Errorf("%s answered %d %s, want 409 %s before its handler", name, response.Code, response.Body.String(), contracts.StaleEpochCode)
					continue
				}
				fenced++
			}
		}
	}
	if want := []string{fenceRaiseRoute, internalFenceRaiseRoute}; !slices.Equal(raises, want) {
		t.Errorf("the walk met the raise at %v, want %v", raises, want)
	}
	for _, code := range []string{apicode.BrowserSignInRequired.Name(), apicode.OAuthScopeRequired.Name(), apicode.ProjectScopeDeployment.Name()} {
		if outside[code] == 0 {
			t.Errorf("the walk met no write route whose outer layer answers %s (fenceOuterRefusal), want one at least", code)
		}
	}
	rows, err := rig.Database.Pool.Query(context.Background(), `select idempotency_key from request_keys`)
	if err != nil {
		t.Fatalf("read the request keys: %v", err)
	}
	claimed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the request keys: %v", err)
	}
	for _, key := range claimed {
		if name, sent := keys[key]; sent {
			t.Errorf("%s stored a request_keys row (%s) for a write the fence refused", name, key)
		}
	}

	t.Logf("walked %d write routes: %d fenced, %d refused outside the wrapper %v, %d refused by the hosted CI resolver, %d raise rows",
		writes, fenced, refusedOutside, outside, hosted, len(raises))
	if len(unmounted) > 0 {
		t.Errorf("routeHandler mounts the fence's wrapper on no chain of %v, want every write route's", unmounted)
	}
}
