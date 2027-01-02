//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueKeyCensusInputsFile = "../../testdata/issue_key_census_inputs.txt"

const issueKeyPathType = "path"

const issueKeyMarkRoute = http.MethodPatch + " /api/v2/me/marks/{kind}/{id}"

type issueKeyPathAnswer struct {
	status int
	code   string
}

var issueKeyPathAnswers = map[string]issueKeyPathAnswer{}

// The census parts below send each write that takes an issue key the next key of a project, which
// no issue has yet, while another transaction holds that key's owner lock, from before the request
// until the work it leaves has ended. Each write answers without waiting for the lock. Its window
// compares the fingerprint of every table (databaseFingerprint), which leaves out duty_holds and
// the publish and claim bookkeeping columns of events, comment and message deliveries and delivery
// intents; it compares dpop_proofs and session_owners by identity (jti and htu, session and login),
// and a request may add only its own proof and its session's tie. A write that changes tables by
// design names them, and leaves the key in no value there, but for the issue of the run context
// that POST /api/v2/going-runs records. The window waits for the detached work of the servers that
// answered, and for the relay and the outbox; work they do not track is not judged. The path parts
// cover the wildcards of the routes' paths, test hooks' included, and the body parts the fields of
// their bodies, each part every eighth of its cases; TestTheIssueKeyCensusPartsHoldEveryRow builds
// the cases again for each part, as the parts do, and checks that every build lists them in one
// order under distinct names, that the parts together run each case once and that they hold every
// row of the census.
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

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart5(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 5)
}

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart6(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 6)
}

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart7(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 7)
}

func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart8(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyPathCases, 8)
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

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart5(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 5)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart6(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 6)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart7(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 7)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLockPart8(t *testing.T) {
	runIssueKeyCensusPart(t, issueKeyBodyCases, 8)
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
	for _, build := range []func(*testing.T, *testserver.RouteTour) []issueKeyCase{issueKeyPathCases, issueKeyBodyCases} {
		first := issueKeyCaseNames(build(t, tour))
		ran := make(map[string]int, len(first))
		for _, name := range first {
			if _, twice := ran[name]; twice {
				t.Errorf("two census cases are named %s", name)
			}
			ran[name] = 0
		}
		for part := 1; part <= issueKeyCensusParts; part++ {
			cases := build(t, tour)
			if names := issueKeyCaseNames(cases); !slices.Equal(names, first) {
				at := 0
				for at < min(len(names), len(first)) && names[at] == first[at] {
					at++
				}
				t.Errorf("part %d built %d cases in another order than the first build of %d, from case %d on", part, len(names), len(first), at)
			}
			for index, c := range cases {
				if issueKeyCensusPartOf(index) != part {
					continue
				}
				ran[c.name]++
				for _, row := range c.rows {
					held[row] = true
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(ran)) {
			if ran[name] != 1 {
				t.Errorf("the census parts run the case %s %d times, want once", name, ran[name])
			}
		}
	}
	census, err := readIssueKeyCensus(issueKeyCensusFolder)
	if err != nil {
		t.Fatal(err)
	}
	wanted, read := issueKeyRows(t, tour.Served, census)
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

func TestTheIssueKeyCensusKeepsItsCallersBackendWhenTheRecordOfASessionUseRunsOutOfTime(t *testing.T) {
	t.Parallel()
	ends := &issueKeySessionUseEnds{}
	testcleanup.Add(t, ends.release)
	issues := &unbornIssues{
		tour:     testserver.NewRouteTourServing(t, apptest.RegisterModules),
		tourCall: &issueKeyTourCall{parent: t, ends: ends},
	}
	const name = "PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement"
	for _, c := range issueKeyPathCases(t, issues.tour) {
		if c.name != name {
			continue
		}
		t.Run(c.name, func(t *testing.T) { c.run(t, issues) })
		if ends.cancelled.Load() == 0 {
			t.Fatalf("%s: the test ended no record of a session's use while its backend waited for agent_sessions", name)
		}
		return
	}
	t.Fatalf("no census case is named %s", name)
}

func issueKeyCaseNames(cases []issueKeyCase) []string {
	names := make([]string, len(cases))
	for index, c := range cases {
		names[index] = c.name
	}
	return names
}

const issueKeyCensusParts = 8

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
	for index, c := range cases {
		if issueKeyCensusPartOf(index) != part {
			continue
		}
		if !t.Run(c.name, func(t *testing.T) { c.run(t, issues) }) {
			if issues.tourCall != nil && issues.tourCall.cleanupIncomplete {
				return
			}
			issues.tourCall = nil
		}
	}
}

func issueKeyCensusPartOf(index int) int {
	return index%issueKeyCensusParts + 1
}

func issueKeyPathCases(t *testing.T, tour *testserver.RouteTour) []issueKeyCase {
	t.Helper()
	pathRows := issueKeyPathRows()
	twins := map[string]bool{}
	for _, row := range pathRows {
		twins[row.route] = true
	}
	mountedRoutes := map[string]core.ApiRouteForTest{}
	for _, mounted := range testserver.ServedRoutes(tour.Served) {
		mountedRoutes[mounted.Method+" "+mounted.Pattern] = mounted
	}
	var cases []issueKeyCase
	var markRows []string
	var marks []func(t *testing.T, issues *unbornIssues) bool
	for _, step := range testserver.TourSteps() {
		if step.Method == http.MethodGet || !strings.HasPrefix(step.Pattern, "/issues/{key}") && step.Route() != issueKeyMarkRoute {
			continue
		}
		param, setup := "key", step.Setup
		marking := step.Route() == issueKeyMarkRoute
		if marking {
			param = "id"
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
		if mounted, served := mountedRoutes[twin.route]; served && !twins[twin.route] {
			twins[twin.route], v1 = true, &mounted
		}
		rows := []string{row.Name()}
		if v1 != nil {
			rows = append(rows, twin.Name())
		}
		walk := func(t *testing.T, issues *unbornIssues, request testserver.TourRequest) {
			unborn := apitest.NextIssueKey(t, issues.tour.Database, projectOfKey(t, request.Path[param]))
			request.Path = maps.Clone(request.Path)
			request.Path[param] = unborn
			own := request.As
			request.As = issues.reachingCaller(t, own)
			issues.Run(t, issues.tour.Served, row, route, request, unborn)
			if request.As.Token != own.Token {
				bound, scoped := request, row
				bound.As, scoped.status, scoped.code = own, http.StatusForbidden, "PROJECT_SCOPE"
				if route.Scope == core.ScopeNoWriteForAPI || row.route == "POST /api/v2/issues/{key}/check-in/reminders" {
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
		if !marking {
			cases = append(cases, issueKeyCase{name: step.NameMethod(), rows: rows, run: func(t *testing.T, issues *unbornIssues) {
				walk(t, issues, setup(t, issues.tour))
			}})
			continue
		}
		for _, name := range rows {
			if !slices.Contains(markRows, name) {
				markRows = append(markRows, name)
			}
		}
		marks = append(marks, func(t *testing.T, issues *unbornIssues) bool {
			request := setup(t, issues.tour)
			if request.Path["kind"] != "issue" {
				return false
			}
			walk(t, issues, request)
			return true
		})
	}
	if len(marks) > 0 {
		cases = append(cases, issueKeyCase{name: issueKeyMarkRoute, rows: markRows, run: func(t *testing.T, issues *unbornIssues) {
			marked := false
			for _, mark := range marks {
				marked = mark(t, issues) || marked
			}
			if !marked {
				t.Fatalf("no step of %s marks an issue, so the census walks none of its keys", issueKeyMarkRoute)
			}
		}})
	}
	for _, row := range pathRows {
		cases = append(cases, issueKeyCase{name: row.caseName(), rows: []string{row.Name()}, run: func(t *testing.T, issues *unbornIssues) {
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
	cases := []issueKeyCase{{name: reviewRow.caseName(), rows: []string{reviewRow.Name()}, run: func(t *testing.T, issues *unbornIssues) {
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
		cases = append(cases, issueKeyCase{name: row.caseName(), rows: []string{row.Name()}, run: func(t *testing.T, issues *unbornIssues) {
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
	ends              *issueKeySessionUseEnds
}

func issueKeyOneConnectionPool(t *testing.T, deps core.Deps, what string, ends *issueKeySessionUseEnds) *pgxpool.Pool {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	if ends != nil {
		ends.database = deps.Store
		if traced, ok := config.ConnConfig.Tracer.(pgx.QueryTracer); ok {
			ends.next = traced
		}
		config.ConnConfig.Tracer = ends
	}
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open %s: %v", what, err)
	}
	return opened
}

func issueKeySessionUsesAside(records *store.Pool) store.Decorator {
	return func(next store.Conn) store.Conn { return issueKeySessionUseConn{Conn: next, records: records} }
}

type issueKeySessionUseConn struct {
	store.Conn
	records *store.Pool
}

func (c issueKeySessionUseConn) BeginTx(ctx context.Context, options store.BeginOptions) (pgx.Tx, error) {
	if options.Settings != core.SessionUseSettingsForTest {
		return c.Conn.BeginTx(ctx, options)
	}
	return c.records.BeginSet(ctx, options.TxOptions, options.Settings)
}

type issueKeySessionUseEnds struct {
	next      pgx.QueryTracer
	database  *store.Store
	mu        sync.Mutex
	held      *issueKeySessionUseHold
	cancelled atomic.Int32
}

type issueKeySessionUseHold struct {
	tx   pgx.Tx
	stop chan struct{}
	done chan struct{}
}

type issueKeySessionUseEnd struct{}

type issueKeySessionUseLook struct{}

var errIssueKeyRecordEnded = errors.New("the test ended the record of a session's use while it waited for agent_sessions")

func (e *issueKeySessionUseEnds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if e.next != nil {
		ctx = e.next.TraceQueryStart(ctx, conn, data)
	}
	end, timed := ctx.Value(issueKeySessionUseEnd{}).(context.CancelCauseFunc)
	if _, known, _ := store.SessionUseStatementsForTest(); !timed || data.SQL != known {
		return ctx
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.held != nil {
		return ctx
	}
	holder, err := e.database.Pool.Begin(context.Background())
	if err != nil {
		return ctx
	}
	var holderPID uint32
	for _, statement := range []string{`set local lock_timeout = '5s'`, `lock table public.agent_sessions in access exclusive mode`} {
		if _, err = holder.Exec(context.Background(), statement); err != nil {
			break
		}
	}
	if err == nil {
		err = holder.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&holderPID)
	}
	if err != nil {
		_ = holder.Rollback(context.Background())
		return ctx
	}
	hold := &issueKeySessionUseHold{tx: holder, stop: make(chan struct{}), done: make(chan struct{})}
	e.held = hold
	recordPID := conn.PgConn().PID()
	go func() {
		defer close(hold.done)
		for {
			select {
			case <-hold.stop:
				return
			default:
			}
			var waits bool
			if err := e.database.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, holderPID, recordPID).Scan(&waits); err == nil && waits {
				end(errIssueKeyRecordEnded)
				return
			}
		}
	}()
	return context.WithValue(ctx, issueKeySessionUseLook{}, hold)
}

func (e *issueKeySessionUseEnds) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if e.next != nil {
		e.next.TraceQueryEnd(ctx, conn, data)
	}
	if _, looked := ctx.Value(issueKeySessionUseLook{}).(*issueKeySessionUseHold); !looked {
		return
	}
	if data.Err != nil && !pgconn.SafeToRetry(data.Err) && errors.Is(context.Cause(ctx), errIssueKeyRecordEnded) {
		e.cancelled.Add(1)
	}
	e.release()
}

func (e *issueKeySessionUseEnds) release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.held == nil {
		return
	}
	close(e.held.stop)
	<-e.held.done
	_ = e.held.tx.Rollback(context.Background())
	e.held = nil
}

type issueKeySessionUseClock struct{ clock.Clock }

func (c *issueKeySessionUseClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	limited, cancel := c.Clock.WithTimeout(ctx, d)
	if d != core.SessionUseTimeoutForTest {
		return limited, cancel
	}
	ended, end := context.WithCancelCause(limited)
	return context.WithValue(ended, issueKeySessionUseEnd{}, end), func() {
		end(nil)
		cancel()
	}
}

func (c *issueKeyTourCall) next(t *testing.T, deps core.Deps) (*api.ServerForTest, http.Handler, uint32) {
	t.Helper()
	if c.pool != nil {
		c.served.SessionRecords.Forget()
		c.pool.Reset()
		return c.served, c.handler, issueKeyBackendPID(t, c.pool)
	}
	opened := issueKeyOneConnectionPool(t, deps, "the census caller's one-connection pool", c.ends)
	records := issueKeyOneConnectionPool(t, deps, "the census caller's pool for the records of session uses", c.ends)
	c.pool = opened
	decorators := []store.Decorator{issueKeySessionUsesAside(store.NewPool(records))}
	if c.ends != nil {
		deps.Clock = &issueKeySessionUseClock{Clock: cmp.Or[clock.Clock](deps.Clock, clock.Real())}
	}
	deps.Store = &store.Store{Pool: store.NewPool(opened, decorators...)}
	deps.Notices = nil
	testcleanup.Add(c.parent, func() {
		testwait.Returns(c.parent, "the census caller's one-connection pool to close", deps.Store.Pool.Close)
		testwait.Returns(c.parent, "the census caller's pool for the records of session uses to close", records.Close)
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
	answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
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
		Code   string `json:"code"`
		Error  string `json:"error"`
		ID     string `json:"id"`
		Reason string `json:"reason"`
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
	keptRun := ""
	if slices.Contains(row.writes, "going_runs") {
		keptRun = answered.ID
	}
	problems, after := window.Problems(t, sending, u.tour.WriterSession(request), u.tour.ExpectedTie(request.As.Token), keptRun)
	if len(problems) > 0 {
		t.Fatalf("%s %s", what, strings.Join(problems, "; "))
	}
	if len(row.writes) > 0 {
		if later, _ := window.Since(after).Problems(t, nil, "", "", ""); len(later) > 0 {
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
	sender   string
	// variant tells this row from another of the same route, field, code and sender, as the state
	// a body sets.
	variant string
}

func (row issueKeyRow) caseName() string {
	return strings.TrimSpace(row.Name() + " " + row.code + " " + row.sender + " " + row.variant)
}

func (row issueKeyRow) Name() string { return row.route + " " + row.field }

func issueKeyRows(t *testing.T, served *api.ServerForTest, census map[string]map[string]issueKeyCensusRow) (map[string]bool, map[string]bool) {
	t.Helper()
	wanted, read := map[string]bool{}, map[string]bool{}
	seen := map[string]map[string]bool{}
	var unclassified, unread, walkable []string
	writes := 0
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(served).TestHooks.Enabled, func(route core.ApiRouteForTest) bool {
		return !testserver.MadeUp(route) && len(issueKeyWrites([]core.ApiRouteForTest{route})) == 1
	})
	for _, route := range issueKeyWrites(slices.DeleteFunc(testserver.ServedRoutes(served), testserver.MadeUp)) {
		name := route.Method + " " + route.Pattern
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
			if entry.takes == "issue" {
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
		visits.Add(route)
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
		for path, row := range paths {
			if !seen[typeName][path] {
				t.Errorf("%s records %s %s, which no write route's request type holds", row.at, typeName, path)
			}
		}
	}
	for _, found := range []struct {
		lines []string
		fault string
	}{
		{unclassified, "records this field neither as taking an issue key nor as taking none: write its row in <subject>.txt there, for the subject that owns the route"},
		{unread, "does not say how the server reads this field's contents, which the census cannot walk"},
		{walkable, "says how the server reads this field, which the census walks"},
	} {
		slices.Sort(found.lines)
		for _, line := range slices.Compact(found.lines) {
			t.Errorf("%s: %s %s", line, issueKeyCensusFolder, found.fault)
		}
	}
	return wanted, read
}

func issueKeyWrites(table []core.ApiRouteForTest) []core.ApiRouteForTest {
	return slices.DeleteFunc(core.RoutesAndEntries(table), func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodGet || route.AtSecondAddress()
	})
}

func TestTheIssueKeyCensusReadsAWriteThatOnlyACaseServes(t *testing.T) {
	t.Parallel()
	row := testserver.OnlyACaseOf(t, &api.ServerForTest{Server: &core.Server{}}, http.MethodPost, "/issues/{key}/comments")
	writes := issueKeyWrites(requestkit.MountRowForTest(row))
	if len(writes) != 1 || writes[0].Pattern != "/api/v2/_test/issues/{key}/comments" {
		t.Errorf("the census reads %d writes of an address with one case, want the entry of the case: %+v", len(writes), writes)
	}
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

func issueKeyOnly(fields map[string]any) func(map[string]any, string) {
	return func(body map[string]any, unborn string) {
		clear(body)
		setting(fields)(body, unborn)
	}
}

func issueKeyRefused(route, field string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest), mutate func(map[string]any, string)) issueKeyRow {
	return issueKeyRow{route: route, field: field, status: status, code: code, namesKey: true, base: base, mutate: mutate}
}

func issueKeyAnswered(route, field string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest), mutate func(map[string]any, string)) issueKeyRow {
	return issueKeyRow{route: route, field: field, status: status, code: code, base: base, mutate: mutate}
}

func issueKeyValid(row issueKeyRow) issueKeyRow {
	row.valid = true
	return row
}

func issueKeyPlanTask(at string, fields map[string]any) func(map[string]any, string) {
	return setting(map[string]any{at: []any{apitest.WithFields(map[string]any{"id": "check", "role": "tester", "merges": false}, fields)}})
}

var issueKeyBodyRowsByModule apitest.ModuleRows[[]issueKeyRow]

func issueKeyRequest(as testserver.TourCaller, path func(unborn string) map[string]string, body func(unborn string) any) func(*testing.T, *testserver.RouteTour, string) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, unborn string) testserver.TourRequest {
		return testserver.TourRequest{Path: path(unborn), Body: body(unborn), As: as}
	}
}

func issueKeyPath(unborn string) map[string]string { return map[string]string{"key": unborn} }

func issueKeyPathAnd(name, value string) func(string) map[string]string {
	return func(unborn string) map[string]string { return map[string]string{"key": unborn, name: value} }
}

func issueKeyFixedBody(body any) func(string) any { return func(string) any { return body } }

func issueKeyDaemon(unborn string) map[string]any {
	return apitest.DaemonSessionOf(unborn[:strings.LastIndex(unborn, "-")])
}

func issueKeyPathRow(route string, status int, code string, setup func(*testing.T, *testserver.RouteTour, string) testserver.TourRequest) issueKeyRow {
	return issueKeyRow{route: route, field: "{key}", status: status, code: code, setup: setup}
}

func issueKeyNodeRow(route string, body map[string]any) issueKeyRow {
	return issueKeyRow{route: route, field: "{id}", status: http.StatusNotFound, code: "NOT_FOUND", setup: func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
		return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key, "id": "dispatch://" + unborn}, Body: body, As: testserver.TourPerson("alice")}
	}}
}

var issueKeyPathRowsByModule apitest.ModuleRows[[]issueKeyRow]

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
	const writer = "ses-of-the-request"
	for _, window := range []struct {
		name    string
		repeats int
		writes  []string
		before  func(*testing.T)
		send    func(*testing.T)
		want    []string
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
				found, _ := opened.Problems(t, nil, writer, "", "")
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
	for _, server := range window.servers {
		testserver.AwaitBackgroundWrites(t, server)
	}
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
