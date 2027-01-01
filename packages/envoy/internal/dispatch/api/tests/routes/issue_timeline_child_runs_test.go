//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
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
		Key   string          `json:"key"`
		Spans json.RawMessage `json:"spans"`
		Runs  json.RawMessage `json:"runs"`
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
		if string(child.Runs) != "null" || string(child.Spans) == "null" {
			t.Errorf("faulted: %s has runs %s and status spans %s, want null runs and the status spans still read", child.Key, child.Runs, child.Spans)
		}
	}
}
