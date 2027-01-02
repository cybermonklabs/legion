//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// seedFinishedIssue files an issue of project and closes it, with a plan, a step and a retro that the project's daemon recorded,
// and a retro that is an attempt of a task. Each retro's rating names the project.
func seedFinishedIssue(t *testing.T, rig *testserver.PrivateProjectRig, project string) (issue, plan string) {
	t.Helper()
	issue, plan = rig.Issue(t, project, "A finished issue", nil), uuid.NewString()
	daemon := apitest.DaemonSessionOf(project)
	apitest.PutPlanRecordOK(t, rig.Handler, issue, plan, apitest.DefaultPlanBody(daemon, 1))
	apitest.RecordRuns(t, rig.Handler, project, issue,
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(1)), Ended: new(apitest.At(4)), Result: "passed"})
	apitest.PutRatingOK(t, rig.Handler, issue, uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(daemon, 1),
		map[string]any{"rating": 3, "rating_reason": "A step of " + project}))
	seedAttemptOf(t, rig, issue, project, "An attempt of "+project)
	apitest.CloseIssueAt(t, rig.Handler, rig.Database, issue, apitest.At(200))
	return issue, plan
}

// seedAttemptOf records a retro of issue that an agent of project made, as an attempt of a task, with reason in its rating.
func seedAttemptOf(t *testing.T, rig *testserver.PrivateProjectRig, issue, project, reason string) {
	t.Helper()
	run := uuid.NewString()
	apitest.SeedFinishedAttempt(t, rig.Database, issue, uuid.NewString(), run, "generated/retro/1/of-"+strings.ToLower(project), "retro", "retro", "pass", "", 30, 90, new(4), &reason)
	apitest.SeedExec(t, rig.Database, "give the run to "+project, `update workflow_task_attempts set team_project = $3 where issue_key = $1 and id = $2::uuid`, issue, run, project)
}

// TestProjectPlansAnswerTheSameInEachStateOfRowSecurity reads the finished issues of a public project, of a private one and of
// one that doesn't exist, in each state of row security. Each reader gets the same answers in all of them. The public issue's
// plan hands a task to the private one, and an agent of the private project made one of its runs: only who sees that project
// reads either.
//
// At the end, the role of requests loses its rights to each table of the runs, and no answer changes, since the route reads them
// under its owner rule. Once the project's own row is hidden, the route answers as for a missing project: what it reads as the
// owner stands behind a read in the role of requests.
func TestProjectPlansAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownDaemon                  = "the private project's own daemon"
		foreignRun                 = "A run that the private project's agent made"
		public, private            = apitest.BrokerTestProject, apitest.PrivateTestProject
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for _, person := range []string{outsider, listed, unlisted, apitest.UnlistedPerson} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	privateIssue, _ := seedFinishedIssue(t, rig, private)
	publicIssue, publicPlan := seedFinishedIssue(t, rig, public)
	seedAttemptOf(t, rig, publicIssue, private, foreignRun)
	apitest.SeedExec(t, rig.Database, "hand a task of the public plan to the private issue", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,0,child_issue}', to_jsonb($2::text))
		where kind = 'plan' and id = $1`, publicPlan, privateIssue)
	rig.MakePrivate(t)
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, private)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	path := func(project string) string { return "/api/v2/projects/" + project + "/plans" }
	type caller struct {
		name  string
		sees  []string
		read  func(project string) *httptest.ResponseRecorder
		first map[string]string
	}
	person := func(name, login string, sees ...string) caller {
		return caller{name, sees, func(project string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path(project), nil, login)
		}, map[string]string{}}
	}
	full := []caller{
		person("a member", apitest.BrokerTestPerson, public, private),
		person("a full member who isn't on the list", outsider, public),
		{ownDaemon + ", whose person isn't on the list", []string{public, private}, func(project string) *httptest.ResponseRecorder {
			return rig.Send(t, ownDaemon, http.MethodGet, path(project), nil)
		}, map[string]string{}},
	}
	limited := []caller{
		person("a limited member on the list", listed, private),
		person("a limited member who isn't on the list", unlisted, public),
	}
	requireAsFirst := func(what string, by caller, project string) {
		t.Helper()
		answer := by.read(project)
		body := answer.Body.String()
		if answer.Code != http.StatusOK {
			t.Fatalf("%s, %s reads the plans of %s: %d %s, want 200", what, by.name, project, answer.Code, body)
		}
		if _, asked := by.first[project]; !asked {
			by.first[project] = body
			seesPrivate := slices.Contains(by.sees, private)
			for _, part := range []struct {
				text  string
				shown bool
			}{
				{"A step of " + project, true}, {"An attempt of " + project, true},
				{privateIssue, seesPrivate}, {foreignRun, project == public && seesPrivate},
			} {
				if strings.Contains(body, part.text) != part.shown {
					t.Errorf("%s, %s reads %q in the plans of %s: %t, want %t: %s", what, by.name, part.text, project, !part.shown, part.shown, body)
				}
			}
		}
		if body != by.first[project] {
			t.Errorf("%s, %s reads the plans of %s:\n%s\nwant what it answered first:\n%s", what, by.name, project, body, by.first[project])
		}
	}
	requireAsMissing := func(what string, by caller, project string) {
		t.Helper()
		got, want := by.read(project), by.read(apitest.MissingProject)
		apitest.RequireRefused(t, want, http.StatusNotFound, apicode.ProjectNotFound.Name())
		if got.Code != want.Code || got.Body.String() != strings.ReplaceAll(want.Body.String(), apitest.MissingProject, project) {
			t.Errorf("%s, %s reads the plans of %s: %d %s, want what a project that doesn't exist answers, %d %s", what, by.name, project, got.Code, got.Body, want.Code, want.Body)
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", private)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", public)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		state.RequireRole(t, "the plans of a project", func() {
			for _, by := range callers {
				for _, project := range []string{public, private} {
					if slices.Contains(by.sees, project) {
						requireAsFirst("while "+state.Name, by, project)
					} else {
						requireAsMissing("while "+state.Name, by, project)
					}
				}
			}
		})
	})

	var runTables string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select string_agg(format('public.%I', tablename), ', ') from pg_catalog.pg_tables
		where schemaname = 'public' and tablename like 'workflow\_%'`).Scan(&runTables); err != nil {
		t.Fatalf("list the tables of the runs: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "close each table of the runs to requests", `revoke all on `+runTables+` from `+store.RequestRole)
	storetest.HideFromRequests(t, rig.Database, "events", "true")
	requireAsFirst("with the runs closed to the role of requests", full[1], public)
	requireAsFirst("with the runs closed to the role of requests", limited[1], public)
	storetest.HideFromRequests(t, rig.Database, "projects", `key = '`+public+`'`)
	requireAsMissing("with the project hidden from the role of requests", full[0], public)
}

// TestProjectPlansHoldToTheGrantsOfTheirOwnSnapshot takes the project from a reader after the server's check in front of the
// route and before the route's own snapshot, beside a request pool with row security on. The reader gets the answer of a
// missing project, and the project's owner still reads the plans.
func TestProjectPlansHoldToTheGrantsOfTheirOwnSnapshot(t *testing.T) {
	t.Parallel()
	const project, path = apitest.BrokerTestProject, "/api/v2/projects/" + apitest.BrokerTestProject + "/plans"
	hook := &apitest.AfterTheViewerRead{}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer: hook, Register: testserver.BesideRequests(t, roles.Load, storetest.Request, api.RegisterForTest),
	})
	apitest.SeedSnapshotReader(t, rig.Database)
	issue, _ := seedFinishedIssue(t, rig, project)
	read := func(login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
	}
	requirePlans := func(login string) {
		t.Helper()
		if answer := read(login); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"issue":"`+issue+`"`) {
			t.Fatalf("%s reads the plans: %d %s, want 200 with %s", login, answer.Code, answer.Body, issue)
		}
	}
	requirePlans(apitest.SnapshotReader)
	hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, project) }
	testserver.AwaitBackgroundWrites(t, rig.Served)
	hook.Armed.Store(true)
	lost := read(apitest.SnapshotReader)
	if !hook.Ran.Load() {
		t.Fatalf("the read asked nothing of what its caller sees, so nothing was taken from it: %d %s", lost.Code, lost.Body)
	}
	apitest.RequireRefused(t, lost, http.StatusNotFound, apicode.ProjectNotFound.Name())
	if strings.Contains(lost.Body.String(), issue) {
		t.Errorf("the refusal names the issue %s: %s", issue, lost.Body)
	}
	requirePlans(apitest.BrokerTestPerson)
}
