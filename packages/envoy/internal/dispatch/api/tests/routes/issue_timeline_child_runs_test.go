//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type timelineChildRunsAnswer struct {
	Tasks []struct {
		Key  string `json:"key"`
		Runs []struct {
			Session string `json:"session_id"`
		} `json:"runs"`
	} `json:"tasks"`
	ChildIssues []struct {
		Key         string          `json:"key"`
		Spans       json.RawMessage `json:"spans"`
		Runs        json.RawMessage `json:"runs"`
		OmittedRuns json.RawMessage `json:"omitted_runs"`
	} `json:"child_issues"`
	FoldedAgentSpans json.RawMessage `json:"folded_agent_spans"`
	Omitted          int             `json:"omitted_folded_agent_spans"`
	SignsIncomplete  bool            `json:"signs_incomplete"`
}

type timelineChildTestRun struct {
	Role    string     `json:"role"`
	Session string     `json:"session_id"`
	Ended   *time.Time `json:"ended_at"`
}

func timelineChildRunRow(t *testing.T, answer timelineChildRunsAnswer, key string) json.RawMessage {
	t.Helper()
	for _, child := range answer.ChildIssues {
		if child.Key == key {
			return child.Runs
		}
	}
	t.Fatalf("the timeline has no row of %s: %+v", key, answer.ChildIssues)
	return nil
}

func writeTimelineChildren(t *testing.T, tour *testserver.RouteTour, root apitest.TourIssue) (started, finished string) {
	t.Helper()
	project := tour.ProjectOf(t, root)
	started = apitest.CreateIssue(t, tour.Handler, map[string]string{"project": project, "parent": root.Key, "title": "Started child"}, "alice").Key
	finished = apitest.CreateIssue(t, tour.Handler, map[string]string{"project": project, "parent": root.Key, "title": "Finished child"}, "alice").Key
	apitest.SeedExec(t, tour.Database, "start one child and finish the other", `
		update issues set status = case when key = $1 then 'in_progress' else 'done' end,
		                  closed_at = case when key = $2 then now() end
		where key in ($1, $2)`, started, finished)
	return started, finished
}

func writeTimelineReportedRun(t *testing.T, tour *testserver.RouteTour, issue, session string, at time.Time, report string) string {
	t.Helper()
	id := timelineRun(t, tour, apitest.TourIssue{Key: issue}, "work", session, at, nil)
	tour.WriteStep(t, apitest.TourIssue{Key: issue}, id, map[string]any{"result": "passed", "ended_at": at.Add(10 * time.Minute), "report": report})
	return id
}

func TestIssueTimelineRunsAndFoldedSpansLeaveOutAPrivateAgentsRunAndGiveNoReport(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root, other := tour.Issue(t), tour.Issue(t)
	privateProject := tour.ProjectOf(t, other)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, privateProject)
	started, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	shown, hidden := uuid.NewString(), uuid.NewString()
	for _, issue := range []string{root.Key, started, finished} {
		writeTimelineReportedRun(t, tour, issue, "public-"+issue, start, shown)
		id := writeTimelineReportedRun(t, tour, issue, "private-"+issue, start.Add(20*time.Minute), hidden)
		apitest.SeedExec(t, tour.Database, "a private project's agent wrote the run", `
			update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $2::text)
			where kind = 'step' and id = $1`, id, privateProject, "private-"+issue)
	}

	check := func(reader string, sees bool) {
		t.Helper()
		response := apitest.WantStatus(t, "read the timeline as "+reader, tour.Serve(timelineRequest(t, root.Key, reader)), http.StatusOK)
		body := response.Body.String()
		answer := timelineOf[timelineChildRunsAnswer](t, response)
		want := 1
		if sees {
			want = 2
		}
		var rootRuns int
		for _, task := range answer.Tasks {
			if task.Key != "work" {
				continue
			}
			rootRuns += len(task.Runs)
		}
		var startedRuns []timelineChildTestRun
		if err := json.Unmarshal(timelineChildRunRow(t, answer, started), &startedRuns); err != nil || startedRuns == nil {
			t.Fatalf("%s: the started child's runs are %s (%v), want a list", reader, timelineChildRunRow(t, answer, started), err)
		}
		for _, run := range startedRuns {
			if run.Role != "implement" {
				t.Errorf("%s: the started child's run %+v, want an implement run", reader, run)
			}
		}
		var spans []struct {
			Role string     `json:"role"`
			From time.Time  `json:"from"`
			To   *time.Time `json:"to"`
		}
		if err := json.Unmarshal(answer.FoldedAgentSpans, &spans); err != nil || spans == nil {
			t.Fatalf("%s: folded_agent_spans = %s (%v), want a list", reader, answer.FoldedAgentSpans, err)
		}
		if rootRuns != want || len(startedRuns) != want || len(spans) != want || answer.Omitted != 0 || answer.SignsIncomplete {
			t.Errorf("%s: %d runs of the issue, %d of the started child and %d folded spans (%d omitted, signs_incomplete %t); want %d of each, none omitted and complete",
				reader, rootRuns, len(startedRuns), len(spans), answer.Omitted, answer.SignsIncomplete, want)
		}
		if got := string(timelineChildRunRow(t, answer, finished)); got != "null" {
			t.Errorf("%s: the finished child's runs are %s, want null: its runs come only as spans", reader, got)
		}
		for _, secret := range []string{"private-" + root.Key, "private-" + started, "private-" + finished} {
			if strings.Contains(body, secret) != (sees && secret != "private-"+finished) {
				t.Errorf("%s: the answer holds %q: %t, want %t", reader, secret, strings.Contains(body, secret), sees && secret != "private-"+finished)
			}
		}
		for _, id := range []string{shown, hidden} {
			if strings.Contains(body, id) {
				t.Errorf("%s: the answer holds the handoff id %s that a run reported, want no run's report", reader, id)
			}
		}
	}
	check("alice", true)
	check("bob", false)
}

func TestIssueTimelineChildRunsNotReadInTheBudgetAreNullAndMarked(t *testing.T) {
	t.Parallel()
	fault := &apitest.FailingStatement{Marker: "ranked_groups", Passes: 1}
	tour := testserver.NewRouteTourTracing(t, fault)
	root := tour.Issue(t)
	started, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	writeTimelineReportedRun(t, tour, started, "worker-started", start, uuid.NewString())
	writeTimelineReportedRun(t, tour, finished, "worker-finished", start, uuid.NewString())

	read := func() timelineChildRunsAnswer {
		t.Helper()
		return timelineOf[timelineChildRunsAnswer](t, apitest.WantStatus(t, "read the timeline", tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
	}
	control := read()
	if runs := string(timelineChildRunRow(t, control, started)); fault.Failed.Load() != 0 || !strings.Contains(runs, "worker-started") ||
		string(control.FoldedAgentSpans) == "null" || control.SignsIncomplete {
		t.Fatalf("control: started runs %s, folded spans %s, signs_incomplete %t, %d failed reads; want the runs, one span and a complete answer",
			runs, control.FoldedAgentSpans, control.SignsIncomplete, fault.Failed.Load())
	}
	faulted := read()
	if fault.Failed.Load() != 1 {
		t.Fatalf("the children's run read failed %d times, want once", fault.Failed.Load())
	}
	if len(faulted.ChildIssues) != 2 || string(faulted.FoldedAgentSpans) != "null" || !faulted.SignsIncomplete {
		t.Errorf("faulted: %d child rows, folded spans %s, signs_incomplete %t; want both rows, null spans and true",
			len(faulted.ChildIssues), faulted.FoldedAgentSpans, faulted.SignsIncomplete)
	}
	for _, child := range faulted.ChildIssues {
		if string(child.Runs) != "null" || string(child.OmittedRuns) != "null" || string(child.Spans) == "null" {
			t.Errorf("faulted: %s has runs %s, omitted_runs %s and status spans %s, want null runs and counts and the status spans still read",
				child.Key, child.Runs, child.OmittedRuns, child.Spans)
		}
	}
}

// TestIssueTimelineEndsARunThatAnImportCarriedOn: the issue's own timeline and its parent's give
// such a run the end that /steps gives it, also where the parent shows the child's newest runs alone.
func TestIssueTimelineEndsARunThatAnImportCarriedOn(t *testing.T) {
	t.Parallel()
	const session = "session-0123456789abcdef"
	rig := testserver.NewTaskWorkflowRig(t)
	parent := apitest.CreateIssue(t, rig.Handler, map[string]string{"project": rig.ProjectOf(t, rig.Issue), "title": "The parent"}, "alice").Key
	apitest.WantStatus(t, "give the issue a parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue.Key,
		map[string]string{"parent": parent}, "alice"), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "start the issue", `update issues set status = 'in_progress' where key = $1`, rig.Issue.Key)
	continued := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, session).Token, testserver.TesterWithEmptyPlan)
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, continued.Body(continued.Attempt)),
		continued.Import, continued.Plan, 2)
	run := continued.Attempt["id"].(string)
	type end struct {
		Role    string     `json:"role"`
		EndedAt *time.Time `json:"ended_at"`
		Result  *string    `json:"result"`
	}
	inTimelines := func() map[string]end {
		t.Helper()
		ends, answers := map[string]end{}, map[string]string{}
		keep := func(where string, runs []end) {
			for _, held := range runs {
				if held.Role == "test" {
					ends[where] = held
				}
			}
		}
		for where, key := range map[string]string{"the issue's own timeline": rig.Issue.Key, "its parent's timeline": parent} {
			response := apitest.WantStatus(t, "read "+where, rig.Serve(timelineRequest(t, key, "alice")), http.StatusOK)
			answers[where] = response.Body.String()
			answer := timelineOf[struct {
				Tasks []struct {
					Runs []end `json:"runs"`
				} `json:"tasks"`
				ChildIssues []struct {
					Runs []end `json:"runs"`
				} `json:"child_issues"`
			}](t, response)
			for _, task := range answer.Tasks {
				keep(where, task.Runs)
			}
			for _, child := range answer.ChildIssues {
				keep(where, child.Runs)
			}
		}
		if len(ends) != 2 {
			t.Fatalf("the run stands in %v, want it in both timelines: %v", ends, answers)
		}
		return ends
	}
	for where, got := range inTimelines() {
		if got.EndedAt != nil || got.Result != nil {
			t.Errorf("%s: the run has the end %v and the result %v while it runs, want neither", where, got.EndedAt, got.Result)
		}
	}
	over := apitest.DatabaseClock(t, rig.Database)
	apitest.WantStatus(t, "end its launch", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1/execution", rig.Daemon, report.LaunchExecution{
		TeamRun: continued.Attempt["team_run"].(string), EndedAt: &over, BindingID: continued.Attempt["launches"].([]map[string]any)[0]["binding_id"].(string)}), http.StatusOK)
	apitest.WantStatus(t, "retire its launch", rig.Call(t, http.MethodDelete, "/runs/"+run+"/launches/1", rig.Daemon, nil), http.StatusOK)
	steps := apitest.DecodeBody[struct {
		Items []model.StepRecord `json:"items"`
	}](t, apitest.WantStatus(t, "read its steps", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue.Key+"/steps", nil, "alice"), http.StatusOK)).Items
	at := slices.IndexFunc(steps, func(step model.StepRecord) bool { return step.ID == run })
	if at < 0 || steps[at].EndedAt == nil || steps[at].Result != "stopped" {
		t.Fatalf("the steps are %+v, want the run %s stopped, with its end", steps, run)
	}
	stopped := func(runs int) {
		t.Helper()
		for where, got := range inTimelines() {
			if got.EndedAt == nil || !got.EndedAt.Equal(*steps[at].EndedAt) || got.Result == nil || *got.Result != "stopped" {
				t.Errorf("%s, with %d runs: the run has the end %v and the result %v, want the end %v and stopped, as in its steps", where, runs, got.EndedAt, got.Result, steps[at].EndedAt)
			}
		}
	}
	stopped(1)
	writeTimelineEndedRuns(t, rig.Database, rig.Issue.Key, steps[at].StartedAt.Add(-24*time.Hour), 200)
	stopped(201)
}

// writeTimelineEndedRuns records count ended implement runs of issue, the k-th by session worker-k
// from start plus k minutes to start plus k+1 minutes.
func writeTimelineEndedRuns(t *testing.T, database *store.Store, issue string, start time.Time, count int) {
	t.Helper()
	apitest.SeedExec(t, database, fmt.Sprintf("record %d ended runs of %s", count, issue), `
		with recorded as (
			insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
			select 'step', gen_random_uuid()::text, 'step', 'live', 'project', jsonb_build_object(
				'issue', $1::text, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', 1, 'role', 'implementer',
				'session', 'worker-' || k, 'started_at', $2::timestamptz + k * interval '1 minute',
				'ended_at', $2::timestamptz + (k + 1) * interval '1 minute', 'result', 'passed'),
				$2::timestamptz, jsonb_build_object('kind', 'session', 'id', 'legion-daemon'), 0
			from generate_series(1, $3::int) k returning kind, id, made_at, made_by)
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select kind, id, 'part_of', 'issue', $1::text, made_at, made_by, 0 from recorded`, issue, start, count)
}

func timelineChildOmittedRuns(t *testing.T, answer timelineChildRunsAnswer, key string) string {
	t.Helper()
	for _, child := range answer.ChildIssues {
		if child.Key == key {
			return string(child.OmittedRuns)
		}
	}
	t.Fatalf("the timeline has no row of %s", key)
	return ""
}

func TestIssueTimelineStartedChildKeepsItsNewestRunsAndCountsTheRest(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	started, _ := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-10 * time.Hour)
	writeTimelineEndedRuns(t, tour.Database, started, start, 200)
	row := func(stage string) ([]timelineChildTestRun, string) {
		t.Helper()
		answer := timelineOf[timelineChildRunsAnswer](t, apitest.WantStatus(t, stage, tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
		var runs []timelineChildTestRun
		if err := json.Unmarshal(timelineChildRunRow(t, answer, started), &runs); err != nil {
			t.Fatalf("%s: decode the runs of %s: %v", stage, started, err)
		}
		return runs, timelineChildOmittedRuns(t, answer, started)
	}
	held := func(runs []timelineChildTestRun, session string) bool {
		return slices.ContainsFunc(runs, func(run timelineChildTestRun) bool { return run.Session == session })
	}
	if runs, omitted := row("200 runs"); len(runs) != 200 || omitted != "0" || !held(runs, "worker-1") {
		t.Fatalf("control: the started child shows %d runs, worker-1's among them %t, and omitted_runs %s; want 200 with worker-1's and 0",
			len(runs), held(runs, "worker-1"), omitted)
	}
	working := timelineRun(t, tour, apitest.TourIssue{Key: started}, "work", "currently-working", start.Add(300*time.Minute), nil)
	runs, omitted := row("201 runs")
	if len(runs) != 200 || omitted != "1" || !held(runs, "currently-working") || held(runs, "worker-1") {
		t.Errorf("the started child shows %d runs and omitted_runs %s, the open run among them %t and the oldest %t; want 200, 1, the open run and not the oldest",
			len(runs), omitted, held(runs, "currently-working"), held(runs, "worker-1"))
	}

	ended := start.Add(310 * time.Minute)
	seedTimelineAttempt(t, tour, started, working, "work", "currently-working", start.Add(300*time.Minute), ended)
	runs, omitted = row("the newest run ended by its attempt")
	newest := slices.IndexFunc(runs, func(run timelineChildTestRun) bool { return run.Session == "currently-working" })
	if len(runs) != 200 || omitted != "1" || newest < 0 || runs[newest].Ended == nil || !runs[newest].Ended.Equal(ended) {
		t.Errorf("the started child shows %d runs, omitted_runs %s and the newest run at %d of %+v; want 200, 1 and that run ended at %v", len(runs), omitted, newest, runs[max(newest, 0)], ended)
	}

	unstarted := timelineRun(t, tour, apitest.TourIssue{Key: started}, "later", "started-by-its-attempt", start, map[string]any{"started_at": nil})
	seedTimelineAttempt(t, tour, started, unstarted, "later", "started-by-its-attempt", start.Add(305*time.Minute), ended)
	if runs, omitted = row("a run whose attempt alone has its start"); len(runs) != 200 || omitted != "2" || !held(runs, "started-by-its-attempt") || held(runs, "worker-2") {
		t.Errorf("the started child shows %d runs and omitted_runs %s, the run that its attempt starts among them %t and the second oldest %t; want 200, 2, that run and not the second oldest",
			len(runs), omitted, held(runs, "started-by-its-attempt"), held(runs, "worker-2"))
	}

	seedTimelineAttempt(t, tour, started, uuid.NewString(), "apart", "an-attempt-alone", start.Add(250*time.Minute), ended)
	if runs, omitted = row("and an attempt alone beside it"); len(runs) != 200 || omitted != "3" || !held(runs, "started-by-its-attempt") || !held(runs, "an-attempt-alone") || held(runs, "worker-3") {
		t.Errorf("the started child shows %d runs and omitted_runs %s, the run that its attempt starts among them %t, the attempt alone %t and the third oldest %t; want 200, 3, both and not the third oldest",
			len(runs), omitted, held(runs, "started-by-its-attempt"), held(runs, "an-attempt-alone"), held(runs, "worker-3"))
	}
}

func TestIssueTimelineFoldedChildKeepsItsNewestRunsAndCountsTheRest(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	_, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-10 * time.Hour)
	writeTimelineEndedRuns(t, tour.Database, finished, start, 200)
	read := func(stage string) ([]time.Time, int, string) {
		t.Helper()
		answer := timelineOf[timelineChildRunsAnswer](t, apitest.WantStatus(t, stage, tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
		var spans []struct {
			From time.Time `json:"from"`
		}
		if err := json.Unmarshal(answer.FoldedAgentSpans, &spans); err != nil {
			t.Fatalf("%s: decode folded_agent_spans %s: %v", stage, answer.FoldedAgentSpans, err)
		}
		froms := make([]time.Time, len(spans))
		for i, span := range spans {
			froms[i] = span.From
		}
		return froms, answer.Omitted, timelineChildOmittedRuns(t, answer, finished)
	}
	oldest, newest := start.Add(time.Minute), start.Add(300*time.Minute)
	held := func(froms []time.Time, at time.Time) bool {
		return slices.ContainsFunc(froms, func(from time.Time) bool { return from.Equal(at) })
	}
	if froms, spans, runs := read("200 runs"); len(froms) != 200 || spans != 0 || runs != "0" || !held(froms, oldest) {
		t.Fatalf("control: %d folded spans, the oldest run's among them %t, omitted_folded_agent_spans %d and omitted_runs %s; want 200 with the oldest, 0 and 0",
			len(froms), held(froms, oldest), spans, runs)
	}
	writeTimelineReportedRun(t, tour, finished, "newest-worker", newest, uuid.NewString())
	froms, spans, runs := read("201 runs")
	if len(froms) != 200 || spans != 1 || runs != "1" || !held(froms, newest) || held(froms, oldest) {
		t.Errorf("%d folded spans, the newest run's among them %t and the oldest's %t, omitted_folded_agent_spans %d and omitted_runs %s; want 200 with the newest and not the oldest, 1 and 1",
			len(froms), held(froms, newest), held(froms, oldest), spans, runs)
	}
}

type timelineRunReadKey struct{}

// timelineRunReads counts the rows that the children's first and newest run reads return, and
// fails the next newest read once failNewest is set.
type timelineRunReads struct {
	failNewest atomic.Bool
	failed     atomic.Int32
	mu         sync.Mutex
	rows       map[string]int64
}

func (reads *timelineRunReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	var read string
	switch {
	case strings.Contains(data.SQL, "ranked_groups"):
		read = "first"
	case strings.Contains(data.SQL, "numbered as materialized"):
		read = "newest"
	default:
		return ctx
	}
	ctx = context.WithValue(ctx, timelineRunReadKey{}, read)
	if read == "newest" && reads.failNewest.Swap(false) {
		reads.failed.Add(1)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return cancelled
	}
	return ctx
}

func (reads *timelineRunReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if read, ok := ctx.Value(timelineRunReadKey{}).(string); ok {
		reads.mu.Lock()
		reads.rows[read] += data.CommandTag.RowsAffected()
		reads.mu.Unlock()
	}
}

func (reads *timelineRunReads) take() map[string]int64 {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	rows := reads.rows
	reads.rows = map[string]int64{}
	return rows
}

func TestIssueTimelineReadsTheNewestRunsOfALargeChildWithoutItsHistoryOrItsSibling(t *testing.T) {
	t.Parallel()
	// The rows bound, not the time, tells the whole history from the newest: at 60,000 runs the
	// newest read alone can take most of the one-second budget on a busy machine.
	const count = 20000
	reads := &timelineRunReads{rows: map[string]int64{}}
	tour := testserver.NewRouteTourTracing(t, reads)
	root := tour.Issue(t)
	large, small := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-60 * 24 * time.Hour)
	writeTimelineEndedRuns(t, tour.Database, large, start, count)
	smallAt := start.Add(time.Minute)
	writeTimelineReportedRun(t, tour, small, "small-child-worker", smallAt, uuid.NewString())
	type run struct {
		Session string `json:"session_id"`
		Attempt int    `json:"attempt"`
	}
	read := func(stage string) (timelineChildRunsAnswer, []run, map[string]int64) {
		t.Helper()
		reads.take()
		began := time.Now()
		response := tour.Serve(timelineRequest(t, root.Key, "alice"))
		elapsed := time.Since(began)
		rows := reads.take()
		t.Logf("%s: %d runs, the request took %s, the first run read returned %d rows and the newest %d", stage, count, elapsed, rows["first"], rows["newest"])
		answer := timelineOf[timelineChildRunsAnswer](t, apitest.WantStatus(t, stage, response, http.StatusOK))
		var runs []run
		if err := json.Unmarshal(timelineChildRunRow(t, answer, large), &runs); err != nil {
			t.Fatalf("%s: decode the runs of the large child %s: %v", stage, timelineChildRunRow(t, answer, large), err)
		}
		return answer, runs, rows
	}
	attemptOf := func(runs []run, session string) int {
		if i := slices.IndexFunc(runs, func(r run) bool { return r.Session == session }); i >= 0 {
			return runs[i].Attempt
		}
		return 0
	}
	showsSmall := func(answer timelineChildRunsAnswer) bool {
		var spans []struct {
			From time.Time `json:"from"`
		}
		_ = json.Unmarshal(answer.FoldedAgentSpans, &spans)
		return slices.ContainsFunc(spans, func(span struct {
			From time.Time `json:"from"`
		}) bool {
			return span.From.Equal(smallAt)
		})
	}

	answer, runs, rows := read("newest read")
	if rows["first"]+rows["newest"] > 2*200+1 {
		t.Errorf("the run reads returned %d rows, want at most the first 200 of each child and the newest 200 of the large one", rows["first"]+rows["newest"])
	}
	if answer.SignsIncomplete || len(runs) != 200 || attemptOf(runs, fmt.Sprint("worker-", count)) != count ||
		attemptOf(runs, fmt.Sprint("worker-", count-200)) != 0 || timelineChildOmittedRuns(t, answer, large) != fmt.Sprint(count-200) || !showsSmall(answer) {
		t.Errorf("signs_incomplete %t, %d runs of the large child, the newest at attempt %d and the 201st newest held %t, omitted_runs %s, the sibling's span %t; "+
			"want complete, the newest 200 with the newest at attempt %d, omitted_runs %d and the sibling's span",
			answer.SignsIncomplete, len(runs), attemptOf(runs, fmt.Sprint("worker-", count)), attemptOf(runs, fmt.Sprint("worker-", count-200)) != 0,
			timelineChildOmittedRuns(t, answer, large), showsSmall(answer), count, count-200)
	}

	reads.failNewest.Store(true)
	faulted, runs, _ := read("newest read failed")
	if reads.failed.Load() != 1 {
		t.Fatalf("the newest run read failed %d times, want once", reads.failed.Load())
	}
	if !faulted.SignsIncomplete || len(runs) != 200 || attemptOf(runs, "worker-1") != 1 || attemptOf(runs, fmt.Sprint("worker-", count)) != 0 ||
		timelineChildOmittedRuns(t, faulted, large) != fmt.Sprint(count-200) || timelineChildOmittedRuns(t, faulted, small) != "0" || !showsSmall(faulted) {
		t.Errorf("faulted: signs_incomplete %t, %d runs of the large child, the first held %t and the newest %t, omitted_runs %s and the sibling's %s, the sibling's span %t; "+
			"want incomplete, the first 200 in plan order, omitted_runs %d and 0 and the sibling's span",
			faulted.SignsIncomplete, len(runs), attemptOf(runs, "worker-1") != 0, attemptOf(runs, fmt.Sprint("worker-", count)) != 0,
			timelineChildOmittedRuns(t, faulted, large), timelineChildOmittedRuns(t, faulted, small), showsSmall(faulted), count-200)
	}
}
