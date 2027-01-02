//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type keptRunAnswers struct {
	mergeBot string
	live     int64
	updated  time.Time
	events   int64
	page     string
}

func keptRunAnswersOf(t *testing.T, rig testserver.TaskWorkflowRig) keptRunAnswers {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	ctx, pool := t.Context(), rig.Database.Pool
	revisions, err := mergebotstore.New(pool).IssueRevisions(ctx, apitest.SettlementRepo, []string{rig.Issue.Key})
	if err != nil {
		t.Fatal(err)
	}
	kept := keptRunAnswers{mergeBot: revisions[rig.Issue.Key]}
	if kept.live, err = workflowstore.IssueRunsRevision(ctx, pool, rig.Issue.Key); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select updated_at, last_seq from issues where key = $1`, rig.Issue.Key).Scan(&kept.updated, &kept.events); err != nil {
		t.Fatal(err)
	}
	kept.page = apitest.WantStatus(t, "read the runs on the page", rig.Call(t, http.MethodGet, "/steps?limit=200", testserver.TourPerson("alice"), nil), http.StatusOK).Body.String()
	return kept
}

// TestEachWriteOfARunMovesEachKeptAnswer makes each write that begins, changes or ends a run that an
// attempt of a task holds. After each one, the merge bot's revision of the issue, the revision of its
// live view and the time of its last change have all moved, and the same request again moves none. An
// update of the issue appends an event each time, so there the live view alone must stay. A write that
// tells of a run with an event of its own also announces each event that it stored, or an open page
// would not hear of it. A write that changes the runs on the issue's page appends an event that tells of
// a run, whatever the row expects.
func TestEachWriteOfARunMovesEachKeptAnswer(t *testing.T) {
	t.Parallel()
	type runWrite struct {
		name    string
		arrange func(t *testing.T) (testserver.TaskWorkflowRig, func(t *testing.T))
		tells   int64
		silent  bool
		updates bool
	}
	work := map[string]any{"id": "work", "role": "implementer"}
	send := func(rig testserver.TaskWorkflowRig, method, path string, body any) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			apitest.WantStatus(t, method+" "+path, rig.Call(t, method, path, rig.Daemon, body), http.StatusOK)
		}
	}
	type start struct {
		testserver.TaskSettlementFixture
		attempt string
		binding report.Binding
	}
	taken := func(t *testing.T) start {
		t.Helper()
		f := testserver.NewTaskSettlementFixture(t, work)
		attempt := f.Take(t, "work", f.Team)
		return start{f, attempt, report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, attempt)}}
	}
	launch := func(s start, number string, binding report.Binding) func(*testing.T) {
		return send(s.TaskWorkflowRig, http.MethodPut, "/runs/"+s.attempt+"/launches/"+number+apitest.DurableReportBind, binding)
	}
	running := func(t *testing.T) start {
		t.Helper()
		s := taken(t)
		s.binding.Session = s.Worker(t, "session-of-the-run").Token
		launch(s, "1", s.binding)(t)
		return s
	}
	recorded := func(t *testing.T) start {
		t.Helper()
		s := taken(t)
		s.WriteStep(t, s.Issue, s.attempt, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(s.Issue.Key))))
		return s
	}
	imported := func(t *testing.T) start {
		t.Helper()
		s := recorded(t)
		launch(s, "1", s.binding)(t)
		return s
	}
	execution := func(s start) func(*testing.T) {
		return send(s.TaskWorkflowRig, http.MethodPut, "/runs/"+s.attempt+"/launches/1/execution",
			report.LaunchExecution{TeamRun: s.Team, BindingID: s.binding.BindingID, EndedAt: new(time.Now().UTC().Truncate(time.Microsecond))})
	}
	correct := func(t *testing.T, s start) func(*testing.T) {
		t.Helper()
		const corrected = "acme/gadgets"
		s.ServeRepositoryRead(corrected)
		return func(t *testing.T) {
			t.Helper()
			apitest.WantStatus(t, "correct the issue's repository", s.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
				map[string]string{"repo": corrected}), http.StatusOK)
		}
	}
	release := func(t *testing.T, s start, ends ...report.LaunchEnd) func(*testing.T) {
		t.Helper()
		closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the held task", s.Call(t, http.MethodPost,
			"/tasks/work/release/close", s.Daemon, map[string]string{"team_run": s.Team, "attempt": s.attempt}), http.StatusOK))
		return send(s.TaskWorkflowRig, http.MethodPost, "/tasks/work/release/open",
			report.TaskOpenInput{TeamRun: s.Team, ReleaseID: closed.ReleaseID, Ended: append([]report.LaunchEnd{}, ends...)})
	}
	retire := func(s start, number string) func(*testing.T) {
		return send(s.TaskWorkflowRig, http.MethodDelete, "/runs/"+s.attempt+"/launches/"+number+"?cancel=true", nil)
	}
	isLegionPR := func(t *testing.T, s start, want bool) {
		t.Helper()
		got, err := workflowstore.IsLegionPR(t.Context(), s.Database.Pool, s.Issue.Key, apitest.SettlementRepo, apitest.SettlementPull, "a-branch-of-the-worker")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("the pull request that the start names is Legion's: %t, want %t", got, want)
		}
	}
	plan := func(rig testserver.TaskWorkflowRig, generation int, tasks []map[string]any, cancel ...string) func(*testing.T) {
		body := map[string]any{"source": "default", "generation": generation, "tasks": tasks}
		if len(cancel) != 0 {
			body["cancellations"] = []map[string]string{{"task": cancel[0], "reason": "The plan no longer needs it."}}
		}
		return send(rig, http.MethodPut, "/plans/"+uuid.NewString(), body)
	}
	submit := func(f testserver.TaskSettlementFixture, attempt, binding string, worker testserver.TourCaller, facts report.Facts) func(*testing.T) {
		key := uuid.NewString()
		return func(t *testing.T) {
			t.Helper()
			apitest.WantStatus(t, "report", f.Serve(f.ReportRequest(t, attempt, worker,
				report.Submission{Launch: 1, BindingID: binding, Facts: facts}, key)), http.StatusOK)
		}
	}
	check := func(state, reason string) delivery.CheckStateAtForTest {
		return *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: state, Reason: reason, Version: 1})
	}
	tested := func(t *testing.T, before delivery.CheckStateAtForTest) (testserver.TaskSettlementFixture, func(*testing.T)) {
		t.Helper()
		f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
		attempt, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-tester")
		binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, before)
		return f, func(t *testing.T) {
			t.Helper()
			receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tested", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "waiting")
		}
	}

	for _, row := range []runWrite{
		{name: "a take", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			f := testserver.NewTaskSettlementFixture(t, work)
			return f.TaskWorkflowRig, send(f.TaskWorkflowRig, http.MethodPost, "/tasks/work/take", apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "work")))
		}},
		{name: "the return of a failed task", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("failing"))
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			produced := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
			failing, reviewer := f.Take(t, "failing", f.Team), f.Worker(t, "session-failing")
			failed := f.ReportReview(t, failing, f.ConfirmAt(t, failing, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
			slot, input := f.TaskWorkflowRig.ReadTaskRetry(t, "join", "", produced, []string{failed.ID})
			return f.TaskWorkflowRig, send(f.TaskWorkflowRig, http.MethodPost, "/tasks/"+url.PathEscape(slot)+"/take?return=true", input)
		}},
		{name: "the close of a release", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			return s.TaskWorkflowRig, send(s.TaskWorkflowRig, http.MethodPost, "/tasks/work/release/close", map[string]string{"team_run": s.Team, "attempt": s.attempt})
		}},
		{name: "the end of a release", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			return s.TaskWorkflowRig, release(t, s, report.LaunchEnd{Attempt: s.attempt, Number: 1, BindingID: s.binding.BindingID})
		}},
		{name: "the end of the release of an imported run", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := imported(t)
			return s.TaskWorkflowRig, release(t, s, report.LaunchEnd{Attempt: s.attempt, Number: 1, BindingID: s.binding.BindingID})
		}},
		{name: "the end of the release of an imported run without a start", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := recorded(t)
			return s.TaskWorkflowRig, release(t, s)
		}},
		{name: "a first start without a session", silent: true, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := taken(t)
			return s.TaskWorkflowRig, launch(s, "1", s.binding)
		}},
		{name: "a start gets its session", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := taken(t)
			s.binding.Repository, s.binding.PullRequest, s.binding.Revision = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
			launch(s, "1", s.binding)(t)
			isLegionPR(t, s, false)
			s.binding.Session = s.Worker(t, "session-of-the-run").Token
			bind := launch(s, "1", s.binding)
			return s.TaskWorkflowRig, func(t *testing.T) {
				t.Helper()
				bind(t)
				isLegionPR(t, s, true)
			}
		}},
		{name: "a start with its session", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := taken(t)
			s.binding.Session = s.Worker(t, "session-of-the-run").Token
			return s.TaskWorkflowRig, launch(s, "1", s.binding)
		}},
		{name: "a start gets its role type", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			s.binding.RoleType = "implementation"
			return s.TaskWorkflowRig, launch(s, "1", s.binding)
		}},
		{name: "a second start without a session", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			retire(s, "1")(t)
			s.binding.Session, s.binding.BindingID = "", uuid.NewString()
			return s.TaskWorkflowRig, launch(s, "2", s.binding)
		}},
		{name: "the execution of a start", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			return s.TaskWorkflowRig, execution(s)
		}},
		{name: "the execution of an imported run's start without a session", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := imported(t)
			return s.TaskWorkflowRig, execution(s)
		}},
		{name: "the retirement of a start", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			return s.TaskWorkflowRig, retire(s, "1")
		}},
		{name: "the retirement of a start without a session", silent: true, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := taken(t)
			launch(s, "1", s.binding)(t)
			return s.TaskWorkflowRig, retire(s, "1")
		}},
		{name: "the retirement of an imported run's start without a session", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := imported(t)
			return s.TaskWorkflowRig, retire(s, "1")
		}},
		{name: "an imported run's next start without a session", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := imported(t)
			retire(s, "1")(t)
			s.binding.BindingID = uuid.NewString()
			return s.TaskWorkflowRig, launch(s, "2", s.binding)
		}},
		{name: "the retirement of a step node's start", silent: true, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			rig, step := testserver.NewTaskWorkflowRig(t), uuid.NewString()
			rig.WriteStep(t, rig.Issue, step, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))))
			path := "/runs/" + step + "/launches/1"
			send(rig, http.MethodPut, path+apitest.DurableReportBind, report.Binding{Start: 1, Session: rig.Worker(t, "session-of-the-run").Token, BindingID: uuid.NewString()})(t)
			return rig, send(rig, http.MethodDelete, path+"?cancel=true", nil)
		}},
		{name: "a corrected repository", tells: 1, updates: true, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			return s.TaskWorkflowRig, correct(t, s)
		}},
		{name: "a corrected repository under an imported run", tells: 1, updates: true, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := imported(t)
			return s.TaskWorkflowRig, correct(t, s)
		}},
		{name: "a corrected repository under an imported run without a start", tells: 1, updates: true, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := recorded(t)
			return s.TaskWorkflowRig, correct(t, s)
		}},
		{name: "a report", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			return s.TaskWorkflowRig, submit(s.TaskSettlementFixture, s.attempt, s.binding.BindingID, s.Worker(t, s.binding.Session),
				report.Facts{Summary: "Built", Commit: apitest.TaskWorkflowHead, Body: "{}"})
		}},
		{name: "the report of a start that ended", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := running(t)
			retire(s, "1")(t)
			return s.TaskWorkflowRig, submit(s.TaskSettlementFixture, s.attempt, s.binding.BindingID, s.Worker(t, s.binding.Session),
				report.Facts{Summary: "Built", Commit: apitest.TaskWorkflowHead, Body: "{}"})
		}},
		{name: "a check that decides a report", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			f, report := tested(t, check("no", "no_result"))
			report(t)
			return f.TaskWorkflowRig, func(t *testing.T) { f.PublishAt(t, apitest.TaskWorkflowHead, nil, check("yes", "")) }
		}},
		{name: "a settlement that changes no check", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			f, report := tested(t, check("yes", ""))
			if _, err := f.Database.Pool.Exec(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`, f.Issue.Key); err != nil {
				t.Fatal(err)
			}
			report(t)
			return f.TaskWorkflowRig, func(t *testing.T) {
				var owed *string
				if err := f.Database.Pool.QueryRow(t.Context(), `select basis_owed::text from check_state_serials where issue_key = $1`, f.Issue.Key).Scan(&owed); err != nil {
					t.Fatal(err)
				}
				f.PublishAt(t, apitest.TaskWorkflowHead, owed, check("yes", ""))
			}
		}},
		{name: "an import", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			rig, run := testserver.NewTaskWorkflowRig(t), uuid.NewString()
			return rig, send(rig, http.MethodPut, "/workflow/import", map[string]any{
				"import_id": uuid.NewString(),
				"plan":      map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1, "tasks": []map[string]any{work}},
				"attempts": []map[string]any{{"id": run, "task": "work", "team_run": uuid.NewString(), "current": true,
					"launches": []map[string]any{{"number": 1, "session": "session-of-the-run", "binding_id": uuid.NewString(), "agent_key": "implementer",
						"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + rig.Issue.Key}}}}},
			})
		}},
		{name: "the continuation of an import", arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			rig := testserver.NewTaskWorkflowRig(t)
			continuation := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, "session-of-the-run").Token, testserver.TesterRunning)
			return rig, send(rig, http.MethodPut, "/workflow/import/continuation", continuation.Body(continuation.Attempt))
		}},
		{name: "a plan that leaves out the task of an imported run without a start", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s := recorded(t)
			return s.TaskWorkflowRig, plan(s.TaskWorkflowRig, 2, []map[string]any{{"id": "other", "role": "implementer"}}, "work")
		}},
		{name: "a plan that takes the cancelled task of an imported run back", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s, other := imported(t), map[string]any{"id": "other", "role": "implementer"}
			plan(s.TaskWorkflowRig, 2, []map[string]any{other}, "work")(t)
			execution(s)(t)
			return s.TaskWorkflowRig, plan(s.TaskWorkflowRig, 3, []map[string]any{other, work})
		}},
		{name: "a plan that takes a cancelled task back", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			s, other := running(t), map[string]any{"id": "other", "role": "implementer"}
			plan(s.TaskWorkflowRig, 2, []map[string]any{other}, "work")(t)
			execution(s)(t)
			return s.TaskWorkflowRig, plan(s.TaskWorkflowRig, 3, []map[string]any{other, work})
		}},
		{name: "a plan that ends the wait of a failure round", tells: 1, arrange: func(t *testing.T) (testserver.TaskWorkflowRig, func(*testing.T)) {
			tasks := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("failing"), apitest.ReviewOfJoin("owed")}
			f := testserver.NewTaskSettlementFixture(t, tasks...)
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			failing, owed := f.Take(t, "failing", f.Team), f.Take(t, "owed", f.Team)
			f.ConfirmAt(t, owed, f.Worker(t, "session-owed"), apitest.TaskWorkflowHead)
			reviewer := f.Worker(t, "session-failing")
			f.ReportReview(t, failing, f.ConfirmAt(t, failing, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
			testserver.CloseReportedTask(t, f, "join", join)
			return f.TaskWorkflowRig, plan(f.TaskWorkflowRig, 2, tasks[:2], "owed")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, write := row.arrange(t)
			before := keptRunAnswersOf(t, rig)
			tally, end := apitest.TallyEvents(t, api.ServerDepsForTest(rig.Served).Events, rig.Database)
			defer end()
			write(t)
			after := keptRunAnswersOf(t, rig)
			for answer, moved := range map[string]bool{
				"the merge bot's revision of the issue": after.mergeBot != before.mergeBot,
				"the revision of the issue's live view": after.live > before.live,
				"the time of the issue's last change":   after.updated.After(before.updated),
				"the number of the issue's events":      after.events > before.events,
			} {
				if moved == row.silent {
					t.Errorf("%s moved: %t, want %t", answer, moved, !row.silent)
				}
			}
			if row.tells != 0 {
				_, stored := tally.AwaitCounted(t, row.name)
				if got := stored[report.TaskChangedEvent]; got != row.tells {
					t.Errorf("the write appended %d %s events, want %d", got, report.TaskChangedEvent, row.tells)
				}
				tally.Require(t, row.name, stored)
			}
			if after.page != before.page {
				rows, err := rig.Database.Pool.Query(t.Context(), `select type from events where issue_key = $1 and seq > $2`, rig.Issue.Key, before.events)
				if err != nil {
					t.Fatal(err)
				}
				types, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(types, workflowstore.TellsOfRun) {
					t.Errorf("the write changed the runs on the page from %s to %s, and none of its events tells of a run: %v", before.page, after.page, types)
				}
			}
			write(t)
			again := keptRunAnswersOf(t, rig)
			if row.updates {
				after, again = keptRunAnswers{live: after.live}, keptRunAnswers{live: again.live}
			}
			if again != after {
				t.Errorf("the same write again moved what Dispatch keeps from %+v to %+v", after, again)
			}
		})
	}
}
