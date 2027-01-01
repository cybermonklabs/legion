//go:build testhooks

package issues_test

import (
	"bufio"
	"cmp"
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiMoveIssues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueKeyCensusFile = "../../testdata/issue_key_census.txt"

const issueKeyCensusInputsFile = "../../testdata/issue_key_census_inputs.txt"

const issueKeyPathType = "path"

const issueKeyMarkRoute = http.MethodPatch + " /api/v2/me/marks/{kind}/{id}"

var issueKeyPathAnswers = map[string]struct {
	status int
	code   string
}{
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}":             {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}":          {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text":  {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/runs/{run}/reports":                       {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}":      {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}": {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution":   {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/tasks/{task}/take":                       {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":              {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":               {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check":            {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/notice-comments":                         {http.StatusForbidden, "NOTICE_DAEMON_REQUIRED"},
	"PUT /api/v2/issues/{key}/workflow/import":                          {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/workflow/import/continuation":             {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/workflow/waits/{id}":                      {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":      {http.StatusNotFound, "ISSUE_NOT_FOUND"},
}

// The census parts below send each write that takes an issue key the next key of a project, which
// no issue has yet, while another transaction holds that key's owner lock, from before the request
// until the work it leaves has ended. Each write answers without waiting for the lock. Its window
// compares the fingerprint of every table (databaseFingerprint), which leaves out duty_holds and
// the publish and claim bookkeeping columns of events, comment and message deliveries and delivery
// intents; it compares dpop_proofs and session_owners by identity (jti and htu, session and login),
// and a request may add only its own proof and its session's tie. A write that changes tables by
// design names them, and leaves the key in no value there, but for the issue of the run context
// that POST /api/v2/going-runs records, and the issue of a declared check that POST
// /api/v2/projects/{key}/test-reports stores as the report sent it and refuses in its receipt. The
// window waits for the detached work of the servers that answered, and for the relay and the
// outbox; work they do not track is not judged. The path parts cover the wildcards of the routes'
// paths, test hooks' included, and the body parts the fields of their bodies, each part a fixed
// slice of its cases; TestTheIssueKeyCensusPartsHoldEveryRow checks that the parts together run
// each case once and every row of the census.
func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart1(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 1)
}

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart2(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 2)
}

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart3(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 3)
}

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart4(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 4)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart1(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 1)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart2(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 2)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart3(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 3)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart4(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 4)
}

func TestAPlanlessWorkflowImportRefusesADifferentPlanIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	project, people := architectWaits(t, tour)
	ask := people.Open(t)
	key := people.Issue.Key
	body := map[string]any{
		"import_id": uuid.NewString(), "plan": map[string]any{"issue": key}, "attempts": []any{},
		"person_wait": map[string]any{
			"id": uuid.NewString(), "ask_id": ask.ID,
			"ask_revision": testserver.PeopleAskEvent(t, tour, key, ask.ID, "ask.opened").Seq,
		},
	}
	row := issueKeyRow{
		route: "PUT /api/v2/issues/{key}/workflow/import", field: "plan.issue",
		status: http.StatusConflict, code: "RUN_REPORT_CONFLICT", valid: true,
		base: func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
			return project, testserver.TourRequest{Path: map[string]string{"key": key}, Body: body, As: people.Daemon}
		},
		mutate: setting(map[string]any{"plan.issue": "$"}),
	}
	(&unbornIssues{tour: tour}).RunOnBase(t, row)
}

func TestAnImportedLaunchMayBePlacedOnItsTasksBlockOnlyInThePathIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	other := tour.Issue(t).Key
	for _, test := range []struct {
		name   string
		owner  func(issue string) string
		status int
	}{
		{"the block of the path issue's plan", func(issue string) string { return issue }, http.StatusOK},
		{"the block of another issue's plan", func(string) string { return other }, http.StatusConflict},
		{"the block of an issue whose key starts with the path issue's", func(issue string) string { return issue + "2" }, http.StatusConflict},
		{"the block of another issue's plan in lower case", func(string) string { return strings.ToLower(other) }, http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, request := taskImportOfWorkAlone(t, tour, core.ApiRouteForTest{})
			body, block := tourBodyMap(t, request.Body), "$/plan-md#work@1"
			setting(map[string]any{"plan.tasks.0.block_id": block, "attempts.0.launches.0.placement.place_key": block})(body, test.owner(request.Path["key"]))
			request.Body = body
			answer := tour.Send(t, tour.MountedRoute(t, "PUT /api/v2/issues/{key}/workflow/import"), request, "")
			if test.status == http.StatusOK {
				apitest.WantStatus(t, "import a launch placed on its task's block", answer, http.StatusOK)
				return
			}
			apitest.RequireRefused(t, answer, test.status, "RUN_REPORT_CONFLICT")
		})
	}
}

func TestTheIssueKeyCensusPartsHoldEveryRow(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	held := map[string]bool{}
	for _, cases := range [][]issueKeyCase{issueKeyPathCases(t, tour), issueKeyBodyCases(t, tour)} {
		ran := make([]int, len(cases))
		for part := 1; part <= issueKeyCensusParts; part++ {
			low, high := issueKeyCensusPartBounds(len(cases), part)
			for index := low; index < high; index++ {
				ran[index]++
				for _, row := range cases[index].rows {
					held[row] = true
				}
			}
		}
		for index, times := range ran {
			if times != 1 {
				t.Errorf("the census parts run the case %s %d times, want once", cases[index].name, times)
			}
		}
	}
	wanted, read := issueKeyRows(t, tour.Served, readIssueKeyCensus(t))
	checkIssueKeyCensusInputs(t, read)
	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		if !held[name] {
			t.Errorf("no census part runs a row for %s, which the census records as taking an issue key", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if !wanted[name] {
			t.Errorf("a census part runs a row for %s, which the census does not record as taking an issue key", name)
		}
	}
}

const issueKeyCensusParts = 4

type issueKeyCase struct {
	name string
	rows []string
	run  func(t *testing.T, issues *unbornIssues)
}

func runIssueKeyCensusPart(t *testing.T, build func(*testing.T, *testserver.RouteTour) []issueKeyCase, part int) {
	t.Parallel()
	issues := &unbornIssues{
		tour:     testserver.NewRouteTourServing(t, apptest.RegisterModules),
		tourCall: &issueKeyTourCall{parent: t},
	}
	cases := build(t, issues.tour)
	low, high := issueKeyCensusPartBounds(len(cases), part)
	for _, c := range cases[low:high] {
		if !t.Run(c.name, func(t *testing.T) { c.run(t, issues) }) {
			if issues.tourCall != nil && issues.tourCall.cleanupIncomplete {
				return
			}
			issues.tourCall = nil
		}
	}
}

func issueKeyCensusPartBounds(cases, part int) (int, int) {
	return cases * (part - 1) / issueKeyCensusParts, cases * part / issueKeyCensusParts
}

func issueKeyPathCases(t *testing.T, tour *testserver.RouteTour) []issueKeyCase {
	t.Helper()
	pathRows := issueKeyPathRows()
	twins := map[string]bool{}
	for _, row := range pathRows {
		twins[row.route] = true
	}
	var cases []issueKeyCase
	for _, step := range testserver.TourSteps() {
		if step.Method == http.MethodGet || !strings.HasPrefix(step.Pattern, "/issues/{key}") && step.Route() != issueKeyMarkRoute {
			continue
		}
		param, setup := "key", step.Setup
		if step.Route() == issueKeyMarkRoute {
			marks := step.Setup(t, tour)
			if marks.Path["kind"] != "issue" {
				continue
			}
			param, setup = "id", func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return marks }
		}
		route := tour.StepRoute(t, step)
		row := issueKeyRow{route: route.Method + " " + route.Pattern, field: "{" + param + "}", status: http.StatusNotFound}
		for _, missing := range step.Missing {
			if missing.Param == param {
				row.code = missing.Code.Name()
			}
		}
		if answer, declared := issueKeyPathAnswers[row.route]; declared && row.code == "" {
			row.status, row.code = answer.status, answer.code
		}
		twin := row
		twin.route = route.Method + " /api/v1" + step.Pattern
		var v1 *core.ApiRouteForTest
		if !twins[twin.route] {
			for _, mounted := range api.ServerRoutesForTest(tour.Served) {
				if mounted.Method+" "+mounted.Pattern == twin.route {
					twins[twin.route], v1 = true, &mounted
				}
			}
		}
		c := issueKeyCase{name: step.NameMethod(), rows: []string{row.Name()}}
		if v1 != nil {
			c.rows = append(c.rows, twin.Name())
		}
		c.run = func(t *testing.T, issues *unbornIssues) {
			request := setup(t, issues.tour)
			unborn := apitest.NextIssueKey(t, issues.tour.Database, projectOfKey(t, request.Path[param]))
			request.Path = maps.Clone(request.Path)
			request.Path[param] = unborn
			own := request.As
			request.As = issues.reachingCaller(t, own)
			issues.Run(t, issues.tour.Served, row, route, request, unborn)
			if request.As.Token != own.Token {
				bound, scoped := request, row
				bound.As, scoped.status, scoped.code = own, http.StatusForbidden, "PROJECT_SCOPE"
				if route.Scope == core.ScopeNoWriteForAPI {
					scoped.status, scoped.code = http.StatusNotFound, "ISSUE_NOT_FOUND"
				}
				issues.Run(t, issues.tour.Served, scoped, route, bound, unborn)
			}
			if v1 == nil {
				return
			}
			unborn = apitest.NextIssueKey(t, issues.tour.Database, projectOfKey(t, unborn))
			request.Path[param] = unborn
			issues.Run(t, issues.tour.Served, twin, *v1, request, unborn)
		}
		cases = append(cases, c)
	}
	for _, row := range pathRows {
		cases = append(cases, issueKeyCase{name: row.Name(), rows: []string{row.Name()}, run: func(t *testing.T, issues *unbornIssues) {
			if row.base != nil {
				issues.RunOnBase(t, row)
				return
			}
			route := issues.tour.MountedRoute(t, row.route)
			unborn := apitest.NextIssueKey(t, issues.tour.Database, issues.tour.Project(t))
			issues.Run(t, issues.tour.Served, row, route, row.setup(t, issues.tour, unborn), unborn)
		}})
	}
	return cases
}

func issueKeyBodyCases(t *testing.T, _ *testserver.RouteTour) []issueKeyCase {
	t.Helper()
	reviewRow := issueKeyRow{
		route: "PUT /api/v2/going-runs/{id}/plan-review", field: "rows[].values{}",
		status: http.StatusBadRequest, code: "GOING_PLAN_REVIEW_INPUT",
	}
	cases := []issueKeyCase{{name: reviewRow.Name(), rows: []string{reviewRow.Name()}, run: func(t *testing.T, issues *unbornIssues) {
		tour := issues.tour
		w := testserver.NewCookieCommandWitness(t, tour.Database, false)
		issue, blocker, replacement := tour.Issue(t), tour.Issue(t), tour.Issue(t)
		path, _ := w.Propose(t, "Review an issue blocker", agentwire.PlanChange{
			Tool: "dispatch_issue_blocker_add",
			Arguments: apitest.CommandJSON(t, map[string]any{
				"issue": issue.Key, "blocked_by": []string{blocker.Key},
			}),
		})
		plan := w.ReadPlan(t, path)
		unborn := apitest.NextIssueKey(t, tour.Database, projectOfKey(t, issue.Key))
		ticked := true
		input := going.GoingReviewInputForTest{
			Decision: "approve", Plan: plan.Number, Version: plan.Version,
			Rows: []goingplan.Tick{{
				Row: 0, Tick: &ticked,
				Values: map[string]json.RawMessage{"blocked_by": apitest.CommandJSON(t, []string{unborn})},
			}},
		}
		issues.Run(t, w.Server, reviewRow, tour.MountedRoute(t, reviewRow.route), testserver.TourRequest{
			Path: map[string]string{"id": plan.Run}, As: testserver.TourCaller{Cookie: w.AliceCookie}, Body: input,
		}, unborn)
		if kept := w.ReadPlan(t, path); kept.State != "waiting" || kept.Version != plan.Version ||
			!goingplan.SameValue(kept.Rows[0].Arguments, plan.Rows[0].Arguments) {
			t.Fatalf("the refused review changed the waiting plan: %+v", kept)
		}
		input.Rows[0].Values["blocked_by"] = apitest.CommandJSON(t, []string{replacement.Key})
		accepted := apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", input, "")
		apitest.RequireCommandStatus(t, "review an existing replacement blocker", accepted, http.StatusOK)
		reviewed := apitest.DecodeBody[goingplan.Plan](t, accepted)
		var arguments struct {
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(reviewed.Rows[0].Arguments, &arguments); err != nil ||
			reviewed.State != "approved" || !slices.Equal(arguments.BlockedBy, []string{replacement.Key}) {
			t.Fatalf("the review did not approve the edited blocker: %+v, %v", reviewed, err)
		}
	}}}
	for _, row := range issueKeyBodyRows() {
		cases = append(cases, issueKeyCase{name: row.Name(), rows: []string{row.Name()}, run: func(t *testing.T, issues *unbornIssues) {
			issues.RunOnBase(t, row)
		}})
	}
	return cases
}

type unbornIssues struct {
	tour     *testserver.RouteTour
	tourCall *issueKeyTourCall
}

type issueKeyTourCall struct {
	parent            *testing.T
	served            *api.ServerForTest
	handler           http.Handler
	pool              *pgxpool.Pool
	cleanupIncomplete bool
}

func (c *issueKeyTourCall) next(t *testing.T, deps core.Deps) (*api.ServerForTest, http.Handler, uint32) {
	t.Helper()
	if c.pool != nil {
		c.served.SessionRecords.Forget()
		c.pool.Reset()
		return c.served, c.handler, issueKeyBackendPID(t, c.pool)
	}
	config := deps.Store.Pool.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the census caller's one-connection pool: %v", err)
	}
	c.pool = opened
	deps.Store = &store.Store{Pool: store.NewPool(opened)}
	deps.Notices = nil
	testcleanup.Add(c.parent, func() {
		testwait.Returns(c.parent, "the census caller's one-connection pool to close", deps.Store.Pool.Close)
	})
	pid := issueKeyBackendPID(t, c.pool)
	mux := http.NewServeMux()
	c.served = api.RegisterForTest(mux, c.parent.Context(), deps)
	c.handler = mux
	testcleanup.Add(c.parent, func() { testserver.WaitBackgroundOf(c.parent, c.served) })
	return c.served, c.handler, pid
}

func issueKeyBackendPID(t *testing.T, pool *pgxpool.Pool) uint32 {
	t.Helper()
	conn, err := pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatalf("acquire the census caller's connection: %v", err)
	}
	defer conn.Release()
	return conn.Conn().PgConn().PID()
}

func (u *unbornIssues) reachingCaller(t *testing.T, caller testserver.TourCaller) testserver.TourCaller {
	t.Helper()
	answer, told := u.tour.BrokerAnswer(caller.Token)
	if caller.Token == "" || !told || len(answer.Projects) == 0 {
		return caller
	}
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	twin := caller
	twin.Token = caller.Token + "-person"
	u.tour.BrokerSays(twin.Token, answer)
	return twin
}

func (u *unbornIssues) RunOnBase(t *testing.T, row issueKeyRow) {
	t.Helper()
	route := u.tour.MountedRoute(t, row.route)
	project, accepted := row.base(t, u.tour, route)
	if project == "" {
		project = u.tour.Project(t)
	}
	unborn := apitest.NextIssueKey(t, u.tour.Database, project)
	request := accepted
	if row.mutate == nil {
		request.Path = maps.Clone(accepted.Path)
		request.Path["key"] = unborn
	} else {
		body := tourBodyMap(t, accepted.Body)
		row.mutate(body, unborn)
		request.Body = body
	}
	u.Run(t, u.tour.Served, row, route, request, unborn)
	if row.valid {
		apitest.WantStatus(t, row.Name()+" naming an issue that exists", u.tour.Send(t, route, accepted, ""), http.StatusOK)
	}
}

func (u *unbornIssues) Run(t *testing.T, served *api.ServerForTest, row issueKeyRow, route core.ApiRouteForTest, request testserver.TourRequest, unborn string) {
	t.Helper()
	if row.status >= http.StatusBadRequest && row.code == "" {
		t.Fatalf("the row of %s names no code for its %d refusal", row.Name(), row.status)
	}
	deps := *api.ServerDepsForTest(served)
	reuse := served == u.tour.Served && u.tourCall != nil
	var call *api.ServerForTest
	var handler http.Handler
	var pid uint32
	if reuse {
		call, handler, pid = u.tourCall.next(t, deps)
	} else {
		own, mux, backend := testserver.OneConnectionServerOn(t, deps, deps.Store.Pool.Config())
		call, handler, pid = own, mux, backend()
	}
	window := openKeyWindow(t, unborn, row.writes, served, call)
	defer window.hold.Release()
	sending := u.tour.Request(t, route, request, "")
	what := row.Name() + " naming " + unborn
	if reuse {
		finished := make(chan struct{})
		routeHandler := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(finished)
			routeHandler.ServeHTTP(w, r)
		})
		tourCall := u.tourCall
		testcleanup.Add(t, func() {
			if !t.Failed() || tourCall.cleanupIncomplete {
				return
			}
			idle := make(chan struct{})
			go func() {
				<-finished
				api.ServerDetachedForTest(call).Wait()
				close(idle)
			}()
			allowance := testwait.CleanupShare()
			if _, joined := testwait.Within(idle, allowance); !joined {
				tourCall.cleanupIncomplete = true
				t.Errorf("the census request and its detached work did not finish within %s of cleanup", allowance)
			}
		})
	}
	answer := apitest.AnsweredAtOnce(t, window.hold, handler, pid, sending, what)
	var answered struct {
		Code     string `json:"code"`
		Error    string `json:"error"`
		ID       string `json:"id"`
		Reason   string `json:"reason"`
		ReportID int64  `json:"report_id"`
	}
	_ = json.Unmarshal(answer.Body.Bytes(), &answered)
	switch {
	case answer.Code != row.status || row.code != "" && answered.Code != row.code:
		t.Fatalf("%s answered %d %s, want %d %s", what, answer.Code, answer.Body.String(), row.status, row.code)
	case row.reason != "" && answered.Reason != row.reason:
		t.Fatalf("%s answered %d %s, want the reason %q", what, answer.Code, answer.Body.String(), row.reason)
	case row.namesKey && !window.key.in(answered.Error):
		t.Fatalf("%s answered %d %s, whose message does not name %s", what, answer.Code, answer.Body.String(), unborn)
	}
	var kept keptRecord
	if slices.Contains(row.writes, "going_runs") {
		kept.run = answered.ID
	}
	if slices.Contains(row.writes, "test_reports") {
		kept.report = answered.ReportID
	}
	problems, after := window.Problems(t, sending, u.tour.WriterSession(request), u.tour.ExpectedTie(request.As.Token), kept)
	if len(problems) > 0 {
		t.Fatalf("%s %s", what, strings.Join(problems, "; "))
	}
	if len(row.writes) > 0 {
		if later, _ := window.Since(after).Problems(t, nil, "", "", keptRecord{}); len(later) > 0 {
			t.Fatalf("%s: after its window closed, its work went on writing: %s", what, strings.Join(later, "; "))
		}
	}
	if reuse {
		if observed := issueKeyBackendPID(t, u.tourCall.pool); observed != pid {
			t.Fatalf("%s changed its request backend from %d to %d during the window", what, pid, observed)
		}
	}
}

type issueKeyRow struct {
	route    string
	field    string
	status   int
	code     string
	reason   string
	namesKey bool
	valid    bool
	setup    func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest
	base     func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest)
	mutate   func(body map[string]any, unborn string)
	writes   []string
}

func (row issueKeyRow) Name() string { return row.route + " " + row.field }

func issueKeyRows(t *testing.T, served *api.ServerForTest, census map[string]map[string]issueKeyEntry) (map[string]bool, map[string]bool) {
	t.Helper()
	wanted, read := map[string]bool{}, map[string]bool{}
	seen := map[string]map[string]bool{}
	var unclassified, unread, walkable []string
	writes := 0
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if route.Method == http.MethodGet || route.AtSecondAddress() {
			continue
		}
		writes++
		classify := func(typeName, path, field, opaque string) {
			if seen[typeName] == nil {
				seen[typeName] = map[string]bool{}
			}
			seen[typeName][path] = true
			entry, recorded := census[typeName][path]
			line := fmt.Sprintf("%s: %s %s", name, typeName, path)
			switch {
			case !recorded:
				unclassified = append(unclassified, line)
			case opaque != "" && entry.read == "":
				unread = append(unread, line+" ("+opaque+")")
			case opaque == "" && entry.read != "":
				walkable = append(walkable, line)
			}
			if entry.class == "issue" {
				wanted[name+" "+field] = true
			}
		}
		literal := ""
		for _, segment := range strings.Split(route.Pattern, "/") {
			if !strings.HasPrefix(segment, "{") {
				literal = segment
				continue
			}
			classify(issueKeyPathType, literal+"/"+segment, segment, "")
		}
		for _, typ := range requestTypesOf(route) {
			paths := requestJSONPaths(typ, read)
			for _, path := range slices.Sorted(maps.Keys(paths)) {
				classify(typ.String(), path, path, paths[path])
			}
		}
	}
	pairs := 0
	for _, paths := range seen {
		pairs += len(paths)
	}
	if writes == 0 || pairs == 0 {
		t.Fatalf("the issue key census read %d write routes and %d request-type/path pairs, so it judged nothing", writes, pairs)
	}
	t.Logf("the issue key census read %d write routes and %d distinct request-type/path pairs", writes, pairs)
	for typeName, paths := range census {
		for path := range paths {
			if !seen[typeName][path] {
				t.Errorf("%s records %s %s, which no write route's request type holds", issueKeyCensusFile, typeName, path)
			}
		}
	}
	for _, found := range []struct {
		lines []string
		fault string
	}{
		{unclassified, "records this field neither as taking an issue key nor as taking none"},
		{unread, "does not say how the server reads this field's contents, which the census cannot walk"},
		{walkable, "says how the server reads this field, which the census walks"},
	} {
		slices.Sort(found.lines)
		for _, line := range slices.Compact(found.lines) {
			t.Errorf("%s: %s %s", line, issueKeyCensusFile, found.fault)
		}
	}
	return wanted, read
}

func requestTypesOf(route core.ApiRouteForTest) []reflect.Type {
	var types []reflect.Type
	if request := core.ApiRouteShapeForTest(route).Request; request != nil {
		types = append(types, reflect.TypeOf(request))
	}
	for _, kind := range slices.Sorted(maps.Keys(route.Body.Arms)) {
		if arm := route.Body.Arms[kind]; arm != nil {
			types = append(types, arm)
		}
	}
	return types
}

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

func requestJSONPaths(typ reflect.Type, read map[string]bool) map[string]string {
	paths := map[string]string{}
	var walk func(typ reflect.Type, prefix string, inside []reflect.Type)
	walk = func(typ reflect.Type, prefix string, inside []reflect.Type) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		read[typ.PkgPath()] = true
		decodesJSON := reflect.PointerTo(typ).Implements(jsonUnmarshaler)
		decodesText := !decodesJSON && reflect.PointerTo(typ).Implements(textUnmarshaler)
		opaque := ""
		switch {
		case decodesText || slices.Contains(inside, typ):
		case typ.Kind() == reflect.Interface:
			opaque = typ.String()
		case decodesJSON && typ.Kind() != reflect.Struct:
			if takesStructuredJSON(typ) {
				opaque = typ.String()
			}
		case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Uint8:
			opaque = typ.String()
		case typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array:
			walk(typ.Elem(), prefix+"[]", inside)
			return
		case typ.Kind() == reflect.Map:
			walk(typ.Key(), prefix+"{key}", inside)
			walk(typ.Elem(), prefix+"{}", inside)
			return
		case typ.Kind() == reflect.Struct:
			walked := len(paths)
			inside = append(slices.Clone(inside), typ)
			for index := range typ.NumField() {
				field := typ.Field(index)
				tag := field.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if name == "" && field.Anonymous && field.Type.Kind() == reflect.Struct {
					walk(field.Type, prefix, inside)
					continue
				}
				if !field.IsExported() {
					continue
				}
				if name == "" {
					name = field.Name
				}
				walk(field.Type, strings.TrimPrefix(prefix+"."+name, "."), inside)
			}
			if !decodesJSON || len(paths) > walked {
				return
			}
			if takesStructuredJSON(typ) {
				opaque = typ.String()
			}
		}
		path := cmp.Or(prefix, ".")
		paths[path] = cmp.Or(paths[path], opaque)
	}
	walk(typ, "", nil)
	return paths
}

func takesStructuredJSON(typ reflect.Type) bool {
	for _, probe := range []string{`{}`, `[]`, `{"census":"probe"}`, `["census"]`} {
		if json.Unmarshal([]byte(probe), reflect.New(typ).Interface()) == nil {
			return true
		}
	}
	return false
}

type issueKeyEntry struct{ class, read string }

func readIssueKeyCensus(t *testing.T) map[string]map[string]issueKeyEntry {
	t.Helper()
	file, err := os.Open(issueKeyCensusFile)
	if err != nil {
		t.Fatalf("open the census: %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close the census: %v", err)
		}
	}()
	census := map[string]map[string]issueKeyEntry{}
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[2] != "issue" && fields[2] != "none" {
			t.Fatalf("%s:%d: %q is not <request type> <JSON path> issue|none [how the server reads it]", issueKeyCensusFile, number, line)
		}
		if census[fields[0]] == nil {
			census[fields[0]] = map[string]issueKeyEntry{}
		}
		if _, twice := census[fields[0]][fields[1]]; twice {
			t.Fatalf("%s:%d: %s %s is recorded twice", issueKeyCensusFile, number, fields[0], fields[1])
		}
		census[fields[0]][fields[1]] = issueKeyEntry{class: fields[2], read: strings.Join(fields[3:], " ")}
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("read the census: %v", err)
	}
	return census
}

func checkIssueKeyCensusInputs(t *testing.T, read map[string]bool) {
	t.Helper()
	const apiDirectory = "packages/envoy/internal/dispatch/api"
	apiPackage := reflect.TypeFor[api.ServerForTest]().PkgPath()
	module, inEnvoy := strings.CutSuffix(apiPackage, strings.TrimPrefix(apiDirectory, "packages/envoy/"))
	if !inEnvoy {
		t.Fatalf("the api package %s is not at %s", apiPackage, apiDirectory)
	}
	walked := map[string]bool{}
	for importPath := range read {
		if importPath == apiPackage || strings.HasPrefix(importPath, apiPackage+"/") {
			continue
		}
		if relative, inTree := strings.CutPrefix(importPath, module); inTree {
			walked["packages/envoy/"+relative] = true
		}
	}
	content, err := os.ReadFile(issueKeyCensusInputsFile)
	if err != nil {
		t.Fatalf("read the census inputs: %v", err)
	}
	listed := map[string]bool{}
	for line := range strings.Lines(string(content)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			listed[line] = true
		}
	}
	t.Logf("the issue key census read request types of %d packages outside %s", len(walked), apiDirectory)
	if len(walked) == 0 {
		t.Errorf("the issue key census read request types of no package outside %s, so it checked no input", apiDirectory)
	}
	for _, directory := range slices.Sorted(maps.Keys(walked)) {
		if !listed[directory] {
			t.Errorf("%s does not list %s, whose types a write route's request holds", issueKeyCensusInputsFile, directory)
		}
	}
	for _, directory := range slices.Sorted(maps.Keys(listed)) {
		if !walked[directory] {
			t.Errorf("%s lists %s, whose types no write route's request holds", issueKeyCensusInputsFile, directory)
		}
	}
}

func projectOfKey(t *testing.T, key string) string {
	t.Helper()
	cut := strings.LastIndex(key, "-")
	if cut < 0 {
		t.Fatalf("%q is no issue key", key)
	}
	return key[:cut]
}

func tourBodyMap(t *testing.T, body any) map[string]any {
	t.Helper()
	if body == nil {
		return map[string]any{}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the step's body: %v", err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatalf("the step's body %s is no JSON object: %v", encoded, err)
	}
	return object
}

func fromStep(name string, project func(request testserver.TourRequest) string) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		method, pattern := route.Method, strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v2"), "/api/v1")
		if route.Version == core.ApiV1ForTest && route.Successor.Pattern != "" {
			method, pattern = route.Successor.Method, route.Successor.Pattern
		}
		for _, step := range testserver.TourSteps() {
			if step.Method == method && step.Pattern == pattern && step.Name == name {
				request := step.Setup(t, tour)
				return project(request), request
			}
		}
		t.Fatalf("the route tour has no step %s %s %q", method, pattern, name)
		return "", testserver.TourRequest{}
	}
}

func pathIssueProject(request testserver.TourRequest) string {
	key := request.Path["key"]
	return key[:strings.LastIndex(key, "-")]
}

func pathProject(request testserver.TourRequest) string { return request.Path["key"] }

func setting(fields map[string]any) func(map[string]any, string) {
	return func(body map[string]any, unborn string) {
		for path, value := range fields {
			setJSONPath(body, path, value, unborn)
		}
	}
}

func setJSONPath(body map[string]any, path string, value any, unborn string) {
	value = withKey(value, unborn)
	parts := strings.Split(path, ".")
	for index := 0; index < len(parts)-1; index++ {
		switch held := body[parts[index]].(type) {
		case []any:
			index++
			at, err := strconv.Atoi(parts[index])
			if err != nil {
				panic(fmt.Sprintf("%s names no index of its list: %v", path, err))
			}
			body = held[at].(map[string]any)
		case map[string]any:
			body = held
		default:
			next := map[string]any{}
			body[parts[index]] = next
			body = next
		}
	}
	body[parts[len(parts)-1]] = value
}

func withKey(value any, unborn string) any {
	switch value := value.(type) {
	case string:
		return strings.ReplaceAll(value, "$", unborn)
	case []any:
		out := make([]any, len(value))
		for index, item := range value {
			out[index] = withKey(item, unborn)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(value))
		for name, item := range value {
			out[name] = withKey(item, unborn)
		}
		return out
	}
	return value
}

func issueKeyBodyRows() []issueKeyRow {
	only := func(fields map[string]any) func(map[string]any, string) {
		return func(body map[string]any, unborn string) {
			clear(body)
			setting(fields)(body, unborn)
		}
	}
	refused := func(route, field string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest), mutate func(map[string]any, string)) issueKeyRow {
		return issueKeyRow{route: route, field: field, status: status, code: code, namesKey: true, base: base, mutate: mutate}
	}
	answered := func(route, field string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest), mutate func(map[string]any, string)) issueKeyRow {
		return issueKeyRow{route: route, field: field, status: status, code: code, base: base, mutate: mutate}
	}
	writing := func(row issueKeyRow, tables ...string) issueKeyRow {
		row.writes = tables
		return row
	}
	valid := func(row issueKeyRow) issueKeyRow {
		row.valid = true
		return row
	}
	check := "dispatch://$/artifact/verification-md#b-k1"
	block := "dispatch://$/verification-md#b-k1"
	var rows []issueKeyRow
	for _, version := range []string{"v1", "v2"} {
		create := "POST /api/" + version + "/issues"
		patch := "PATCH /api/" + version + "/issues/{key}"
		inAnother := fromStep("", noProject)
		rows = append(rows,
			refused(create, "parent", http.StatusBadRequest, "PARENT_INPUT", inAnother, setting(map[string]any{"parent": "$"})),
			refused(create, "needs", http.StatusBadRequest, "NEEDS_INPUT", inAnother, setting(map[string]any{"needs": []any{"$"}})),
			refused(create, "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", inAnother, setting(map[string]any{"blocked_by": []any{"$"}})),
			refused(patch, "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", pathIssueProject), only(map[string]any{"parent": "$"})),
			answered(patch, "rank.after", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), only(map[string]any{"rank": map[string]any{"after": "$"}})),
			answered(patch, "rank.before", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), only(map[string]any{"rank": map[string]any{"before": "$"}})),
			refused(patch, "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", pathIssueProject), only(map[string]any{"needs": []any{"$"}})),
			refused(patch, "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), only(map[string]any{"blocked_by": []any{"$"}})),
			refused(patch, "needs_add[]", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), only(map[string]any{"needs_add": []any{"$"}})),
			answered(patch, "needs_remove[]", http.StatusOK, "", fromStep("", pathIssueProject), only(map[string]any{"needs_remove": []any{"$"}})),
			answered(patch, "folded_into", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", fromStep("", pathIssueProject), only(map[string]any{
				"status": "done", "folded_into": "$", "fold_reason": "The other issue holds this work.", "expected_sequence": 1,
			})),
			valid(refused(patch, "folded_into", http.StatusBadRequest, "INVALID_ISSUE", foldTargetBase, setting(map[string]any{"folded_into": "$"}))),
			refused("POST /api/"+version+"/issues/{key}/results", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/results/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			answered("POST /api/"+version+"/issues/{key}/lenses", "on", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
			answered("POST /api/"+version+"/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/risks", "lens", http.StatusNotFound, "NOT_FOUND", issueBase, setting(map[string]any{
				"lens": "dispatch://$", "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
			})),
			refused("POST /api/"+version+"/issues/{key}/risks", "prevented_by", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
				return map[string]any{"lens": lens}
			}), setting(map[string]any{
				"heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": block,
			})),
			refused("POST /api/"+version+"/issues/{key}/nodes/{id}/pointers", "to", http.StatusNotFound, "NOT_FOUND", lensBase(func(string) map[string]any {
				return map[string]any{}
			}), setting(map[string]any{
				"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": block,
			})),
			refused("POST /api/"+version+"/issues/{key}/nodes/{id}/pointers", "from", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
				return map[string]any{"to": lens}
			}), setting(map[string]any{
				"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerRetargetForTest, "from": block,
			})),
			refused("POST /api/"+version+"/issues/{key}/results", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/issues/{key}/results/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			refused("POST /api/"+version+"/issues/{key}/result-carries", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/result-carries/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/result-carries", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/issues/{key}/result-carries/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "returned[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"returned": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "starting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "holding[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"holding": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "waiting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
			answered("POST /api/"+version+"/delivery-rank", "issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"issues": []any{"$"}})),
			answered("POST /api/"+version+"/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
				setting(map[string]any{"kind": "issue", "id": "$"})),
			answered("POST /api/"+version+"/issues/{key}/asks", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/comments", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/asks", "under", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/comments", "under", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/asks", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/comments", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/asks", "responds_to", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/comments", "responds_to", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", pathIssueProject),
				setting(map[string]any{"after": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", pathIssueProject),
				setting(map[string]any{"after": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
				setting(map[string]any{"after": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
				setting(map[string]any{"after": "dispatch://$"})),
		)
	}
	for _, route := range []string{"POST /api/v1/projects/{key}/related", "POST /api/v2/projects/{key}/related-searches"} {
		rows = append(rows,
			refused(route, "exclude_issue", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issue": "$"})),
			refused(route, "exclude_issues[]", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issues": []any{"$"}})),
		)
	}
	const take, taskImport = "POST /api/v2/issues/{key}/tasks/{task}/take", "PUT /api/v2/issues/{key}/workflow/import"
	selected := func(fields map[string]any) func(map[string]any, string) {
		return setting(map[string]any{"tasks": []any{apitest.WithFields(map[string]any{"id": "check", "role": "tester", "merges": false}, fields)}})
	}
	for _, version := range []string{"v1", "v2"} {
		plans := "PUT /api/" + version + "/issues/{key}/plans/{id}"
		rows = append(rows,
			refused(plans, "tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, selected(map[string]any{"child_issue": "$"})),
			refused(plans, "tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, selected(map[string]any{"needs": []any{"dispatch://$"}})),
		)
	}
	rows = append(rows,
		valid(answered(take, "team_issue", http.StatusForbidden, "RUN_REPORT_FORBIDDEN", outsideTakeBase, setting(map[string]any{"team_issue": "$"}))),
		valid(answered(take, "dependency_inputs[].issue", http.StatusConflict, "RUN_REPORT_CONFLICT", fromStep("", pathIssueProject), setting(map[string]any{"dependency_inputs": []any{map[string]any{"issue": "$", "task_key": "work", "attempt": uuid.NewString()}}}))),
		valid(answered(taskImport, "plan.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"plan.issue": "$"}))),
		valid(refused(taskImport, "plan.tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.child_issue": "$"}))),
		valid(refused(taskImport, "plan.tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.needs": []any{"dispatch://$/tasks/default/work"}}))),
		valid(answered(taskImport, "plan.tasks[].qualified_needs[].issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.qualified_needs.0.issue": "$"}))),
		valid(answered(taskImport, "plan.tasks[].qualified_needs[].reference", http.StatusBadRequest, "PLAN_INPUT", taskImportBase,
			setting(map[string]any{"plan.tasks.0.qualified_needs.0.reference": "dispatch://$/tasks/default/work"}))),
		valid(refused(taskImport, "plan.tasks[].dependency_inputs[].issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.dependency_inputs.0.issue": "$"}))),
		valid(answered(taskImport, "attempts[].report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"attempts.0.report.issue": "$"}))),
		valid(answered(taskImport, "attempts[].launches[].placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase,
			setting(map[string]any{"attempts.0.launches.0.placement.place_key": "legion/$"}))),
		valid(answered(taskImport, "plan.tasks[].block_id", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportOfWorkAlone,
			setting(map[string]any{"plan.tasks.0.block_id": "legion/$", "attempts.0.launches.0.placement.place_key": "legion/$"}))),
		valid(answered(taskImport, "attempts[].prepared_placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"attempts.1.prepared_placement.place_key": "$"}))),
		valid(answered(taskImport+"/continuation", "attempt.report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskContinuationBase, setting(map[string]any{"attempt.report.issue": "$"}))),
		valid(answered(taskImport+"/continuation", "attempt.launches[].placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskContinuationBase,
			setting(map[string]any{"attempt.launches.0.placement.place_key": "legion/$"}))),
		issueKeyRow{route: "POST /api/v2/issues/{key}/workflow/prepared-pull-check", field: "branch", status: http.StatusOK, reason: "branch_not_owned",
			base: preparedPullBranchBase, mutate: setting(map[string]any{"branch": "legion/$.d"})},
	)
	now := time.Now().UTC().Format(time.RFC3339)
	for route, through := range map[string]string{
		"POST /api/v1/me/inbox/read": "read_through", "POST /api/v1/me/inbox/read-by-type": "read_through",
		"POST /api/v1/me/inbox/dismiss": "dismiss_through", "POST /api/v1/me/inbox/dismiss-by-type": "dismiss_through",
	} {
		fields := map[string]any{"issue": "$", through: now}
		if strings.HasSuffix(route, "-by-type") {
			fields["type"] = []any{"comment"}
		}
		rows = append(rows, answered(route, "issue", http.StatusOK, "", inboxBase, setting(fields)))
	}
	rows = append(rows,
		issueKeyRow{route: "PUT /api/v2/issues/{key}/role-holder-session-set", field: "holders[].claim", status: http.StatusBadRequest, code: "INVALID_ROLE_HOLDER", base: fromStep("", pathIssueProject), mutate: func(body map[string]any, unborn string) {
			holders, _ := body["holders"].([]any)
			if len(holders) > 0 {
				holder, _ := holders[0].(map[string]any)
				holder["claim"] = testserver.ClaimTokenOf(unborn, "implementer")
			}
		}},
		answered("PATCH /api/v2/me/marks", "items[].id", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("named marks of several kinds", noProject),
			only(map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "$", "pinned": true}}})),
		answered("PATCH /api/v2/me/marks", "filter.issue", http.StatusOK, "", fromStep("the narrowing read", noProject), setting(map[string]any{"filter.issue": "$"})),
		answered("POST /api/v2/me/capability-checks", "targets{}", http.StatusOK, "", fromStep("", noProject), only(map[string]any{"command": "dispatch_comment", "targets": map[string]any{"issue": "$"}})),
		answered("POST /api/v2/me/capability-checks", "policy{}", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"policy.parent": "$"})),
		answered("POST /api/v2/issues/{key}/parent-approvals", "divides", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", fromStep("", pathIssueProject), setting(map[string]any{
			"divides": map[string]any{"r1": "dispatch://$/spec#b-r1"},
		})),
		answered("POST /api/v2/issues/{key}/parent-approvals", "carries", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"verification_version": 1, "carries": map[string]any{"c1": "dispatch://$/verification-md#b-c1"},
		})),
		answered("POST /api/v1/issues/{key}/status-change", "parent", http.StatusOK, "", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"status": "done", "dry_run": true, "parent": "$",
		})),
		refused("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", "prevented_by", http.StatusBadRequest, "ARTIFACT_INPUT", premortemBase, setting(map[string]any{
			"dry_run": true, "prevented_by": []any{map[string]any{"risk": 1, "checks": []any{block}, "reason": "It holds."}},
		})),
		writing(answered("POST /api/v2/going-runs", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending"),
		writing(answered("POST /api/v2/going-requests", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "text_trees"),
		writing(answered("POST /api/v2/projects/{key}/test-reports", "inventory.declarations[].checks[].issue", http.StatusCreated, "", fromStep("", pathProject),
			func(body map[string]any, unborn string) {
				report := apitest.TestReportBody(apitest.SpecResultsCommit, "main", "push", nil, apitest.TestReportDeclared{
					TestID: "TestACheckOfAnIssueNotYetCreated", File: "census_test.go", Issue: unborn, Block: "b-k1", Revision: 1, Outcome: "pass",
				})
				body["inventory"], body["outcomes"] = report["inventory"], report["outcomes"]
			}), "test_reports"),
		refused("POST /api/v2/issues/{key}/node-operations", "ops[].under", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			only(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
			}}})),
		answered("POST /api/v2/issues/{key}/node-operations", "ops[].after", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			only(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
				"after": "dispatch://$/message/5d0c8a3e-9b1f-4e7a-8c2d-6f3a1b9e7d40",
			}}})),
		answered("POST /api/v2/issues/{key}/node-operations", "ops[].informed_by[]", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			only(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
				"informed_by": []any{"dispatch://$/message/5d0c8a3e-9b1f-4e7a-8c2d-6f3a1b9e7d40"},
			}}})),
	)
	return rows
}

func withVerification(base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest)) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		project, request := base(t, tour, route)
		tour.IssueDocument(t, request.Path["key"], "verification.md", apitest.TourChecks)
		return project, request
	}
}

func noProject(testserver.TourRequest) string { return "" }

func foldTargetBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	const architect = "ses-the-census-fold-architect"
	project := tour.Project(t)
	create := func(body map[string]any) string {
		t.Helper()
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body, created.Code, created.Body.String())
		}
		issue := apitest.DecodeBody[apitest.TourIssue](t, created)
		testserver.AwaitSettled(t, tour.Database, issue.Document)
		return issue.Key
	}
	parent := create(map[string]any{"project": project, "title": "A parent that manages a child",
		"spec": "# Spec\n\nA passage the fold reads.", "labels": []any{"legion"}})
	child := create(map[string]any{"project": project, "title": "A child the census folds",
		"spec": "# Spec\n\nA passage the fold reads.", "parent": parent})
	published := tour.Send(t, tour.MountedRoute(t, "PUT /api/v1/issues/{key}/role-holders"), testserver.TourRequest{
		Path: map[string]string{"key": parent}, As: testserver.OutageByItsDaemon(t, tour, project, nil).As,
		Body: map[string]any{"holders": []any{map[string]any{"role": "architect", "session": architect}}},
	}, "")
	if published.Code != http.StatusOK {
		t.Fatalf("publish %s's architect: %d %s", parent, published.Code, published.Body.String())
	}
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Projects = architect, []string{project}
	token := "a-tour-fold-architect-token-" + child
	tour.BrokerSays(token, answer)
	return project, testserver.TourRequest{
		Path: map[string]string{"key": child}, As: testserver.TourCaller{Token: token, Broker: caller},
		Body: map[string]any{"status": "done", "folded_into": parent, "fold_reason": "The other issue holds this work.",
			"expected_sequence": apitest.IssueLastSeq(t, tour.Database, child)},
	}
}

func taskPlanBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	request := testserver.OutageByItsDaemon(t, tour, project, map[string]any{"source": "default", "generation": 1})
	request.Path = map[string]string{"key": issue.Key, "id": uuid.NewString()}
	return project, request
}

func taskImportBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	testserver.SetDefaultRepository(t, tour.Handler, project, apitest.PreparedFixtureRepo)
	const session, pull = "session-imported", 47
	work, team := uuid.NewString(), uuid.NewString()
	need := map[string]any{"reference": "dispatch://" + issue.Key + "/tasks/default/work", "issue": issue.Key, "task_key": "default/work"}
	request := testserver.OutageByItsDaemon(t, tour, project, map[string]any{
		"import_id": uuid.NewString(),
		"plan": map[string]any{"id": uuid.NewString(), "issue": issue.Key, "source": "default", "generation": 1, "tasks": []any{
			map[string]any{"id": "check", "role": "tester", "merges": false, "needs": []any{need["reference"]}, "qualified_needs": []any{need},
				"dependency_inputs": []any{map[string]any{"issue": issue.Key, "task_key": "default/work", "attempt": work}}},
			map[string]any{"id": "work", "role": "implementer", "merges": false},
			map[string]any{"id": "review", "role": "reviewer", "merges": false, "needs": []any{"work"},
				"repository": apitest.PreparedFixtureRepo, "pull_request": pull},
		}},
		"attempts": []any{
			map[string]any{"id": work, "task": "work", "team_run": team, "current": true, "decision": "pass",
				"launches": []any{map[string]any{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
					"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "repository": apitest.PreparedFixtureRepo}}},
				"report": map[string]any{"id": uuid.NewString(), "issue": issue.Key, "run": work, "launch": 1, "session": session,
					"status": report.Applied, "summary": "Did the work.", "commit": apitest.PreparedFixtureI}},
			map[string]any{"id": uuid.NewString(), "task": "review", "team_run": team, "current": true,
				"inputs": []any{map[string]any{"attempt": work, "attests": false}},
				"prepared_placement": map[string]any{"workspace": "issue", "place_key": issue.Key, "repository": apitest.PreparedFixtureRepo,
					"revision": apitest.PreparedFixtureR, "pull_request": pull}},
		},
	})
	request.Path = map[string]string{"key": issue.Key}
	return project, request
}

func taskImportOfWorkAlone(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := taskImportBase(t, tour, route)
	body := tourBodyMap(t, request.Body)
	plan := body["plan"].(map[string]any)
	plan["tasks"] = plan["tasks"].([]any)[1:2]
	body["attempts"] = body["attempts"].([]any)[:1]
	request.Body = body
	return project, request
}

func architectWaits(t *testing.T, tour *testserver.RouteTour) (string, testserver.PeopleReviewFixture) {
	t.Helper()
	issue := tour.Issue(t)
	session := "session-architect-of-" + issue.Key
	return projectOfKey(t, issue.Key), testserver.PeopleReviewFixtureFor(t, tour, issue, session, testserver.PeopleSession(t, tour, issue, session))
}

func waitBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, people := architectWaits(t, tour)
	ask := people.Open(t)
	return project, testserver.TourRequest{
		Path: map[string]string{"key": people.Issue.Key, "id": uuid.NewString()}, As: people.Architect,
		Body: map[string]any{"ask_id": ask.ID, "ask_revision": testserver.PeopleAskEvent(t, tour, people.Issue.Key, ask.ID, "ask.opened").Seq},
	}
}

func waitAcknowledgementBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, people := architectWaits(t, tour)
	ask, wait := people.Wait(t)
	people.Answer(t, ask, people.Person, "The release branch.", nil)
	return project, testserver.TourRequest{
		Path: map[string]string{"key": people.Issue.Key, "id": wait}, As: people.Architect,
		Body: map[string]any{"answer_event_id": testserver.PeopleAskEvent(t, tour, people.Issue.Key, ask.ID, "ask.answered").ID, "disposition": "received"},
	}
}

func taskContinuationBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	request := testserver.OutageByItsDaemon(t, tour, project, nil)
	continuation := testserver.PrepareTaskContinuation(t, testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: request.As}, "session-earlier-tester", testserver.TesterPassed)
	request.Path, request.Body = map[string]string{"key": issue.Key}, continuation.Body(continuation.Attempt)
	return project, request
}

func preparedPullBranchBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := fromStep("", pathIssueProject)(t, tour, route)
	key := request.Path["key"]
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: key}, Daemon: request.As}
	rig.ServeRepositoryRead(apitest.PreparedFixtureRepo)
	testserver.SetDefaultRepository(t, tour.Handler, project, apitest.PreparedFixtureRepo)
	tour.Github.Answer(http.MethodGet, "/repos/"+apitest.PreparedFixtureRepo+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "[]")
	})
	plan := testserver.CreateIssueDocument(t, tour.Handler, key, "plan.md", "A legacy plan.")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	apitest.WantStatus(t, "select a legacy plan with the task of the branch", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"implementer"}}},
	}), http.StatusOK)
	checked := apitest.DecodeBody[legion.PreparedPullCheckResultForTest](t, apitest.WantStatus(t, "check the branch of the existing issue",
		tour.Send(t, route, request, ""), http.StatusOK))
	if checked.Reason != "pull_missing" {
		t.Fatalf("the branch of the existing issue should pass its owner check and reach the pull lookup, got %+v", checked)
	}
	return project, request
}

func outsideTakeBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	source := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, project, nil).As}
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, tour.Handler, project, "acme/source")
	apitest.SetIssueStatus(t, tour.Handler, issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, tour)
	return projectOfKey(t, taker.Issue.Key), testserver.TourRequest{
		Path: map[string]string{"key": issue.Key, "task": "work"}, As: taker.Daemon,
		Body: apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer"),
	}
}

func outsideTakeSourceBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	_, request := outsideTakeBase(t, tour, route)
	return pathIssueProject(request), request
}

// byAFullMember is the tour's own request of a task release, sent by a signed-in person who is a full
// member while no project is private, so nothing hides the path's issue from them.
func byAFullMember(fields map[string]any) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		const login = "alice"
		project, request := fromStep("", pathIssueProject)(t, tour, route)
		var private int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from projects where visibility = 'private'`).Scan(&private); err != nil {
			t.Fatalf("count the private projects: %v", err)
		}
		member, err := access.MemberKind(t.Context(), tour.Database.Pool, login)
		if err != nil {
			t.Fatal(err)
		}
		if private != 0 || member != model.MemberFull {
			t.Fatalf("%s is a %q member and %d projects are private, want a full member and none", login, member, private)
		}
		body := tourBodyMap(t, request.Body)
		setting(fields)(body, "")
		request.As, request.Body = testserver.TourPerson(login), body
		return project, request
	}
}

func inboxBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	return tour.Project(t), testserver.TourRequest{Body: map[string]any{}, As: testserver.TourPerson("alice")}
}

func issueBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	return projectOfKey(t, issue.Key), testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{}, As: testserver.TourPerson("alice")}
}

func lensBase(body func(lens string) map[string]any) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		project, request := issueBase(t, tour, route)
		key := request.Path["key"]
		invoked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+key+"/lenses",
			map[string]any{"on": "dispatch://" + key, "kind": graphstore.LensKindPreMortem}, "alice")
		if invoked.Code != http.StatusCreated {
			t.Fatalf("invoke a pre-mortem on %s: %d %s", key, invoked.Code, invoked.Body.String())
		}
		lens := apitest.DecodeBody[apiMoveIssues.LensInvokedForTest](t, invoked).Address
		if strings.Contains(route.Pattern, "{id}") {
			request.Path["id"] = lens
		}
		request.Body = body(lens)
		return project, request
	}
}

func premortemBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := issueBase(t, tour, route)
	document := tour.IssueDocument(t, request.Path["key"], "premortem.md", apitest.ReadPremortemCapture(t).Document.Markdown)
	request.Path["slug"] = document.Slug
	return project, request
}

func issueKeyPathRows() []issueKeyRow {
	person, agent := testserver.TourPerson("alice"), testserver.TourBearer("agent-token")
	on := func(as testserver.TourCaller, path func(unborn string) map[string]string, body func(unborn string) any) func(*testing.T, *testserver.RouteTour, string) testserver.TourRequest {
		return func(_ *testing.T, _ *testserver.RouteTour, unborn string) testserver.TourRequest {
			return testserver.TourRequest{Path: path(unborn), Body: body(unborn), As: as}
		}
	}
	key := func(unborn string) map[string]string { return map[string]string{"key": unborn} }
	keyAnd := func(name, value string) func(string) map[string]string {
		return func(unborn string) map[string]string { return map[string]string{"key": unborn, name: value} }
	}
	fixed := func(body any) func(string) any { return func(string) any { return body } }
	daemon := func(unborn string) map[string]any {
		return apitest.DaemonSessionOf(unborn[:strings.LastIndex(unborn, "-")])
	}
	lens, check := "dispatch://lens/"+uuid.NewString(), "dispatch://lens/"+uuid.NewString()
	row := func(route string, status int, code string, setup func(*testing.T, *testserver.RouteTour, string) testserver.TourRequest) issueKeyRow {
		return issueKeyRow{route: route, field: "{key}", status: status, code: code, setup: setup}
	}
	onBase := func(route string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest)) issueKeyRow {
		return issueKeyRow{route: route, field: "{key}", status: status, code: code, base: base, valid: true}
	}
	node := func(route string, body map[string]any) issueKeyRow {
		return issueKeyRow{route: route, field: "{id}", status: http.StatusNotFound, code: "NOT_FOUND", setup: func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key, "id": "dispatch://" + unborn}, Body: body, As: person}
		}}
	}
	return []issueKeyRow{
		row("PATCH /api/v1/issues/{key}", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"title": "A title for an issue not yet created"}))),
		row("POST /api/v1/issues/{key}/comments", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"body": "A remark on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/asks", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"question": "Which store do we use?"}))),
		row("POST /api/v1/issues/{key}/handoffs/{phase}", http.StatusNotFound, "NOT_FOUND", on(agent, keyAnd("phase", "test"),
			fixed(map[string]any{"body": `{"tested":"H1"}`, "actor": apitest.SessionActor()}))),
		row("POST /api/v1/issues/{key}/messages", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"body": "A note on an issue not yet created."}))),
		row("POST /api/v2/issues/{key}/notice-comments", http.StatusForbidden, "PROJECT_SCOPE", func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
			request := testserver.OutageByItsDaemon(t, tour, projectOfKey(t, unborn), map[string]any{
				"body": "A notice on an issue not yet created.\n\n<!-- legion-outbox:7 -->", "actor": daemon(unborn),
			})
			request.Path = key(unborn)
			return request
		}),
		onBase("PUT /api/v2/issues/{key}/workflow/import", http.StatusForbidden, "PROJECT_SCOPE", taskImportBase),
		onBase("PUT /api/v2/issues/{key}/workflow/import/continuation", http.StatusForbidden, "PROJECT_SCOPE", taskContinuationBase),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/take", http.StatusForbidden, "PROJECT_SCOPE", fromStep("", pathIssueProject)),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/take", http.StatusForbidden, "PROJECT_SCOPE", outsideTakeSourceBase),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/release/close", http.StatusNotFound, "ISSUE_NOT_FOUND", byAFullMember(nil)),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/release/open", http.StatusNotFound, "ISSUE_NOT_FOUND", byAFullMember(map[string]any{"verified_team_stop": true})),
		onBase("PUT /api/v2/issues/{key}/workflow/waits/{id}", http.StatusForbidden, "PROJECT_SCOPE", waitBase),
		onBase("PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", http.StatusForbidden, "PROJECT_SCOPE", waitAcknowledgementBase),
		row("PUT /api/v1/issues/{key}/role-holders", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, key, func(unborn string) any {
			return map[string]any{"holders": []any{}, "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/design-gates", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"gates": []any{}}))),
		row("PUT /api/v1/issues/{key}/steps/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, keyAnd("id", uuid.NewString()), fixed(map[string]any{}))),
		row("PUT /api/v1/issues/{key}/steps/{id}/rating", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"rating": 3, "rating_reason": "It held.", "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/steps/{id}/experiment", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"experiment": "e1", "variant": "v1", "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/plans/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"generation": 1, "source": "default", "tasks": []any{}, "actor": daemon(unborn)}
		})),
		row("POST /api/v1/issues/{key}/constraints", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"standard": "A standard", "reference": "Its notes"}))),
		row("POST /api/v1/issues/{key}/risks", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{
			"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": check,
		}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/pointers", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/findings", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"text": "A finding on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/state", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"state": graphstore.StateOvertaken}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/settle", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens), fixed(map[string]any{}))),
		node("POST /api/v1/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		node("POST /api/v1/issues/{key}/nodes/{id}/pointers", map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}),
		node("POST /api/v1/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		node("POST /api/v1/issues/{key}/nodes/{id}/settle", map[string]any{}),
		node("POST /api/v2/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		node("POST /api/v2/issues/{key}/nodes/{id}/pointers", map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}),
		node("PUT /api/v2/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		node("PUT /api/v2/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateSettled}),
		row("POST /api/v1/issues/{key}/lenses", http.StatusNotFound, "NOT_FOUND", on(person, key, func(unborn string) any {
			return map[string]any{"on": "dispatch://" + unborn + "/spec", "kind": "trade-off"}
		})),
		row("POST /api/v1/issues/{key}/artifacts", http.StatusNotFound, "NOT_FOUND", on(person, key,
			fixed(map[string]any{"name": "notes.md", "content": "A note on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/edits", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "spec"),
			fixed(map[string]any{"ops": []map[string]any{{"op": "replace", "find": "A", "with": "B"}}}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/versions", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "spec"),
			fixed(map[string]any{"summary": "A version of a document of an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "premortem"),
			fixed(map[string]any{"prevented_by": []any{}, "dry_run": true}))),
		row("POST /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", on(agent, key, fixed(map[string]any{"actor": apitest.SessionActor()}))),
		row("DELETE /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", on(agent, key, fixed(map[string]any{"actor": apitest.SessionActor()}))),
		row("POST /api/v1/issues/{key}/results", http.StatusBadRequest, "UNKNOWN_CHECK", on(agent, key,
			fixed(apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, map[string]any{"actor": apitest.SessionActor()})))),
		row("POST /api/v1/issues/{key}/results/dry-run", http.StatusBadRequest, "UNKNOWN_CHECK", on(agent, key,
			fixed(apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, map[string]any{"actor": apitest.SessionActor()})))),
		row("POST /api/v1/issues/{key}/status-change", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"status": "in_progress"}))),
		row("PUT /api/v1/me/issues/{key}/state", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"pinned": true}))),
		row("DELETE /api/v1/issues/{key}/subscribers/{session_id}", http.StatusNotFound, "NOT_FOUND", func(_ *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
			tour.Listener.Mu.Lock()
			tour.Listener.Interests["watcher"] = []string{"notifications.dispatch.issue." + unborn + ".>"}
			tour.Listener.Mu.Unlock()
			return testserver.TourRequest{Path: keyAnd("session_id", "watcher")(unborn), As: person}
		}),
		row("DELETE /api/v1/issues/{key}/subscribers/{session_id}", http.StatusNotFound, "SUBSCRIBER_NOT_FOUND",
			on(person, keyAnd("session_id", "unlisted"), fixed(nil))),
		row("POST /api/v1/issues/{key}/_test/ask-repair", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(nil))),
		row("POST /api/v2/_test/issues/{key}/ask-repair", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(nil))),
		row("POST /api/v1/issues/{key}/_test/events", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"type": model.ArtifactRemoved.Type()}))),
		row("POST /api/v2/_test/issues/{key}/events", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"type": model.ArtifactRemoved.Type()}))),
	}
}

func TestTheIssueKeyCensusJudgesWhatEachWindowWrote(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	database := tour.Database
	project := tour.Project(t)
	key := apitest.NextIssueKey(t, database, project)
	issue := tour.Issue(t)
	plant := func(statement string, args ...any) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
				t.Fatalf("plant %q: %v", statement, err)
			}
		}
	}
	event := func(payload string) func(*testing.T) {
		return plant(`insert into events (project_key, seq, type, actor, payload, notify)
			select $1, coalesce(max(seq), 0) + 1, 'plant', '{}', $2::jsonb, false from events where project_key = $1`, project, payload)
	}
	claim := `{"claim": "` + testserver.ClaimTokenOf(key, "implementer") + `"}`
	reportOf := func(planted *int64, payload, receipt string) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if err := database.Pool.QueryRow(context.Background(), `insert into test_reports (project, repository, repository_id, repository_owner_id,
				commit_sha, tested_sha, workflow, publisher, event, ref, check_run_id, run_id, run_attempt, run_kind, branch, payload_sha256, payload, receipt)
				values ($1, 'plant/repository', 1, 1, 'plant', 'plant', 'plant', 'plant', 'push', 'refs/heads/main', 1, 1, 1, 'main', 'main',
					gen_random_uuid()::text, $2::jsonb, $3::jsonb) returning id`, project, payload, receipt).Scan(planted); err != nil {
				t.Fatalf("plant a test report: %v", err)
			}
		}
	}
	declared := `{"inventory": {"declarations": [{"test_id": "t", "checks": [{"issue": "` + key + `", "block": "b-k1", "revision": 1}]}]}}`
	refused := `{"report_id": 0, "refused": [{"issue": "` + key + `", "block": "b-k1", "test_id": "t"}]}`
	var keptReport, namingReport, unrefusedReport int64
	const writer = "ses-of-the-request"
	for _, window := range []struct {
		name    string
		repeats int
		writes  []string
		before  func(*testing.T)
		send    func(*testing.T)
		want    []string
		kept    *int64
	}{
		{name: "a window with no request", repeats: 3, send: func(*testing.T) {}},
		{name: "a window with a GET", repeats: 3, send: func(t *testing.T) {
			t.Helper()
			if read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+issue.Key, nil, "alice"); read.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", issue.Key, read.Code, read.Body.String())
			}
		}},
		{name: "a drain of the search queue row that a write before the window left",
			before: plant(`insert into search_items_queue (kind, item_id) values ('issue', $1)`, issue.Key),
			send: func(t *testing.T) {
				t.Helper()
				apitest.DrainSearchItems(t, context.Background(), database)
			}},
		{name: "a written row without the key", send: plant(`insert into refs (from_kind, from_id, to_kind, to_id)
			values ('plant', gen_random_uuid()::text, 'issue', 'NONE-1')`), want: []string{"changed table refs"}},
		{name: "the use of the session it comes from", send: plant(`insert into agent_sessions (id) values ($1)`, writer)},
		{name: "a row of another session", send: plant(`insert into agent_sessions (id) values ('ses-of-nobody')`), want: []string{"changed table agent_sessions"}},
		{name: "a claim token outside the tables it writes", send: event(claim), want: []string{"changed table events", "events.payload = "}},
		{name: "a claim token in a table it writes", writes: []string{"events"}, send: event(claim), want: []string{"left in the tables it writes events.payload = "}},
		{name: "the key after an ampersand in a table it writes", writes: []string{"events"}, send: event(`{"page": "a&` + key + `"}`),
			want: []string{"left in the tables it writes events.payload = "}},
		{name: "a longer key in a table it writes", writes: []string{"events"}, send: event(`{"issue": "` + key + `0"}`)},
		{name: "the key in a bytea value of a table it writes", writes: []string{"request_keys"}, send: plant(`insert into request_keys
			(login, idempotency_key, request_digest, method, path, leased_at, status, response)
			values ('alice', gen_random_uuid()::text, 'plant', 'POST', '/api/v2/plant', null, 200, convert_to($1, 'UTF8'))`,
			`{"issue": "`+key+`"}`), want: []string{"request_keys.response = "}},
		{name: "a test report that keeps the key as a declared check that it refused", writes: []string{"test_reports"}, kept: &keptReport,
			send: reportOf(&keptReport, declared, refused)},
		{name: "a test report that names the key beyond its declared checks", writes: []string{"test_reports"}, kept: &namingReport,
			send: reportOf(&namingReport, `{"commit": "`+key+`", "inventory": {"declarations": []}}`, refused),
			want: []string{"left in the tables it writes test_reports.payload = "}},
		{name: "a test report that keeps the key as a declared check that it did not refuse", writes: []string{"test_reports"}, kept: &unrefusedReport,
			send: reportOf(&unrefusedReport, declared, `{"refused": []}`),
			want: []string{"with no refusal of a check of " + key, "left in the tables it writes test_reports.payload = "}},
		{name: "detached work that queues on the key's owner lock", send: func(t *testing.T) {
			t.Helper()
			started := api.ServerDetachedForTest(tour.Served).Go(func() {
				ctx := context.Background()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return
				}
				defer func() { _ = tx.Rollback(ctx) }()
				_ = store.LockOwner(ctx, tx, store.IssueOwner(key))
			})
			if !started {
				t.Fatal("the test server's detached work has stopped taking work")
			}
		}, want: []string{"queued behind " + key + "'s owner lock"}},
	} {
		t.Run(window.name, func(t *testing.T) {
			for range max(window.repeats, 1) {
				if window.before != nil {
					window.before(t)
				}
				opened := openKeyWindow(t, key, window.writes, tour.Served)
				window.send(t)
				var kept keptRecord
				if window.kept != nil {
					kept.report = *window.kept
				}
				found, _ := opened.Problems(t, nil, writer, "", kept)
				opened.hold.Release()
				problems := strings.Join(found, "; ")
				if len(window.want) == 0 && problems != "" {
					t.Fatalf("the census judged %s: %s, want nothing", window.name, problems)
				}
				for _, want := range window.want {
					if !strings.Contains(problems, want) {
						t.Fatalf("the census judged %s: %q, want %q in it", window.name, problems, want)
					}
				}
			}
		})
	}
}

func openKeyWindow(t *testing.T, key string, writes []string, served *api.ServerForTest, calls ...*api.ServerForTest) *keyWindow {
	t.Helper()
	window := &keyWindow{database: api.ServerDepsForTest(served).Store, servers: append([]*api.ServerForTest{served}, calls...), key: newKeyNaming(key), writes: writes}
	window.hold = apitest.HoldKeyOwner(t, window.database, key)
	if queued := window.drain(t); queued != "" {
		t.Fatalf("before the window opened, %s", queued)
	}
	apitest.DrainSearchItems(t, context.Background(), window.database)
	window.before = readWindowState(t, window.database)
	window.named = window.key.Values(t, window.database, writes)
	return window
}

func newKeyNaming(key string) keyNaming {
	return keyNaming{key: key, pattern: regexp.MustCompile(`(^|[^a-z0-9]|\\u[0-9a-f]{4}|\\[bfnrt])` + regexp.QuoteMeta(strings.ToLower(key)) + `($|[^0-9])`)}
}
