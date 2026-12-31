//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const visibilityPageFunction = "dispatch_end_visible"
const visibilityPageAutoFunction = "pg_temp.filtered_page_visibility_auto"

type visibilityPageStatement struct {
	sql  string
	args []any
}

type visibilityPageCapture struct {
	mu       sync.Mutex
	settings map[*pgx.Conn][]visibilityPageStatement
	page     visibilityPageStatement
	applied  []visibilityPageStatement
}

func (c *visibilityPageCapture) record(conn *pgx.Conn, sql string, args []any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings == nil || c.page.sql != "" {
		return
	}
	trimmed := strings.TrimSpace(sql)
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "begin" || strings.HasPrefix(lower, "begin "):
		delete(c.settings, conn)
	case strings.HasPrefix(lower, "set ") || strings.HasPrefix(lower, "select set_config("):
		c.settings[conn] = append(c.settings[conn], visibilityPageStatement{sql, slices.Clone(args)})
	case strings.HasPrefix(trimmed, "with q as not materialized (") && strings.Contains(trimmed, "p.passage_score is null"):
		c.page = visibilityPageStatement{sql, slices.Clone(args)}
		c.applied = slices.Clone(c.settings[conn])
	}
}

func (c *visibilityPageCapture) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.record(conn, data.SQL, data.Args)
	return ctx
}

func (*visibilityPageCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *visibilityPageCapture) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		c.record(conn, query.SQL, query.Arguments)
	}
	return ctx
}

func (*visibilityPageCapture) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*visibilityPageCapture) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

// visibilityPageArgs splits the arguments of a captured function call at depth zero.
func visibilityPageArgs(text string) (args []string, end int, err error) {
	var depth, start int
	var quoted bool
	for i, ch := range text {
		if ch == '\'' {
			quoted = !quoted
		} else if !quoted {
			switch ch {
			case '(':
				depth++
			case ')':
				if depth == 0 {
					return append(args, strings.TrimSpace(text[start:i])), i + 1, nil
				}
				depth--
			case ',':
				if depth == 0 {
					args = append(args, strings.TrimSpace(text[start:i]))
					start = i + 1
				}
			}
		}
	}
	return nil, 0, fmt.Errorf("visibility call has no closing parenthesis")
}

func visibilityInlinePage(sql, body string) (string, int, error) {
	const call = visibilityPageFunction + "("
	var query strings.Builder
	var count int
	for {
		before, rest, found := strings.Cut(sql, call)
		query.WriteString(before)
		if !found {
			return query.String(), count, nil
		}
		args, end, err := visibilityPageArgs(rest)
		if err != nil || len(args) != 3 || !strings.HasSuffix(args[0], ")::text") || !strings.HasSuffix(args[1], ")::text") || !strings.HasSuffix(args[2], "::jsonb") {
			return "", 0, fmt.Errorf("visibility site %d is not the expected kind, address and viewer: %v", count+1, err)
		}
		kind := strings.TrimSuffix(strings.TrimPrefix(args[0], "("), ")::text")
		address := strings.TrimSuffix(strings.TrimPrefix(args[1], "("), ")::text")
		query.WriteString(strings.NewReplacer("end_kind", kind, "end_id", address, "end_viewer", args[2]).Replace(body))
		sql = rest[end:]
		count++
	}
}

type visibilityPageMode struct {
	label, setting, query string
	generic               bool
}

func measureFilteredVisibilityPage(t *testing.T, cfg *pgx.ConnConfig, settings []visibilityPageStatement, source string, mode visibilityPageMode, args []any, round int) [][]any {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatalf("%s: open a fresh measurement connection: %v", mode.label, err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if strings.Contains(mode.query, visibilityPageAutoFunction) {
		create := "create function " + visibilityPageAutoFunction + "(end_kind text, end_id text, end_viewer jsonb) returns boolean language plpgsql stable parallel safe as $probe$" + source + "$probe$"
		if _, err := conn.Exec(ctx, create); err != nil {
			t.Fatalf("%s: create the function without its planning override: %v", mode.label, err)
		}
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", mode.label, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.sql, setting.args...); err != nil {
			t.Fatalf("%s: replay a captured session setting: %v", mode.label, err)
		}
	}
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode.setting); err != nil {
		t.Fatalf("%s: set the outer planning mode: %v", mode.label, err)
	}
	prepared, err := tx.Prepare(ctx, "filtered_page", mode.query)
	if err != nil || len(prepared.ParamOIDs) != len(args) {
		t.Fatalf("%s: prepare actual SQL with %d arguments: %v", mode.label, len(args), err)
	}
	placeholders := make([]string, len(args))
	bindings := []any{pgx.QueryExecModeSimpleProtocol}
	for i, arg := range args {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		encoded, err := conn.TypeMap().Encode(prepared.ParamOIDs[i], pgx.TextFormatCode, arg, nil)
		if err != nil {
			t.Fatalf("%s: encode argument %d: %v", mode.label, i+1, err)
		}
		if encoded == nil {
			bindings = append(bindings, nil)
		} else {
			bindings = append(bindings, string(encoded))
		}
	}
	execute := "execute filtered_page(" + strings.Join(placeholders, ",") + ")"
	for _, sample := range []string{"first", "reuse"} {
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, timing off, summary on, format json) "+execute, bindings...).Scan(&raw); err != nil {
			t.Fatalf("%s %s: analyze the prepared page: %v", mode.label, sample, err)
		}
		var plan []struct {
			Plan struct {
				ActualRows int `json:"Actual Rows"`
			} `json:"Plan"`
			Planning  float64 `json:"Planning Time"`
			Execution float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 || (sample == "first" && plan[0].Planning <= 0) || plan[0].Execution <= 0 || plan[0].Plan.ActualRows <= 0 {
			t.Fatalf("%s %s: expected nonempty measured result-page plan, got %+v (%v)", mode.label, sample, plan, err)
		}
		t.Logf("FILTERED PAGE round=%d arm=%s sample=%s plan_ms=%.6f execute_ms=%.6f rows=%d", round, mode.label, sample, plan[0].Planning, plan[0].Execution, plan[0].Plan.ActualRows)
	}
	var generic, custom int
	wantedGeneric := 0
	if mode.generic {
		wantedGeneric = 2
	}
	const counters = `select generic_plans, custom_plans from pg_prepared_statements where name = 'filtered_page'`
	if err := tx.QueryRow(ctx, counters).Scan(&generic, &custom); err != nil || generic != wantedGeneric || custom != 2-wantedGeneric {
		t.Fatalf("%s: observed generic=%d custom=%d, want generic=%d custom=%d: %v", mode.label, generic, custom, wantedGeneric, 2-wantedGeneric, err)
	}
	rows, err := tx.Query(ctx, execute, bindings...)
	if err != nil {
		t.Fatalf("%s: read the prepared page rows: %v", mode.label, err)
	}
	values, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
	if err != nil || len(values) == 0 {
		t.Fatalf("%s: expected a nonempty result page, got %d rows: %v", mode.label, len(values), err)
	}
	return values
}

func readFilteredVisibilityModes(t *testing.T) {
	trace := &visibilityPageCapture{}
	database := storetest.OpenFilled(t, filteredBaseFilled(t))
	database.Pool = storetest.Traced(t, database.Pool, trace, nil)
	world := newFilteredWorldOn(t, database)
	ctx := t.Context()
	var source string
	var config []string
	const definition = `select prosrc, proconfig from pg_proc where oid = 'public.dispatch_end_visible(text,text,jsonb)'::regprocedure`
	if err := database.Pool.QueryRow(ctx, definition).Scan(&source, &config); err != nil || !slices.Equal(config, []string{"plan_cache_mode=force_generic_plan"}) {
		t.Fatalf("the pinned migration's visibility function settings: %v (%v)", config, err)
	}
	body, ok := strings.CutPrefix(strings.TrimSpace(source), "begin\n  return ")
	if !ok || !strings.HasSuffix(body, ";\nend") {
		t.Fatal("the installed visibility function does not contain the expected one return expression")
	}
	body = strings.TrimSuffix(body, ";\nend")
	for _, kind := range []string{"document", "comment"} {
		t.Run(kind, func(t *testing.T) {
			trace.mu.Lock()
			trace.settings = map[*pgx.Conn][]visibilityPageStatement{}
			trace.page = visibilityPageStatement{}
			trace.applied = nil
			trace.mu.Unlock()
			got := world.search(t, filteredSearchOf{kind: kind, filter: filteredFilters[0], exact: 4})
			if got.err != nil || len(got.answer.Results) == 0 {
				t.Fatalf("capture the real filtered page: %d results, %v", len(got.answer.Results), got.err)
			}
			trace.mu.Lock()
			page, settings := trace.page, trace.applied
			trace.settings = nil
			trace.mu.Unlock()
			inline, sites, err := visibilityInlinePage(page.sql, body)
			if err != nil || sites == 0 || sites != strings.Count(page.sql, visibilityPageFunction+"(") || len(page.args) == 0 {
				t.Fatalf("capture visible result-page sites: %d, arguments %d: %v", sites, len(page.args), err)
			}
			queryMode := database.Pool.Config().ConnConfig.DefaultQueryExecMode
			if explicit, ok := page.args[0].(pgx.QueryExecMode); ok {
				queryMode = explicit
				page.args = page.args[1:]
			}
			moved := strings.ReplaceAll(page.sql, visibilityPageFunction+"(", visibilityPageAutoFunction+"(")
			arms := []visibilityPageMode{
				{"inline", "auto", inline, false},
				{"outer-generic", "force_generic_plan", inline, true},
				{"function", "auto", moved, false},
				{"function-and-outer-generic", "force_generic_plan", moved, true},
				{"exact-scratch-function", "auto", page.sql, false},
			}
			t.Logf("FILTERED PAGE capture kind=%s sites=%d arguments=%d settings=%d live_mode=%s", kind, sites, len(page.args), len(settings), queryMode)
			for round, order := range [][]int{{0, 1, 2, 3, 4}, {4, 3, 2, 1, 0}, {2, 0, 4, 1, 3}} {
				var expected [][]any
				for _, index := range order {
					arm := arms[index]
					rows := measureFilteredVisibilityPage(t, database.Pool.Config().ConnConfig, settings, source, arm, page.args, round+1)
					if expected == nil {
						expected = rows
					} else if !reflect.DeepEqual(rows, expected) {
						t.Fatalf("%s round %d changed the result page (%d rows versus %d)", arm.label, round+1, len(rows), len(expected))
					}
				}
				t.Logf("FILTERED PAGE parity round=%d rows=%d arms=%d", round+1, len(expected), len(arms))
			}
		})
	}
}
