//go:build testhooks

package issuelists_test

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type nativeParityStepPage struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
}

func nativeParitySteps(t *testing.T, rig testserver.TaskWorkflowRig, reader testserver.TourCaller) nativeParityStepPage {
	t.Helper()
	mounted := rig.RequireMounted(t, http.MethodGet, "/issues/{key}/steps")
	request := rig.Request(t, mounted, testserver.TourRequest{
		As: reader, Path: map[string]string{"key": rig.Issue.Key}, Query: url.Values{"limit": {"200"}},
	}, "")
	return apitest.DecodeBody[nativeParityStepPage](t, apitest.WantStatus(t, "read dedicated steps", rig.Serve(request), http.StatusOK))
}

func checkNativeStepListParity(t *testing.T, rig testserver.TaskWorkflowRig, reader testserver.TourCaller, steps nativeParityStepPage, checkQueries func(string)) {
	t.Helper()
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + core.LegionProjectOfForTest(rig.Issue.Key) + "/issues"} {
		route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}})
		request := rig.Request(t, *route, testserver.TourRequest{
			As: reader, Query: url.Values{"key": {rig.Issue.Key}, "include": {"steps"}},
		}, "")
		response := rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		page := apitest.DecodeBody[struct {
			Items []includedStepsRow `json:"items"`
		}](t, apitest.WantStatus(t, path, response, http.StatusOK))
		if len(page.Items) != 1 || page.Items[0].Key != rig.Issue.Key || page.Items[0].Steps == nil || page.Items[0].StepCount == nil {
			t.Fatalf("%s did not return steps and step_count for the fixture issue: %s", path, response.Body)
		}
		row := page.Items[0]
		if *row.StepCount != steps.Total {
			t.Errorf("%s counted %d steps, want dedicated total %d", path, *row.StepCount, steps.Total)
		}
		if !slices.Equal(rawTexts(*row.Steps), rawTexts(steps.Items)) {
			got, want := runIDs(t, path, *row.Steps), runIDs(t, "dedicated steps", steps.Items)
			t.Errorf("%s returned %d steps starting %v, want %d starting %v with the dedicated route's record bodies and order", path, len(got), got[:min(2, len(got))], len(want), want[:min(2, len(want))])
		}
		if checkQueries != nil {
			checkQueries(path)
		}
	}
}

func explainMountedStepRead(t *testing.T, rig testserver.TaskWorkflowRig, path string, read returnedStatement) []byte {
	t.Helper()
	var plan []byte
	if err := rig.Database.Pool.QueryRow(t.Context(),
		"explain (analyze, buffers, verbose, timing off, format json) "+read.sql, read.args...).Scan(&plan); err != nil {
		t.Fatalf("%s: explain the mounted step query: %v", path, err)
	}
	return plan
}

func checkHistoricalStepVisits(t *testing.T, rig testserver.TaskWorkflowRig, path string, statements []returnedStatement, expected int) {
	t.Helper()
	var reads []returnedStatement
	for _, statement := range statements {
		if readsRunNodes(statement) {
			reads = append(reads, statement)
		}
	}
	if len(reads) != 1 {
		t.Fatalf("%s sent %d queries reading historical payloads, want 1", path, len(reads))
	}
	checkHistoricalStepPlan(t, path, explaintest.OnePlan(t, explainMountedStepRead(t, rig, path, reads[0])), expected)
}

func checkHistoricalStepPlan(t *testing.T, path string, plan json.RawMessage, expected int) {
	t.Helper()
	var visits float64
	var found bool
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "workflow_nodes" {
			found = true
			visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		}
	}
	if !found || visits != float64(expected) {
		t.Errorf("%s visited %.0f workflow node rows (scan present: %t), want %d historical payloads:\n%s", path, visits, found, expected, plan)
	}
}

var nativeAttemptBodyColumn = regexp.MustCompile(`\b([a-zA-Z_][a-zA-Z_0-9]*)\.(task|fix_check)\b`)

func checkNativeStepMetadataReads(t *testing.T, path, phase string, read returnedStatement, nodes []explaintest.Node, payloadAlias string, indexOnly bool, minimum int) {
	t.Helper()
	metadata := map[string]bool{}
	var visits float64
	for _, node := range nodes {
		switch {
		case node.Relation == "workflow_task_attempt_keys":
			t.Errorf("%s %s plan reads the copied attempt keys as %s", path, phase, node.Alias)
		case node.Relation == "workflow_task_attempts" && node.Alias != payloadAlias:
			visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
			metadata[node.Alias] = true
			if indexOnly && (node.Type != "Index Only Scan" || node.Index != "workflow_task_attempts_steps") {
				t.Errorf("%s %s plan reads the attempts as %s before the bound by a %s of %q, want an index-only scan of workflow_task_attempts_steps",
					path, phase, node.Alias, node.Type, node.Index)
			}
		}
	}
	if visits < float64(minimum) {
		t.Errorf("%s %s plan visited %.0f attempt rows, want at least %d", path, phase, visits, minimum)
	}
	for _, ref := range nativeAttemptBodyColumn.FindAllStringSubmatch(read.sql, -1) {
		if metadata[ref[1]] {
			t.Errorf("%s %s query reads attempt payload %s before the bound", path, phase, ref[0])
		}
	}
	for _, node := range nodes {
		if node.Loops == 0 {
			continue
		}
		if node.TempWrittenBlocks > 0 {
			t.Errorf("%s %s plan wrote %.0f temporary blocks at %s", path, phase, node.TempWrittenBlocks, node.Type)
		}
		for _, expr := range node.Output {
			if !indexOnly && node.Relation == "workflow_task_attempts" {
				break
			}
			for _, ref := range nativeAttemptBodyColumn.FindAllStringSubmatch(expr, -1) {
				if metadata[ref[1]] {
					t.Errorf("%s %s plan exposes attempt payload %s in %s Output before the bound", path, phase, ref[0], node.Type)
				}
			}
		}
		for _, expr := range []string{node.Filter, node.JoinFilter, node.IndexCond, node.RecheckCond, node.HashCond, node.MergeCond} {
			for _, ref := range nativeAttemptBodyColumn.FindAllStringSubmatch(expr, -1) {
				if metadata[ref[1]] {
					t.Errorf("%s %s plan evaluates attempt payload %s before the bound: %s", path, phase, ref[0], expr)
				}
			}
		}
	}
}

func checkNativeStepPayloadRead(t *testing.T, path string, read returnedStatement, plan json.RawMessage) {
	t.Helper()
	var visits float64
	scans := 0
	indexed := true
	nodes := explaintest.Nodes(t, plan)
	checkNativeStepMetadataReads(t, path, "picker", read, nodes, "a", true, 200)
	var picked, limited, keysRead float64
	for _, node := range nodes {
		inPicker := node.SubplanName == "CTE picked"
		for parent := node.Parent; !inPicker && parent >= 0; parent = nodes[parent].Parent {
			inPicker = nodes[parent].SubplanName == "CTE picked"
		}
		switch {
		case node.SubplanName == "CTE picked":
			picked += node.Rows * node.Loops
		case inPicker && node.Type == "Limit" && node.Rows == 200 && node.Loops == 1:
			limited += node.Rows
		case node.Type == "CTE Scan" && node.CTE == "picked":
			keysRead += node.Rows * node.Loops
		case node.Relation == "workflow_task_attempts" && node.Alias == "a":
			scans++
			indexed = indexed && !inPicker && node.Rows == 1 && node.Loops == 200 &&
				node.Type == "Index Scan" && node.Index == "workflow_task_attempts_pkey" &&
				strings.Contains(node.IndexCond, "issue_key = p.issue") && strings.Contains(node.IndexCond, "id = p.id") &&
				node.Filter == "" && node.RecheckCond == ""
			visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
		}
	}
	if read.rows != 200 || visits != 200 || scans != 1 || !indexed || picked != 200 || limited != 200 || keysRead != 200 {
		t.Errorf("%s returned %d native payload rows after %.0f capped keys (%.0f picked, %.0f read), and visited %.0f bodies in %d attempt scans (all keyed after picking: %t), want 200 keys and 200 indexed body visits:\n%s",
			path, read.rows, limited, picked, keysRead, visits, scans, indexed, plan)
	}
}

func TestIssueListsKeepNativeStepsInTheirOrderedPrefix(t *testing.T) {
	t.Parallel()
	trace := &returnedRows{}
	rig := tracedStepParityRig(t, trace)
	rig.SetPlan(t, apitest.GraphTask("early"), apitest.GraphTask("history"), apitest.GraphTask("duplicate"))
	team := uuid.NewString()
	early := rig.Take(t, "early", team)
	rig.Confirm(t, early, team, rig.Worker(t, "native-prefix-early"))
	duplicate := rig.Take(t, "duplicate", team)
	rig.Confirm(t, duplicate, team, rig.Worker(t, "native-prefix-duplicate"))
	reader := testserver.TourPerson("alice")
	before := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated native-only steps", before.Items); before.Total != 2 || !slices.Equal(ids, []string{early, duplicate}) {
		t.Fatalf("both launched attempts must appear before the historical runs are written, got %v of %d", ids, before.Total)
	}
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + core.LegionProjectOfForTest(rig.Issue.Key) + "/issues"} {
		route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}})
		request := rig.Request(t, *route, testserver.TourRequest{
			As: reader, Query: url.Values{"include": {"steps"}, "limit": {"0"}},
		}, "")
		counted := apitest.DecodeV2IssueListPage(t, rig.Serve(request))
		if len(counted.Items) != 0 || counted.Total == nil || *counted.Total != 1 || counted.Next != nil {
			t.Fatalf("GET %s with include=steps and limit=0 answered %+v, want no issue, the count of 1 and no next page", path, counted)
		}
	}
	write := func(id, task string, at time.Time) {
		t.Helper()
		apitest.WantStatus(t, "write a historical step", rig.Call(t, http.MethodPut, "/steps/"+id, rig.Daemon, map[string]any{
			"task": task, "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": at,
		}), http.StatusOK)
	}
	wantIDs := []string{early}
	for index := range 204 {
		id := uuid.NewString()
		write(id, "history", apitest.StepStart.Add(time.Duration(index)*time.Minute))
		if index < 199 {
			wantIDs = append(wantIDs, id)
		}
	}
	write(duplicate, "duplicate", apitest.StepStart)
	steps := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated mixed steps", steps.Items); steps.Total != 206 || !slices.Equal(ids, wantIDs) {
		t.Fatalf("dedicated steps returned %d rows of %d, want the early native run followed by 199 historical runs and an exact total of 206", len(ids), steps.Total)
	}
	trace.take()
	checkNativeStepListParity(t, rig, reader, steps, func(path string) {
		checkHistoricalStepVisits(t, rig, path, trace.take(), 199)
	})
	t.Run("reference lookup in the same snapshot", checkNativeStepReferenceSnapshot)
	t.Run("attempt deleted between count and picker", checkNativeStepPickerSnapshot)
}

func checkNativeStepPickerSnapshot(t *testing.T) {
	for _, project := range []bool{false, true} {
		name := "global"
		if project {
			name = "project"
		}
		t.Run(name, func(t *testing.T) {
			probe := &apitest.HoldConversationStatement{Prefix: "\n\t\twith picked as materialized ("}
			rig := tracedStepParityRig(t, probe)
			writer := storetest.Reopened(t, rig.Database, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = nil
			})
			rig.SetPlan(t, apitest.GraphTask("delete"), apitest.GraphTask("keep"))
			team := uuid.NewString()
			first := rig.Take(t, "delete", team)
			rig.Confirm(t, first, team, rig.Worker(t, "delete-between-reads"))
			second := rig.Take(t, "keep", team)
			rig.Confirm(t, second, team, rig.Worker(t, "keep-between-reads"))
			reader := testserver.TourPerson("alice")
			before := nativeParitySteps(t, rig, reader)
			requireNativeParityStepIDs(t, "steps before delete", before, []string{first, second})

			path := "/api/v2/issues"
			if project {
				path = "/api/v2/projects/" + core.LegionProjectOfForTest(rig.Issue.Key) + "/issues"
			}
			route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}})
			read := func(want nativeParityStepPage) {
				t.Helper()
				request := rig.Request(t, *route, testserver.TourRequest{
					As: reader, Query: url.Values{"include": {"steps"}, "key": {rig.Issue.Key}},
				}, "")
				page := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, apitest.WantStatus(t, path, rig.Serve(request), http.StatusOK))
				if len(page.Items) != 1 || page.Items[0].StepCount == nil || page.Items[0].Steps == nil {
					t.Fatalf("%s did not return the selected issue's steps and count: %+v", path, page.Items)
				}
				row := page.Items[0]
				if *row.StepCount != want.Total || !slices.Equal(rawTexts(*row.Steps), rawTexts(want.Items)) {
					t.Errorf("%s returned %d records and count %d across a native attempt delete, want %d records and count %d",
						path, len(*row.Steps), *row.StepCount, len(want.Items), want.Total)
				}
			}
			deleteAttempt := func() {
				tag, err := writer.Pool.Exec(t.Context(), `delete from workflow_task_attempts where issue_key = $1 and id = $2`,
					rig.Issue.Key, first)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the attempt before picking: %v, %s", err, tag)
				}
			}
			probe.Before.Store(&deleteAttempt)
			read(before)
			if probe.Before.Load() != nil {
				t.Fatal("the request never reached the native picker")
			}
			after := nativeParitySteps(t, rig, reader)
			requireNativeParityStepIDs(t, "steps after delete", after, []string{second})
			read(after)
		})
	}
}

type nativeStepRefReadKey struct{}

type nativeStepRefStatementKey struct{}

type nativeStepRefRead struct {
	armed atomic.Bool
	ran   atomic.Bool
	act   func()
}

func (h *nativeStepRefRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(nativeStepRefReadKey{}) == h &&
		strings.Contains(data.SQL, "from issue_external_links where lower(url)") {
		return context.WithValue(ctx, nativeStepRefStatementKey{}, true)
	}
	return ctx
}

func (h *nativeStepRefRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(nativeStepRefStatementKey{}) != nil && h.armed.CompareAndSwap(true, false) {
		h.act()
		h.ran.Store(true)
	}
}

func checkNativeStepReferenceSnapshot(t *testing.T) {
	const ref = "example-org/example-repo#4242"
	const link = "https://github.com/example-org/example-repo/issues/4242"
	const before = "title while the reference is attached"
	const after = "title written after removing the reference"
	const firstOwner, nextOwner = "alice@example.com", "bob@example.com"
	type billedIssue struct {
		includedStepsRow
		BillingOwner *string `json:"billing_owner_email"`
	}
	for _, routeStatus := range []string{"", "no_holder"} {
		t.Run("status="+routeStatus, func(t *testing.T) {
			hook := &nativeStepRefRead{}
			rig := tracedStepParityRig(t, hook)
			rig.SetPlan(t, apitest.GraphTask("work"))
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			rig.Confirm(t, attempt, team, rig.Worker(t, "reference-snapshot-worker"))
			if routeStatus != "" {
				apitest.WantStatus(t, "set the issue's route", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
					"/api/v1/issues/"+rig.Issue.Key, map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
			}
			apitest.SeedExec(t, rig.Database, "make the fixture project public",
				`update projects set visibility = 'public' where key = $1`, core.LegionProjectOfForTest(rig.Issue.Key))
			apitest.SeedExec(t, rig.Database, "name and assign the issue before removing the reference",
				`update issues set title = $2, assignee = $3 where key = $1`, rig.Issue.Key, before, firstOwner)
			apitest.SeedExec(t, rig.Database, "attach the reference", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, rig.Issue.Key, link)
			query := url.Values{"ref": {ref}, "key": {rig.Issue.Key}, "include": {"steps", "billing_owner_email"}}
			if routeStatus != "" {
				query.Set("route_status", routeStatus)
			}
			mounted := rig.RequireMounted(t, http.MethodGet, "/issues")
			request := func() *http.Request {
				return rig.Request(t, mounted, testserver.TourRequest{As: testserver.TourPerson("alice"), Query: query}, "")
			}
			hook.act = func() {
				apitest.SeedExec(t, rig.Database, "replace the title and remove the reference together", `
					with removed as (delete from issue_external_links where issue_key = $1 and url = $2 returning issue_key)
					update issues set title = $3, assignee = $4 where key in (select issue_key from removed)`, rig.Issue.Key, link, after, nextOwner)
			}
			hook.armed.Store(true)
			racing := request()
			response := apitest.WantStatus(t, "list the issue across a reference change", rig.Serve(racing.WithContext(
				context.WithValue(racing.Context(), nativeStepRefReadKey{}, hook))), http.StatusOK)
			if !hook.ran.Load() {
				t.Fatal("the reference read did not release the concurrent update")
			}
			if !strings.Contains(response.Body.String(), before) || strings.Contains(response.Body.String(), after) {
				t.Errorf("reference lookup and issue title came from different snapshots: %s", response.Body)
			}
			page := apitest.DecodeBody[core.LogPage[billedIssue]](t, response)
			if page.Total == nil || *page.Total != 1 || len(page.Items) != 1 {
				t.Fatalf("the list did not keep the snapshot's linked issue: %s", response.Body)
			}
			row := page.Items[0]
			if row.Key != rig.Issue.Key || row.Steps == nil || row.StepCount == nil || *row.StepCount != 1 ||
				!slices.Equal(runIDs(t, "reference snapshot", *row.Steps), []string{attempt}) {
				t.Errorf("the linked issue's snapshot did not include its native attempt: %s", response.Body)
			}
			if row.BillingOwner == nil || *row.BillingOwner != firstOwner {
				t.Errorf("the linked issue's snapshot did not keep its billing owner: %s", response.Body)
			}
			gone := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, apitest.WantStatus(t, "read the reference after removal", rig.Serve(request()), http.StatusOK))
			if gone.Total == nil || *gone.Total != 0 || len(gone.Items) != 0 {
				t.Errorf("the removed reference still listed issues: %+v", gone)
			}
			query.Del("ref")
			visible := apitest.WantStatus(t, "read the issue directly after removal", rig.Serve(request()), http.StatusOK)
			visiblePage := apitest.DecodeBody[core.LogPage[billedIssue]](t, visible)
			if !strings.Contains(visible.Body.String(), after) || len(visiblePage.Items) != 1 ||
				visiblePage.Items[0].BillingOwner == nil || *visiblePage.Items[0].BillingOwner != nextOwner {
				t.Errorf("the independently visible issue did not get its new title and billing owner: %s", visible.Body)
			}
		})
	}
}

func requireNativeParityStepIDs(t *testing.T, what string, steps nativeParityStepPage, want []string) {
	t.Helper()
	if ids := runIDs(t, what, steps.Items); steps.Total != len(want) || !slices.Equal(ids, want) {
		t.Fatalf("%s returned step IDs %v of %d, want %v of %d", what, ids, steps.Total, want, len(want))
	}
}

func seedNativeParityRerun(t *testing.T, rig testserver.TaskWorkflowRig, reader testserver.TourCaller) (ids []string, worker string) {
	t.Helper()
	rig.SetPlan(t, apitest.GraphTask("work"))
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	rig.Confirm(t, attempt, team, rig.Worker(t, "first-launch-"+rig.Issue.Key))
	path := "/runs/" + attempt + "/launches/"
	apitest.WantStatus(t, "retire the first native launch", rig.Call(t, http.MethodDelete, path+"1?cancel=true", rig.Daemon, nil), http.StatusOK)
	rerun := rig.Worker(t, "rerun-launch-"+rig.Issue.Key)
	apitest.WantStatus(t, "confirm the second native launch", rig.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": team, "session": rerun.Token, "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, attempt),
	}), http.StatusOK)

	const tied = "00000000-0000-0000-0000-000000000001"
	apitest.SeedExec(t, rig.Database, "record a second native attempt with the same start time", `
		with held as (
			update workflow_task_attempts set started_at = $4
			where issue_key = $1 and id = $2::uuid
			returning issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at
		), tied as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select issue_key, $3::uuid, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at
			from held returning id
		)
		insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select l.issue_key, tied.id, l.launch, tied.id::text, l.kind, l.place, l.start_no, $5, gen_random_uuid()
		from workflow_run_launches l cross join tied
		where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
		rig.Issue.Key, attempt, tied, apitest.StepStart, "tied-attempt-"+rig.Issue.Key)

	writeHistory := func(id string, started time.Time) {
		t.Helper()
		apitest.WantStatus(t, "write a historical step", rig.Call(t, http.MethodPut, "/steps/"+id, rig.Daemon, map[string]any{
			"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": started,
		}), http.StatusOK)
	}
	history := uuid.NewString()
	writeHistory(history, apitest.StepStart.Add(-2*time.Minute))
	writeHistory(attempt, apitest.StepStart.Add(-time.Minute))
	requireNativeParityStepIDs(t, "dedicated steps before deleting the historical twin", nativeParitySteps(t, rig, reader),
		[]string{history, attempt, tied})

	apitest.SeedExec(t, rig.Database, "delete the historical step node", `delete from workflow_nodes where kind = 'step' and id = $1`, attempt)
	if edges := apitest.CountRows(t, rig.Database, `
		select count(*) from workflow_tuples where from_kind = 'step' and from_id = $1 and kind = 'part_of'
			and to_kind = 'issue' and to_id = $2 and asserted`, attempt, rig.Issue.Key); edges != 1 {
		t.Fatalf("the deleted historical step still needs one ownership edge, got %d", edges)
	}
	return []string{history, tied, attempt}, rerun.Token
}

func TestIssueListsMatchDedicatedStepsAcrossPagesAfterDeletingHistoricalTwins(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	project := tour.Project(t)
	daemon := testserver.OutageByItsDaemon(t, tour, project, nil).As
	reader := testserver.TourPerson("alice")
	const pageSize = 20
	keys := make([]string, pageSize+1)
	for index := range keys {
		key := testserver.CreateProjectIssue(t, tour.Handler, project, "Step parity issue "+strconv.Itoa(index+1), "")
		apitest.SetBoardRank(t, tour.Database, key, string(rune('a'+index)))
		keys[index] = key
	}

	wantIDs := map[string][]string{}
	dedicated := make(map[string]nativeParityStepPage, len(keys))
	for index, key := range keys {
		rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: key}, Daemon: daemon}
		var worker string
		if index == 0 || index == pageSize {
			wantIDs[key], worker = seedNativeParityRerun(t, rig, reader)
		}
		steps := nativeParitySteps(t, rig, reader)
		requireNativeParityStepIDs(t, "dedicated steps for "+key, steps, wantIDs[key])
		if worker != "" {
			for index, item := range steps.Items[1:] {
				var record model.StepRecord
				if err := json.Unmarshal(item, &record); err != nil {
					t.Fatalf("decode native step for %s: %v", key, err)
				}
				if record.Attempt != index+1 || record.StartedAt == nil || !record.StartedAt.Equal(apitest.StepStart) {
					t.Fatalf("native step for %s did not have tied start %s and attempt ordinal %d: %s", key, apitest.StepStart, index+1, item)
				}
				if index == 1 && (record.Session != worker || record.Result != "") {
					t.Fatalf("rerun step for %s did not use the active second launch with worker %s: %s", key, worker, item)
				}
			}
		}
		dedicated[key] = steps
	}

	checkPage := func(target string, response *httptest.ResponseRecorder, offset int) {
		t.Helper()
		page := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, apitest.WantStatus(t, target, response, http.StatusOK))
		wantKeys := keys[offset:min(offset+pageSize, len(keys))]
		if page.Total == nil || *page.Total != len(keys) || page.Limit != pageSize || page.Offset != offset || len(page.Items) != len(wantKeys) {
			t.Fatalf("%s returned page %+v, want %d of %d issues at limit %d offset %d",
				target, page, len(wantKeys), len(keys), pageSize, offset)
		}
		for index, row := range page.Items {
			if row.Key != wantKeys[index] || row.Steps == nil || row.StepCount == nil {
				t.Fatalf("%s row %d did not return issue %s with steps and step_count: %+v", target, index, wantKeys[index], row)
			}
			listed := nativeParityStepPage{Items: *row.Steps, Total: *row.StepCount}
			requireNativeParityStepIDs(t, target+" issue "+row.Key, listed, wantIDs[row.Key])
			if own := dedicated[row.Key]; listed.Total != own.Total || !slices.Equal(rawTexts(listed.Items), rawTexts(own.Items)) {
				t.Errorf("%s step records or total for %s differ from the dedicated route:\nlist: %s of %d\ndedicated: %s of %d",
					target, row.Key, listed.Items, listed.Total, own.Items, own.Total)
			}
		}
	}
	for _, pattern := range []string{"/issues", "/projects/{key}/issues"} {
		mounted := tour.RequireMounted(t, http.MethodGet, pattern)
		query := url.Values{"include": {"steps"}, "sort": {"rank"}, "limit": {strconv.Itoa(pageSize)}}
		if pattern == "/issues" {
			query.Set("project", project)
		}
		request := func() *http.Request {
			return tour.Request(t, mounted, testserver.TourRequest{
				As: reader, Path: map[string]string{"key": project}, Query: query,
			}, "")
		}
		for _, offset := range []int{0, pageSize} {
			query.Set("offset", strconv.Itoa(offset))
			offsetRequest := request()
			checkPage(offsetRequest.URL.RequestURI(), tour.Serve(offsetRequest), offset)
		}
		query.Del("offset")
		query.Set("continuation", "true")
		first := request()
		firstResponse := tour.Serve(first)
		checkPage(first.URL.RequestURI(), firstResponse, 0)
		next, _ := apitest.NextTargetOf(t, firstResponse)
		lastResponse := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, next, nil, reader.Login)
		checkPage(next, lastResponse, pageSize)
		requireNoNextLink(t, next, lastResponse)
	}
}

func tracedStepParityRig(t *testing.T, trace pgx.QueryTracer) testserver.TaskWorkflowRig {
	t.Helper()
	tour := testserver.NewRouteTourTracing(t, trace)
	issue := tour.Issue(t)
	return testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

func TestIssueListsKeepNativeAttemptsBehindTheTeamSightRule(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	taker, team, attempt := issuestest.TakeNativeStepFromPrivateTeam(t, source)
	outsider := testserver.OutageByItsDaemon(t, source.RouteTour, source.Project(t), nil).As
	apitest.WantStatus(t, "verify denied reads of the private team's issue", taker.Call(t, http.MethodGet, "/workflow", outsider, nil), http.StatusNotFound)
	worker := taker.Worker(t, "native-private-team-worker")
	apitest.WantStatus(t, "confirm the private team's launch", source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.LaunchRevision(t, attempt)}), http.StatusOK)
	for _, test := range []struct {
		name   string
		reader testserver.TourCaller
		want   []string
	}{
		{"executing team may see its attempt", taker.Daemon, []string{attempt}},
		{"unrelated daemon cannot see the team attempt", outsider, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			steps := nativeParitySteps(t, source, test.reader)
			if ids := runIDs(t, "dedicated native team steps", steps.Items); steps.Total != len(test.want) || !slices.Equal(ids, test.want) {
				t.Fatalf("dedicated steps returned %v of %d, want %v", ids, steps.Total, test.want)
			}
			checkNativeStepListParity(t, source, test.reader, steps, nil)
		})
	}
}

func TestIssueListsExcludePrivatePositionalStepsBeforeCounting(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, apitest.GraphTask("work"))
	team := uuid.NewString()
	run := rig.Take(t, "work", team)
	const nativeSession = "visible-native-worker"
	const positionalSession = "private-positional-worker"
	rig.Confirm(t, run, team, rig.Worker(t, nativeSession))
	apitest.CreateTestProject(t, rig.Handler, "HID")
	publicSibling, privateSibling, privateMerge := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, step := range []struct{ id, session string }{
		{run, positionalSession},
		{publicSibling, "public-positional-worker"},
		{privateSibling, "private-positional-sibling"},
	} {
		apitest.WantStatus(t, "store "+step.session, rig.Call(t, http.MethodPut, "/steps/"+step.id, rig.Daemon, map[string]any{
			"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1,
			"started_at": apitest.StepStart, "session": step.session,
		}), http.StatusOK)
	}
	apitest.WantStatus(t, "store a merge", rig.Call(t, http.MethodPut, "/steps/"+privateMerge, rig.Daemon, map[string]any{
		"task": "work", "step": 0, "kind": "merge", "role": "merger", "generation": 1,
		"started_at": apitest.StepStart, "session": "private-merger", "repo": "acme/widgets", "pull_request": 12,
	}), http.StatusOK)
	for id, maker := range map[string]string{
		run:            `{"kind": "session", "id": "legion-daemon:HID"}`,
		privateSibling: `{"kind": "session", "id": "worker", "project": "HID"}`,
		privateMerge:   `{"kind": "session", "id": "helper", "act": {"session": "legion-daemon:HID"}}`,
	} {
		apitest.SeedExec(t, rig.Database, "a positional record made by an agent of the foreign project",
			`update workflow_nodes set made_by = $2::text::jsonb where kind = 'step' and id = $1`, id, maker)
	}

	check := func(login, path string, wantCount int, wantSessions map[string]string) {
		t.Helper()
		target := path + "?" + url.Values{"include": {"steps"}, "key": {rig.Issue.Key}}.Encode()
		response := apitest.WantStatus(t, login+" "+target, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login), http.StatusOK)
		page := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, response)
		if len(page.Items) != 1 || page.Items[0].Key != rig.Issue.Key || page.Items[0].Steps == nil || page.Items[0].StepCount == nil {
			t.Fatalf("%s %s did not return the fixture issue with steps and step_count: %s", login, path, response.Body)
		}
		row := page.Items[0]
		if *row.StepCount != wantCount || len(*row.Steps) != wantCount {
			t.Errorf("%s %s returned %d items with step_count %d, want %d", login, path, len(*row.Steps), *row.StepCount, wantCount)
		}
		for _, raw := range *row.Steps {
			var record model.StepRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if want, ok := wantSessions[record.ID]; !ok || record.Session != want {
				t.Errorf("%s %s returned run %s with session %q, want %q", login, path, record.ID, record.Session, want)
			}
		}
		own := "/api/v2/issues/" + rig.Issue.Key
		steps := apitest.DecodeBody[nativeParityStepPage](t, apitest.WantStatus(t, login+" "+own+"/steps",
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, own+"/steps?limit=200", nil, login), http.StatusOK))
		if steps.Total != wantCount || !slices.Equal(rawTexts(steps.Items), rawTexts(*row.Steps)) {
			t.Errorf("%s reads the steps of the issue as %s of %d, want the runs of %s: %s", login, steps.Items, steps.Total, path, *row.Steps)
		}
		evidence := apitest.DecodeBody[struct {
			BlockerEvidence struct {
				Merges []json.RawMessage `json:"merges"`
			} `json:"blocker_evidence"`
		}](t, apitest.WantStatus(t, login+" "+own, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, own+"?include=blocker_evidence", nil, login), http.StatusOK))
		if _, seen := wantSessions[privateMerge]; (len(evidence.BlockerEvidence.Merges) == 1) != seen {
			t.Errorf("%s reads the merges %s of the issue, want the private one shown: %t", login, evidence.BlockerEvidence.Merges, seen)
		}
	}
	paths := []string{"/api/v2/issues", "/api/v2/projects/" + core.LegionProjectOfForTest(rig.Issue.Key) + "/issues"}
	all := map[string]string{run: positionalSession, publicSibling: "public-positional-worker", privateSibling: "private-positional-sibling", privateMerge: "private-merger"}
	for _, path := range paths {
		check("bob", path, 4, all)
	}
	apitest.SeedExec(t, rig.Database, "make the foreign project's records private",
		`update projects set visibility = 'private' where key = 'HID'`)
	for _, path := range paths {
		check("alice", path, 4, all)
		check("bob", path, 2, map[string]string{run: nativeSession, publicSibling: "public-positional-worker"})
	}
}

// For each reader, the steps that an issue list gives of an issue are the ones that the issue's own
// page gives the same reader, and the read of the issue's runs and its workflow number each of them the
// same. A positional record that a daemon of a project the reader does not see wrote neither hides the
// native run that shares its id nor counts, and a record that the reader sees stands in for its native
// twin. It takes the end that it lacks from a twin that the reader sees, with the session of the start
// that ended, and a native run counts from its first start with a session.
func TestIssueListStepsAreTheIssuePagesForEachReader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("check"))
	apitest.CreateTestProject(t, rig.Handler, "HID")
	const (
		hiddenTwinWorker  = "native-worker-beside-a-private-record"
		visibleTwinWorker = "native-worker-beside-a-visible-record"
		privateRecord     = "private-record-of-the-work-run"
		privateSibling    = "private-sibling-record"
		ownRecord         = "own-record-of-the-check-run"
		publicSibling     = "public-sibling-record"
	)
	workTeam, checkTeam := uuid.NewString(), uuid.NewString()
	work := rig.Take(t, "work", workTeam)
	rig.Confirm(t, work, workTeam, rig.Worker(t, hiddenTwinWorker))
	check := rig.Take(t, "check", checkTeam)
	rig.Confirm(t, check, checkTeam, rig.Worker(t, visibleTwinWorker))
	privateSiblingRun, publicSiblingRun := uuid.NewString(), uuid.NewString()
	for _, step := range []struct{ id, task, session string }{
		{work, "work", privateRecord},
		{privateSiblingRun, "work", privateSibling},
		{check, "check", ownRecord},
		{publicSiblingRun, "check", publicSibling},
	} {
		apitest.WantStatus(t, "store "+step.session, rig.Call(t, http.MethodPut, "/steps/"+step.id, rig.Daemon, map[string]any{
			"task": step.task, "step": 1, "kind": "step", "role": "implementer", "generation": 1,
			"started_at": apitest.StepStart, "session": step.session,
		}), http.StatusOK)
	}
	apitest.SeedExec(t, rig.Database, "retain the records of the foreign daemon",
		`update workflow_nodes set made_by = '{"kind":"session","id":"legion-daemon:HID"}' where kind = 'step' and id = any($1)`,
		[]string{work, privateSiblingRun})

	ended := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	node := func(kind, role, task, session string, more map[string]any) string {
		t.Helper()
		id, place := uuid.NewString(), 1
		if kind == "merge" {
			place = 0
		}
		apitest.WantStatus(t, "store "+session, rig.Call(t, http.MethodPut, "/steps/"+id, rig.Daemon, apitest.WithFields(map[string]any{
			"task": task, "step": place, "kind": kind, "role": role, "generation": 1, "started_at": apitest.StepStart, "session": session,
		}, more)), http.StatusOK)
		return id
	}
	attempt := func(one listedAttempt) string {
		t.Helper()
		return one.seed(t, rig, work)
	}
	planning := attempt(listedAttempt{task: "@plan", role: "planner", plan: new(""), sessions: []string{"planning-worker"}})
	attempt(listedAttempt{task: "default/again", role: "implementer"})
	attempt(listedAttempt{task: "default/again", role: "implementer", sessions: []string{""}})
	again := attempt(listedAttempt{task: "default/again", role: "implementer", sessions: []string{"worker-of-the-first-start", ""}})
	attempt(listedAttempt{task: "default/silent", role: "implementer", sessions: []string{""}})
	openRecord := node("step", "tester", "open", "record-without-an-end", nil)
	attempt(listedAttempt{id: openRecord, task: "default/open", role: "tester", sessions: []string{"native-worker"}, ended: &ended})
	merged := node("merge", "merger", "merged", "record-without-a-pull-request", map[string]any{"ended_at": apitest.StepEnd, "result": "passed"})
	attempt(listedAttempt{id: merged, task: "generated/merger/1/default/merged", role: "merger", sessions: []string{"native-worker"}, ended: &ended, pull: 12})
	borrowed := node("step", "acceptance", "borrowed", "record-under-the-id-of-a-private-run", nil)
	attempt(listedAttempt{id: borrowed, team: "HID", task: "default/borrowed", role: "acceptance", sessions: []string{"private-native-worker"}, ended: &ended, pull: 13})
	unplanned := node("step", "tester", "unplanned", "record-of-a-plan-that-is-gone", nil)
	attempt(listedAttempt{id: unplanned, task: "default/unplanned", role: "tester", plan: new("gone"), sessions: []string{"native-worker"}})
	replanned := attempt(listedAttempt{task: "default/unplanned", role: "tester", sessions: []string{"worker-of-the-newer-run"}})
	attempt(listedAttempt{task: "default/numbered", role: "tester"})
	numbered := node("step", "tester", "numbered", "only-record-of-the-second-attempt", nil)
	attempt(listedAttempt{id: numbered, task: "default/numbered", role: "tester", sessions: []string{"native-worker"}})
	besideHidden := attempt(listedAttempt{task: "work", role: "implementer", sessions: []string{"worker-after-the-hidden-run"}})
	apitest.SeedExec(t, rig.Database, "make the foreign project private", `update projects set visibility = 'private' where key = 'HID'`)

	seen := func(session string, end *time.Time) string {
		if end == nil {
			return session + " runs"
		}
		return session + " ended " + end.UTC().Format(time.RFC3339)
	}
	both := map[string]string{
		check: seen(ownRecord, nil), publicSiblingRun: seen(publicSibling, nil),
		planning: seen("planning-worker", nil), again: seen("worker-of-the-first-start", nil),
		openRecord: seen("native-worker", &ended), merged: seen("record-without-a-pull-request", &apitest.StepEnd),
		unplanned: seen("record-of-a-plan-that-is-gone", nil), replanned: seen("worker-of-the-newer-run", nil),
		numbered: seen("only-record-of-the-second-attempt", nil), besideHidden: seen("worker-after-the-hidden-run", nil),
	}
	with := func(more map[string]string) map[string]string {
		maps.Copy(more, both)
		return more
	}

	normalized := func(t *testing.T, raw json.RawMessage) (string, model.StepRecord) {
		t.Helper()
		var fields any
		var record model.StepRecord
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		return apitest.AsJSON(t, fields), record
	}
	lists := []string{"/api/v2/issues", "/api/v2/projects/" + core.LegionProjectOfForTest(rig.Issue.Key) + "/issues"}
	for _, reader := range []struct {
		login string
		want  map[string]string
	}{
		{"alice", with(map[string]string{work: seen(privateRecord, nil), privateSiblingRun: seen(privateSibling, nil),
			borrowed: seen("private-native-worker", &ended)})},
		{"bob", with(map[string]string{work: seen(hiddenTwinWorker, nil), borrowed: seen("record-under-the-id-of-a-private-run", nil)})},
	} {
		t.Run(reader.login, func(t *testing.T) {
			read := apitest.WantStatus(t, "read the issue's steps as "+reader.login, apitest.DispatchRequest(t, rig.Handler,
				http.MethodGet, "/api/v1/issues/"+rig.Issue.Key+"/steps", nil, reader.login), http.StatusOK)
			var issuePage struct {
				Tasks []struct {
					Steps []json.RawMessage `json:"steps"`
				} `json:"tasks"`
			}
			if err := json.Unmarshal(read.Body.Bytes(), &issuePage); err != nil {
				t.Fatal(err)
			}
			var page []string
			runs, numbers := map[string]string{}, map[string]int{}
			for _, task := range issuePage.Tasks {
				for _, raw := range task.Steps {
					fields, record := normalized(t, raw)
					page = append(page, fields)
					runs[record.ID], numbers[record.ID] = seen(record.Session, record.EndedAt), record.Attempt
				}
			}
			if !maps.Equal(runs, reader.want) || len(page) != len(runs) {
				t.Errorf("the issue page gives %s %d runs, with the sessions and ends\n%v\nwant\n%v", reader.login, len(page), runs, reader.want)
			}
			every := apitest.DecodeBody[issues.IssueRuns](t, apitest.WantStatus(t, "read the issue's runs as "+reader.login,
				apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue.Key+"/runs", nil, reader.login), http.StatusOK))
			for _, run := range every.Runs {
				if number, shown := numbers[run.ID]; shown && number != run.Attempt {
					t.Errorf("the issue page gives the run of %q the number %d, and the read of the issue's runs %d", run.Session, number, run.Attempt)
				}
			}
			workflow := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the issue's workflow as "+reader.login,
				apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue.Key+"/workflow", nil, reader.login), http.StatusOK))
			inWorkflow := map[string]int{}
			for _, attempt := range workflow.Attempts {
				if attempt.Step != nil {
					inWorkflow[attempt.ID] = attempt.Step.Attempt
				}
			}
			for id, number := range inWorkflow {
				if numbers[id] != number {
					t.Errorf("the workflow gives the run of %q the number %d, and the issue page %d", runs[id], number, numbers[id])
				}
			}
			if _, shown := inWorkflow[numbered]; !shown {
				t.Error("the workflow gives no step to the attempt with the only record of its task")
			}
			for run, want := range map[string]int{again: 3, numbered: 1, besideHidden: 2} {
				if numbers[run] != want {
					t.Errorf("the issue page gives the run of %q the number %d, want %d", runs[run], numbers[run], want)
				}
			}
			for _, path := range lists {
				target := path + "?" + url.Values{"include": {"steps"}, "key": {rig.Issue.Key}}.Encode()
				response := apitest.WantStatus(t, reader.login+" "+target, apitest.DispatchRequest(t, rig.Handler,
					http.MethodGet, target, nil, reader.login), http.StatusOK)
				listed := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, response)
				if len(listed.Items) != 1 || listed.Items[0].Key != rig.Issue.Key || listed.Items[0].Steps == nil || listed.Items[0].StepCount == nil {
					t.Fatalf("%s %s did not return the issue with steps and step_count: %s", reader.login, path, response.Body)
				}
				var steps []string
				for _, raw := range *listed.Items[0].Steps {
					fields, _ := normalized(t, raw)
					steps = append(steps, fields)
				}
				if count := *listed.Items[0].StepCount; count != len(page) {
					t.Errorf("%s %s counts %d steps, want the issue page's %d", reader.login, path, count, len(page))
				}
				if !slices.Equal(steps, page) {
					t.Errorf("%s %s lists the steps\n%s\nwant the issue page's\n%s", reader.login, path,
						strings.Join(steps, "\n"), strings.Join(page, "\n"))
				}
			}
		})
	}
}

type listedAttempt struct {
	id, team, task, role string
	plan                 *string
	sessions             []string
	ended                *time.Time
	pull                 int
}

func (one listedAttempt) seed(t *testing.T, rig testserver.TaskWorkflowRig, beside string) string {
	t.Helper()
	id := cmp.Or(one.id, uuid.NewString())
	apitest.SeedExec(t, rig.Database, "the slot of "+one.task, `insert into workflow_task_slots (issue_key, task_key, task_id)
		values ($1, $2, $2) on conflict do nothing`, rig.Issue.Key, one.task)
	apitest.SeedExec(t, rig.Database, "the attempt of "+one.task, `
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select issue_key, $2::uuid, $3, $3, gen_random_uuid(), $4, coalesce($5, plan_id), plan_version, jsonb_build_object('id', $3::text, 'role', $6::text), now()
		from workflow_task_attempts where issue_key = $1 and id = $7::uuid`,
		rig.Issue.Key, id, one.task, cmp.Or(one.team, core.LegionProjectOfForTest(rig.Issue.Key)), one.plan, one.role, beside)
	for i, session := range one.sessions {
		apitest.SeedExec(t, rig.Database, "a start of "+one.task, `
			insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement, ended_at)
			values ($1, $2::uuid, $3, $2, 'task', 0, $3, $4, gen_random_uuid(),
				jsonb_strip_nulls(jsonb_build_object('repository', 'acme/widgets', 'pull_request', nullif($5::int, 0))), $6)`,
			rig.Issue.Key, id, i+1, session, one.pull, one.ended)
	}
	return id
}

type nativeStepViewerReadKey struct{}

type nativeStepViewerRead struct{ apitest.AfterTheViewerRead }

func (h *nativeStepViewerRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(nativeStepViewerReadKey{}) != h {
		return ctx
	}
	return h.AfterTheViewerRead.TraceQueryStart(ctx, conn, data)
}

func TestNativeStepsHideLaunchAfterExecutingProjectGrantRevocation(t *testing.T) {
	t.Parallel()
	checkNativeStepGrantRevocation(t, false)
}

func TestIssueStepsKeepNativeRunWhenItsPositionalRecordBecomesPrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, apitest.GraphTask("work"))
	team := uuid.NewString()
	run := rig.Take(t, "work", team)
	const nativeSession = "visible-native-worker"
	const positionalSession = "private-positional-worker"
	rig.Confirm(t, run, team, rig.Worker(t, nativeSession))
	apitest.CreateTestProject(t, rig.Handler, "HID")
	apitest.SeedExec(t, rig.Database, "make the foreign project's records private",
		`update projects set visibility = 'private' where key = 'HID'`)
	apitest.WantStatus(t, "store the positional record", rig.Call(t, http.MethodPut, "/steps/"+run, rig.Daemon, map[string]any{
		"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1,
		"started_at": apitest.StepStart, "session": positionalSession,
	}), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "retain a positional record made by the foreign daemon",
		`update workflow_nodes set made_by = '{"kind":"session","id":"legion-daemon:HID"}' where kind = 'step' and id = $1`, run)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + rig.Issue.Key + "/steps"
			for _, test := range []struct{ login, session string }{{"alice", positionalSession}, {"bob", nativeSession}} {
				response := apitest.WantStatus(t, "read steps as "+test.login, apitest.DispatchRequest(t, rig.Handler,
					http.MethodGet, path, nil, test.login), http.StatusOK)
				var records []model.StepRecord
				if version == "v1" {
					records = issues.StepRecordsOf(apitest.DecodeBody[model.IssueSteps](t, response).Tasks)
				} else {
					page := apitest.DecodeBody[core.LogPage[model.StepRecord]](t, response)
					records = page.Items
				}
				if len(records) != 1 || records[0].ID != run || records[0].Session != test.session {
					t.Errorf("%s should see one run with session %s, got %s", test.login, test.session, response.Body)
				}
			}
		})
	}
}

func TestNativeStepsHideLaunchAfterSourceProjectGrantRevocation(t *testing.T) {
	t.Parallel()
	checkNativeStepGrantRevocation(t, true)
}

func checkNativeStepGrantRevocation(t *testing.T, sourceGrant bool) {
	t.Helper()
	const lateTitle = "title written after revocation"
	type listCase struct {
		name, pattern    string
		filtered, routed bool
	}
	routes := []listCase{
		{"global", "/issues", true, false},
		{"project", "/projects/{key}/issues", true, false},
		{"dedicated", "/issues/{key}/steps", false, false},
	}
	if sourceGrant {
		routes = append(routes,
			listCase{"global-plain", "/issues", false, false},
			listCase{"project-plain", "/projects/{key}/issues", false, false},
			listCase{"global-filtered-status", "/issues", true, true},
			listCase{"project-filtered-status", "/projects/{key}/issues", true, true},
			listCase{"global-plain-status", "/issues", false, true},
			listCase{"project-plain-status", "/projects/{key}/issues", false, true},
		)
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			hook := &nativeStepViewerRead{}
			source := tracedStepParityRig(t, hook)
			executor := source
			var team, attempt string
			if sourceGrant {
				source.SetPlan(t, apitest.GraphTask("work"))
				team = uuid.NewString()
				attempt = source.Take(t, "work", team)
				apitest.SeedExec(t, source.Database, "make the source project private",
					`update projects set visibility = 'private' where key = $1`, core.LegionProjectOfForTest(source.Issue.Key))
			} else {
				executor, team, attempt = issuestest.TakeNativeStepFromPrivateTeam(t, source)
			}
			apitest.SeedSnapshotReader(t, source.Database)
			reader := testserver.TourPerson(apitest.SnapshotReader)
			grantPath := "/api/v2/projects/" + core.LegionProjectOfForTest(executor.Issue.Key) + "/access/persons/" + url.PathEscape(reader.Login)
			apitest.WantStatus(t, "read the private project's issue before the grant", executor.Call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
			apitest.WantStatus(t, "grant access to the private project", apitest.DispatchRequest(t, source.Handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
			apitest.WantStatus(t, "read the private project's issue with the grant", executor.Call(t, http.MethodGet, "/workflow", reader, nil), http.StatusOK)

			mounted := source.RequireMounted(t, http.MethodGet, route.pattern)
			key, query := source.Issue.Key, url.Values{"include": {"steps"}, "limit": {"20"}}
			if route.filtered {
				query.Set("key", source.Issue.Key)
			}
			visible := ""
			switch route.pattern {
			case "/issues":
				query.Set("project", core.LegionProjectOfForTest(key))
				if sourceGrant {
					project := source.Project(t)
					visible = testserver.CreateProjectIssue(t, source.Handler, project, "Issue still visible after revocation", "")
					query.Add("project", project)
					if route.filtered {
						query.Add("key", visible)
					}
				}
			case "/projects/{key}/issues":
				key = core.LegionProjectOfForTest(key)
			case "/issues/{key}/steps":
				query = url.Values{"limit": {"200"}}
			}
			if route.routed {
				query.Set("route_status", "no_holder")
				for _, issue := range []string{source.Issue.Key, visible} {
					if issue != "" {
						apitest.WantStatus(t, "give the fixture issue a route", apitest.DispatchRequest(t, source.Handler, http.MethodPatch,
							"/api/v1/issues/"+issue, map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
					}
				}
			}
			request := func(caller testserver.TourCaller) *http.Request {
				return source.Request(t, mounted, testserver.TourRequest{As: caller, Path: map[string]string{"key": key}, Query: query}, "")
			}
			readPage := func(what string, response *httptest.ResponseRecorder) nativeParityStepPage {
				t.Helper()
				apitest.WantStatus(t, what, response, http.StatusOK)
				if route.pattern == "/issues/{key}/steps" {
					return apitest.DecodeBody[nativeParityStepPage](t, response)
				}
				list := apitest.DecodeBody[struct {
					Items []includedStepsRow `json:"items"`
				}](t, response)
				for _, row := range list.Items {
					if row.Key == source.Issue.Key && row.Steps != nil && row.StepCount != nil {
						return nativeParityStepPage{Items: *row.Steps, Total: *row.StepCount}
					}
				}
				t.Fatalf("%s did not return the source issue with steps and step_count: %s", what, response.Body)
				return nativeParityStepPage{}
			}
			if before := readPage("read source steps before confirmation", source.Serve(request(reader))); before.Total != 0 || len(before.Items) != 0 {
				t.Fatalf("before confirmation got %d of %d steps, want zero", len(before.Items), before.Total)
			}

			worker := executor.Worker(t, "native-after-grant-revocation-worker")
			launch := source.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, executor.Daemon,
				map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.LaunchRevision(t, attempt)})
			confirmations := 0
			revoke := func() {
				apitest.WantStatus(t, "revoke access to the private project", apitest.DispatchRequest(t, source.Handler, http.MethodDelete, grantPath, nil, "alice"), http.StatusOK)
			}
			hook.Act = func() {
				revoke()
				if sourceGrant {
					apitest.SeedExec(t, source.Database, "change the source issue's title after revocation",
						`update issues set title = $2 where key = $1`, source.Issue.Key, lateTitle)
				}
				apitest.WantStatus(t, "confirm the launch after revocation", source.Serve(launch), http.StatusOK)
				confirmations++
			}
			race := func() *httptest.ResponseRecorder {
				hook.Ran.Store(false)
				hook.Armed.Store(true)
				racing := request(reader)
				response := source.Serve(racing.WithContext(context.WithValue(racing.Context(), nativeStepViewerReadKey{}, hook)))
				if !hook.Ran.Load() {
					t.Fatal("the viewer-read hook did not revoke the grant")
				}
				return response
			}
			revoked := race()
			if confirmations != 1 {
				t.Fatalf("the viewer-read hook completed %d launch confirmations, want one", confirmations)
			}
			retainedResponse := source.Serve(request(executor.Daemon))
			if sourceGrant && route.pattern != "/issues/{key}/steps" && !strings.Contains(retainedResponse.Body.String(), lateTitle) {
				t.Fatalf("retained reader did not see the title written after revocation: %s", retainedResponse.Body)
			}
			retained := readPage("read source steps with retained access", retainedResponse)
			if retained.Total != 1 || len(retained.Items) != 1 {
				t.Fatalf("retained reader got %d of %d steps, want one", len(retained.Items), retained.Total)
			}
			var step model.StepRecord
			if err := json.Unmarshal(retained.Items[0], &step); err != nil {
				t.Fatal(err)
			}
			if step.Issue != source.Issue.Key || step.ID != attempt || step.Session != worker.Token {
				t.Fatalf("retained reader did not get issue %s, attempt %s, and worker %s: %s",
					source.Issue.Key, attempt, worker.Token, retained.Items[0])
			}
			if persisted := apitest.CountRows(t, source.Database, `
				select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2 and session <> ''`,
				source.Issue.Key, attempt); persisted != 1 {
				t.Fatalf("persisted %d launches with worker sessions for attempt %s, want one", persisted, attempt)
			}
			apitest.WantStatus(t, "read the private project's issue after revocation", executor.Call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
			body := revoked.Body.String()
			if strings.Contains(body, attempt) || strings.Contains(body, worker.Token) {
				t.Errorf("revoked reader saw attempt %s or worker %s: %s", attempt, worker.Token, body)
			}
			if sourceGrant {
				requireNativeSourceStepsHidden(t, route.pattern, lateTitle, visible, 0, revoked)
				if route.pattern != "/issues/{key}/steps" {
					apitest.WantStatus(t, "restore access before the offset read", apitest.DispatchRequest(t, source.Handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
					query.Set("offset", "20")
					hook.Act = revoke
					if route.name == "global-plain" {
						query.Set("sort", "rank")
						apitest.SetBoardRank(t, source.Database, source.Issue.Key, "z")
						apitest.SetBoardRank(t, source.Database, visible, "y")
						for index := range 20 {
							earlier := testserver.CreateProjectIssue(t, source.Handler, core.LegionProjectOfForTest(visible), "Earlier visible issue "+strconv.Itoa(index+1), "")
							apitest.SetBoardRank(t, source.Database, earlier, string(rune('a'+index)))
						}
						before := readPage("read the source attempt on the second page", source.Serve(request(reader)))
						requireNativeParityStepIDs(t, "source attempt on the second page", before, []string{attempt})
						response := apitest.WantStatus(t, "read the second page through revocation", race(), http.StatusOK)
						page := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, response)
						if page.Total == nil || *page.Total != 21 || page.Offset != 20 || len(page.Items) != 1 || page.Items[0].Key != visible {
							t.Fatalf("the second page should retain only the last visible issue: %s", response.Body)
						}
						for _, withheld := range []string{lateTitle, attempt, worker.Token} {
							if strings.Contains(response.Body.String(), withheld) {
								t.Errorf("the second page exposed a revoked issue detail: %s", response.Body)
							}
						}
					} else {
						requireNativeSourceStepsHidden(t, route.pattern, lateTitle, visible, 20, race())
					}
				}
				if route.name == "project" {
					apitest.WantStatus(t, "restore access before the blank-key read", apitest.DispatchRequest(t, source.Handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
					query.Del("offset")
					query.Set("key", " ")
					requireNativeSourceStepsHidden(t, route.pattern, lateTitle, visible, 0, race())
				}
				return
			}
			hidden := readPage("read source steps with revoked executing-project access", revoked)
			if hidden.Total != 0 || len(hidden.Items) != 0 {
				t.Errorf("revoked reader got %d of %d steps, want zero: %s", len(hidden.Items), hidden.Total, body)
			}
		})
	}
}

func requireNativeSourceStepsHidden(t *testing.T, pattern, title, visible string, offset int, response *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(response.Body.String(), title) {
		t.Errorf("revoked reader received the title written after revocation: %s", response.Body)
	}
	refusal := ""
	switch pattern {
	case "/issues/{key}/steps":
		refusal = "ISSUE_NOT_FOUND"
	case "/projects/{key}/issues":
		refusal = "PROJECT_NOT_FOUND"
	}
	if refusal != "" {
		apitest.RequireRefused(t, response, http.StatusNotFound, refusal)
		fields := apitest.DecodeBody[map[string]json.RawMessage](t, response)
		for _, field := range []string{"items", "total", "steps", "step_count"} {
			if _, present := fields[field]; present {
				t.Errorf("the revoked read's refusal contains %s: %s", field, response.Body)
			}
		}
		return
	}
	page := apitest.DecodeBody[core.LogPage[includedStepsRow]](t, apitest.WantStatus(t, "read with revoked source access", response, http.StatusOK))
	wantTotal := 0
	if visible != "" {
		wantTotal = 1
	}
	wantRows := wantTotal
	if offset != 0 {
		wantRows = 0
	}
	if page.Total == nil || *page.Total != wantTotal || page.Offset != offset || len(page.Items) != wantRows {
		t.Fatalf("revoked reader got an unexpected issue page at offset %d: %s", offset, response.Body)
	}
	for _, row := range page.Items {
		if row.Key != visible || row.Steps == nil || len(*row.Steps) != 0 || row.StepCount == nil || *row.StepCount != 0 {
			t.Errorf("the page should retain only the visible issue and its empty steps: %s", response.Body)
		}
	}
}

func TestIssueListsKeepTheNativeReportOnItsAcceptingLaunch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "retro", "role": "retro"})
	team := uuid.NewString()
	attempt := rig.Take(t, "retro", team)
	worker := rig.Worker(t, "native-report-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	const summary = "Reviewed the launch"
	const reason = "The work matched the plan."
	input := map[string]any{"launch": 1, "binding_id": binding, "summary": summary, "rating": 4, "rating_reason": reason}
	saved := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, apitest.WantStatus(t, "accept a native retro report", rig.Serve(rig.ReportRequest(t, attempt, worker, input, uuid.NewString())), http.StatusOK))
	var accepted time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select created_at from events where issue_key = $1 and type = 'workflow.report.accepted'
			and payload->>'receipt' = $2 and payload->>'run' = $3`, rig.Issue.Key, saved.ID, attempt).Scan(&accepted); err != nil {
		t.Fatalf("read the acceptance event for the mounted submission: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "record distinct types for both launches", `
		update workflow_task_attempts set task = task || '{"launch_role_types":{"1":"quick-retro","2":"full-retro"}}'
		where issue_key = $1 and id = $2`, rig.Issue.Key, attempt)
	apitest.SeedExec(t, rig.Database, "record the reported launch's own end and model", `
		update workflow_run_launches set ended_at = $3, execution_model = 'reported-model', retired = true
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt, apitest.StepStart)
	apitest.SeedExec(t, rig.Database, "record a later launch without a standing report", `
		insert into workflow_run_launches
		    (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, execution_model)
		select issue_key, run_id, 2, task, kind, place, start_no, 'unreported-worker', gen_random_uuid(), 'unreported-model'
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
	reader := testserver.TourPerson("alice")
	steps := nativeParitySteps(t, rig, reader)
	if steps.Total != 1 || len(steps.Items) != 1 {
		t.Fatalf("dedicated route returned %d of %d records, want exactly one reported attempt", len(steps.Items), steps.Total)
	}
	var step model.StepRecord
	if err := json.Unmarshal(steps.Items[0], &step); err != nil {
		t.Fatal(err)
	}
	if step.ID != attempt || step.Session != worker.Token || step.Type != "quick-retro" || step.Model != "reported-model" ||
		step.Report != nil || step.Rating == nil || *step.Rating != 4 ||
		step.RatingReason == nil || *step.RatingReason != reason || step.EndedAt == nil || !step.EndedAt.Equal(accepted) {
		t.Fatalf("dedicated step lost the standing report or used another launch or end time: %s", steps.Items[0])
	}
	checkNativeStepListParity(t, rig, reader, steps, nil)
}

func TestIssueListsReadMixedPagesInAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	tour := testserver.NewRouteTourTracing(t, counter)
	project := tour.Project(t)
	daemon := testserver.OutageByItsDaemon(t, tour, project, nil).As
	want := map[string][]string{}
	titles := []string{"Tune the parser", "Upgrade the database", "Publish a release", "Review the artwork"}
	for _, title := range titles {
		key := testserver.CreateProjectIssue(t, tour.Handler, project, title, "")
		rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: key}, Daemon: daemon}
		rig.SetPlan(t, apitest.GraphTask("work"), map[string]any{"id": "tail", "role": "retro", "needs": []string{}})
		team := uuid.NewString()
		tail := rig.Take(t, "tail", team)
		worker := rig.Worker(t, "native-tail-"+key)
		binding := rig.Confirm(t, tail, team, worker)
		apitest.WantStatus(t, "accept the native-only task's report", rig.Serve(rig.ReportRequest(t, tail, worker, map[string]any{
			"launch": 1, "binding_id": binding, "summary": "Reviewed the work",
		}, uuid.NewString())), http.StatusOK)
		attempt := rig.Take(t, "work", team)
		rig.Confirm(t, attempt, team, rig.Worker(t, "native-mixed-"+key))
		historical := uuid.NewString()
		apitest.WantStatus(t, "write a historical step of the same task", rig.Call(t, http.MethodPut, "/steps/"+historical, rig.Daemon, map[string]any{
			"task": "work", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": apitest.StepStart,
		}), http.StatusOK)
		apitest.SeedExec(t, rig.Database, "read a plan version that no longer lists either task", `
			update workflow_tuples set to_id = '[]'
			where from_kind = 'plan' and kind = 'tasks' and to_kind = 'value' and asserted
				and from_id = (select plan_id from workflow_task_attempts where issue_key = $1 and id = $2)`,
			key, attempt)
		want[key] = []string{historical, attempt, tail}
	}
	for _, path := range []string{"/api/v2/issues?project=" + project, "/api/v2/projects/" + project + "/issues"} {
		var counts []int
		for _, size := range []int{1, len(titles) - 1, len(titles)} {
			target := apitest.WithQuery(path, "include=steps&limit="+strconv.Itoa(size))
			counter.TakeBatched()
			page := apitest.DecodeBody[struct {
				Items []includedStepsRow `json:"items"`
			}](t, apitest.WantStatus(t, target, apitest.CountedGet(t, tour.Handler, target), http.StatusOK))
			if len(page.Items) != size {
				t.Fatalf("%s returned %d issues, want %d", target, len(page.Items), size)
			}
			for _, row := range page.Items {
				if row.StepCount == nil || *row.StepCount != 3 || row.Steps == nil || !slices.Equal(runIDs(t, target, *row.Steps), want[row.Key]) {
					t.Fatalf("%s lost the step order for %s: want history, its native attempt, then the native-only task", target, row.Key)
				}
			}
			direct, batched := counter.TakeBatched()
			count := len(batched)
			for _, statement := range direct {
				if !strings.HasPrefix(statement, "batch of ") {
					count++
				}
			}
			reportReads := 0
			for _, statement := range append(direct, batched...) {
				if strings.Contains(statement, "from public.events") && strings.Contains(statement, "payload->>'receipt' = any(") {
					reportReads++
				}
			}
			if reportReads != 1 {
				t.Errorf("%s sent %d acceptance-event statements, want one for %d reported issues", target, reportReads, size)
			}
			counts = append(counts, count)
		}
		if counts[0] == 0 || counts[0] != counts[1] {
			t.Errorf("%s sent %v statements for one and %d mixed issues of %d, want the same nonzero number", path, counts[:2], len(titles)-1, len(titles))
		}
		if counts[2] != counts[0]-1 {
			t.Errorf("%s sent %d statements for the page that holds the whole list, want one less than the %d of a page with a next: it needs no count", path, counts[2], counts[0])
		}
	}
}

func TestIssueListsKeepCountingHistoryWhenNativeAttemptsFillThePage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	tables := []string{"issues", "workflow_task_attempts", "workflow_run_launches", "workflow_run_reports", "workflow_step_order"}
	for _, table := range tables {
		apitest.SeedExec(t, rig.Database, "keep the fixture unvacuumed", "alter table "+table+" set (autovacuum_enabled = false)")
	}
	rig.SetPlan(t, apitest.GraphTask("native"), apitest.GraphTask("history"))
	team := uuid.NewString()
	first := rig.Take(t, "native", team)
	rig.Confirm(t, first, team, rig.Worker(t, "native-full-page"))
	var later []string
	const copies, unstarted = 4096, 320
	apitest.SeedExec(t, rig.Database, "add attempt body data", `
		update workflow_task_attempts set task = task || jsonb_build_object('padding', (
			select string_agg(md5(n::text), '') from generate_series(1, 128) n
		)) where issue_key = $1 and id = $2::uuid`, rig.Issue.Key, first)
	err := rig.Database.Pool.QueryRow(t.Context(), `
		with copies as materialized (
			select ('00000000-0000-0000-0000-' || lpad(spread.n::text, 12, '0'))::uuid as id, spread.n
			from generate_series($3::int, 1, -1) as spread(n)
		), attempts as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select a.issue_key, c.id, a.task_key, a.task_id, a.team_run, a.team_project, a.plan_id,
				a.plan_version, a.task, a.started_at + least(c.n, 198) * interval '1 second'
			from workflow_task_attempts a cross join copies c
			where a.issue_key = $1 and a.id = $2::uuid
			returning id
		), launches as (
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, execution_model, placement, agent_key, durable_reports)
			select l.issue_key, a.id, l.launch, l.task, l.kind, l.place, l.start_no + c.n, l.session,
				gen_random_uuid(), l.execution_model, l.placement, l.agent_key, l.durable_reports
			from workflow_run_launches l cross join attempts a join copies c on c.id = a.id
			where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1
			returning run_id
		)
		select array_agg(l.run_id::text order by c.n)
		from launches l join copies c on c.id = l.run_id`, rig.Issue.Key, first, copies).Scan(&later)
	if err != nil || len(later) != copies {
		t.Fatalf("seed %d later attempts: inserted %d launches, error %v", copies, len(later), err)
	}
	apitest.SeedExec(t, rig.Database, "seed earlier native attempts without launches", `
		insert into workflow_task_attempts
			(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select a.issue_key, ('00000000-0000-4001-8000-' || lpad(n::text, 12, '0'))::uuid,
			a.task_key, a.task_id, a.team_run, a.team_project, a.plan_id, a.plan_version,
			a.task, a.started_at - interval '1 day'
		from workflow_task_attempts a cross join generate_series(1, $3::int) n
		where a.issue_key = $1 and a.id = $2::uuid`, rig.Issue.Key, first, unstarted)
	apitest.SeedExec(t, rig.Database, "seed attempts of other issues without launches", `
		with others as (
			insert into issues (key, project_key, number, title, status, closed_at, rank, created_by)
			select i.project_key || '-' || n, i.project_key, n, 'Other issue ' || n, 'done', now(),
				'U' || lpad(n::text, 6, '0'), i.created_by
			from issues i cross join generate_series(1001, 1300) n
			where i.key = $1
			returning key
		), slots as (
			insert into workflow_task_slots (issue_key, task_key, task_id)
			select o.key, a.task_key, a.task_id
			from others o cross join workflow_task_attempts a
			where a.issue_key = $1 and a.id = $2::uuid
			returning issue_key
		)
		insert into workflow_task_attempts
			(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		select s.issue_key, a.task_key, a.task_id, a.team_run, a.team_project, a.plan_id, a.plan_version,
			a.task, a.started_at + n * interval '1 second'
		from slots s cross join generate_series(1, 15) n cross join workflow_task_attempts a
		where a.issue_key = $1 and a.id = $2::uuid`, rig.Issue.Key, first)
	reader := testserver.TourPerson("alice")
	before := nativeParitySteps(t, rig, reader)
	if ids := runIDs(t, "dedicated steps before writing history", before.Items); before.Total != copies+1 ||
		!slices.Equal(ids, append([]string{first}, later[:199]...)) {
		t.Fatalf("dedicated steps returned %d rows of %d before history, want the first 200 of %d native attempts", len(ids), before.Total, copies+1)
	}
	for _, id := range []string{first, uuid.NewString()} {
		apitest.WantStatus(t, "write a historical step", rig.Call(t, http.MethodPut, "/steps/"+id, rig.Daemon, map[string]any{
			"task": "history", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": apitest.StepStart,
		}), http.StatusOK)
	}
	var taskForm json.RawMessage
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select attributes->'tasks' from workflow_nodes
		where kind = 'plan' and id = (select plan_id from workflow_task_attempts where issue_key = $1 and id = $2::uuid)`,
		rig.Issue.Key, first).Scan(&taskForm); err != nil {
		t.Fatalf("read the original plan's tasks: %v", err)
	}
	for _, regime := range []string{"unvacuumed", "vacuumed"} {
		if regime == "vacuumed" {
			vacuumNativeStepPlans(t, rig.Database, tables)
		}
		var visiblePages int
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select relallvisible from pg_class where oid = 'workflow_task_attempts'::regclass`).Scan(&visiblePages); err != nil {
			t.Fatalf("read the attempts' visibility map summary: %v", err)
		}
		t.Logf("%s native attempts have %d all-visible pages", regime, visiblePages)
		if (visiblePages > 0) != (regime == "vacuumed") {
			t.Fatalf("%s native attempts have an unexpected %d all-visible pages", regime, visiblePages)
		}
		t.Run(regime, func(t *testing.T) {
			for _, shape := range []struct {
				name  string
				tasks json.RawMessage
			}{
				{"task", taskForm},
				{"positional", json.RawMessage(`[{"id":"native","steps":["implementer"]}]`)},
			} {
				t.Run(shape.name, func(t *testing.T) {
					apitest.SeedExec(t, rig.Database, "select the plan form while preserving saved task versions", `
						update workflow_nodes set attributes = jsonb_set(attributes, '{tasks}', $3::jsonb)
						where kind = 'plan' and id = (select plan_id from workflow_task_attempts where issue_key = $1 and id = $2::uuid)`,
						rig.Issue.Key, first, shape.tasks)
					steps := nativeParitySteps(t, rig, reader)
					if ids := runIDs(t, "dedicated native prefix", steps.Items); steps.Total != copies+2 || !slices.Equal(ids, later[:200]) {
						t.Fatalf("dedicated steps returned %d rows of %d, want the first 200 later attempts of %d steps", len(ids), steps.Total, copies+2)
					}
					for index, item := range steps.Items {
						want := unstarted + index + 2
						var record model.StepRecord
						if err := json.Unmarshal(item, &record); err != nil || record.Attempt != want {
							t.Fatalf("dedicated native record %d has attempt %d, want %d: %v", index, record.Attempt, want, err)
						}
					}
					checkMountedNativeStepPlans(t, rig, steps, regime == "vacuumed", copies+1, unstarted+1)
				})
			}
		})
	}
}

func vacuumNativeStepPlans(t *testing.T, database *store.Store, tables []string) {
	t.Helper()
	for _, table := range tables {
		if _, err := database.Pool.Exec(t.Context(), "vacuum (analyze) "+table); err != nil {
			t.Fatalf("vacuum and analyze %s: %v", table, err)
		}
	}
}
