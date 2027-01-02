//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type signTimelineTask struct {
	timelineTestTask
	Large *struct {
		Repo   string  `json:"repo"`
		Number int     `json:"number"`
		Ratio  float64 `json:"ratio"`
	} `json:"large_pull_request"`
	Slow     *float64 `json:"slow_first_run_hours"`
	SentBack *int     `json:"sent_back"`
}

type signTimelineAnswer struct {
	Tasks       []signTimelineTask   `json:"tasks"`
	Outputs     []timelineTestOutput `json:"outputs"`
	ChildIssues []struct {
		timelineChildRosterRow
		Runs json.RawMessage `json:"runs"`
	} `json:"child_issues"`
	EstimateRatio   *timelineEstimateTestRatio `json:"estimate_ratio"`
	SignsIncomplete bool                       `json:"signs_incomplete"`
}

func signTimeline(t *testing.T, tour *testserver.RouteTour, issue, reader string) signTimelineAnswer {
	t.Helper()
	return timelineOf[signTimelineAnswer](t, apitest.WantStatus(t, "read the issue timeline", tour.Serve(timelineRequest(t, issue, reader)), http.StatusOK))
}

func signTimelineTaskByKey(t *testing.T, answer signTimelineAnswer, key string) signTimelineTask {
	t.Helper()
	for _, task := range answer.Tasks {
		if task.Key == key {
			return task
		}
	}
	t.Fatalf("timeline has no task %q: %+v", key, answer.Tasks)
	return signTimelineTask{}
}

func TestIssueTimelineCountsOnlyTheWorkNamedByFailedReview(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "joiner", "merges": true},
		map[string]any{"id": "right", "role": "joiner", "merges": true},
		map[string]any{"id": "review", "role": "security-reviewer", "type": "review", "attests": []string{"left", "right"}},
	)
	for _, task := range []string{"left", "right"} {
		work := f.Take(t, task, f.Team)
		worker := f.Worker(t, "timeline-"+task)
		binding := f.ConfirmAt(t, work, worker, apitest.TaskWorkflowHead)
		f.ReportFor(t, work, binding, worker, report.Facts{
			Summary: "Joined " + task, Verdict: "pass", Commit: apitest.TaskWorkflowHead,
		})
	}
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "timeline-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	f.ReportFor(t, review, binding, reviewer, report.Facts{
		Summary: "Only the left side failed", Verdict: "fail", FailedTasks: []string{"left"}, Commit: apitest.TaskWorkflowHead,
	})
	answer := signTimeline(t, f.RouteTour, f.Issue.Key, "alice")
	for _, want := range []struct {
		key      string
		sentBack int
	}{{"left", 1}, {"right", 0}, {"review", 0}} {
		task := signTimelineTaskByKey(t, answer, want.key)
		if task.SentBack == nil || *task.SentBack != want.sentBack {
			t.Errorf("task %s sent_back = %v, want %d", want.key, task.SentBack, want.sentBack)
		}
		if want.key == "review" && (len(task.Runs) != 1 || task.Runs[0].Role != "review" || string(task.Runs[0].Result) != `"failed"`) {
			t.Errorf("review row must keep the failed review run: %+v", task.Runs)
		}
	}
}

func TestIssueTimelineShowsTheLargestPullSign(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	const repo = "example/widgets"
	for _, number := range []int{7, 8} {
		apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: number, State: "open", Issue: issue.Key})
		timelineRun(t, tour, issue, "work", fmt.Sprintf("pull-worker-%d", number), apitest.DatabaseClock(t, tour.Database), map[string]any{"repo": repo, "pull_request": number})
	}
	seedTimelinePullSizes(t, tour, issue.Key)
	apitest.SeedExec(t, tour.Database, "make pull request 8 larger", `update pull_request_heads
		set file_counts = '{75,25,102}' where repo = $1 and number = 8`, repo)
	answer := signTimeline(t, tour, issue.Key, "alice")
	if large := answer.Tasks[1].Large; large == nil || large.Repo != repo || large.Number != 8 || large.Ratio < 3.999 || large.Ratio > 4.001 {
		t.Fatalf("large pull sign = %+v, want %s#8 at four times the median", large, repo)
	}
}

func seedTimelinePullSizes(t *testing.T, tour *testserver.RouteTour, issue string) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "store open pull request sizes",
		`update pull_request_heads set file_counts = '{75,25,51}', file_counts_head_sha = head_sha,
			file_counts_base_ref = base_ref where issue_key = $1`, issue)
	apitest.SeedExec(t, tour.Database, "store repository size history", `
		insert into pull_request_heads
			(repo, number, head_sha, base_ref, state, pull_created_at, merged_at, file_counts, file_counts_head_sha, file_counts_base_ref)
		select h.repo, 1000+n, repeat('a',40), 'main', 'merged', now() - interval '7 days',
			now() - interval '7 days' + n * interval '1 hour', array[75,25,n]::bigint[], repeat('a',40), 'main'
		from (select distinct repo from pull_request_heads where issue_key = $1) h cross join generate_series(1,50) n`, issue)
}

func TestIssueTimelineSignQueryCountDoesNotGrow(t *testing.T) {
	t.Parallel()
	trace := &apitest.PoolStatements{}
	tour := testserver.NewRouteTourTracing(t, trace)
	marked := context.WithValue(t.Context(), apitest.CountedRead{}, true)
	var one int
	if err := tour.Database.Pool.QueryRow(marked, "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("run tracing control: %d, %v", one, err)
	}
	if !slices.ContainsFunc(trace.Since(0), func(stmt apitest.DrivenStatement) bool { return stmt.Marked && stmt.Sql == "select 1" }) {
		t.Fatal("tracer did not see a marked database statement")
	}
	measure := func(count int) int {
		t.Helper()
		issue := tour.Issue(t)
		start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
		var plan strings.Builder
		for i := 1; i <= count; i++ {
			fmt.Fprintf(&plan, ":::plan_task{#work-%d steps=\"implementer\"}\nBuild part %d\n:::\n\n", i, i)
		}
		tour.IssueDocument(t, issue.Key, "plan.md", plan.String())
		for i := 1; i <= count; i++ {
			repo := fmt.Sprintf("example/widget-%d-%d", count, i)
			task, session := fmt.Sprintf("work-%d", i), fmt.Sprintf("worker-%d", i)
			apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: i, State: "open", Issue: issue.Key})
			timelineRun(t, tour, issue, task, session, start, map[string]any{"repo": repo, "pull_request": i, "role": "builder", "type": "implementation"})
			artifact := tour.IssueDocument(t, issue.Key, task+".md", "# Notes\n")
			apitest.SeedExec(t, tour.Database, "attribute fixture document to its run", `update artifact_versions set
				created_at = $2, authors = jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $3::text)) where artifact_id = $1`,
				artifact.ID, start.Add(time.Minute), session)
			checked := start.Add(2 * time.Minute)
			check := timelineRun(t, tour, issue, task, "pull-reviewer", checked, map[string]any{"step": 2, "role": "security-reviewer", "type": "review"})
			tour.WriteStep(t, issue, check, map[string]any{"ended_at": checked, "result": "failed"})
		}
		seedTimelinePullSizes(t, tour, issue.Key)
		testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, issue))
		request := timelineRequest(t, issue.Key, "alice")
		before := trace.Count()
		answer := timelineOf[signTimelineAnswer](t, apitest.WantStatus(t, "read the measured timeline", tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))), http.StatusOK))
		statements := slices.DeleteFunc(trace.Since(before), func(stmt apitest.DrivenStatement) bool { return !stmt.Marked })
		if !slices.ContainsFunc(statements, func(stmt apitest.DrivenStatement) bool {
			return strings.Contains(stmt.Sql, "from wanted join pull_request_heads")
		}) {
			t.Fatal("the measured request skipped the pull request visibility query")
		}
		if len(answer.Tasks) != count {
			t.Fatalf("wanted %d tasks, got %d", count, len(answer.Tasks))
		}
		var pulls int
		for i, task := range answer.Tasks {
			key, session := fmt.Sprintf("work-%d", i+1), fmt.Sprintf("worker-%d", i+1)
			if task.Key != key || len(task.Runs) != 2 || task.Runs[0].Session != session ||
				task.Runs[0].Role != "implement" || task.Runs[1].Role != "review" || len(task.Outputs) != 2 ||
				task.Outputs[0].Kind != "pull_request" || task.Outputs[0].Number != i+1 ||
				task.Outputs[1].Kind != "document" || task.Outputs[1].Name != key+".md" {
				t.Fatalf("wanted two runs, a pull request, and a document for %s, got %+v", key, task)
			}
			if task.Large != nil && task.Large.Ratio > 1.5 {
				pulls++
			}
			if task.SentBack == nil || *task.SentBack != 1 {
				t.Errorf("task %s sent_back = %v, want 1", task.Key, task.SentBack)
			}
		}
		if pulls != count ||
			!slices.ContainsFunc(statements, func(stmt apitest.DrivenStatement) bool { return strings.Contains(stmt.Sql, "regr_slope") }) ||
			!slices.ContainsFunc(statements, func(stmt apitest.DrivenStatement) bool {
				return strings.Contains(stmt.Sql, "l.ended_at as ended, r.id::text as receipt")
			}) ||
			!slices.ContainsFunc(statements, func(stmt apitest.DrivenStatement) bool {
				return strings.Contains(stmt.Sql, "select attempt::text, input_attempt::text")
			}) {
			t.Fatalf("wanted %d tasks and large pull signs with both model reads and the check lookup traced; got %d tasks, %d signs and %d statements", count, len(answer.Tasks), pulls, len(statements))
		}
		t.Logf("%d tasks with runs, pull requests in distinct repositories, and documents: %d SQL statements", count, len(statements))
		return len(statements)
	}
	if small, large := measure(1), measure(24); !reflect.DeepEqual(small, large) {
		t.Fatalf("query count rose from %d to %d", small, large)
	}
}

func seedTimelineSizeSign(t *testing.T, tour *testserver.RouteTour) string {
	t.Helper()
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	const repo = "example/widgets"
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 7, State: "open", Issue: issue.Key})
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	build := timelineRun(t, tour, issue, "work", "pull-worker", start, map[string]any{"repo": repo, "pull_request": 7})
	tour.WriteStep(t, issue, build, map[string]any{"ended_at": start.Add(time.Minute), "result": "passed"})
	checked := start.Add(2 * time.Minute)
	check := timelineRun(t, tour, issue, "work", "pull-reviewer", checked, map[string]any{"step": 2, "role": "security-reviewer", "type": "review"})
	tour.WriteStep(t, issue, check, map[string]any{"ended_at": checked.Add(time.Minute), "result": "failed"})
	seedTimelinePullSizes(t, tour, issue.Key)
	return issue.Key
}

func TestIssueTimelineKeepsFactsWhenSizeReadFails(t *testing.T) {
	t.Parallel()
	var sizeErr error
	trace := &apitest.SweepQueryTrace{
		Match: func(ctx context.Context, sql string) bool {
			return ctx.Value(apitest.CountedRead{}) == true && strings.Contains(sql, "regr_slope")
		},
		End: func(_ string, data pgx.TraceQueryEndData) {
			sizeErr = data.Err
		},
	}
	tour := testserver.NewRouteTourTracing(t, trace)
	key := seedTimelineSizeSign(t, tour)
	before := signTimelineTaskByKey(t, signTimeline(t, tour, key, "alice"), "work")
	if before.Large == nil {
		t.Fatal("the control must show a large pull request before the SQL error")
	}
	if before.SentBack == nil || *before.SentBack != 1 {
		t.Fatalf("the control must show sent_back = 1 before the SQL error: %+v", before)
	}
	apitest.SeedExec(t, tour.Database, "leave the timeline source intact and fail the optional size SQL",
		`alter table pull_request_heads rename column file_counts to unavailable_file_counts`)
	request := timelineRequest(t, key, "alice")
	response := tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
	if !store.ReadSQLState(sizeErr).Is("42703") {
		t.Fatalf("the size query must fail with undefined_column, got %v (response %d %s)", sizeErr, response.Code, response.Body)
	}
	answer := timelineOf[signTimelineAnswer](t, apitest.WantStatus(t, "timeline after its size read fails", response, http.StatusOK))
	if !answer.SignsIncomplete {
		t.Error("timeline did not mark the failed optional model read as incomplete")
	}
	if len(answer.Tasks) != 2 || answer.Tasks[1].Key != "work" {
		t.Fatalf("timeline lost the work row that was present before the sign error: %+v", answer)
	}
	work := answer.Tasks[1]
	if len(work.Runs) != 2 || len(work.Outputs) == 0 ||
		!reflect.DeepEqual(work.Runs, before.Runs) || !reflect.DeepEqual(work.Outputs, before.Outputs) {
		t.Errorf("timeline changed the work runs or outputs after the size read failed: %+v", work)
	}
	if work.Large != nil || work.Slow != nil {
		t.Errorf("timeline kept optional model signs after the size read failed: %+v", work)
	}
	if work.SentBack == nil {
		t.Fatal("timeline omitted the numeric sent_back after the size read failed")
	}
	if *work.SentBack != 1 {
		t.Errorf("sent_back after the size read failed = %d, want 1", *work.SentBack)
	}
}

func TestIssueTimelineReturnsFactsWithinEarlySignsBudget(t *testing.T) {
	t.Parallel()
	var sizeErr error
	trace := &apitest.SweepQueryTrace{
		Match: func(ctx context.Context, sql string) bool {
			return ctx.Value(apitest.CountedRead{}) == true && strings.Contains(sql, "regr_slope")
		},
		End: func(_ string, data pgx.TraceQueryEndData) {
			sizeErr = data.Err
		},
	}
	tour := testserver.NewRouteTourTracing(t, trace)
	key := seedTimelineSizeSign(t, tour)
	project := tour.ProjectOf(t, apitest.TourIssue{Key: key})
	child := apitest.CreateIssue(t, tour.Handler, map[string]string{
		"project": project, "parent": key, "title": "Child with a status span",
	}, "alice")
	apitest.SeedExec(t, tour.Database, "record a moving child and its creation mark",
		`with active as (
			update issues set status = 'in_progress' where key = $1 returning key
		) update events e set payload = jsonb_set(e.payload, '{status}', '"in_progress"')
		  from active where e.issue_key = active.key and e.type = 'issue.created'`, child.Key)
	tour.IssueDocument(t, child.Key, "plan.md", fmt.Sprintf(timelinePlan, child.Key))
	timelineRun(t, tour, apitest.TourIssue{Key: child.Key}, "work", "child-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), nil)
	past := createTimelineEstimateIssue(t, tour, project)
	began := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, past, began.Add(-time.Hour), 60, 60, 60, 60, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, past, task, "implementer", began, time.Hour)
	}
	closeTimelineEstimateIssue(t, tour, past, began.Add(2*time.Hour))
	control := signTimeline(t, tour, key, "alice")
	before := signTimelineTaskByKey(t, control, "work")
	if control.SignsIncomplete || before.Large == nil || before.SentBack == nil || *before.SentBack != 1 {
		t.Fatalf("control must show complete signs and sent_back = 1: %+v", control)
	}
	requireTimelineEstimate(t, control.EstimateRatio, project, 5, 1, 1, 1)
	if len(control.ChildIssues) != 1 || !strings.Contains(string(control.ChildIssues[0].Spans), `"in_progress"`) ||
		!strings.Contains(string(control.ChildIssues[0].Runs), `"child-worker"`) {
		t.Fatalf("control must show the child's status span and run, got %+v", control.ChildIssues)
	}
	childTask := slices.IndexFunc(control.Tasks, func(task signTimelineTask) bool { return task.IssueKey == child.Key })
	if childTask < 0 {
		t.Fatalf("control has no descendant task from %s", child.Key)
	}
	descendant := control.Tasks[childTask]
	if descendant.Large != nil || descendant.Slow != nil || descendant.SentBack != nil {
		t.Fatalf("descendant task carries own-task signs: %+v", descendant)
	}
	apitest.SeedExec(t, tour.Database, "delay the estimate and child reads and make the signs exceed their remaining time",
		`alter table artifact_versions rename to timeline_estimate_versions;
		 create view artifact_versions as select v.* from timeline_estimate_versions v
		 where (select true from pg_sleep(case when strpos(current_query(), 'with started as materialized') > 0 then 0.25 else 0 end));
		 alter table events rename to timeline_status_events;
		 create view events as select e.* from timeline_status_events e
		 where (select true from pg_sleep(case when strpos(current_query(), '/* timeline child status marks */') > 0 then 0.25 else 0 end));
		 alter table pull_request_heads rename to timeline_model_heads;
		 create view pull_request_heads as select h.* from timeline_model_heads h
		 where (select true from pg_sleep(case when strpos(current_query(), 'regr_slope') > 0 then 0.75 else 0 end))`)
	request := timelineRequest(t, key, "alice")
	start := time.Now()
	response := tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
	elapsed := time.Since(start)
	t.Logf("timeline answered in %s", elapsed)
	if elapsed >= 1500*time.Millisecond {
		t.Errorf("timeline answered in %s, want under 1.5 seconds", elapsed)
	}
	answer := timelineOf[signTimelineAnswer](t, apitest.WantStatus(t, "timeline after its sign budget", response, http.StatusOK))
	if !store.ReadSQLState(sizeErr).Is("57014") {
		t.Errorf("size statement must be canceled by PostgreSQL, got %v", sizeErr)
	}
	requireTimelineEstimate(t, answer.EstimateRatio, project, 5, 1, 1, 1)
	if !reflect.DeepEqual(answer.ChildIssues, control.ChildIssues) {
		t.Errorf("signs timeout changed the child's completed history from %+v to %+v", control.ChildIssues, answer.ChildIssues)
	}
	work := signTimelineTaskByKey(t, answer, "work")
	if !answer.SignsIncomplete || work.Large != nil || work.Slow != nil {
		t.Errorf("timeline must mark missing optional signs as incomplete: %+v", answer)
	}
	if work.SentBack == nil || *work.SentBack != 1 || !reflect.DeepEqual(work.Runs, before.Runs) ||
		!reflect.DeepEqual(work.Outputs, before.Outputs) || !reflect.DeepEqual(answer.Outputs, control.Outputs) {
		t.Errorf("timeline changed required facts when optional signs timed out: %+v", answer)
	}
}

func TestIssueTimelineReturnsErrorWhenCheckCountReadFails(t *testing.T) {
	t.Parallel()
	var lookupErr error
	trace := &apitest.SweepQueryTrace{
		Match: func(ctx context.Context, sql string) bool {
			return ctx.Value(apitest.CountedRead{}) == true &&
				strings.HasPrefix(sql, "select attempt::text, input_attempt::text from workflow_task_attempt_inputs")
		},
		End: func(_ string, data pgx.TraceQueryEndData) {
			lookupErr = data.Err
		},
	}
	tour := testserver.NewRouteTourTracing(t, trace)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	build := timelineRun(t, tour, issue, "work", "worker", start, nil)
	tour.WriteStep(t, issue, build, map[string]any{"ended_at": start.Add(time.Minute), "result": "passed"})
	checked := start.Add(2 * time.Minute)
	check := timelineRun(t, tour, issue, "work", "reviewer", checked, map[string]any{"step": 2, "role": "security-reviewer", "type": "review"})
	tour.WriteStep(t, issue, check, map[string]any{"ended_at": checked.Add(time.Minute), "result": "failed"})

	work := signTimelineTaskByKey(t, signTimeline(t, tour, issue.Key, "alice"), "work")
	if work.SentBack == nil || *work.SentBack != 1 {
		t.Fatalf("the control must show sent_back = 1 before the SQL error: %+v", work)
	}
	apitest.SeedExec(t, tour.Database, "fail the check-count query",
		`alter table workflow_task_attempt_inputs rename column attests to unavailable_attests`)
	request := timelineRequest(t, issue.Key, "alice")
	response := tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
	if !store.ReadSQLState(lookupErr).Is("42703") {
		t.Fatalf("the check-count query must fail with undefined_column, got %v (response %d %s)", lookupErr, response.Code, response.Body)
	}
	apitest.WantStatus(t, "the timeline when its check-count read fails", response, http.StatusInternalServerError)
	if code, _ := testserver.RefusalOf(t, response); code != "INTERNAL" {
		t.Errorf("timeline refusal code = %q, want INTERNAL", code)
	}
}
