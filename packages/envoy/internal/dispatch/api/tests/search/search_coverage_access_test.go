//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var coveragePaths = []string{"/api/v1/search/coverage", "/api/v2/search-coverage"}

const closeTheCoverageSources = `do $close$
declare
	closed text;
begin
	foreach closed in array array['search_coverage_counts', 'search_coverage_deltas', 'embedding_queue', 'search_upkeep_counts',
		'search_upkeep_issues', 'search_upkeep_marks', 'search_upkeep_mark_texts', 'search_upkeep_state', 'search_upkeep_window_ages'] loop
		execute format('revoke select, insert, update, delete on public.%I from dispatch_app', closed);
		execute format('alter table public.%I enable row level security', closed);
		execute format('create policy coverage_closed_to_requests on public.%I to dispatch_app using (false)', closed);
	end loop;
	revoke execute on function public.search_upkeep_issue_classes(text[]) from public, dispatch_app;
	revoke execute on function public.search_upkeep_kept_triggers_stand() from public, dispatch_app;
end $close$`

func coverageOnRequests(t *testing.T, f testserver.AccessFixture, served *api.ServerForTest, requests *store.Store) http.Handler {
	t.Helper()
	deps := f.Deps
	deps.Store = requests
	routes := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(testserver.DirectServer(deps)) {
		routes[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.Handler)
	found := 0
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Method != http.MethodGet || !slices.Contains(coveragePaths, route.Pattern) {
			continue
		}
		request, ok := routes[route.Method+" "+route.Pattern]
		if !ok {
			continue
		}
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			viewer, err := served.CallerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", route.Pattern, err)
				return
			}
			request.Handler(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			})))
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		found++
	}
	if found != len(coveragePaths) {
		t.Fatalf("found %d of the coverage routes %v", found, coveragePaths)
	}
	return mux
}

func coverageBody(t *testing.T, handler http.Handler, path, login string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: status=%d body=%s, want 200", path, login, response.Code, response.Body.String())
	}
	return response.Body.String()
}

func requireTheOwnersReport(t *testing.T, stage string, owners, requests http.Handler, login string) {
	t.Helper()
	for _, path := range coveragePaths {
		answered := false
		for range 5 {
			before := coverageBody(t, owners, path, login)
			got := coverageBody(t, requests, path, login)
			if after := coverageBody(t, owners, path, login); before != after {
				continue
			}
			answered = true
			if got != before {
				t.Errorf("%s, %s as %s: the request role's report differs from the owner's:\n%s\nwant:\n%s", stage, path, login, got, before)
			}
			break
		}
		if !answered {
			t.Fatalf("%s, %s as %s: the owner's report changed between its two reads in each of 5 tries", stage, path, login)
		}
	}
}

const noCoverageText = "it answers only an open caller who may read every project, and never a restricted member"

var coverageSnapshotBegin = regexp.MustCompile(`(?i)^\s*begin\b.*\brepeatable read\b`)

func requireNotFound(t *testing.T, stage string, handler http.Handler, path, login string) {
	t.Helper()
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
	if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), noCoverageText) {
		t.Errorf("%s, %s as %s: status=%d body=%s, want 404 NOT_FOUND", stage, path, login, refused.Code, refused.Body.String())
	}
}

func requireNoReport(t *testing.T, stage string, sent *storetest.SentStatements, owners, requests http.Handler, login string) {
	t.Helper()
	for _, path := range coveragePaths {
		requireNotFound(t, stage+", the owner pool", owners, path, login)
		from := sent.StatementCount()
		requireNotFound(t, stage+", the request role", requests, path, login)
		for _, statement := range sent.StatementsSince(from) {
			if coverageSnapshotBegin.MatchString(statement.SQL) {
				t.Errorf("%s, %s as %s on the request role opened the coverage snapshot, want the route to refuse before it", stage, path, login)
				break
			}
		}
	}
}

var coverageEarlyCheck = "select " + access.EveryProjectClause("$1")

type accessChangeBeforeTheSnapshot struct {
	database *store.Store
	mu       sync.Mutex
	checked  bool
	project  string
	made     string
	err      error
}

func (change *accessChangeBeforeTheSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	change.mu.Lock()
	defer change.mu.Unlock()
	switch {
	case data.SQL == coverageEarlyCheck:
		change.checked = true
	case change.checked && change.project != "" && coverageSnapshotBegin.MatchString(data.SQL):
		_, change.err = change.database.Pool.Exec(context.WithoutCancel(ctx),
			`insert into projects (key, name, default_assignee, visibility) values ($1, $1, 'alice', 'public')`, change.project)
		change.made, change.project = change.project, ""
	}
	return ctx
}

func (*accessChangeBeforeTheSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func (change *accessChangeBeforeTheSnapshot) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	change.mu.Lock()
	defer change.mu.Unlock()
	for _, queued := range data.Batch.QueuedQueries {
		if queued.SQL == coverageEarlyCheck {
			change.checked = true
		}
	}
	return ctx
}

func (*accessChangeBeforeTheSnapshot) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (*accessChangeBeforeTheSnapshot) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {
}

func (change *accessChangeBeforeTheSnapshot) arm(project string) {
	change.mu.Lock()
	defer change.mu.Unlock()
	change.checked, change.project, change.made, change.err = false, project, "", nil
}

func (change *accessChangeBeforeTheSnapshot) disarm() (string, error) {
	change.mu.Lock()
	defer change.mu.Unlock()
	change.project = ""
	return change.made, change.err
}

func requireAnAccessChangeBeforeTheSnapshotRefused(t *testing.T, stage string, f testserver.AccessFixture, served *api.ServerForTest, login string) {
	t.Helper()
	change := &accessChangeBeforeTheSnapshot{database: f.Database}
	requestStore := storetest.Request(t, storetest.TracedStore(t, f.Database, change))
	storetest.RequireRoleOf(t, requestStore, stage, store.RequestRole)
	projects := []string{"RACEA", "RACEB", "RACEC", "RACED"}
	for _, pool := range []struct {
		name    string
		handler http.Handler
	}{
		{"the owner pool", coverageOnRequests(t, f, served, storetest.TracedStore(t, f.Database, change))},
		{"the request role", coverageOnRequests(t, f, served, requestStore)},
	} {
		for _, path := range coveragePaths {
			coverageBody(t, pool.handler, path, login)
			project := projects[0]
			projects = projects[1:]
			change.arm(project)
			refused := apitest.DispatchRequest(t, pool.handler, http.MethodGet, path, nil, login)
			if made, err := change.disarm(); err != nil || made != project {
				t.Fatalf("%s, %s on %s as %s: project %s was not made between the route's check and the snapshot (made %q, %v)",
					stage, path, pool.name, login, project, made, err)
			}
			if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), noCoverageText) {
				t.Errorf("%s, %s on %s as %s, project %s made after the route's check: status=%d body=%s, want 404 NOT_FOUND",
					stage, path, pool.name, login, project, refused.Code, refused.Body.String())
			}
		}
	}
}

var keptCoverageRead = regexp.MustCompile(`\bwith\s+deltas\s+as\b`)

func requireTheKeptReadAlone(t *testing.T, sent *storetest.SentStatements, requests http.Handler, login string) {
	t.Helper()
	for _, path := range coveragePaths {
		from := sent.StatementCount()
		coverageBody(t, requests, path, login)
		reads := 0
		for _, statement := range sent.StatementsSince(from) {
			if keptCoverageRead.MatchString(statement.SQL) {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("%s as %s sent the kept counts' read %d times, want once", path, login, reads)
		}
	}
}

func TestSearchCoverageAnswersThroughTheRequestRoleUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	for _, email := range []string{apitest.AccessOwner, apitest.AccessFull} {
		testserver.SeedMember(t, database, deps, email, "full", "")
	}
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	f.Project(t, "SHOWN")
	f.Project(t, "HIDDEN")
	for _, project := range []string{"SHOWN", "HIDDEN"} {
		testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", project)
	}
	sent := &storetest.SentStatements{}
	requestStore := storetest.Request(t, storetest.SentStore(t, database, sent))
	storetest.RequireRoleOf(t, requestStore, "before the coverage reads", store.RequestRole)
	requests := coverageOnRequests(t, f, served, requestStore)
	apitest.SeedExec(t, database, "close the report's sources to requests", closeTheCoverageSources)

	for _, login := range []string{apitest.AccessOwner, apitest.AccessFull} {
		requireTheOwnersReport(t, "every project public", handler, requests, login)
	}
	requireNoReport(t, "every project public, a restricted member who sees every project", sent, handler, requests, apitest.AccessRestricted)
	f.MakePrivate(t, "HIDDEN")
	requireTheOwnersReport(t, "HIDDEN private", handler, requests, apitest.AccessOwner)
	requireTheKeptReadAlone(t, sent, requests, apitest.AccessOwner)
	requireNoReport(t, "HIDDEN private, a member who does not see HIDDEN", sent, handler, requests, apitest.AccessFull)
	requireNoReport(t, "HIDDEN private, a restricted member who sees every project", sent, handler, requests, apitest.AccessRestricted)
	requireAnAccessChangeBeforeTheSnapshotRefused(t, "HIDDEN private", f, served, apitest.AccessOwner)

	apitest.SeedExec(t, database, "drop the kept count triggers", kepttriggers.DropSQL)
	apitest.ApplySearchUpkeep(t, database)
	requireTheOwnersReport(t, "the search upkeep, HIDDEN private", handler, requests, apitest.AccessOwner)
	requireNoReport(t, "the search upkeep, a member who does not see HIDDEN", sent, handler, requests, apitest.AccessFull)
	requireNoReport(t, "the search upkeep, a restricted member who sees every project", sent, handler, requests, apitest.AccessRestricted)
	f.Project(t, "LATER")
	testserver.MakeProjectPrivate(t, database, deps, "LATER")
	requireNoReport(t, "the search upkeep, LATER private, which the owner of SHOWN and HIDDEN does not see", sent, handler, requests, apitest.AccessOwner)
}
