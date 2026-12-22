package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func init() {
	readRowDrives["GET /api/v2/workflow-changes"] = rowDrive{
		target:    "/api/v2/workflow-changes?day=2026-12-07",
		statement: statementOf(`\bfrom\s+workflow_tuples\b`),
	}
	sightWalkSeeds = append(sightWalkSeeds, seedHiddenWorkflowChange)
}

// seedHiddenWorkflowChange records a write of a plan of HIDDEN's issue on 2026-12-07, the day the
// mounted walk reads workflow changes of (readRowDrives), so GET /api/v2/workflow-changes answers
// a viewer that sees HIDDEN that write, which names HIDDEN's issue, and a viewer that does not
// none of it.
func seedHiddenWorkflowChange(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "a plan of HIDDEN's issue",
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', 'sight-hidden-plan', 'plan', 'project', 'live', jsonb_build_object('issue', $1::text), '2026-12-07T12:00:00Z', '{}', 0)`, f.hidden.issue)
	seedExec(t, tour.database, "a write of that plan",
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('plan', 'sight-hidden-plan', 'issue', 'value', $1, '2026-12-07T12:00:00Z', '{}', 0)`, f.hidden.issue)
}

// workflowChangeRead is one change as GET /api/v2/workflow-changes answers it.
type workflowChangeRead struct {
	Node      string    `json:"node"`
	Kind      string    `json:"kind"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

// retimeWrites moves the writes of workflow node kind/id, oldest first, to the times given: each
// write's tuples share the time its handler stamped, which a test cannot choose.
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
		seedExec(t, database, "retime a workflow write", `update workflow_tuples set at = $4 where from_kind = $1 and from_id = $2 and at = $3`, kind, id, at, times[i])
	}
}

// GET /api/v2/workflow-changes answers each write of an issue's plan, and each write of a run of
// an acceptance step, whose time falls in the UTC day, oldest first: the node, plan or acceptance,
// its issue and the write's time. A run of another role is no change, and a write of an issue the
// caller does not see is left out. A read that lists every step, one that groups a node's writes
// into one, or one that leaves out the day's bounds or the project's visibility fails here.
func TestWorkflowChangesListThePlanAndAcceptanceWritesOfADay(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	issue := createTestIssue(t, handler, "WF", "A planned issue")
	hidden := createTestIssue(t, handler, "PRIV", "A private planned issue")

	plan, privatePlan := uuid.NewString(), uuid.NewString()
	for _, write := range []struct{ issue, project, id string }{{issue, "WF", plan}, {hidden, "PRIV", privatePlan}} {
		putPlanRecordOK(t, handler, write.issue, write.id, map[string]any{
			"actor": daemonSessionOf(write.project), "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
		})
	}
	// The daemon's session writes with the shared agent token, which sees the public projects alone
	// (access.Resolve), and the sight gate holds the plan write to that, so PRIV turns private once
	// its plan is written; every read below is made after.
	seedExec(t, database, "private project", `update projects set owner='alice',visibility='private' where key='PRIV'`)
	implementer := startRun(t, handler, "WF", issue, "a", "implementer", 1, 1, at(0))
	acceptance := startRun(t, handler, "WF", issue, "a", "acceptance", 2, 1, at(10))
	putStepOK(t, handler, issue, acceptance, map[string]any{
		"actor": daemonSessionOf("WF"), "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": at(15),
	})

	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	retimeWrites(t, database, "plan", plan, day.Add(9*time.Hour))
	retimeWrites(t, database, "step", implementer, day.Add(9*time.Hour+30*time.Minute))
	retimeWrites(t, database, "step", acceptance, day.Add(10*time.Hour), day.Add(24*time.Hour))
	retimeWrites(t, database, "plan", privatePlan, day.Add(24*time.Hour-time.Microsecond))

	read := func(login, query string) ([]workflowChangeRead, []byte) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?"+query, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s = %d %s", login, query, response.Code, response.Body.String())
		}
		var raw map[string][]map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		if keys := slices.Sorted(maps.Keys(raw)); !slices.Equal(keys, []string{"changes"}) {
			t.Fatalf("the answer's members are %v, want changes alone: %s", keys, response.Body.String())
		}
		for _, member := range raw["changes"] {
			if keys := slices.Sorted(maps.Keys(member)); !slices.Equal(keys, []string{"changed_at", "issue", "kind", "node"}) {
				t.Fatalf("a change's members are %v, want changed_at, issue, kind and node: %s", keys, response.Body.String())
			}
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
	privateWrite := workflowChangeRead{Node: privatePlan, Kind: "plan", Issue: hidden, ChangedAt: day.Add(24*time.Hour - time.Microsecond)}
	acceptanceEnd := workflowChangeRead{Node: acceptance, Kind: "acceptance", Issue: issue, ChangedAt: day.Add(24 * time.Hour)}

	if got, _ := read("alice", "day=2026-12-07"); !same(got, []workflowChangeRead{planWrite, acceptanceStart, privateWrite}) {
		t.Fatalf("alice's changes of 2026-12-07 = %+v, want the plan, the acceptance run's start and the private plan, in time order",
			got)
	}
	if got, _ := read("bob", "day=2026-12-07"); !same(got, []workflowChangeRead{planWrite, acceptanceStart}) {
		t.Fatalf("bob's changes of 2026-12-07 = %+v, want none of PRIV's, whose project he does not see", got)
	}
	if got, _ := read("alice", "day=2026-12-08"); !same(got, []workflowChangeRead{acceptanceEnd}) {
		t.Fatalf("alice's changes of 2026-12-08 = %+v, want the acceptance run's end alone", got)
	}
	if _, body := read("alice", "day=2026-12-09"); !bytes.Equal(bytes.TrimSpace(body), []byte(`{"changes":[]}`)) {
		t.Fatalf("a day with no change answered %s, want {\"changes\":[]}", body)
	}
	assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?day=2026-12-07", nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	for _, tc := range []struct{ query, code string }{
		{"", "INVALID_QUERY"},
		{"day=bad", "INVALID_QUERY"},
		{"day=2026-12-32", "INVALID_QUERY"},
		{"day=2026-12-07&issue=WF-1", "QUERY_KEY_UNKNOWN"},
	} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

// TestWorkflowChangesAnswersEachWriteOnce writes a plan and runs of its implementer and acceptance
// steps through the plan and step handlers (api/plans.go, api/steps.go), at Dispatch's own clock,
// for an issue that holds an open pull request of a repository the merge window reads. Each write
// of the plan and of the acceptance run records one pending change of result, which the window's
// journal takes and deletes (merge_window_journal_dispatch_changes); the read must still answer
// each of those writes once, with its node, kind, issue and the time the handler stamped. A write
// appends a tuple for each attribute it sets, all at that one time, so a read that answered
// tuples, not writes, answers the plan several times and fails here, and so does a read of the
// pending changes, which the journal has emptied.
func TestWorkflowChangesAnswersEachWriteOnce(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice")
	issue := createTestIssue(t, handler, "WO", "A planned issue")
	seedExec(t, database, "the merge window's read of a repository",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets', 'main', 'base', '{}', now())`)
	seedExec(t, database, "an open pull request of the issue",
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/widgets', 7, 'head-seven', 'open', $1)`, issue)
	plan := uuid.NewString()
	putPlanRecordOK(t, handler, issue, plan, map[string]any{
		"actor": daemonSessionOf("WO"), "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
	})
	implementer := startRun(t, handler, "WO", issue, "a", "implementer", 1, 1, at(0))
	acceptance := startRun(t, handler, "WO", issue, "a", "acceptance", 2, 1, at(10))
	putStepOK(t, handler, issue, acceptance, map[string]any{
		"actor": daemonSessionOf("WO"), "task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": at(15),
	})

	// The writes as the tuples hold them: each distinct time of a node is one write.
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
	seedExec(t, database, "the journal's pass over the pending changes", `select merge_window_journal_dispatch_changes()`)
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
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/workflow-changes?day="+day, nil, "alice")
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

// The day read finds its day's tuples through store.WorkflowTuplesAtIndex, which the boot builds
// after its migrations (store.BuildSearchIndexes), rather than scan every tuple: on an analyzed
// month of one issue's workflow writes, 2,880 nodes of twelve tuples each written in time order, as
// Dispatch writes them, the plan made for one day's values and the generic plan a prepared statement
// settles on each read workflow_tuples through the index and scan none of it. With the index
// dropped the boot's build reads the indexes not ready, builds that one alone, reads every index
// ready, and at its next run builds none, and the plans read through the index again. Control: with
// the index out of store's list, which the template's build then leaves out too, the plan for the
// day's values reads workflow_tuples without it, and the first check fails.
func TestTheWorkflowDayReadFindsItsDayThroughTheTimeIndex(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice")
	issue := createTestIssue(t, handler, "WFAT", "A planned issue of many writes")
	first := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	seedExec(t, database, "a month of workflow nodes", `
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select case when g % 10 = 0 then 'plan' else 'step' end, 'wfat-' || g, case when g % 10 = 0 then 'plan' else 'step' end,
		       'public', 'current', jsonb_strip_nulls(jsonb_build_object('issue', $1::text,
		         'role', case when g % 10 in (1, 2) then 'acceptance' when g % 10 = 0 then null else 'implementer' end)),
		       $2::timestamptz + make_interval(secs => g * 900), '{}', 0
		from generate_series(1, 2880) g`, issue, first)
	seedExec(t, database, "their tuples, in the order of their times", `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, case when k = 1 then 'part_of' else 'attribute_' || k end, case when k = 1 then 'issue' else 'value' end,
		       case when k = 1 then $1::text else md5(n.id || k) end, n.made_at + case when k > 6 then interval '7 minutes' else interval '0' end, '{}', 0
		from workflow_nodes n cross join generate_series(1, 12) k
		where n.id like 'wfat-%'
		order by 6, n.id, k`, issue)
	seedExec(t, database, "the planner's statistics", `analyze workflow_nodes, workflow_tuples`)
	day := first.AddDate(0, 0, 14)
	requireThroughTheIndex := func(when string) {
		t.Helper()
		var valued []byte
		if err := database.Pool.QueryRow(t.Context(), "explain (format json) "+workflowChangesStatement,
			day, day.AddDate(0, 0, 1), access.VisibilityArgument(everyProjectViewer)).Scan(&valued); err != nil {
			t.Fatalf("explain the day read with one day's values: %v", err)
		}
		for _, read := range []struct {
			name string
			plan json.RawMessage
		}{
			{"the plan for one day's values", explaintest.OnePlan(t, valued)},
			{"the generic plan", workflowDayReadGenericPlan(t, database)},
		} {
			indexed := slices.ContainsFunc(explaintest.IndexScans(t, read.plan), func(scan explaintest.IndexScan) bool {
				return scan.Index == store.WorkflowTuplesAtIndex
			})
			if !indexed || explaintest.SeqScansRelation(t, read.plan, "workflow_tuples") {
				t.Fatalf("%s, %s reads workflow_tuples other than through %s:\n%s", when, read.name, store.WorkflowTuplesAtIndex, explaintest.Outline(t, read.plan))
			}
		}
	}
	requireThroughTheIndex("with the template's indexes built")
	requireReady := func(want bool, when string) {
		t.Helper()
		if ready, err := database.SearchIndexesReady(t.Context()); err != nil || ready != want {
			t.Fatalf("%s, SearchIndexesReady answered %t, %v; want %t", when, ready, err, want)
		}
	}
	seedExec(t, database, "the loss of the time index", "drop index "+store.WorkflowTuplesAtIndex)
	requireReady(false, "with the time index dropped")
	built, err := database.BuildSearchIndexes(t.Context())
	if err != nil || !slices.Equal(built, []string{store.WorkflowTuplesAtIndex}) {
		t.Fatalf("the boot's build with the time index dropped built %q, %v; want %s alone", built, err, store.WorkflowTuplesAtIndex)
	}
	requireReady(true, "once the boot's build built the time index")
	requireThroughTheIndex("once the boot's build built the time index")
	if again, err := database.BuildSearchIndexes(t.Context()); err != nil || len(again) != 0 {
		t.Fatalf("the boot's next build built %q, %v; want none, since every index is valid", again, err)
	}
}

// workflowDayReadGenericPlan is the generic plan of the day read, its parameters unbound
// (EXPLAIN (GENERIC_PLAN)), the plan a prepared statement settles on once it stops planning for
// each request's day. It is sent as a simple query, so no value is bound.
func workflowDayReadGenericPlan(t *testing.T, database *store.Store) json.RawMessage {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	results, err := connection.Conn().PgConn().Exec(t.Context(), "explain (generic_plan, format json) "+workflowChangesStatement).ReadAll()
	if err != nil {
		t.Fatalf("explain the day read's generic plan: %v", err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain the day read's generic plan answered %d results", len(results))
	}
	return explaintest.OnePlan(t, results[0].Rows[0][0])
}
