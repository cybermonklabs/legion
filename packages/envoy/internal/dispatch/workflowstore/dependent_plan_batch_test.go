package workflowstore

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	got, err := DependentTaskPlanIssueKeysOfSources(t.Context(), database.Pool, []string{"LEG-4", "LEG-3", "LEG-2", "LEG-2"})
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
	if _, err := database.Pool.Exec(t.Context(), `update workflow_nodes set attributes = jsonb_set(attributes, '{tasks}', '"not an array"'::jsonb) where id = $1`, older.ID); err != nil {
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
