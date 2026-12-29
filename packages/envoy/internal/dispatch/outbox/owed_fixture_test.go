package outbox

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type countBenchmarkArm struct {
	marked      bool
	path        string
	connections int
	imports     int
}

var countBenchmarkArms = []countBenchmarkArm{
	{true, "hot", 4, 3}, {false, "hot", 4, 3},
	{true, "cold", 1, 0}, {false, "cold", 1, 0},
}

func seedMixedCountBacklog(b *testing.B, database *store.Store, marked bool) {
	b.Helper()
	if _, err := database.Pool.Exec(b.Context(), "alter sequence events_id_seq increment by 2"); err != nil {
		b.Fatal(err)
	}
	seedMixedBacklog(b, database, 1000, 100, marked)
	tx, err := database.Pool.Begin(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, query := range []string{
		`set local session_replication_role = replica`,
		`insert into events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
		 select id + 1, issue_key, seq + 100, 'message.created', actor, '{"body":"published history"}', false, now(), created_at
		 from events where published_at is null`,
		`update issues set last_seq = 200 where number <= 1000`,
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		 select 'plan', 'count-plan-' || n || '-' || generation, 'plan', 'project', 'live',
		        jsonb_build_object('issue', 'TT-' || n, 'project', 'TT', 'generation', generation, 'source', 'default',
		          'tasks', jsonb_build_array(jsonb_build_object('id', 'work', 'role', 'implementer',
		            'qualified_needs', jsonb_build_array(jsonb_build_object('reference', 'dispatch://TT-' || (n % 1000 + 1),
		              'issue', 'TT-' || (n % 1000 + 1)))))),
		        now() + generation * interval '1 second', '{"kind":"user","id":"alice"}', 0
		 from generate_series(1, 1000) n, generate_series(1, 2) generation`,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		 select kind, id, 'part_of', 'issue', attributes ->> 'issue', made_at, made_by, 0
		 from workflow_nodes where kind = 'plan' and id like 'count-plan-%'`,
		`analyze issues, events, workflow_nodes, workflow_tuples`,
	} {
		if _, err := tx.Exec(b.Context(), query); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(b.Context()); err != nil {
		b.Fatal(err)
	}
	found, err := workflowstore.DependentTaskPlanIssueKeysOfSources(b.Context(), database.Pool, []string{"TT-1", "TT-1000"})
	if err != nil || len(found["TT-1"]) != 1 || found["TT-1"][0] != "TT-1000" || len(found["TT-1000"]) != 1 || found["TT-1000"][0] != "TT-999" {
		b.Fatalf("selected-plan fixture was not reached: %v, %v", found, err)
	}
	b.Log("fixture: 100000 unsent events, 100000 interleaved published events, 1000 roles, 1000 current and 1000 superseded plans")
}

func warmCountConnections(t testing.TB, pool *store.Pool, count int) {
	t.Helper()
	var held []*pgxpool.Conn
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range count {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
}

func benchmarkCountPool(b *testing.B, base *store.Store, connections int, trace pgx.QueryTracer) *store.Store {
	b.Helper()
	database := reopenCountPool(b, farStore(b, base, *backlogPostgresRTT), trace)
	warmCountConnections(b, database.Pool, connections)
	return database
}

func reopenCountPool(t testing.TB, database *store.Store, trace pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 51, 0, 0
		config.ConnConfig.Tracer = trace
	})
}

func checkedPlanDependents(t testing.TB, reached *atomic.Int64) func(context.Context, store.Queryer, []string) (map[string][]string, error) {
	t.Helper()
	return func(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
		found, err := workflowstore.DependentTaskPlanIssueKeysOfSources(ctx, q, sources)
		for _, issues := range found {
			reached.Add(int64(len(issues)))
		}
		return found, err
	}
}

func reportCountPlans(b *testing.B, database *store.Store) {
	b.Helper()
	trace := &statementTracer{}
	traced := reopenCountPool(b, database, trace)
	if err := readOwed(b.Context(), countDeps(b, traced), ampleBudget, func(ctx context.Context, reader *owedReader) error {
		ranges, err := reader.countRanges(ctx)
		if err != nil {
			return err
		}
		reader.counting, reader.bounded = true, true
		for _, bounds := range ranges {
			reader.first, reader.last = bounds.first, bounds.last
			if err := reader.open(ctx); err != nil {
				return err
			}
			if _, err := reader.tx.Exec(ctx, "close "+owedCursor); err != nil {
				return err
			}
		}
		for _, statement := range append(trace.matching("ntile(4)"), trace.matching("declare "+owedCursor)...) {
			rows, err := reader.tx.Query(ctx, "explain (analyze, buffers, format json) "+statement.sql, statement.args...)
			if err != nil {
				return err
			}
			plans, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if err != nil {
				return err
			}
			b.Logf("count plan for %s: %s", statement.sql, plans)
		}
		return nil
	}); err != nil {
		b.Fatal(fmt.Errorf("capture actual count plans: %w", err))
	}
}
