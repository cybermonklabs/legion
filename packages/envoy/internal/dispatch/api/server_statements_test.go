package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachMountedRouteSucceedsWhereItsStatementsAreJudged: TestAllPublicDeploymentUnchanged judges what the reads send and
// the parts of compatibilityRun what the writes send, each with the answer that its drive names. A route whose drive there
// is refused succeeds here, so that no route is judged by its refusal alone.
func TestEachMountedRouteSucceedsWhereItsStatementsAreJudged(t *testing.T) {
	t.Parallel()
	succeeds := map[string]bool{}
	for _, drives := range []map[string]rowDrive{readRowDrives, getWriteDrives} {
		for name, drive := range drives {
			succeeds[name] = drive.status < http.StatusMultipleChoices
		}
	}
	for _, drives := range compatibilityDrives(t) {
		for _, drive := range drives {
			name := drive.route.Method + " " + drive.route.Pattern
			succeeds[name] = succeeds[name] || drive.status < http.StatusMultipleChoices
		}
	}
	var sent storetest.ServerStatements
	tour := newRouteTourOn(t, sent.Store(t, storetest.Open(t)))
	steps := append(tourSteps(),
		tourStep{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Status: http.StatusOK, Setup: shadowOfADayWithoutRuns},
		tourStep{Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Status: http.StatusOK, Setup: aRunWithAPlan})
	for _, route := range tour.served.routes() {
		name := route.Method + " " + route.Pattern
		// This release restores no document: each answer is 409 RESTORE_NOT_AVAILABLE, and that is the route's work.
		restores := strings.HasSuffix(route.Pattern, "/artifacts/{id}/restores")
		if succeeds[name] || restores || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		at := slices.IndexFunc(steps, func(step tourStep) bool {
			direct := step.Method == route.Method && versionPrefix(route.Version)+step.Pattern == route.Pattern
			return step.Status < http.StatusMultipleChoices && step.Setup != nil && (direct || compatibilityLegacyMatch(route, step))
		})
		if at < 0 {
			t.Errorf("%s has no drive that succeeds, so nobody has seen what it sends", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			request := steps[at].Setup(t, tour)
			if name == "GET /api/v1/credential-grants" {
				request.Query = url.Values{"approver": {"me"}}
			}
			answer := httptest.NewRecorder()
			tour.handler.ServeHTTP(answer, tour.request(t, route, request, ""))
			if answer.Code != steps[at].Status {
				t.Errorf("%s answers %d %s, want %d", name, answer.Code, cutBody(answer.Body.String()), steps[at].Status)
			}
		})
	}
	(&rlsServer{handler: tour.handler, served: tour.served, database: tour.database}).awaitWork(t)
	sent.Require(t, "the routes whose drives are refused", 1)
}

func aRunWithAPlan(t *testing.T, tour *routeTour) tourRequest {
	run := tour.goingRun(t)
	seedGoingPlan(t, tour.database, run, tour.issue(t).Key)
	return tourRequest{Path: map[string]string{"id": run}, As: tourBearer(tour.personToken)}
}

func shadowOfADayWithoutRuns(_ *testing.T, tour *routeTour) tourRequest {
	const repo = "/repos/cybermonklabs/legion"
	for path, body := range map[string]map[string]any{
		"GET " + repo + "/installation":                                          {"id": 77, "app_slug": "dispatch-test", "permissions": map[string]any{"actions": "read"}},
		"POST /app/installations/77/access_tokens":                               {"token": "ghs_fake_77", "expires_at": "2099-01-01T00:00:00Z"},
		"GET " + repo + "/actions/workflows/" + mergeBotShadowWorkflow + "/runs": {"total_count": 0, "workflow_runs": []any{}},
	} {
		method, target, _ := strings.Cut(path, " ")
		status := http.StatusOK
		if method == http.MethodPost {
			status = http.StatusCreated
		}
		tour.github.answer(method, target, compatibilityLegacyGitHubJSON(status, body))
	}
	tour.served.deps.MergeWindowRepos = []string{"cybermonklabs/legion"}
	return tourRequest{Query: map[string][]string{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
}

// TestAHandlerThatSetsItsOwnRoleIsNamed and one that reads the retired session storage: the controls of the check on
// everything that the routes send.
func TestAHandlerThatSetsItsOwnRoleIsNamed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, statement, want string }{
		{"one that takes dispatch_open", `select set_config('role', 'dispatch_open', true)`, "sets a role in a way of its own"},
		{"one that reads the retired session storage", `select from public.session_projects`, "names session_projects"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var sent storetest.ServerStatements
			tour := newRouteTourOn(t, sent.Store(t, storetest.Open(t)))
			mux := http.NewServeMux()
			mux.Handle("/", tour.handler)
			mux.HandleFunc("GET /own-statement", func(w http.ResponseWriter, r *http.Request) {
				tx, err := tour.served.deps.Store.Pool.Begin(store.WithViewer(r.Context(), store.Viewer{Open: true}))
				if err != nil {
					t.Errorf("begin the handler's transaction: %v", err)
					return
				}
				defer tx.Rollback(r.Context())
				_, _ = tx.Exec(r.Context(), row.statement)
			})
			dispatchRequest(t, mux, http.MethodGet, "/api/v1/projects", nil, "alice")
			if faults := sent.Faults(); len(faults) != 0 {
				t.Fatalf("the server's own handler is reported: %q", faults)
			}
			dispatchRequest(t, mux, http.MethodGet, "/own-statement", nil, "alice")
			if faults := sent.Faults(); len(faults) != 1 || !strings.Contains(faults[0], row.want) || !strings.Contains(faults[0], row.statement) {
				t.Errorf("the check reports %q, want one fault that says %q and names %q", faults, row.want, row.statement)
			}
		})
	}
}

// requireNothingHidden asks each route of drives that can hide a row to hide one, and then wants every project public and
// every person a full member: without the policies nothing would keep a hidden row from anybody. It speaks of the routes
// alone. access.TestNothingIsHiddenBeforeRowSecurityIsOn holds the writers behind them, and nothing holds a new writer.
func (world *compatibilityWorld) requireNothingHidden(t *testing.T, drives []compatibilityDrive) {
	t.Helper()
	for _, drive := range drives {
		for member, value := range hidingMembers(drive.route) {
			sent := drive.setup(t, world.tour)
			body := compatibilityBody(t, sent.Body)
			body[member] = value
			sent.Body = body
			world.serve(t, drive.route, sent)
		}
	}
	world.server.awaitWork(t)
	if hidden := hiddenRows(t, world.tour.database); len(hidden) != 0 {
		t.Errorf("while the policies are off, the routes of this part hid %q", hidden)
	}
}

// hidingMembers are the members of a write's document that can hide rows, each with the value that does.
func hidingMembers(route apiRoute) map[string]string {
	members := map[string]string{}
	for _, body := range append(slices.Collect(maps.Values(route.Body.Arms)), route.Body.Type, route.Shape.Request) {
		document := reflect.TypeOf(body)
		for document != nil && document.Kind() == reflect.Pointer {
			document = document.Elem()
		}
		if document == nil || document.Kind() != reflect.Struct {
			continue
		}
		for _, field := range reflect.VisibleFields(document) {
			for value := range strings.SplitSeq(field.Tag.Get("enum"), ",") {
				if value == model.ProjectPrivate || value == string(model.MemberRestricted) {
					name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
					members[name] = value
				}
			}
		}
	}
	return members
}

func hiddenRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	var hidden []string
	if err := database.Pool.QueryRow(t.Context(), `select array(
		select 'project ' || key from public.projects where visibility <> 'public'
		union all select 'person ' || email from public.people where member_kind <> 'full' order by 1)`).Scan(&hidden); err != nil {
		t.Fatalf("read what is hidden: %v", err)
	}
	return hidden
}

func TestTheRoutesThatCanHideARowAreAskedAndAHiddenRowIsSeen(t *testing.T) {
	t.Parallel()
	asked := map[string]bool{}
	for _, drives := range compatibilityDrives(t) {
		for _, drive := range drives {
			for member, value := range hidingMembers(drive.route) {
				asked[drive.route.Method+" "+drive.route.Pattern+" "+member+"="+value] = true
			}
		}
	}
	want := []string{
		"PUT /api/v1/members/{email} member_kind=restricted", "PUT /api/v1/projects/{key}/access visibility=private",
		"PUT /api/v2/members/{email} member_kind=restricted", "PUT /api/v2/projects/{key}/access visibility=private",
	}
	if got := slices.Sorted(maps.Keys(asked)); !slices.Equal(got, want) {
		t.Errorf("the walk asks %q to hide a row, want %q", got, want)
	}
	database := storetest.Open(t)
	seedExec(t, database, "two rows that anybody sees", `with project as (
		insert into projects (key, name, default_assignee) values ('SEEN', 'Seen', 'alice@example.com'))
		insert into people (email) values ('alice@example.com')`)
	if hidden := hiddenRows(t, database); len(hidden) != 0 {
		t.Errorf("the check sees %q hidden before a write hides something", hidden)
	}
	seedExec(t, database, "a private project", `update projects set visibility = 'private' where key = 'SEEN'`)
	seedExec(t, database, "a limited member", `update people set member_kind = 'restricted' where email = 'alice@example.com'`)
	if hidden, want := hiddenRows(t, database), []string{"person alice@example.com", "project SEEN"}; !slices.Equal(hidden, want) {
		t.Errorf("the check sees %q hidden, want %q", hidden, want)
	}
}
