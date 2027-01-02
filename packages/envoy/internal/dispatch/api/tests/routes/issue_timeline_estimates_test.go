//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type timelineEstimateTestRatio struct {
	Project string  `json:"project"`
	Tasks   int     `json:"tasks"`
	Median  float64 `json:"median"`
	Q25     float64 `json:"q25"`
	Q75     float64 `json:"q75"`
}

func readTimelineEstimate(t testing.TB, handler http.Handler, issue, reader string) *timelineEstimateTestRatio {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+issue+"?exclude=artifacts&include=timeline", nil, reader))
	if response.Code != http.StatusOK {
		t.Fatalf("timeline of %s as %s = %d %s, want 200", issue, reader, response.Code, response.Body.Bytes())
	}
	answer := timelineOf[map[string]json.RawMessage](t, response)
	if string(answer["signs_incomplete"]) == "true" {
		t.Fatalf("timeline of %s marked estimate history incomplete: %s", issue, response.Body.Bytes())
	}
	field, ok := answer["estimate_ratio"]
	if !ok {
		t.Fatalf("timeline of %s has no estimate_ratio field: %s", issue, response.Body.Bytes())
	}
	var ratio *timelineEstimateTestRatio
	if err := json.Unmarshal(field, &ratio); err != nil {
		t.Fatalf("decode estimate_ratio: %v", err)
	}
	return ratio
}

func requireTimelineEstimate(t testing.TB, got *timelineEstimateTestRatio, project string, count int, q25, median, q75 float64) {
	t.Helper()
	want := timelineEstimateTestRatio{Project: project, Tasks: count, Q25: q25, Median: median, Q75: q75}
	if got == nil || *got != want {
		t.Fatalf("estimate_ratio = %+v, want %+v", got, want)
	}
}

func timelineEstimatePlan(sizes ...int) string {
	var plan strings.Builder
	for i, size := range sizes {
		fmt.Fprintf(&plan, ":::plan_task{#task-%d", i+1)
		if size > 0 {
			fmt.Fprintf(&plan, ` size="%d"`, size)
		}
		fmt.Fprintf(&plan, "}\nBuild part %d\n:::\n\n", i+1)
	}
	return plan.String()
}

func seedTimelineEstimatePlan(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, at time.Time, sizes ...int) string {
	t.Helper()
	doc := tour.IssueDocument(t, issue.Key, "plan.md", timelineEstimatePlan(sizes...))
	apitest.SeedExec(t, tour.Database, "date the original plan", `with made as (
		update artifacts set created_at = $2 where id = $1 returning id
	) update artifact_versions set created_at = $2 where artifact_id in (select id from made) and number = 1`, doc.ID, at)
	return doc.ID
}

func seedTimelineEstimateRun(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, task int, role string, start time.Time, duration time.Duration) string {
	t.Helper()
	key := fmt.Sprintf("task-%d", task)
	id := uuid.NewString()
	kind, step := "step", 1
	switch role {
	case "retro":
		kind, role, step = "retro", "implementer", 0
	case "merger":
		kind, step = "merge", 0
	}
	fields := map[string]any{
		"task": key, "kind": kind, "role": role, "step": step, "generation": 1,
		"session": "estimate-worker", "started_at": start,
	}
	if duration > 0 {
		fields["ended_at"], fields["result"] = start.Add(duration), "passed"
	}
	tour.WriteStep(t, issue, id, fields)
	return id
}

func closeTimelineEstimateIssue(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, at time.Time) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "finish the issue's positional tasks", `update issues set status = 'done', closed_at = $2 where key = $1`, issue.Key, at)
}

func TestIssueTimelineEstimateRatioRequiresFiveUsableTasks(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, issue, start.Add(-time.Hour), 60, 60, 60, 60, 0, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, issue, task, "implementer", start, time.Hour)
	}
	seedTimelineEstimateRun(t, tour, issue, 6, "implementer", start, 0)
	closeTimelineEstimateIssue(t, tour, issue, start.Add(2*time.Hour))
	if ratio := readTimelineEstimate(t, tour.Handler, issue.Key, "alice"); ratio != nil {
		t.Fatalf("four usable samples should yield null, got %+v", ratio)
	}
}

func TestIssueTimelineEstimateRatioUsesPlanAtFirstRun(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	project := tour.ProjectOf(t, issue)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	plan := seedTimelineEstimatePlan(t, tour, issue, start.Add(-time.Hour), 60, 60, 60, 60, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, issue, task, "planner", start, 15*time.Minute)
		seedTimelineEstimateRun(t, tour, issue, task, "implementer", start.Add(2*time.Hour), time.Duration(task)*time.Hour)
	}
	edited := testserver.UploadIssueDocument(t, tour.Handler, issue.Key, "plan.md", timelineEstimatePlan(600, 600, 600, 600, 600))
	if edited.ID != plan {
		t.Fatalf("plan edit made document %s, want %s", edited.ID, plan)
	}
	apitest.SeedExec(t, tour.Database, "date the plan edit after planning and before implementation", `update artifact_versions set created_at = $2 where artifact_id = $1 and number = 2`, plan, start.Add(time.Hour))
	closeTimelineEstimateIssue(t, tour, issue, start.Add(8*time.Hour))

	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "alice"), project, 5, 2, 3, 4)
	work := timelineTaskByKey(t, timelineAnswer(t, tour, issue.Key, "alice"), "task-3")
	if work.Estimate == nil || *work.Estimate != 600 {
		t.Fatalf("live estimate_minutes = %v, want the new raw size of 600", work.Estimate)
	}
}

func TestIssueTimelineEstimateRatioUnionsEndedWork(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	project := tour.ProjectOf(t, issue)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, issue, start.Add(-3*time.Hour), 60, 60, 60, 60, 60)
	for i, minutes := range []int{30, 60, 90, 240, 480} {
		seedTimelineEstimateRun(t, tour, issue, i+1, "implementer", start, time.Duration(minutes)*time.Minute)
	}
	seedTimelineEstimateRun(t, tour, issue, 3, "planner", start.Add(-2*time.Hour), time.Hour)
	seedTimelineEstimateRun(t, tour, issue, 3, "reviewer", start.Add(time.Hour), time.Hour)
	seedTimelineEstimateRun(t, tour, issue, 3, "retro", start.Add(2*time.Hour), 2*time.Hour)
	seedTimelineEstimateRun(t, tour, issue, 3, "implementer", start.Add(5*time.Hour), 0)
	closeTimelineEstimateIssue(t, tour, issue, start.Add(9*time.Hour))

	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "alice"), project, 5, 1, 2, 4)
}

func seedTimelineAttempt(t *testing.T, tour *testserver.RouteTour, issue, id, task, session string, start, end time.Time) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "the attempt of "+task, `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt) values ($1, 'default/' || $3, $3, $2::uuid)
		), attempt as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			values ($1, $2::uuid, 'default/' || $3, $3, gen_random_uuid(), '', '', 0,
				jsonb_build_object('id', $3::text, 'role', 'implementer', 'type', 'implementation', 'needs', '[]'::jsonb), $5)
			returning id
		)
		insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, ended_at, retired)
		select $1, id, 1, $2, 'task', 0, 1, $4, gen_random_uuid(), 'estimate-worker', '{"workspace": "issue"}', $6, false from attempt`,
		issue, id, task, session, start, end)
}

func TestIssueTimelineEstimateRatioCountsEachFormOfARunToItsEnd(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	project := tour.ProjectOf(t, issue)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, issue, start.Add(-time.Hour), 60, 60, 60, 60, 60)
	for _, task := range []int{1, 2} {
		seedTimelineEstimateRun(t, tour, issue, task, "implementer", start, time.Duration(task)*time.Hour)
	}
	imported := seedTimelineEstimateRun(t, tour, issue, 3, "builder", start, 0)
	seedTimelineAttempt(t, tour, issue.Key, imported, "task-3", "estimate-worker", start, start.Add(3*time.Hour))
	seedTimelineAttempt(t, tour, issue.Key, uuid.NewString(), "task-4", "estimate-worker", start, start.Add(4*time.Hour))
	seedTimelineEstimateRun(t, tour, issue, 5, "implementer", start, time.Hour)
	merge := seedTimelineEstimateRun(t, tour, issue, 5, "merger", start.Add(time.Hour), 0)
	seedTimelineAttempt(t, tour, issue.Key, merge, "converted-"+uuid.NewString(), "estimate-worker", start.Add(time.Hour), start.Add(5*time.Hour))
	closeTimelineEstimateIssue(t, tour, issue, start.Add(9*time.Hour))

	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "alice"), project, 5, 2, 3, 4)
}

func TestIssueTimelineEstimateRatioConcealsPrivateWork(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	project := tour.ProjectOf(t, issue)
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, issue, start.Add(-time.Hour), 60, 60, 60, 60, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, issue, task, "implementer", start, time.Duration(task)*time.Hour)
	}
	privateRun := seedTimelineEstimateRun(t, tour, issue, 1, "implementer", start.Add(6*time.Hour), 2*time.Hour)
	setTimelineEstimateWriterProject(t, tour, privateRun, private)
	closeTimelineEstimateIssue(t, tour, issue, start.Add(9*time.Hour))
	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "bob"), project, 5, 2, 3, 4)

	candidate := createTimelineEstimateIssue(t, tour, project)
	seedTimelineEstimatePlan(t, tour, candidate, start.Add(-time.Hour), 60)
	run := seedTimelineEstimateRun(t, tour, candidate, 1, "implementer", start, 12*time.Hour)
	setTimelineEstimateWriterProject(t, tour, run, private)
	closeTimelineEstimateIssue(t, tour, candidate, start.Add(13*time.Hour))

	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "bob"), project, 5, 2, 3, 4)
	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "alice"), project, 6, 3, 3.5, 4.75)
}

func TestIssueTimelineEstimateRatioExcludesAuthorOnlyIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	project := tour.ProjectOf(t, issue)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	plan := seedTimelineEstimatePlan(t, tour, issue, start.Add(-time.Hour), 60, 60, 60, 60, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, issue, task, "implementer", start, time.Duration(task)*time.Hour)
	}
	closeTimelineEstimateIssue(t, tour, issue, start.Add(6*time.Hour))
	candidate := createTimelineEstimateIssue(t, tour, project)
	seedTimelineEstimatePlan(t, tour, candidate, start.Add(-time.Hour), 60)
	seedTimelineEstimateRun(t, tour, candidate, 1, "implementer", start, 12*time.Hour)
	closeTimelineEstimateIssue(t, tour, candidate, start.Add(13*time.Hour))
	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "bob"), project, 6, 2.25, 3.5, 4.75)

	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, tour.Database.Pool, func(tx pgx.Tx) error {
		return graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
			Type: graphstore.TypeIssue, ID: candidate.Key, State: graphstore.StateLive, MadeAt: start,
			MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
		})
	}); err != nil {
		t.Fatal(err)
	}
	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "bob"), project, 5, 2, 3, 4)
	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "alice"), project, 6, 2.25, 3.5, 4.75)

	var ref string
	if err := tour.Database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, plan).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, tour.Database.Pool, func(tx pgx.Tx) error {
		return graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
			Type: graphstore.TypeBlock, ID: refs.BlockAddress(ref, "task-5"),
			State: graphstore.StateLive, MadeAt: start, MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if ratio := readTimelineEstimate(t, tour.Handler, issue.Key, "bob"); ratio != nil {
		t.Fatalf("four visible estimate blocks should yield null, got %+v", ratio)
	}
	requireTimelineEstimate(t, readTimelineEstimate(t, tour.Handler, issue.Key, "alice"), project, 6, 2.25, 3.5, 4.75)
}

func TestIssueTimelineEstimateRatioKeepsFactsAfterHistoryTimeout(t *testing.T) {
	t.Parallel()
	var historyErr error
	var childHistoryReads int
	trace := &apitest.SweepQueryTrace{
		Match: func(ctx context.Context, sql string) bool {
			return ctx.Value(apitest.CountedRead{}) == true &&
				(strings.Contains(sql, "with started as materialized") || strings.Contains(sql, "/* timeline child status marks */"))
		},
		End: func(sql string, data pgx.TraceQueryEndData) {
			if strings.Contains(sql, "/* timeline child status marks */") {
				childHistoryReads++
			} else {
				historyErr = data.Err
			}
		},
	}
	tour := testserver.NewRouteTourTracing(t, trace)
	issue := tour.Issue(t)
	project := tour.ProjectOf(t, issue)
	apitest.CreateIssue(t, tour.Handler, map[string]string{
		"project": project, "parent": issue.Key, "title": "Child with optional status history",
	}, "alice")
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour)
	seedTimelineEstimatePlan(t, tour, issue, start.Add(-time.Hour), 60, 60, 60, 60, 60)
	for task := 1; task <= 5; task++ {
		seedTimelineEstimateRun(t, tour, issue, task, "implementer", start, time.Hour)
	}
	closeTimelineEstimateIssue(t, tour, issue, start.Add(2*time.Hour))
	read := func() (map[string]json.RawMessage, time.Duration) {
		t.Helper()
		request := timelineRequest(t, issue.Key, "alice")
		began := time.Now()
		response := tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		elapsed := time.Since(began)
		return timelineOf[map[string]json.RawMessage](t,
			apitest.WantStatus(t, "read the estimate history and timeline facts", response, http.StatusOK)), elapsed
	}
	before, _ := read()
	var ratio *timelineEstimateTestRatio
	if err := json.Unmarshal(before["estimate_ratio"], &ratio); err != nil {
		t.Fatal(err)
	}
	requireTimelineEstimate(t, ratio, project, 5, 1, 1, 1)
	if string(before["signs_incomplete"]) == "true" {
		t.Fatal("the control timeline marked complete history as unavailable")
	}
	if childHistoryReads != 1 || wantTimelineChildSpans(t, before) != "[]" {
		t.Fatalf("healthy child history ran %d statements, child_issues = %s", childHistoryReads, before["child_issues"])
	}

	apitest.SeedExec(t, tour.Database, "delay only the optional estimate's plan version query",
		`alter table artifact_versions rename to timeline_estimate_versions;
		 create view artifact_versions as
		 select v.* from timeline_estimate_versions v
		 where (select true from pg_sleep(case when strpos(current_query(), 'with started as materialized') > 0 then 2.2 else 0 end))`)
	after, elapsed := read()
	t.Logf("timeline answered in %s after cancellation", elapsed)
	if elapsed >= 1800*time.Millisecond {
		t.Errorf("timeline answered in %s, want under 1.8 seconds", elapsed)
	}
	if !store.ReadSQLState(historyErr).Is("57014") {
		t.Errorf("estimate statement was not canceled by PostgreSQL: %v", historyErr)
	}
	if string(after["estimate_ratio"]) != "null" || string(after["signs_incomplete"]) != "true" {
		t.Errorf("after history timeout estimate_ratio = %s, signs_incomplete = %s", after["estimate_ratio"], after["signs_incomplete"])
	}
	if childHistoryReads != 1 || wantTimelineChildSpans(t, after) != "null" {
		t.Errorf("estimate timeout must exhaust the child's shared history budget, ran %d child history statements, child_issues = %s",
			childHistoryReads, after["child_issues"])
	}
	for _, field := range []string{"issue_key", "due_date", "closed_at", "tasks", "omitted_tasks", "outputs"} {
		if before[field] == nil || !reflect.DeepEqual(before[field], after[field]) {
			t.Errorf("history timeout changed %s from %s to %s", field, before[field], after[field])
		}
	}
}

func wantTimelineChildSpans(t *testing.T, body map[string]json.RawMessage) string {
	t.Helper()
	var children []struct {
		Spans json.RawMessage `json:"spans"`
	}
	if err := json.Unmarshal(body["child_issues"], &children); err != nil || len(children) != 1 {
		t.Fatalf("want one child issue, got %s (%v)", body["child_issues"], err)
	}
	return string(children[0].Spans)
}

func createTimelineEstimateIssue(t *testing.T, tour *testserver.RouteTour, project string) apitest.TourIssue {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": "Another finished issue", "spec": "# Spec\n\nBuild the widget.",
	}, "alice")
	return apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create candidate in the public project", created, http.StatusCreated))
}

func setTimelineEstimateWriterProject(t *testing.T, tour *testserver.RouteTour, run, project string) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "record the private-project writer",
		`update workflow_nodes set made_by = jsonb_build_object('kind', 'session', 'id', 'private-worker', 'project', $2::text) where kind = 'step' and id = $1`, run, project)
}

func BenchmarkIssueTimelineEstimateRatio2000FinishedTasks(b *testing.B) {
	const project = "ESTIMATES"
	handler, database, _, _ := testserver.NewRegisteredTestServer(b, testserver.TestServerOptions{})
	benchmarkFeedProject(b, database, project)
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, apitest.NewDispatchRequest(b, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": "Read the project estimate history", "spec": "# Spec\n\nBuild the widget.",
	}, "alice"))
	if created.Code != http.StatusCreated {
		b.Fatalf("create timeline issue = %d %s", created.Code, created.Body.Bytes())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](b, created)
	apitest.SeedExec(b, database, "seed 100 finished issues with 20 tasks each", `with history as (
		insert into issues (key, project_key, number, title, status, created_by, created_at, closed_at, rank)
		select $1 || '-' || (n + 1), $1, n + 1, 'History ' || n, 'done', '{"kind":"user","id":"alice"}',
			now() - interval '24 hours', now() - make_interval(mins => 101 - n), lpad((n + 1)::text, 8, '0')
		from generate_series(1, 100) n returning key, project_key, number
	), plans as (
		insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by, created_at)
		select key, project_key, 'plan-md', 'plan.md', 'doc', 'plan', '{"kind":"user","id":"alice"}', now() - interval '23 hours'
		from history returning id, issue_key
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select id, 1, case when issue_key = $1 || '-101' then $3 else $2 end, now() - interval '23 hours' from plans`,
		project, timelineEstimatePlan(filledTimelineEstimateSizes(20)...), timelineEstimatePlan(append(filledTimelineEstimateSizes(19), 0)...))
	apitest.SeedExec(b, database, "seed the 2,000 positional run nodes and issue links", `with runs as materialized (
		select gen_random_uuid()::text as id, i.key as issue, 'task-' || n as task,
			i.closed_at - case when i.number > 91 then interval '2 hours' else interval '1 hour' end as started,
			i.closed_at as ended
		from issues i cross join generate_series(1, 20) n where i.project_key = $1 and i.status = 'done'
	), nodes as (
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'step', id, 'step', 'project', 'live',
			jsonb_build_object('task', task, 'kind', 'step', 'role', 'implementer', 'type', 'implementation', 'step', 1,
				'generation', 1, 'session', 'estimate-worker', 'started_at', to_char(started at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
				'ended_at', to_char(ended at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), 'result', 'passed'),
			started, '{"kind":"user","id":"alice"}', 0 from runs returning id
	)
	insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
	select 'step', nodes.id, 'part_of', 'issue', runs.issue, runs.started, '{"kind":"user","id":"alice"}', 0
	from nodes join runs using (id)`, project)

	requireTimelineEstimate(b, readTimelineEstimate(b, handler, issue.Key, "alice"), project, 199, 2, 2, 2)
	b.ReportAllocs()
	for b.Loop() {
		requireTimelineEstimate(b, readTimelineEstimate(b, handler, issue.Key, "alice"), project, 199, 2, 2, 2)
	}
}

func filledTimelineEstimateSizes(count int) []int {
	sizes := make([]int, count)
	for i := range sizes {
		sizes[i] = 60
	}
	return sizes
}
