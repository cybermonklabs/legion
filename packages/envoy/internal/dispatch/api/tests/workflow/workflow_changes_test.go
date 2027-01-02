//go:build testhooks

package workflow_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type workflowChangeRead struct {
	Node      string    `json:"node"`
	Kind      string    `json:"kind"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

func retimeWrites(t *testing.T, database *store.Store, kind, id string, times ...time.Time) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select distinct at from workflow_tuples where from_kind = $1 and from_id = $2 order by at`, kind, id)
	if err != nil {
		t.Fatal(err)
	}
	var written []time.Time
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			t.Fatal(err)
		}
		written = append(written, at)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(written) != len(times) {
		t.Fatalf("%s %s holds %d writes, want %d", kind, id, len(written), len(times))
	}
	for i, at := range written {
		apitest.SeedExec(t, database, "retime a workflow write", `update workflow_tuples set at = $4 where from_kind = $1 and from_id = $2 and at = $3`, kind, id, at, times[i])
	}
}

func TestWorkflowChangesListThePlanAndAcceptanceWritesOfADay(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	issue := testserver.CreateTestIssue(t, handler, "WF", "A planned issue")
	hidden := testserver.CreateTestIssue(t, handler, "PRIV", "A private planned issue")

	plan, privatePlan := uuid.NewString(), uuid.NewString()
	for _, write := range []struct{ issue, project, id string }{{issue, "WF", plan}, {hidden, "PRIV", privatePlan}} {
		apitest.PutPlanRecordOK(t, handler, write.issue, write.id, map[string]any{
			"actor": apitest.DaemonSessionOf(write.project), "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
		})
	}
	apitest.SeedExec(t, database, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	implementer := apitest.StartRun(t, handler, "WF", issue, "a", "implementer", 1, 1, apitest.At(0))
	acceptance := apitest.StartRun(t, handler, "WF", issue, "a", "acceptance", 2, 1, apitest.At(10))
	apitest.PutStepOK(t, handler, issue, acceptance, map[string]any{
		"actor": apitest.DaemonSessionOf("WF"), "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": apitest.At(15),
	})
	privateAcceptance := apitest.StartRun(t, handler, "WF", issue, "a", "acceptance", 2, 1, apitest.At(20))
	apitest.SeedExec(t, database, "an acceptance run made by the private project's daemon",
		`update workflow_nodes set made_by = '{"kind": "session", "id": "legion-daemon:PRIV"}' where kind = 'step' and id = $1`, privateAcceptance)

	imported := apitest.StartRun(t, handler, "WF", issue, "a", "acceptance", 2, 1, apitest.At(30))
	apitest.PutStepOK(t, handler, issue, imported, map[string]any{
		"actor": apitest.DaemonSessionOf("WF"), "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": apitest.At(35),
	})
	open := apitest.StartRun(t, handler, "WF", issue, "a", "acceptance", 2, 1, apitest.At(40))

	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	retimeWrites(t, database, "plan", plan, day.Add(9*time.Hour))
	retimeWrites(t, database, "step", implementer, day.Add(9*time.Hour+30*time.Minute))
	retimeWrites(t, database, "step", acceptance, day.Add(10*time.Hour), day.Add(24*time.Hour))
	retimeWrites(t, database, "step", privateAcceptance, day.Add(11*time.Hour))
	retimeWrites(t, database, "step", imported, day.Add(12*time.Hour), day.Add(12*time.Hour+10*time.Minute))
	retimeWrites(t, database, "step", open, day.Add(13*time.Hour))
	retimeWrites(t, database, "plan", privatePlan, day.Add(24*time.Hour-time.Microsecond))

	session := []apitest.TaskRunStart{{Session: "worker"}}
	reportAt := func(accepted time.Time) *apitest.TaskRunReport {
		return &apitest.TaskRunReport{Launch: 1, Decision: report.TaskPass, Accepted: accepted}
	}
	seed := func(run apitest.TaskRun) string {
		t.Helper()
		run.Issue, run.TaskKey, run.Role = issue, "default/a", cmp.Or(run.Role, "acceptance")
		return apitest.SeedTaskRun(t, database, run)
	}
	seed(apitest.TaskRun{ID: imported, Started: day.Add(12 * time.Hour), Starts: session, Report: reportAt(day.Add(12*time.Hour + 10*time.Minute))})
	seed(apitest.TaskRun{ID: open, Role: "tester", Started: day.Add(13 * time.Hour), Starts: session, Report: reportAt(day.Add(13*time.Hour + 20*time.Minute))})
	reported := seed(apitest.TaskRun{Started: day.Add(14 * time.Hour), Starts: session, Report: reportAt(day.Add(24 * time.Hour))})
	lent := seed(apitest.TaskRun{Team: "PRIV", Started: day.Add(15 * time.Hour), Starts: session, Report: reportAt(day.Add(15*time.Hour + 20*time.Minute))})
	silent := seed(apitest.TaskRun{Started: day.Add(16 * time.Hour), Starts: []apitest.TaskRunStart{{Session: "worker", Ended: new(day.Add(16*time.Hour + 10*time.Minute))}, {Ended: new(day.Add(25 * time.Hour)), Retired: true}}})
	waiting := seed(apitest.TaskRun{Started: day.Add(16*time.Hour + 30*time.Minute), Starts: []apitest.TaskRunStart{{Session: "worker", Ended: new(day.Add(16*time.Hour + 40*time.Minute))}, {}}})
	seed(apitest.TaskRun{Started: day.Add(17 * time.Hour), Starts: []apitest.TaskRunStart{{Ended: new(day.Add(17*time.Hour + 10*time.Minute))}}})
	named := seed(apitest.TaskRun{Started: day.Add(17*time.Hour + 20*time.Minute), Starts: []apitest.TaskRunStart{
		{Session: "worker", Ended: new(day.Add(17*time.Hour + 30*time.Minute))}, {Ended: new(day.Add(17*time.Hour + 40*time.Minute))}},
		Report: &apitest.TaskRunReport{Launch: 2, Decision: report.TaskPass}})
	seed(apitest.TaskRun{Role: "tester", Started: day.Add(18 * time.Hour), Starts: session, Report: reportAt(day.Add(18*time.Hour + 10*time.Minute))})

	hiddenRecord := func(at time.Time) string {
		t.Helper()
		id := apitest.StartRun(t, handler, "WF", issue, "a", "acceptance", 2, 1, at)
		apitest.PutStepOK(t, handler, issue, id, map[string]any{
			"actor": apitest.DaemonSessionOf("WF"), "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
			"result": "passed", "ended_at": apitest.At(55),
		})
		apitest.SeedExec(t, database, "a record made by the private project's daemon",
			`update workflow_nodes set made_by = '{"kind": "session", "id": "legion-daemon:PRIV"}' where kind = 'step' and id = $1`, id)
		return id
	}
	apart, otherRole := hiddenRecord(apitest.At(45)), hiddenRecord(apitest.At(50))
	retimeWrites(t, database, "step", apart, day.Add(19*time.Hour), day.Add(19*time.Hour+10*time.Minute))
	retimeWrites(t, database, "step", otherRole, day.Add(20*time.Hour), day.Add(20*time.Hour+10*time.Minute))
	seed(apitest.TaskRun{ID: apart, Started: day.Add(19*time.Hour + 20*time.Minute), Starts: session, Report: reportAt(day.Add(19*time.Hour + 30*time.Minute))})
	seed(apitest.TaskRun{ID: otherRole, Role: "tester", Started: day.Add(20*time.Hour + 20*time.Minute), Starts: session, Report: reportAt(day.Add(20*time.Hour + 30*time.Minute))})

	elsewhere := testserver.CreateTestIssue(t, handler, "ELSE", "An issue with a step under the id of an acceptance of another")
	apitest.PutStepOK(t, handler, elsewhere, silent, map[string]any{
		"actor": apitest.DaemonSessionOf("ELSE"), "task": "a", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "started_at": apitest.At(50),
	})

	read := func(login, query string) ([]workflowChangeRead, []byte) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s = %d %s", login, query, response.Code, response.Body.String())
		}
		var body struct {
			Changes []workflowChangeRead `json:"changes"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		return body.Changes, response.Body.Bytes()
	}
	same := func(got, want []workflowChangeRead) bool {
		return slices.EqualFunc(got, want, func(a, b workflowChangeRead) bool {
			return a.Node == b.Node && a.Kind == b.Kind && a.Issue == b.Issue && a.ChangedAt.Equal(b.ChangedAt)
		})
	}
	planWrite := workflowChangeRead{Node: plan, Kind: "plan", Issue: issue, ChangedAt: day.Add(9 * time.Hour)}
	acceptanceStart := workflowChangeRead{Node: acceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(10 * time.Hour)}
	privateRun := workflowChangeRead{Node: privateAcceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(11 * time.Hour)}
	privateWrite := workflowChangeRead{Node: privatePlan, Kind: "plan", Issue: hidden, ChangedAt: day.Add(24*time.Hour - time.Microsecond)}
	acceptanceAt := func(run string, at time.Duration) workflowChangeRead {
		return workflowChangeRead{Node: run, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(at)}
	}
	importedStart, importedEnd := acceptanceAt(imported, 12*time.Hour), acceptanceAt(imported, 12*time.Hour+10*time.Minute)
	openStart, openEnd := acceptanceAt(open, 13*time.Hour), acceptanceAt(open, 13*time.Hour+20*time.Minute)
	reportedStart, reportedEnd := acceptanceAt(reported, 14*time.Hour), acceptanceAt(reported, 24*time.Hour)
	lentStart, lentEnd := acceptanceAt(lent, 15*time.Hour), acceptanceAt(lent, 15*time.Hour+20*time.Minute)
	silentStart, silentEnd := acceptanceAt(silent, 16*time.Hour), acceptanceAt(silent, 16*time.Hour+10*time.Minute)
	waitingStart, waitingEnd := acceptanceAt(waiting, 16*time.Hour+30*time.Minute), acceptanceAt(waiting, 16*time.Hour+40*time.Minute)
	namedStart, namedEnd := acceptanceAt(named, 17*time.Hour+20*time.Minute), acceptanceAt(named, 17*time.Hour+40*time.Minute)
	acceptanceEnd := workflowChangeRead{Node: acceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(24 * time.Hour)}

	wantAlice := []workflowChangeRead{planWrite, acceptanceStart, privateRun, importedStart, importedEnd, openStart, openEnd,
		reportedStart, lentStart, lentEnd, silentStart, silentEnd, waitingStart, waitingEnd, namedStart, namedEnd,
		acceptanceAt(apart, 19*time.Hour), acceptanceAt(apart, 19*time.Hour+10*time.Minute),
		acceptanceAt(otherRole, 20*time.Hour), acceptanceAt(otherRole, 20*time.Hour+10*time.Minute), privateWrite}
	if got, _ := read("alice", "day=2026-12-07"); !same(got, wantAlice) {
		t.Fatalf("alice's changes of 2026-12-07 = %+v, want each plan, and each acceptance with its start and its end once, in time order: %+v", got, wantAlice)
	}
	wantBob := []workflowChangeRead{planWrite, acceptanceStart, importedStart, importedEnd, openStart, openEnd, reportedStart, silentStart, silentEnd, waitingStart, waitingEnd, namedStart, namedEnd,
		acceptanceAt(apart, 19*time.Hour+20*time.Minute), acceptanceAt(apart, 19*time.Hour+30*time.Minute)}
	if got, _ := read("bob", "day=2026-12-07"); !same(got, wantBob) {
		t.Fatalf("bob's changes of 2026-12-07 = %+v, want none of PRIV's and none that its daemon made, and the run that its daemon recorded and WF's own daemon ran at the times of the attempt alone: %+v", got, wantBob)
	}
	if got, _ := read("alice", "day=2026-12-08"); len(got) != 2 || !slices.ContainsFunc(got, func(one workflowChangeRead) bool {
		return same([]workflowChangeRead{one}, []workflowChangeRead{acceptanceEnd})
	}) ||
		!slices.ContainsFunc(got, func(one workflowChangeRead) bool {
			return same([]workflowChangeRead{one}, []workflowChangeRead{reportedEnd})
		}) {
		t.Fatalf("alice's changes of 2026-12-08 = %+v, want the two ends at its first moment and no end of a start without a session: %+v and %+v", got, acceptanceEnd, reportedEnd)
	}
	if _, body := read("alice", "day=2026-12-09"); !bytes.Equal(bytes.TrimSpace(body), []byte(`{"changes":[]}`)) {
		t.Fatalf("a day with no change answered %s, want {\"changes\":[]}", body)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?day=2026-12-07", nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	for _, tc := range []struct{ query, code string }{
		{"", "INVALID_QUERY"},
		{"day=bad", "INVALID_QUERY"},
		{"day=2026-12-32", "INVALID_QUERY"},
		{"day=2026-12-07&issue=WF-1", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

func TestWorkflowChangesAnswersEachWriteOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice")
	issue := testserver.CreateTestIssue(t, handler, "WO", "A planned issue")
	apitest.SeedExec(t, database, "the merge window's read of a repository",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets', 'main', 'base', '{}', now())`)
	apitest.SeedExec(t, database, "an open pull request of the issue",
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/widgets', 7, 'head-seven', 'open', $1)`, issue)
	plan := uuid.NewString()
	apitest.PutPlanRecordOK(t, handler, issue, plan, map[string]any{
		"actor": apitest.DaemonSessionOf("WO"), "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
	})
	implementer := apitest.StartRun(t, handler, "WO", issue, "a", "implementer", 1, 1, apitest.At(0))
	acceptance := apitest.StartRun(t, handler, "WO", issue, "a", "acceptance", 2, 1, apitest.At(10))
	apitest.PutStepOK(t, handler, issue, acceptance, map[string]any{
		"actor": apitest.DaemonSessionOf("WO"), "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": apitest.At(15),
	})

	rows, err := database.Pool.Query(t.Context(), `select from_kind, from_id, at, count(*) from workflow_tuples
		where (from_kind = 'plan' and from_id = $1) or (from_kind = 'step' and from_id = $2)
		group by 1, 2, 3 order by 3, 1, 2`, plan, acceptance)
	if err != nil {
		t.Fatal(err)
	}
	var writes []workflowChangeRead
	tuples := map[string]int{}
	days := map[string]bool{}
	for rows.Next() {
		var kind, node string
		var stamped time.Time
		var count int
		if err := rows.Scan(&kind, &node, &stamped, &count); err != nil {
			t.Fatal(err)
		}
		if kind == "step" {
			kind = "acceptance"
		}
		writes = append(writes, workflowChangeRead{Node: node, Kind: kind, Issue: issue, ChangedAt: stamped.UTC()})
		tuples[node] += count
		days[stamped.UTC().Format(time.DateOnly)] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var planWrites, acceptanceWrites int
	for _, write := range writes {
		if write.Node == plan {
			planWrites++
		} else {
			acceptanceWrites++
		}
	}
	if planWrites != 1 || acceptanceWrites != 2 || tuples[plan] < 2 {
		t.Fatalf("the handlers wrote the plan %d times in %d tuples and the acceptance run %d times; this test needs one plan write of several tuples and the run's start and end",
			planWrites, tuples[plan], acceptanceWrites)
	}
	written := make([]string, len(writes))
	for i, write := range writes {
		written[i] = write.Node
	}
	nodes := func(what, statement string) []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), statement, []string{plan, implementer, acceptance})
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return read
	}
	if pending := nodes("the pending changes", `select source_id from merge_window_dispatch_changes
		where kind = 'result' and source_id = any($1) order by changed_at, id`); !slices.Equal(pending, written) {
		t.Fatalf("the writes recorded the pending changes of %v, want one for each write of the plan and the acceptance run: %v", pending, written)
	}
	apitest.SeedExec(t, database, "the journal's pass over the pending changes", `select merge_window_journal_dispatch_changes()`)
	var left int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_window_dispatch_changes`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d pending changes are left after the journal's pass (%v), want none", left, err)
	}
	if journalled := nodes("the journal", `select source_id from merge_window_events
		where repo = 'acme/widgets' and number = 7 and source = 'dispatch' and kind = 'result' and source_id = any($1)
		order by event_at, id`); !slices.Equal(journalled, written) {
		t.Fatalf("the journal holds the result rows of %v for #7, want one for each write: %v", journalled, written)
	}

	var answered []workflowChangeRead
	for _, day := range slices.Sorted(maps.Keys(days)) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?day="+day, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read of %s = %d %s", day, response.Code, response.Body.String())
		}
		var body struct {
			Changes []workflowChangeRead `json:"changes"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		for _, change := range body.Changes {
			if change.Node == implementer {
				t.Errorf("the implementer run %s was answered: %+v", implementer, change)
			}
			if change.Node == plan || change.Node == acceptance {
				answered = append(answered, change)
			}
		}
	}
	if !slices.EqualFunc(answered, writes, func(a, b workflowChangeRead) bool {
		return a.Node == b.Node && a.Kind == b.Kind && a.Issue == b.Issue && a.ChangedAt.Equal(b.ChangedAt)
	}) {
		t.Fatalf("the read answered %+v; want each write once, oldest first, as the tuples hold it: %+v", answered, writes)
	}
}
