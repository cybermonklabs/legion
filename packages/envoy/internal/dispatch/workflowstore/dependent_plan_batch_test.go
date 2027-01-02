package workflowstore

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type planBatchQueries struct {
	calls          atomic.Int64
	beforePlanRead func()
	changed        sync.Once
}

func (q *planBatchQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	q.calls.Add(1)
	if q.beforePlanRead != nil && strings.Contains(data.SQL, "select t.to_id, n.id, n.attributes, n.made_at") {
		q.changed.Do(q.beforePlanRead)
	}
	return ctx
}

func (*planBatchQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestDependentPlanBatchUsesNewestPlansAndTwoReads(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedIssues(t, base.Pool, "LEG", seededIssue{"LEG-1", "todo", nil}, seededIssue{"LEG-2", "todo", nil},
		seededIssue{"LEG-3", "todo", nil}, seededIssue{"LEG-4", "todo", nil}, seededIssue{"LEG-5", "todo", nil})
	need := func(issue string) TaskNeed { return TaskNeed{Reference: "dispatch://" + issue, Issue: issue} }
	putPlan(t, base.Pool, qualifiedNeedPlan("LEG-1", 1, needingTask("old", "", need("LEG-4"))), minute(0))
	putPlan(t, base.Pool, qualifiedNeedPlan("LEG-1", 2, needingTask("current", "", need("LEG-2"), need("LEG-3"))), minute(1))
	putPlan(t, base.Pool, qualifiedNeedPlan("LEG-5", 1, needingTask("old", "", need("LEG-2"))), minute(2))
	cancelled := qualifiedNeedPlan("LEG-5", 2, []PlanTask{}...)
	cancelled.CancelAll = true
	putPlan(t, base.Pool, cancelled, minute(3))
	trace := &planBatchQueries{}
	database := storetest.Reopened(t, base, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	connection.Release()
	trace.calls.Store(0)
	got, err := DependentTaskPlanIssueKeysOfSources(t.Context(), database.Pool, []string{"LEG-5", "LEG-4", "LEG-3", "LEG-2", "LEG-2"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"LEG-2": {"LEG-1"}, "LEG-3": {"LEG-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selected dependents=%v, want %v", got, want)
	}
	if calls := trace.calls.Load(); calls != 2 {
		t.Fatalf("batch made %d reads, want one candidate and one plan read", calls)
	}
	before := trace.calls.Load()
	if empty, err := DependentTaskPlanIssueKeysOfSources(t.Context(), database.Pool, nil); err != nil || len(empty) != 0 || trace.calls.Load() != before {
		t.Fatalf("empty sources queried or failed: %v, %v", empty, err)
	}
}

func TestNewestPlansStillDecodesMalformedOlderPlans(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssues(t, database.Pool, "LEG", seededIssue{"LEG-1", "todo", nil})
	older := putPlan(t, database.Pool, qualifiedNeedPlan("LEG-1", 1, needingTask("old", "")), minute(0))
	putPlan(t, database.Pool, qualifiedNeedPlan("LEG-1", 2, needingTask("new", "")), minute(1))
	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set attributes = jsonb_set(attributes, '{tasks}', '"not an array"'::jsonb) where id = $1`, older.ID); err != nil {
		t.Fatal(err)
	}
	if plans, err := NewestPlans(t.Context(), database.Pool, []string{"LEG-1"}); err == nil || plans != nil {
		t.Fatalf("malformed historical plan was hidden: %v, %v", plans, err)
	}
	if plan, err := NewestPlan(t.Context(), database.Pool, "LEG-1"); err == nil || plan != nil {
		t.Fatalf("scalar wrapper hid malformed historical plan: %v, %v", plan, err)
	}
}

func TestNewestPlansKeepGenerationThenTimeThenIDOrdering(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssues(t, database.Pool, "LEG", seededIssue{"LEG-1", "todo", nil}, seededIssue{"LEG-2", "todo", nil})
	putPlan(t, database.Pool, defaultPlan("5a000000-0000-4000-8000-000000000000", "LEG-1", 2), minute(40))
	putPlan(t, database.Pool, defaultPlan("3a000000-0000-4000-8000-000000000000", "LEG-1", 2), minute(60))
	putPlan(t, database.Pool, defaultPlan("9a000000-0000-4000-8000-000000000000", "LEG-1", 1), minute(70))
	putPlan(t, database.Pool, defaultPlan("3b000000-0000-4000-8000-000000000000", "LEG-2", 3), minute(70))
	putPlan(t, database.Pool, defaultPlan("9b000000-0000-4000-8000-000000000000", "LEG-2", 3), minute(70))
	found, err := NewestPlans(t.Context(), database.Pool, []string{"LEG-2", "LEG-1"})
	if err != nil {
		t.Fatal(err)
	}
	if found["LEG-1"] == nil || found["LEG-2"] == nil ||
		found["LEG-1"].ID != "3a000000-0000-4000-8000-000000000000" || found["LEG-2"].ID != "9b000000-0000-4000-8000-000000000000" {
		t.Fatalf("batched newest plans changed the shared comparison: %+v", found)
	}
}

func TestDependentPlanBatchKeepsDelegationAndDropsANonTaskSuccessor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssues(t, database.Pool, "LEG", seededIssue{"LEG-1", "todo", nil}, seededIssue{"LEG-2", "todo", nil},
		seededIssue{"LEG-3", "todo", nil})
	putPlan(t, database.Pool, qualifiedNeedPlan("LEG-1", 1, PlanTask{ID: "delegate", Role: "implementer", ChildIssue: "LEG-2"}), minute(0))
	putPlan(t, database.Pool, qualifiedNeedPlan("LEG-3", 1, PlanTask{ID: "delegate", Role: "implementer", ChildIssue: "LEG-2"}), minute(1))
	putPlan(t, database.Pool, defaultPlan("9c000000-0000-4000-8000-000000000000", "LEG-3", 2), minute(2))
	found, err := DependentTaskPlanIssueKeysOfSources(t.Context(), database.Pool, []string{"LEG-2"})
	want := map[string][]string{"LEG-2": {"LEG-1"}}
	if err != nil || !reflect.DeepEqual(found, want) {
		t.Fatalf("delegated and non-task dependents=%v,%v, want %v", found, err, want)
	}
}

func TestDependentPlanBatchReadsCandidatesAndPlansFromOneSnapshot(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedIssues(t, base.Pool, "LEG", seededIssue{"LEG-1", "todo", nil}, seededIssue{"LEG-2", "todo", nil})
	need := TaskNeed{Reference: "dispatch://LEG-2", Issue: "LEG-2"}
	putPlan(t, base.Pool, qualifiedNeedPlan("LEG-1", 1, needingTask("work", "", need)), minute(0))
	trace := &planBatchQueries{beforePlanRead: func() {
		putPlan(t, base.Pool, qualifiedNeedPlan("LEG-1", 2, PlanTask{ID: "work", Role: "implementer"}), minute(1))
	}}
	database := storetest.Reopened(t, base, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	found, err := DependentTaskPlanIssueKeysOfSources(t.Context(), tx, []string{"LEG-2"})
	want := map[string][]string{"LEG-2": {"LEG-1"}}
	if err != nil || !reflect.DeepEqual(found, want) {
		t.Fatalf("plan switch changed the read snapshot: %v,%v, want %v", found, err, want)
	}
	newest, err := NewestPlan(t.Context(), base.Pool, "LEG-1")
	if err != nil || newest == nil || newest.Generation != 2 {
		t.Fatalf("concurrent plan switch was not reached: %+v,%v", newest, err)
	}
}

// TestDependentPlanBatchReadsNoPlanThatNamesNoneOfItsSources gives each plan facts beside its issue:
// without them Postgres counts the plans behind the tuples of issues right, and the index is used
// even where the statement leaves it the choice.
func TestDependentPlanBatchReadsNoPlanThatNamesNoneOfItsSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const sourceCount, otherPlans, factsOfPlan = 50, 2000, 20
	sources := make([]string, sourceCount)
	want := map[string][]string{}
	for i := range sources {
		sources[i] = fmt.Sprintf("LEG-%d", i+1)
		waiter := fmt.Sprintf("LEG-%d", 101+i)
		seedIssues(t, pool, "LEG", seededIssue{sources[i], "todo", nil}, seededIssue{waiter, "todo", nil})
		need := TaskNeed{Reference: "dispatch://" + sources[i], Issue: sources[i]}
		putPlan(t, pool, qualifiedNeedPlan(waiter, 1, needingTask("work", "", need)), minute(i))
		want[sources[i]] = []string{waiter}
	}
	if _, err := pool.Exec(ctx, `
		with other as materialized (
			select gen_random_uuid()::text as id, 'LEG-' || 1000 + n as issue, 'LEG-' || 100000 + n as needed
			from generate_series(1, $1::int) n
		), nodes as (
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select $2, id, $2, $3, $4, jsonb_build_object('issue', issue, 'tasks', jsonb_build_array(jsonb_build_object(
				'id', 'work', 'qualified_needs', jsonb_build_array(jsonb_build_object('issue', needed))))), $5, '{}', $6
			from other
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select $2, id, $7, $8, issue, $5::timestamptz, '{}'::jsonb, $6::bigint from other
		union all
		select $2, id, $9, $10, fact::text, $5, '{}', $6 from other, generate_series(1, $11::int) fact
	`, otherPlans, KindPlan, VisibilityProject, StateLive, minute(0), NoEvent, RelationPartOf, KindIssue,
		AttributeTasks, KindValue, factsOfPlan); err != nil {
		t.Fatalf("seed plans that name none of the sources: %v", err)
	}
	if _, err := pool.Exec(ctx, `analyze graph_nodes, graph_tuples`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: tx}
	found, err := DependentTaskPlanIssueKeysOfSources(ctx, recorded, sources)
	if err != nil || !reflect.DeepEqual(found, want) {
		t.Fatalf("dependents of %d sources=%v,%v, want %v", sourceCount, found, err, want)
	}
	// Each plan that the needs are read from is read once more, as the newest of its issue.
	for _, read := range []struct {
		name      string
		statement explaintest.Statement
		plans     float64
	}{
		{"the issues whose plans name a source", recorded.Sent[0], sourceCount},
		{"the needs into the sources", explaintest.Statement{SQL: QualifiedNeedsIntoStatement, Args: []any{sources}}, 2 * sourceCount},
	} {
		joined := read.statement
		joined.SQL = strings.Replace(joined.SQL, "offset 0", "", 1)
		joinedReads := 0.0
		for _, mode := range explaintest.PlanCacheModes {
			searches, plans, outline := plansSearchedAndRead(t, pool, read.statement, mode)
			if searches == 0 || plans != read.plans {
				t.Errorf("under %s %s took %.0f searches of graph_nodes_plan_attributes and read %.0f plans, want a search and %.0f plans:\n%s",
					mode, read.name, searches, plans, read.plans, outline)
			}
			_, plans, _ = plansSearchedAndRead(t, pool, joined, mode)
			joinedReads = max(joinedReads, plans)
		}
		if joinedReads <= read.plans {
			t.Errorf("control: without the first offset 0 %s read %.0f plans, so this test does not see what it prevents", read.name, joinedReads)
		}
	}
}

func plansSearchedAndRead(t *testing.T, pool *store.Pool, statement explaintest.Statement, mode string) (searches, plans float64, outline string) {
	t.Helper()
	plan := explaintest.ExplainBuffered(t, t.Context(), pool, statement, mode, "json")
	for _, scan := range explaintest.ScanReads(t, plan) {
		switch {
		case scan.Node.Index == "graph_nodes_plan_attributes":
			searches += scan.Node.Loops
		case scan.Relation == "graph_nodes":
			plans += scan.RowsRead
		}
	}
	return searches, plans, explaintest.Outline(t, plan)
}
