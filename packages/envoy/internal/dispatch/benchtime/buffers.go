package benchtime

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const (
	planForValues = "the plan for its values"
	genericPlan   = "the generic plan"
)

const (
	buffersStatement     = "benchtime_top_buffers"
	cachedPlansStatement = "benchtime_cached_plans"
)

const (
	cachedPlanExecutions = 7
	cachedPlanLogged     = 6
)

type PlanBuffers struct {
	Mode            string
	Hit, Read       int64
	Rows            int64
	Execution       time.Duration
	Explained, Plan json.RawMessage
}

func (p PlanBuffers) Shared() int64 { return p.Hit + p.Read }

type Buffers struct {
	ForValues, Generic PlanBuffers
}

func (b Buffers) Plans() []PlanBuffers { return []PlanBuffers{b.ForValues, b.Generic} }

func (r *Runner) topBuffers(t *testing.T, name string, statement Statement) Buffers {
	t.Helper()
	forValues := r.explainBuffers(t, name, planForValues, "", statement)
	generic := statement
	generic.Setup = append(slices.Clone(statement.Setup), "set local plan_cache_mode = force_generic_plan")
	return Buffers{ForValues: forValues, Generic: r.explainBuffers(t, name, genericPlan, buffersStatement, generic)}
}

func (r *Runner) ReadBuffers(t *testing.T, name string, statement Statement) Buffers {
	t.Helper()
	return r.topBuffers(t, name, statement)
}

func PreparedArguments(t *testing.T, name string, arguments ...any) (parameters, literals []string) {
	t.Helper()
	parameters = make([]string, 0, len(arguments))
	literals = make([]string, 0, len(arguments))
	for index, argument := range arguments {
		parameter, literal, err := sqlLiteral(argument)
		if err != nil {
			t.Fatalf("%s: the argument $%d: %v", name, index+1, err)
		}
		parameters = append(parameters, parameter)
		literals = append(literals, literal)
	}
	return parameters, literals
}

func preparedForm(t *testing.T, name, prepared string, statement Statement) (string, string) {
	t.Helper()
	types, literals := PreparedArguments(t, name, statement.Args...)
	prepare, execute := "prepare "+prepared, "execute "+prepared
	if len(types) > 0 {
		prepare += " (" + strings.Join(types, ", ") + ")"
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	return prepare + " as " + statement.SQL, execute
}

func (r *Runner) ReportCachedPlans(t *testing.T, name string, before, after Statement) {
	t.Helper()
	ctx := context.Background()
	var cacheMode string
	if err := r.conn.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&cacheMode); err != nil {
		t.Fatalf("%s: read plan_cache_mode: %v", name, err)
	}
	r.cachedPlans(t, name, beforeSide, cacheMode, before)
	r.cachedPlans(t, name, afterSide, cacheMode, after)
}

func (r *Runner) cachedPlans(t *testing.T, name, side, cacheMode string, statement Statement) {
	t.Helper()
	ctx := context.Background()
	measured := name + ": " + side
	prepare, execute := preparedForm(t, measured, cachedPlansStatement, statement)
	if _, err := r.conn.Exec(ctx, prepare); err != nil {
		t.Fatalf("%s: prepare the statement: %v", measured, err)
	}
	defer func() {
		if _, err := r.conn.Exec(ctx, "deallocate "+cachedPlansStatement); err != nil {
			t.Errorf("%s: deallocate the prepared statement: %v", measured, err)
		}
	}()
	var generics int64
	for execution := 1; execution <= cachedPlanExecutions; execution++ {
		mode := fmt.Sprintf("execution %d of %d of the prepared statement, under plan_cache_mode %s", execution, cachedPlanExecutions, cacheMode)
		reading := r.explainBuffers(t, measured, mode, "", Statement{SQL: execute, Setup: statement.Setup})
		var genericCount, customCount int64
		if err := r.conn.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where name = $1`,
			cachedPlansStatement).Scan(&genericCount, &customCount); err != nil {
			t.Fatalf("%s: read the plan counts of the prepared statement after %s: %v", measured, mode, err)
		}
		ran := "a plan made for its values"
		if genericCount > generics {
			ran = "its generic plan"
		}
		generics = genericCount
		line := fmt.Sprintf("%s: %s %s ran %s and reads %d shared buffers at its top node (%d hit, %d read); pg_prepared_statements counts %d generic and %d custom plans",
			name, side, mode, ran, reading.Shared(), reading.Hit, reading.Read, genericCount, customCount)
		if execution < cachedPlanLogged {
			t.Log(line)
			continue
		}
		t.Logf("%s, its plan:\n%s", line, reading.Explained)
	}
}

func (r *Runner) explainBuffers(t *testing.T, name, mode, prepared string, statement Statement) PlanBuffers {
	t.Helper()
	ctx := context.Background()
	prepare, explained, arguments := "", statement.SQL, statement.Args
	if prepared != "" {
		prepare, explained = preparedForm(t, name, prepared, statement)
		arguments = nil
	}
	held := false
	defer func() {
		if !held {
			return
		}
		if _, err := r.conn.Exec(ctx, "deallocate "+prepared); err != nil {
			t.Errorf("%s: deallocate the statement %s's buffers were read under: %v", name, mode, err)
		}
	}()
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the reading of %s: %v", name, mode, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range statement.Setup {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %s before the reading of %s: %v", name, setting, mode, err)
		}
	}
	if prepare != "" {
		if _, err := tx.Exec(ctx, prepare); err != nil {
			t.Fatalf("%s: prepare the statement for %s: %v", name, mode, err)
		}
		held = true
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+explained, arguments...).Scan(&raw); err != nil {
		t.Fatalf("%s: explain %s: %v", name, mode, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("%s: roll back the reading of %s: %v", name, mode, err)
	}
	return planBuffersOf(t, name, mode, raw)
}

func planBuffersOf(t testing.TB, name, mode string, raw []byte) PlanBuffers {
	t.Helper()
	plan := explaintest.OnePlan(t, raw)
	top := explaintest.Nodes(t, plan)[0]
	execution, err := executionTime(raw)
	if err != nil {
		t.Fatalf("%s: %s: %v:\n%s", name, mode, err, raw)
	}
	return PlanBuffers{
		Mode: mode, Hit: int64(top.SharedHitBlocks), Read: int64(top.SharedReadBlocks),
		Rows: int64(top.Rows), Execution: execution,
		Explained: raw, Plan: plan,
	}
}

func executionTime(raw []byte) (time.Duration, error) {
	var plans []struct {
		Execution *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		return 0, fmt.Errorf("decode the explain answer: %w", err)
	}
	if len(plans) != 1 || plans[0].Execution == nil {
		return 0, fmt.Errorf("the explain answer carries no Execution Time")
	}
	return time.Duration(*plans[0].Execution * float64(time.Millisecond)), nil
}

func sqlLiteral(argument any) (string, string, error) {
	switch value := argument.(type) {
	case string:
		return "text", store.QuoteLiteral(value), nil
	case []string:
		quoted := make([]string, 0, len(value))
		for _, element := range value {
			quoted = append(quoted, store.QuoteLiteral(element))
		}
		return "text[]", "array[" + strings.Join(quoted, ", ") + "]::text[]", nil
	case bool:
		return "boolean", strconv.FormatBool(value), nil
	case int64:
		return "bigint", strconv.FormatInt(value, 10) + "::bigint", nil
	case []int16:
		numbers := make([]string, 0, len(value))
		for _, number := range value {
			numbers = append(numbers, strconv.Itoa(int(number)))
		}
		return "smallint[]", "array[" + strings.Join(numbers, ", ") + "]::smallint[]", nil
	case time.Time:
		return "timestamptz", store.QuoteLiteral(value.UTC().Format("2006-01-02T15:04:05.000000Z07:00")) + "::timestamptz", nil
	case *time.Time:
		if value == nil {
			return "timestamptz", "null::timestamptz", nil
		}
		return sqlLiteral(*value)
	}
	return "", "", fmt.Errorf("no literal is written for a value of type %T", argument)
}

func (r *Runner) PairBuffers(t *testing.T, name string, before, after Statement) (Buffers, Buffers) {
	t.Helper()
	beforeBuffers := r.topBuffers(t, name+": "+beforeSide, before)
	afterBuffers := r.topBuffers(t, name+": "+afterSide, after)
	logBuffers(t, name, beforeSide, beforeBuffers)
	logBuffers(t, name, afterSide, afterBuffers)
	afterPlans := afterBuffers.Plans()
	for index, plan := range beforeBuffers.Plans() {
		if read := afterPlans[index]; read.Shared() >= plan.Shared() {
			t.Errorf("%s: under %s the after text's top node reads %d shared buffers, not fewer than the before text's %d; %s",
				name, plan.Mode, read.Shared(), plan.Shared(), plansLogged(name))
		}
	}
	return beforeBuffers, afterBuffers
}

func (r *Runner) ReportBuffers(t *testing.T, name string, before Buffers, after Statement) Buffers {
	t.Helper()
	afterBuffers := r.topBuffers(t, name+": "+afterSide, after)
	logBuffers(t, name, beforeSide, before)
	logBuffers(t, name, afterSide, afterBuffers)
	return afterBuffers
}

func (r *Runner) AfterBuffers(t *testing.T, name string, after Statement) {
	t.Helper()
	logBuffers(t, name, afterSide, r.topBuffers(t, name+": "+afterSide, after))
}

func logBuffers(t *testing.T, name, side string, buffers Buffers) {
	t.Helper()
	for _, plan := range buffers.Plans() {
		t.Logf("%s: %s under %s reads %d shared buffers at its top node (%d hit, %d read), its plan:\n%s",
			name, side, plan.Mode, plan.Shared(), plan.Hit, plan.Read, plan.Explained)
	}
}
