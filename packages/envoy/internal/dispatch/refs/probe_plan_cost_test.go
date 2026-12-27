package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type planCostQueryer struct {
	pgx.Tx
	t                   *testing.T
	planning, executing float64
	largest             float64
	largestChars        int
}

func (p *planCostQueryer) explain(sql string, args []any) {
	clean := make([]any, 0, len(args))
	for _, arg := range args {
		if _, mode := arg.(pgx.QueryExecMode); !mode {
			clean = append(clean, arg)
		}
	}
	var out []byte
	if err := p.Tx.QueryRow(context.Background(), `explain (analyze, summary, format json) `+sql, append([]any{pgx.QueryExecModeDescribeExec}, clean...)...).Scan(&out); err != nil {
		p.t.Fatalf("explain: %v | %.80s", err, strings.TrimSpace(sql))
	}
	var plans []struct {
		Planning  float64 `json:"Planning Time"`
		Execution float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(out, &plans); err != nil || len(plans) != 1 {
		p.t.Fatalf("decode the plan: %v", err)
	}
	p.planning += plans[0].Planning
	p.executing += plans[0].Execution
	if plans[0].Planning > p.largest {
		p.largest, p.largestChars = plans[0].Planning, len(sql)
	}
}

func (p *planCostQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.explain(sql, args)
	return p.Tx.Query(ctx, sql, args...)
}

func (p *planCostQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	p.explain(sql, args)
	return p.Tx.QueryRow(ctx, sql, args...)
}

func (p *planCostQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(queued.SQL)), "set ") {
			continue
		}
		p.explain(queued.SQL, queued.Arguments)
	}
	return p.Tx.SendBatch(ctx, batch)
}

func TestProbePlanCost(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, linkedShape)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, owner, visibility) values ('PRIV', 'PRIV', 'alice', 'alice', 'private') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := database.Pool.QueryRow(ctx, `select current_setting('server_version') || ', jit ' || current_setting('jit')`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("COST | PostgreSQL %s", version)
	readers := []struct {
		name string
		who  model.Actor
	}{
		{"limited, reads both projects of the shape", model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, Sees: []string{"NEAR", "SHAPE"}, AnyPrivate: true}}},
		{"every row", model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, Sees: []string{"SHAPE"}}}},
	}
	for _, reader := range readers {
		for _, op := range []struct {
			name, settings string
			run            func(q BatchQueryer) (int, error)
		}{
			{"backlinks read, as its route sets it", `select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)`, func(q BatchQueryer) (int, error) {
				answer, err := Closure(ctx, q, reader.who, "SHAPE-1", closureOrigins)
				return len(answer.LinkedFrom) + len(answer.Links), err
			}},
			{"whole read into the issue", `select set_config('jit', 'off', true), 1`, func(q BatchQueryer) (int, error) {
				edges, err := Edges(ctx, q, reader.who, Query{Origins: closureOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: "SHAPE-1"})
				return len(edges), err
			}},
		} {
			connection, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			inRead := func(read func(tx pgx.Tx)) {
				tx, err := connection.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, op.settings); err != nil {
					t.Fatal(err)
				}
				read(tx)
			}
			var walls []time.Duration
			rows := 0
			for range 17 {
				inRead(func(tx pgx.Tx) {
					start := time.Now()
					if rows, err = op.run(tx); err != nil {
						t.Fatalf("%s: %v", op.name, err)
					}
					walls = append(walls, time.Since(start))
				})
			}
			var plannings, executions []float64
			largest, chars := 0.0, 0
			for range 7 {
				inRead(func(tx pgx.Tx) {
					probe := &planCostQueryer{Tx: tx, t: t}
					if _, err := op.run(probe); err != nil {
						t.Fatalf("%s: %v", op.name, err)
					}
					plannings, executions = append(plannings, probe.planning), append(executions, probe.executing)
					largest, chars = probe.largest, probe.largestChars
				})
			}
			reused, err := connection.Query(ctx, `select length(statement), generic_plans, custom_plans from pg_prepared_statements
				where generic_plans + custom_plans > 5 order by length(statement) desc limit 3`)
			if err != nil {
				t.Fatal(err)
			}
			plans := ""
			for reused.Next() {
				var chars, generic, custom int
				if err := reused.Scan(&chars, &generic, &custom); err != nil {
					t.Fatal(err)
				}
				plans += fmt.Sprintf(" [%d chars: one plan reused %d times, planned %d times]", chars, generic, custom)
			}
			if err := reused.Err(); err != nil {
				t.Fatal(err)
			}
			if _, err := connection.Exec(ctx, `deallocate all`); err != nil {
				t.Fatal(err)
			}
			connection.Hijack().Close(ctx)
			first, early, warm := walls[0], slices.Clone(walls[1:5]), slices.Clone(walls[10:])
			slices.Sort(early)
			slices.Sort(warm)
			slices.Sort(plannings)
			slices.Sort(executions)
			t.Logf("COST | %s | %s | %d rows | wall: first on its connection %d ms, runs 2 to 5 from %d ms, runs 11 to 17 median %d ms (%d to %d);%s | planned afresh: planning median %.1f ms (%.1f to %.1f), execution median %.1f ms | largest statement %d chars, %.1f ms to plan",
				reader.name, op.name, rows, first.Milliseconds(), early[0].Milliseconds(), warm[3].Milliseconds(), warm[0].Milliseconds(), warm[6].Milliseconds(), plans,
				plannings[3], plannings[0], plannings[6], executions[3], chars, largest)
		}
	}
}
