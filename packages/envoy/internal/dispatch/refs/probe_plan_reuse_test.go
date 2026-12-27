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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type probeStatement struct {
	sql    string
	args   []any
	values bool
}

type statementCapture struct {
	pgx.Tx
	seen []probeStatement
}

func (c *statementCapture) note(sql string, args []any) {
	trimmed := strings.ToLower(strings.TrimSpace(sql))
	if strings.HasPrefix(trimmed, "set ") || strings.Contains(trimmed, "set_config(") {
		return
	}
	statement := probeStatement{sql: sql}
	for _, arg := range args {
		if mode, ok := arg.(pgx.QueryExecMode); ok {
			statement.values = mode != pgx.QueryExecModeCacheStatement && mode != pgx.QueryExecModeCacheDescribe
			continue
		}
		statement.args = append(statement.args, arg)
	}
	c.seen = append(c.seen, statement)
}

func (c *statementCapture) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.note(sql, args)
	return c.Tx.Query(ctx, sql, args...)
}

func (c *statementCapture) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.note(sql, args)
	return c.Tx.QueryRow(ctx, sql, args...)
}

func (c *statementCapture) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		c.note(queued.SQL, queued.Arguments)
	}
	return c.Tx.SendBatch(ctx, batch)
}

func probeInRead(t *testing.T, ctx context.Context, conn *pgxpool.Conn, settings string, read func(tx pgx.Tx)) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, settings); err != nil {
		t.Fatal(err)
	}
	read(tx)
}

func probeDrain(rows pgx.Rows) (int, error) {
	n := 0
	for rows.Next() {
		n++
	}
	rows.Close()
	return n, rows.Err()
}

func probeOneLine(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

func TestProbePlanReuseStatements(t *testing.T) {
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
	if err := database.Pool.QueryRow(ctx, `select current_setting('server_version')`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("PROBE | PostgreSQL %s", version)
	readers := []struct {
		name string
		who  model.Actor
	}{
		{"limited", model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, Sees: []string{"NEAR", "SHAPE"}, AnyPrivate: true}}},
		{"every row", model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, Sees: []string{"SHAPE"}}}},
	}
	reads := []struct {
		name, settings string
		run            func(q BatchQueryer, who model.Actor) (int, error)
	}{
		{"whole read into the issue", `select set_config('jit', 'off', true), 1`, func(q BatchQueryer, who model.Actor) (int, error) {
			edges, err := Edges(ctx, q, who, Query{Origins: closureOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: "SHAPE-1"})
			return len(edges), err
		}},
		{"backlinks read as its route sets it", ClosureTag + `select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)`, func(q BatchQueryer, who model.Actor) (int, error) {
			answer, err := Closure(ctx, q, who, "SHAPE-1", closureOrigins)
			return len(answer.LinkedFrom) + len(answer.Links), err
		}},
	}
	for _, reader := range readers {
		for _, read := range reads {
			label := reader.name + " | " + read.name
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var walls []string
			var captured []probeStatement
			for run := 1; run <= 8; run++ {
				probeInRead(t, ctx, conn, read.settings, func(tx pgx.Tx) {
					var q BatchQueryer = tx
					capture := &statementCapture{Tx: tx}
					if run == 8 {
						q = capture
					}
					start := time.Now()
					rows, err := read.run(q, reader.who)
					if err != nil {
						t.Fatalf("%s run %d: %v", label, run, err)
					}
					walls = append(walls, fmt.Sprintf("%d:%dms/%d", run, time.Since(start).Milliseconds(), rows))
					if run == 8 {
						captured = capture.seen
					}
				})
			}
			t.Logf("PROBE | %s | the read on one connection, run:wall/rows: %s", label, strings.Join(walls, " "))
			conn.Hijack().Close(ctx)

			seen := map[string]bool{}
			for index, statement := range captured {
				if seen[statement.sql] {
					continue
				}
				seen[statement.sql] = true
				head := probeOneLine(statement.sql)
				if len(head) > 220 {
					head = head[:220]
				}
				if statement.values {
					t.Logf("PROBE | %s | statement %d (%d chars) plans with its values on every run | %s", label, index, len(statement.sql), head)
					continue
				}
				replay, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				name := fmt.Sprintf("probe_%d", index)
				if _, err := replay.Conn().Prepare(ctx, name, statement.sql); err != nil {
					t.Fatalf("%s statement %d: prepare: %v | %s", label, index, err, head)
				}
				var runs []string
				generics := int64(0)
				var valuesMs, genericMs []float64
				for run := 1; run <= 7; run++ {
					probeInRead(t, ctx, replay, read.settings, func(tx pgx.Tx) {
						start := time.Now()
						rows, err := tx.Query(ctx, name, statement.args...)
						if err != nil {
							t.Fatalf("%s statement %d run %d: %v", label, index, run, err)
						}
						n, err := probeDrain(rows)
						if err != nil {
							t.Fatalf("%s statement %d run %d: %v", label, index, run, err)
						}
						ms := float64(time.Since(start).Microseconds()) / 1000
						var generic, custom int64
						if err := tx.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where name = $1`, name).Scan(&generic, &custom); err != nil {
							t.Fatal(err)
						}
						kind := "values"
						if generic > generics {
							kind = "generic"
							genericMs = append(genericMs, ms)
						} else {
							valuesMs = append(valuesMs, ms)
						}
						generics = generic
						runs = append(runs, fmt.Sprintf("%d:%s %.1fms/%d", run, kind, ms, n))
					})
				}
				replay.Hijack().Close(ctx)
				slices.Sort(valuesMs)
				slices.Sort(genericMs)
				t.Logf("PROBE | %s | statement %d (%d chars, %d args) | %s | %s", label, index, len(statement.sql), len(statement.args), strings.Join(runs, " "), head)
				slow := len(genericMs) > 0 && len(valuesMs) > 0 && genericMs[len(genericMs)/2] > 1.5*valuesMs[len(valuesMs)/2] && genericMs[len(genericMs)/2] > 20
				if !slow {
					continue
				}
				plans, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				probeInRead(t, ctx, plans, read.settings, func(tx pgx.Tx) {
					var raw []byte
					if err := tx.QueryRow(ctx, "explain (analyze, format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
						t.Fatalf("%s statement %d: explain with values: %v", label, index, err)
					}
					var timed []struct {
						Execution float64 `json:"Execution Time"`
					}
					_ = json.Unmarshal(raw, &timed)
					t.Logf("PROBE | %s | statement %d SLOW: generic median %.1fms, values median %.1fms; the plan its values give (%.1fms):\n%s", label, index,
						genericMs[len(genericMs)/2], valuesMs[len(valuesMs)/2], timed[0].Execution, explaintest.Outline(t, explaintest.OnePlan(t, raw)))
				})
				probeInRead(t, ctx, plans, read.settings, func(tx pgx.Tx) {
					var raw []byte
					if err := tx.QueryRow(ctx, "explain (generic_plan, format json) "+statement.sql, pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
						t.Logf("PROBE | %s | statement %d: explain (generic_plan): %v", label, index, err)
						return
					}
					t.Logf("PROBE | %s | statement %d: its generic plan:\n%s\nFULL SQL:\n%s", label, index, explaintest.Outline(t, explaintest.OnePlan(t, raw)), statement.sql)
				})
				plans.Release()
			}
		}
	}
}
