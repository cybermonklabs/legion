//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
	Role    string `json:"role"`
	Session string `json:"session_id"`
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

// writeTimelineEndedRuns records 200 ended implement runs of issue, the k-th by session worker-k from
// start plus k minutes to start plus k+1 minutes.
func writeTimelineEndedRuns(t *testing.T, tour *testserver.RouteTour, issue string, start time.Time) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "record 200 ended runs of "+issue, `
		with recorded as (
			insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
			select 'step', gen_random_uuid()::text, 'step', 'live', 'project', jsonb_build_object(
				'issue', $1::text, 'generation', 1, 'task', 'work', 'kind', 'step', 'step', 1, 'role', 'implementer',
				'session', 'worker-' || k, 'started_at', $2::timestamptz + k * interval '1 minute',
				'ended_at', $2::timestamptz + (k + 1) * interval '1 minute', 'result', 'passed'),
				$2::timestamptz, jsonb_build_object('kind', 'session', 'id', 'legion-daemon'), 0
			from generate_series(1, 200) k returning kind, id, made_at, made_by)
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select kind, id, 'part_of', 'issue', $1::text, made_at, made_by, 0 from recorded`, issue, start)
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
	writeTimelineEndedRuns(t, tour, started, start)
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
	timelineRun(t, tour, apitest.TourIssue{Key: started}, "work", "currently-working", start.Add(300*time.Minute), nil)
	runs, omitted := row("201 runs")
	if len(runs) != 200 || omitted != "1" || !held(runs, "currently-working") || held(runs, "worker-1") {
		t.Errorf("the started child shows %d runs and omitted_runs %s, the open run among them %t and the oldest %t; want 200, 1, the open run and not the oldest",
			len(runs), omitted, held(runs, "currently-working"), held(runs, "worker-1"))
	}
}

func TestIssueTimelineFoldedChildKeepsItsNewestRunsAndCountsTheRest(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	_, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-10 * time.Hour)
	writeTimelineEndedRuns(t, tour, finished, start)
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
