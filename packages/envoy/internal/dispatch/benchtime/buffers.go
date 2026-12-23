package benchtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// planForValues and genericPlan name the two plans topBuffers reads a statement under, in every
// line that logs a reading and in the error a pair fails with.
const (
	planForValues = "the plan for its values"
	genericPlan   = "the generic plan"
)

// buffersStatement is the name topBuffers prepares a statement under for its generic plan, and
// cachedPlansStatement the name ReportCachedPlans prepares one under. One statement is prepared
// under each at a time and deallocated before the next, so one name serves them all.
const (
	buffersStatement     = "benchtime_top_buffers"
	cachedPlansStatement = "benchtime_cached_plans"
)

// cachedPlanExecutions is how many times ReportCachedPlans executes a prepared statement, and
// cachedPlanLogged the first execution whose whole plan it logs. Postgres plans the first five
// executions of a prepared statement for their values and may run its generic plan from the
// sixth on, so the sixth and the seventh are the first that can show the plan a cached
// statement keeps.
const (
	cachedPlanExecutions = 7
	cachedPlanLogged     = 6
)

// PlanBuffers is one plan of a statement, run and measured under EXPLAIN (ANALYZE, BUFFERS,
// FORMAT JSON), with the shared buffers its top node hit and read, the rows that node answered
// and the execution time EXPLAIN reported. A node's buffers count every node under it, so the top
// node's are the whole statement's read: what "fewer buffer reads" is judged on, and what the top
// line of a plan read on production shows. The top node's rows are the statement's answer rows.
type PlanBuffers struct {
	// Mode names the plan: the plan for its values or the generic plan.
	Mode string
	// Hit and Read are the top node's shared buffers found in the cache and read into it.
	Hit, Read int64
	// Rows is the rows the top node answered ("Actual Rows"), which a top node always answers in
	// one loop.
	Rows int64
	// Execution is the plan's own "Execution Time", which leaves out the planning time.
	Execution time.Duration
	// Explained is EXPLAIN's whole answer, with the planning and execution times, as a log
	// prints it. Plan is its one "Plan" node (explaintest.OnePlan), as explaintest's readers and
	// a caller's own reading of the nodes take it.
	Explained, Plan json.RawMessage
}

// Shared is the top node's shared buffers, hit plus read.
func (p PlanBuffers) Shared() int64 { return p.Hit + p.Read }

// Buffers are one statement's top-node shared buffers under the two plans Postgres can run it by
// (explaintest.PlanCacheModes): ForValues, the plan made for the values it is bound to, which is
// the plan every run of a pair reads; and Generic, the plan made with no value known, which a
// prepared statement can settle on from its sixth run, as pgx prepares every statement it sends.
type Buffers struct {
	ForValues, Generic PlanBuffers
}

// Plans are the two readings, the plan for its values first.
func (b Buffers) Plans() []PlanBuffers { return []PlanBuffers{b.ForValues, b.Generic} }

// topBuffers runs statement once under EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) as the plan made
// for its values and once as the generic plan, each on the measurement connection, after the
// statement's Setup, in a transaction of its own that it rolls back, and answers the top-node
// buffers of each plan with the plan. name says which statement it is, in a failure.
//
// The generic plan is read as explaintest.AnalyzedGenericPlan reads one: the statement is
// prepared, plan_cache_mode is force_generic_plan for the transaction, and EXPLAIN runs its
// EXECUTE. An EXECUTE under EXPLAIN takes no bound parameter, so each argument is written into it
// as a literal (PreparedArguments) and the statement is prepared with the literals' types. A
// prepared statement belongs to the session rather than to the transaction, so it is deallocated
// after the rollback.
func (m *Measurement) ReadBuffers(name string, statement Statement) (Buffers, error) {
	forValues, err := m.explainBuffers(name, planForValues, "", statement)
	if err != nil {
		return Buffers{}, err
	}
	generic := statement
	generic.Setup = append(slices.Clone(statement.Setup), "set local plan_cache_mode = force_generic_plan")
	forGeneric, err := m.explainBuffers(name, genericPlan, buffersStatement, generic)
	return Buffers{ForValues: forValues, Generic: forGeneric}, err
}

// ReadBuffers is topBuffers for a caller outside the package, which logs nothing: it answers the
// top-node shared buffers, rows and execution time of statement under the plan made for its
// values and under the generic plan, so a caller prints its own line for each plan beside what
// else it records (the commit, the place, the other side's reading). name says which statement it
// is, in a failure.
func (r *Runner) ReadBuffers(t *testing.T, name string, statement Statement) Buffers {
	t.Helper()
	buffers, err := r.forTest(t).ReadBuffers(name, statement)
	if err != nil {
		t.Fatal(err)
	}
	return buffers
}

// PreparedArguments writes each of arguments as the type a statement is prepared with for it and
// the literal an EXECUTE takes in its place (sqlLiteral), in order: an EXECUTE under EXPLAIN takes
// no bound parameter. topBuffers and ReportCachedPlans prepare a measured statement with them, and
// a plan test hands them to explaintest.GenericPlan or explaintest.AnalyzedGenericPlan for the
// arguments it binds the same statement with elsewhere, rather than keeping a second list by hand.
// An argument of a type sqlLiteral writes no literal for fails t, naming name, the statement, and
// the argument's place.
func PreparedArguments(t *testing.T, name string, arguments ...any) (parameters, literals []string) {
	t.Helper()
	parameters, literals, err := preparedArguments(name, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	return parameters, literals
}

func preparedArguments(name string, arguments ...any) (parameters, literals []string, err error) {
	parameters = make([]string, 0, len(arguments))
	literals = make([]string, 0, len(arguments))
	for index, argument := range arguments {
		parameter, literal, err := sqlLiteral(argument)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: the argument $%d: %w", name, index+1, err)
		}
		parameters = append(parameters, parameter)
		literals = append(literals, literal)
	}
	return parameters, literals, nil
}

// preparedForm is statement as a PREPARE under the name prepared, with each argument's type, and
// as the EXECUTE of it that writes each argument in as a literal (PreparedArguments). name says
// which statement it is, in a failure.
func preparedForm(name, prepared string, statement Statement) (string, string, error) {
	types, literals, err := preparedArguments(name, statement.Args...)
	if err != nil {
		return "", "", err
	}
	prepare, execute := "prepare "+prepared, "execute "+prepared
	if len(types) > 0 {
		prepare += " (" + strings.Join(types, ", ") + ")"
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	return prepare + " as " + statement.SQL, execute, nil
}

// ReportCachedPlans runs each side of a pair as a prepared statement cachedPlanExecutions times on
// the measurement connection, under the session's own plan_cache_mode, as pgx runs every statement
// it prepares, and bounds nothing. Each execution is explained (EXPLAIN (ANALYZE, BUFFERS, FORMAT
// JSON) EXECUTE) after the side's Setup in a transaction it rolls back. It logs, for each
// execution, the top node's shared buffers and whether Postgres ran its generic plan or a plan
// made for the values, which pg_prepared_statements' counts of each tell after the execution, and
// from the sixth execution on the whole plan. It shows which plan each side keeps once Postgres may
// run its cached generic plan, which topBuffers, forcing one plan or the other, does not.
func (r *Runner) ReportCachedPlans(t *testing.T, name string, before, after Statement) {
	t.Helper()
	if err := r.forTest(t).ReportCachedPlans(name, before, after); err != nil {
		t.Fatal(err)
	}
}

// ReportCachedPlans reports which plan PostgreSQL chose across repeated executions of each side.
func (m *Measurement) ReportCachedPlans(name string, before, after Statement) error {
	var cacheMode string
	if err := m.Conn().QueryRow(m.ctx, "select current_setting('plan_cache_mode')").Scan(&cacheMode); err != nil {
		return fmt.Errorf("%s: read plan_cache_mode: %w", name, err)
	}
	if err := m.cachedPlans(name, beforeSide, cacheMode, before); err != nil {
		return err
	}
	return m.cachedPlans(name, afterSide, cacheMode, after)
}

// cachedPlans is one side of ReportCachedPlans. The statement is prepared once, executed
// cachedPlanExecutions times, and deallocated, a failed run's too.
func (m *Measurement) cachedPlans(name, side, cacheMode string, statement Statement) (result error) {
	ctx, conn := m.ctx, m.Conn()
	measured := name + ": " + side
	prepare, execute, err := preparedForm(measured, cachedPlansStatement, statement)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, prepare); err != nil {
		return fmt.Errorf("%s: prepare the statement: %w", measured, err)
	}
	defer func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), "deallocate "+cachedPlansStatement); err != nil {
			result = errors.Join(result, fmt.Errorf("%s: deallocate the prepared statement: %w", measured, err))
		}
	}()
	var generics int64
	for execution := 1; execution <= cachedPlanExecutions; execution++ {
		mode := fmt.Sprintf("execution %d of %d of the prepared statement, under plan_cache_mode %s", execution, cachedPlanExecutions, cacheMode)
		reading, err := m.explainBuffers(measured, mode, "", Statement{SQL: execute, Setup: statement.Setup})
		if err != nil {
			return err
		}
		var genericCount, customCount int64
		if err := conn.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where name = $1`,
			cachedPlansStatement).Scan(&genericCount, &customCount); err != nil {
			return fmt.Errorf("%s: read the plan counts of the prepared statement after %s: %w", measured, mode, err)
		}
		ran := "a plan made for its values"
		if genericCount > generics {
			ran = "its generic plan"
		}
		generics = genericCount
		line := fmt.Sprintf("%s: %s %s ran %s and reads %d shared buffers at its top node (%d hit, %d read); pg_prepared_statements counts %d generic and %d custom plans",
			name, side, mode, ran, reading.Shared(), reading.Hit, reading.Read, genericCount, customCount)
		if execution < cachedPlanLogged {
			m.logf("%s", line)
			continue
		}
		m.logf("%s, its plan:\n%s", line, reading.Explained)
	}
	return nil
}

// explainBuffers is one reading of topBuffers or of ReportCachedPlans: in a transaction it rolls
// back, it runs statement's Setup and explains statement with its arguments. Where prepared names
// a statement, it prepares statement under that name after the Setup (preparedForm) and explains
// the EXECUTE of it instead, and deallocates that name after the rollback, a failed run's too, so
// the next reading can prepare its own under the same name.
func (m *Measurement) explainBuffers(name, mode, prepared string, statement Statement) (reading PlanBuffers, result error) {
	ctx, conn := m.ctx, m.Conn()
	prepare, explained, arguments := "", statement.SQL, statement.Args
	if prepared != "" {
		var err error
		prepare, explained, err = preparedForm(name, prepared, statement)
		if err != nil {
			return PlanBuffers{}, err
		}
		arguments = nil
	}
	held := false
	defer func() {
		if !held {
			return
		}
		if _, err := conn.Exec(context.WithoutCancel(ctx), "deallocate "+prepared); err != nil {
			result = errors.Join(result, fmt.Errorf("%s: deallocate the statement %s's buffers were read under: %w", name, mode, err))
		}
	}()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return PlanBuffers{}, fmt.Errorf("%s: begin the reading of %s: %w", name, mode, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range statement.Setup {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return PlanBuffers{}, fmt.Errorf("%s: %s before the reading of %s: %w", name, setting, mode, err)
		}
	}
	if prepare != "" {
		if _, err := tx.Exec(ctx, prepare); err != nil {
			return PlanBuffers{}, fmt.Errorf("%s: prepare the statement for %s: %w", name, mode, err)
		}
		held = true
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+explained, arguments...).Scan(&raw); err != nil {
		return PlanBuffers{}, fmt.Errorf("%s: explain %s: %w", name, mode, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		return PlanBuffers{}, fmt.Errorf("%s: roll back the reading of %s: %w", name, mode, err)
	}
	return readPlanBuffers(name, mode, raw)
}

// planBuffersOf is the reading of raw, one `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)` answer, taken
// as mode: the shared buffers and the rows of its top node and the execution time it reports. A
// plan that carries no execution time is what EXPLAIN without ANALYZE answers, and a missing time
// read as zero would pass for the fastest run there is, so it fails t (executionTime).
func planBuffersOf(t testing.TB, name, mode string, raw []byte) PlanBuffers {
	t.Helper()
	buffers, err := readPlanBuffers(name, mode, raw)
	if err != nil {
		t.Fatal(err)
	}
	return buffers
}

func readPlanBuffers(name, mode string, raw []byte) (PlanBuffers, error) {
	var plans []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return PlanBuffers{}, fmt.Errorf("%s: %s: expected one EXPLAIN plan: %v:\n%s", name, mode, err, raw)
	}
	var top struct {
		Type string  `json:"Node Type"`
		Hit  float64 `json:"Shared Hit Blocks"`
		Read float64 `json:"Shared Read Blocks"`
		Rows float64 `json:"Actual Rows"`
	}
	if err := json.Unmarshal(plans[0].Plan, &top); err != nil || top.Type == "" {
		return PlanBuffers{}, fmt.Errorf("%s: %s: expected one EXPLAIN plan node: %v:\n%s", name, mode, err, raw)
	}
	execution, err := executionTime(raw)
	if err != nil {
		return PlanBuffers{}, fmt.Errorf("%s: %s: %w:\n%s", name, mode, err, raw)
	}
	return PlanBuffers{
		Mode: mode, Hit: int64(top.Hit), Read: int64(top.Read),
		Rows: int64(top.Rows), Execution: execution,
		Explained: raw, Plan: plans[0].Plan,
	}, nil
}

// executionTime is the "Execution Time" of raw, an `EXPLAIN (ANALYZE, FORMAT JSON)` answer, which
// EXPLAIN writes in milliseconds beside the plan. An answer without one is an error rather than a
// zero.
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

// sqlLiteral writes argument as the literal an EXECUTE takes in its place, with the type the
// statement is prepared with for it: a string as text, a []string as text[], a bool as boolean, a
// []int16 as smallint[], an int64 as bigint, and a time.Time as timestamptz, in UTC, or a
// *time.Time as one, null where it is nil. A time is written to the microsecond Postgres keeps,
// with the digits below it dropped as pgx drops them when it binds a time, rather than with
// nanoseconds Postgres would round, so the literal is the value the plan for its values is bound
// to. Those are the types the measured reads bind: the listing binds a string, a []string, a bool,
// a []int16 and a *time.Time (api's projectListingArguments, as listIssues binds them), the answers
// read binds a time.Time (sessionanswers' List), and the Legion facts' read of the observations
// written since binds an id and a limit (metrics' readObservationsSince). Any other type is an
// error rather than a literal of a guessed type.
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

// PairBuffers reads the top-node shared buffers of a pair's two sides under both plans
// (topBuffers), logs each reading under the name of the side it was read from, and fails t,
// through t.Errorf so the rest of the run still logs, unless the after text reads fewer buffers
// than the before text under each plan. It is the gate of a pair whose claim is fewer buffer
// reads, beside the times its Pair gates. It runs where t runs it, in no subtest of its own, and
// it answers both readings, for a caller that reads more of the plans.
func (r *Runner) PairBuffers(t *testing.T, name string, before, after Statement) (Buffers, Buffers) {
	t.Helper()
	beforeBuffers := r.ReadBuffers(t, name+": "+beforeSide, before)
	afterBuffers := r.ReadBuffers(t, name+": "+afterSide, after)
	if err := reportBufferPair(t.Logf, name, beforeBuffers, afterBuffers); err != nil {
		t.Error(err)
	}
	return beforeBuffers, afterBuffers
}

// PairBuffers reports both plans of each side and requires fewer shared buffers on both after plans.
func (m *Measurement) PairBuffers(name string, before, after Statement) (Buffers, Buffers, error) {
	a, err := m.ReadBuffers(name+": "+beforeSide, before)
	if err != nil {
		return Buffers{}, Buffers{}, err
	}
	b, err := m.ReadBuffers(name+": "+afterSide, after)
	if err != nil {
		return a, Buffers{}, err
	}
	return a, b, reportBufferPair(m.logf, name, a, b)
}

func reportBufferPair(logf func(string, ...any), name string, beforeBuffers, afterBuffers Buffers) error {
	logBuffers(logf, name, beforeSide, beforeBuffers)
	logBuffers(logf, name, afterSide, afterBuffers)
	afterPlans := afterBuffers.Plans()
	var failures error
	for index, plan := range beforeBuffers.Plans() {
		if read := afterPlans[index]; read.Shared() >= plan.Shared() {
			failures = errors.Join(failures, fmt.Errorf("%s: under %s the after text's top node reads %d shared buffers, not fewer than the before text's %d; %s",
				name, plan.Mode, read.Shared(), plan.Shared(), plansLogged(name)))
		}
	}
	return failures
}

// ReportBuffers reads the after side's buffers as PairBuffers does, logs both sides as it does,
// and bounds neither: for a candidate text, measured beside the text it may replace, that no rule
// yet holds. before is the before side's reading, which the caller has already read (PairBuffers
// answers it), so the text it may replace is not run again; it answers the after side's.
func (r *Runner) ReportBuffers(t *testing.T, name string, before Buffers, after Statement) Buffers {
	t.Helper()
	afterBuffers, err := r.forTest(t).ReportBuffers(name, before, after)
	if err != nil {
		t.Fatal(err)
	}
	return afterBuffers
}

// ReportBuffers reports a new reading beside an existing before reading, with no bound.
func (m *Measurement) ReportBuffers(name string, before Buffers, after Statement) (Buffers, error) {
	afterBuffers, err := m.ReadBuffers(name+": "+afterSide, after)
	if err != nil {
		return Buffers{}, err
	}
	logBuffers(m.logf, name, beforeSide, before)
	logBuffers(m.logf, name, afterSide, afterBuffers)
	return afterBuffers, nil
}

// AfterBuffers reads one statement's buffers as topBuffers does, logs them as PairBuffers logs
// the after side's, and bounds nothing: for a read's new work that no before text did, as
// AfterSeries times it.
func (r *Runner) AfterBuffers(t *testing.T, name string, after Statement) {
	t.Helper()
	if err := r.forTest(t).AfterBuffers(name, after); err != nil {
		t.Fatal(err)
	}
}

// AfterBuffers reports the after side's buffer counts and plans, with no bound.
func (m *Measurement) AfterBuffers(name string, after Statement) error {
	buffers, err := m.ReadBuffers(name+": "+afterSide, after)
	if err != nil {
		return err
	}
	logBuffers(m.logf, name, afterSide, buffers)
	return nil
}

// logBuffers is the one line each plan's buffers are reported in, with the plan, so that a count
// can never reach a log without the side and the plan it was read from.
func logBuffers(logf func(string, ...any), name, side string, buffers Buffers) {
	for _, plan := range buffers.Plans() {
		logf("%s: %s under %s reads %d shared buffers at its top node (%d hit, %d read), its plan:\n%s",
			name, side, plan.Mode, plan.Shared(), plan.Hit, plan.Read, plan.Explained)
	}
}
