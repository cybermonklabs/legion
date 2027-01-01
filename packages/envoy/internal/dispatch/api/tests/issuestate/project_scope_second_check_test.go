//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type secondProjectRead struct {
	armed   atomic.Bool
	outside atomic.Int32
	inside  atomic.Int32
	before  func()
}

func (s *secondProjectRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !s.armed.Load() || !strings.Contains(data.SQL, "join public.projects p on p.key = i.project_key") {
		return ctx
	}
	if conn.PgConn().TxStatus() == 'I' {
		s.outside.Add(1)
	} else if s.inside.Add(1) == 1 {
		s.before()
	}
	return ctx
}

func (*secondProjectRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *secondProjectRead) turnPrivate(t *testing.T, deps core.Deps, project string) {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner write: %v", err)
	}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, apitest.BrokerTestPerson, by); err != nil {
		t.Fatalf("give %s to %s: %v", project, apitest.BrokerTestPerson, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the owner write: %v", err)
	}
	s.before = func() {
		if _, err := deps.Store.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, project); err != nil {
			t.Errorf("turn %s private: %v", project, err)
		}
	}
	s.outside.Store(0)
	s.inside.Store(0)
	s.armed.Store(true)
	testcleanup.Add(t, func() { s.armed.Store(false) })
}

func requireDeclaredProjectScope(t *testing.T, route string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Errorf("%s answered %d %s under %q, want 403 PROJECT_SCOPE as a problem",
			route, response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if violations := apitest.TakeRoutePolicyViolations(route); len(violations) != 0 {
		t.Errorf("%s recorded %s", route, apitest.FormatRoutePolicyViolations(violations))
	}
}

// A status change whose issue's project turns private between the route's project check and the
// status change's own check under its locks is refused 403 PROJECT_SCOPE, as a problem, by the
// handler, and the route policy records no violation, since PATCH /api/v2/issues/{key} declares
// the code. The route's check reads the project on the pool, outside a transaction; the status
// change's own check reads it inside the transaction that holds its locks, and the project turns
// private just before that read.
func TestAProjectThatTurnsPrivateBeforeAStatusChangesOwnCheckAnswersItsDeclaredProjectScope(t *testing.T) {
	t.Parallel()
	reads := &secondProjectRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	issue := rig.Issue(t, apitest.PrivateTestProject, "A status change whose project turns private", nil)
	reads.turnPrivate(t, rig.Deps, apitest.PrivateTestProject)
	response := rig.Serve(rig.Caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, apitest.ScopedToken,
		map[string]any{"status": "in_progress", "dry_run": true}))
	if reads.outside.Load() < 1 || reads.inside.Load() < 1 {
		t.Fatalf("the status change read its issue's project %d times outside a transaction and %d times inside one, want the route's read outside and its own inside",
			reads.outside.Load(), reads.inside.Load())
	}
	requireDeclaredProjectScope(t, "PATCH /api/v2/issues/{key}", response)
}

// A retraction whose check's project turns private between the route's project check and the
// retraction's own check is refused 403 PROJECT_SCOPE, as a problem, writes no retraction, and
// records no violation, since PUT /api/v2/results/{id}/state declares the code.
//
// Control: a row that does not declare the code records the refusal as a violation.
func TestAProjectThatTurnsPrivateBeforeARetractionsOwnCheckAnswersItsDeclaredProjectScope(t *testing.T) {
	t.Parallel()
	const route = "PUT /api/v2/results/{id}/state"
	reads := &secondProjectRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	result := testserver.SeedCheckResult(t, rig.BrokerTokenRig, apitest.ProjectFixture{
		Issue: rig.Issue(t, apitest.PrivateTestProject, "A retraction whose project turns private", nil),
	}).Result
	reads.turnPrivate(t, rig.Deps, apitest.PrivateTestProject)
	response := rig.Serve(rig.Caller.Presenting(t, http.MethodPut, "/api/v2/results/"+result+"/state", apitest.ScopedToken,
		map[string]any{"state": "retracted", "reason": "The run was against the wrong commit."}))
	if reads.inside.Load() != 1 {
		t.Fatalf("the retraction read its check's project %d times inside its transaction, want once", reads.inside.Load())
	}
	requireDeclaredProjectScope(t, route, response)
	if _, stands := apitest.StoredRetraction(t, rig.Database, result); stands {
		t.Error("the refused retraction was written")
	}
}

// Each of these routes reads its issue's project again inside the transaction of its own work. A
// project that turns private just before that read is refused 403 PROJECT_SCOPE, as a problem, to a
// credential that names another project, and the route policy records no violation, since each row
// declares the code. A route that takes a daemon gets the other project's own, and that project's
// team takes or holds the task where the route asks for it.
//
// Control: a row that does not declare the code records the refusal as a violation.
func TestAProjectThatTurnsPrivateBeforeAWorkflowRoutesOwnCheckAnswersItsDeclaredProjectScope(t *testing.T) {
	t.Parallel()
	reads := &secondProjectRead{}
	tour := testserver.NewRouteTourTracing(t, reads)
	elsewhere := tour.Project(t)
	steps := map[string]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
		if _, held := steps[step.Route()]; !held && step.Name == "" {
			steps[step.Route()] = step
		}
	}
	for i, route := range []string{
		"PUT /api/v2/issues/{key}/state",
		"GET /api/v2/issues/{key}/runs/{run}/launches/{number}",
		"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution",
		"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text",
		"POST /api/v2/issues/{key}/tasks/{task}/take",
		"POST /api/v2/issues/{key}/tasks/{task}/release/open",
		"POST /api/v2/issues/{key}/tasks/{task}/release/close",
		"PUT /api/v2/issues/{key}/workflow/import",
		"PUT /api/v2/issues/{key}/workflow/import/continuation",
	} {
		t.Run(route, func(t *testing.T) {
			step, toured := steps[route]
			if !toured {
				t.Fatalf("the tour has no step for %s", route)
			}
			request := step.Setup(t, tour)
			testserver.AwaitBackgroundWrites(t, tour.Served)
			answer, told := tour.BrokerAnswer(request.As.Token)
			if !told {
				request.As.Broker = testserver.NewBrokerCaller(t)
				answer = apitest.LiveNamedToken(request.As.Broker.Jkt)
			}
			answer.Projects = []string{elsewhere}
			if strings.HasPrefix(answer.Session, core.LegionDaemonSessionPrefixForTest) {
				answer.Session = core.LegionDaemonSessionPrefixForTest + elsewhere
			}
			request.As = testserver.TourCaller{Token: fmt.Sprintf("%s-elsewhere-%d", request.As.Token, i), Broker: request.As.Broker}
			tour.BrokerSays(request.As.Token, answer)
			switch route {
			case "POST /api/v2/issues/{key}/tasks/{task}/take":
				request.Body.(map[string]any)["team_issue"] = elsewhere + "-1"
			case "POST /api/v2/issues/{key}/tasks/{task}/release/open", "POST /api/v2/issues/{key}/tasks/{task}/release/close":
				apitest.SeedExec(t, tour.Database, "give the toured attempt to a team of the other project",
					`update workflow_task_attempts set team_project = $2 where issue_key = $1`, request.Path["key"], elsewhere)
			}
			reads.turnPrivate(t, *api.ServerDepsForTest(tour.Served), core.LegionProjectOfForTest(request.Path["key"]))
			response := tour.Send(t, tour.StepRoute(t, step), request, "")
			if reads.inside.Load() < 1 {
				t.Error("the request read its issue's project in no transaction, want the handler's own read")
			}
			requireDeclaredProjectScope(t, route, response)
		})
	}
}
