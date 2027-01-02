//go:build testhooks

package workflow_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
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
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedPeople(t, database, "alice", "bob")
	issue := testserver.CreateTestIssue(t, handler, "WF", "A planned issue")
	hidden := testserver.CreateTestIssue(t, handler, "PRIV", "A private planned issue")

	plan, privatePlan := "00000000-0000-4000-8000-000000000001", uuid.NewString()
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

	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	retimeWrites(t, database, "plan", plan, day.Add(10*time.Hour))
	retimeWrites(t, database, "step", implementer, day.Add(9*time.Hour+30*time.Minute))
	retimeWrites(t, database, "step", acceptance, day.Add(10*time.Hour), day.Add(24*time.Hour))
	retimeWrites(t, database, "step", privateAcceptance, day.Add(10*time.Hour))
	retimeWrites(t, database, "plan", privatePlan, day.Add(24*time.Hour-time.Microsecond))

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
	planWrite := workflowChangeRead{Node: plan, Kind: "plan", Issue: issue, ChangedAt: day.Add(10 * time.Hour)}
	acceptanceStart := workflowChangeRead{Node: acceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(10 * time.Hour)}
	privateRun := workflowChangeRead{Node: privateAcceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(10 * time.Hour)}
	privateWrite := workflowChangeRead{Node: privatePlan, Kind: "plan", Issue: hidden, ChangedAt: day.Add(24*time.Hour - time.Microsecond)}
	acceptanceEnd := workflowChangeRead{Node: acceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(24 * time.Hour)}

	runs := []workflowChangeRead{acceptanceStart, privateRun}
	slices.SortFunc(runs, func(a, b workflowChangeRead) int { return strings.Compare(a.Node, b.Node) })
	if got, _ := read("alice", "day=2026-12-07"); !same(got, []workflowChangeRead{runs[0], runs[1], planWrite, privateWrite}) {
		t.Fatalf("alice's changes of 2026-12-07 = %+v, want the two acceptance runs in the order of their ids, the plan of the same instant and the private plan",
			got)
	}
	if got, _ := read("bob", "day=2026-12-07"); !same(got, []workflowChangeRead{acceptanceStart, planWrite}) {
		t.Fatalf("bob's changes of 2026-12-07 = %+v, want none of PRIV's and none that its daemon made, since he does not see that project", got)
	}
	if got, _ := read("alice", "day=2026-12-08"); !same(got, []workflowChangeRead{acceptanceEnd}) {
		t.Fatalf("alice's changes of 2026-12-08 = %+v, want the acceptance run's end alone", got)
	}
	const list = "/api/internal/workflow-changes"
	for _, login := range []string{"alice", "bob"} {
		apitest.RequireListPagesTheWhole(t, handler, list+"?day=2026-12-07", "/api/v2/workflow-changes?day=2026-12-07", "changes", func(target string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		})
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
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list+"?day=2026-12-07", nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	for _, tc := range []struct{ query, code string }{
		{"", "INVALID_INPUT"}, {"?day=bad", "INVALID_QUERY"}, {"?day=2026-12-07&limit=201", "INVALID_INPUT"}, {"?day=2026-12-07&issue=WF-1", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

func TestTheListOfWorkflowChangesReadsItsCallerAndRowsTogether(t *testing.T) {
	t.Parallel()
	var issue string
	bob, alice := testserver.RequireListReadsItsCallerAndRowsTogether(t, testserver.TestServerOptions{Register: apptest.RegisterModules}, "/api/internal/workflow-changes?day=2026-12-07",
		func(writer http.Handler) { issue = testserver.CreateTestIssue(t, writer, "VAULT", "A planned issue") },
		func(writer http.Handler, database *store.Store) {
			plan := uuid.NewString()
			apitest.PutPlanRecordOK(t, writer, issue, plan, map[string]any{
				"actor": apitest.DaemonSessionOf("VAULT"), "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
			})
			retimeWrites(t, database, "plan", plan, time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC))
		})
	if bob.Total != 0 || alice.Total != 1 {
		t.Errorf("afterwards bob reads %d changes and alice %d, want none and one", bob.Total, alice.Total)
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
