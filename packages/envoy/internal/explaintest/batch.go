package explaintest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

var PlanCacheModes = []string{"force_custom_plan", "force_generic_plan"}

var NestedLoopsOnly = []string{"set local enable_hashjoin = off", "set local enable_mergejoin = off"}

type Statement struct {
	SQL  string
	Args []any
}

type Beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

type batchRecorder struct {
	pgx.Tx
	sent []Statement
}

func (r *batchRecorder) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, query := range batch.QueuedQueries {
		r.sent = append(r.sent, Statement{SQL: query.SQL, Args: query.Arguments})
	}
	return unsentBatch{}
}

type unsentBatch struct{ pgx.BatchResults }

func (unsentBatch) Close() error { return nil }

func BatchedBy(t testing.TB, send func(pgx.Tx) error) []Statement {
	t.Helper()
	recorder := &batchRecorder{}
	if err := send(recorder); err != nil {
		t.Fatalf("queue the write: %v", err)
	}
	return recorder.sent
}

type RecordedTx struct {
	pgx.Tx
	Sent []Statement
}

func (r *RecordedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.Sent = append(r.Sent, Statement{SQL: sql, Args: args})
	return r.Tx.Query(ctx, sql, args...)
}

func (r *RecordedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.Sent = append(r.Sent, Statement{SQL: sql, Args: args})
	return r.Tx.QueryRow(ctx, sql, args...)
}

func (r *RecordedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.Sent = append(r.Sent, Statement{SQL: sql, Args: args})
	return r.Tx.Exec(ctx, sql, args...)
}

func (r *RecordedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, query := range batch.QueuedQueries {
		r.Sent = append(r.Sent, Statement{SQL: query.SQL, Args: query.Arguments})
	}
	return r.Tx.SendBatch(ctx, batch)
}

func (r *RecordedTx) Holding(t testing.TB, marker string) Statement {
	t.Helper()
	var found []Statement
	for _, statement := range r.Sent {
		if strings.Contains(statement.SQL, marker) {
			found = append(found, statement)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the reader sent %d statements holding %q, want one", len(found), marker)
	}
	return found[0]
}

var preparedPlans atomic.Int64

func explainExecuted(t testing.TB, ctx context.Context, tx pgx.Tx, statement string, args []any, mode, options, format string) ([]byte, error) {
	t.Helper()
	for _, setting := range []string{"set local statement_timeout = 0", "set local plan_cache_mode = " + mode} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if len(args) > 0 {
		if _, isMode := args[0].(pgx.QueryExecMode); isMode {
			args = args[1:]
		}
	}
	name := fmt.Sprintf("explaintest_plan_%d", preparedPlans.Add(1))
	if _, err := tx.Exec(ctx, "prepare "+name+" as "+statement); err != nil {
		return nil, fmt.Errorf("prepare the statement explained: %w", err)
	}
	defer func() { _, _ = tx.Exec(context.WithoutCancel(ctx), "deallocate "+name) }()
	return explainPrepared(t, ctx, tx, name, args, mode, options, format)
}

// ExplainKept runs a statement that the connection of tx has sent before under explain analyze, with the
// plan that the connection made for it then and keeps, whatever its tables hold now.
func ExplainKept(t testing.TB, ctx context.Context, tx pgx.Tx, statement Statement) json.RawMessage {
	t.Helper()
	const mode = "force_generic_plan"
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode); err != nil {
		t.Fatalf("keep the plan of a statement: %v", err)
	}
	var name string
	var kept bool
	if err := tx.QueryRow(ctx, "select name, generic_plans > 0 and custom_plans = 0 from pg_prepared_statements where statement = $1", statement.SQL).
		Scan(&name, &kept); err != nil || !kept {
		t.Fatalf("the connection keeps no plan of a statement (%v):\n%s", err, statement.SQL)
	}
	plan, err := explainPrepared(t, ctx, tx, name, statement.Args, mode, "analyze", "json")
	if err != nil {
		t.Fatalf("%v\n%s", err, statement.SQL)
	}
	return plan
}

func explainPrepared(t testing.TB, ctx context.Context, tx pgx.Tx, name string, args []any, mode, options, format string) ([]byte, error) {
	t.Helper()
	var parameters []uint32
	if err := tx.QueryRow(ctx, "select parameter_types::oid[] from pg_prepared_statements where name = $1", name).Scan(&parameters); err != nil {
		return nil, fmt.Errorf("read the parameters of the statement explained: %w", err)
	}
	if len(parameters) != len(args) {
		return nil, fmt.Errorf("the statement takes %d parameters and was given %d arguments", len(parameters), len(args))
	}
	types := pgtype.NewMap()
	// EXECUTE takes its arguments as expressions in its own text, not as parameters of the
	// protocol, so each argument is written as a literal (quoteLiteral).
	literals := make([]string, len(args))
	for index, argument := range args {
		text, err := types.Encode(parameters[index], pgtype.TextFormatCode, argument, []byte{})
		if err != nil {
			t.Fatalf("write argument %d (%T) as a literal: %v", index+1, argument, err)
		}
		if text == nil {
			literals[index] = "null"
			continue
		}
		literals[index] = quoteLiteral(string(text))
	}
	execute := "execute " + name
	if len(literals) > 0 {
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	rows, err := tx.Query(ctx, "explain ("+options+", format "+format+") "+execute)
	if err != nil {
		return nil, fmt.Errorf("explain the statement under %s: %w", mode, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("explain the statement under %s: %w", mode, err)
	}
	answer := []byte(strings.Join(lines, "\n"))
	if format == "json" {
		return OnePlan(t, answer), nil
	}
	return answer, nil
}

// quoteLiteral writes s as a string literal that reads as s whatever the connection's
// standard_conforming_strings, by the rule of store.QuoteLiteral, which this package cannot import:
// the store's own tests import this package. A value with a backslash becomes an escape string,
// E'…', with each backslash and each quote doubled and a space before the E; any other value
// stays a plain '…' literal with its quotes doubled.
func quoteLiteral(s string) string {
	quoted := strings.ReplaceAll(s, `'`, `''`)
	if !strings.Contains(s, `\`) {
		return `'` + quoted + `'`
	}
	return ` E'` + strings.ReplaceAll(quoted, `\`, `\\`) + `'`
}

func ExplainAfter(t testing.TB, ctx context.Context, db Beginner, before []Statement, statement Statement, mode, format string) []byte {
	t.Helper()
	answer, err := explainAfter(t, ctx, db, before, statement, mode, format)
	if err != nil {
		t.Fatalf("%v\n%s", err, statement.SQL)
	}
	return answer
}

func explainAfter(t testing.TB, ctx context.Context, db Beginner, before []Statement, statement Statement, mode, format string) ([]byte, error) {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction a plan is read in: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, earlier := range before {
		if _, err := tx.Exec(ctx, earlier.SQL, earlier.Args...); err != nil {
			t.Fatalf("run a statement sent before the one explained: %v", err)
		}
	}
	for _, setting := range NestedLoopsOnly {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	return explainExecuted(t, ctx, tx, statement.SQL, statement.Args, mode, "analyze", format)
}

// ExplainEach runs statements one after the other under explain analyze. The first runs under the
// plan_cache_mode mode, and each other one under the mode that those before it leave.
func ExplainEach(t testing.TB, ctx context.Context, db Beginner, statements []Statement, mode string) []json.RawMessage {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the plans are read in: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	plans := make([]json.RawMessage, len(statements))
	for index, statement := range statements {
		if plans[index], err = explainExecuted(t, ctx, tx, statement.SQL, statement.Args, mode, "analyze", "json"); err != nil {
			t.Fatalf("%v\n%s", err, statement.SQL)
		}
		if err := tx.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&mode); err != nil {
			t.Fatalf("read how the next statement is planned: %v", err)
		}
	}
	return plans
}

func ExplainBuffered(t testing.TB, ctx context.Context, db Beginner, statement Statement, mode, format string) []byte {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction a plan is read in: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	answer, err := explainExecuted(t, ctx, tx, statement.SQL, statement.Args, mode, "analyze, buffers", format)
	if err != nil {
		t.Fatalf("%v\n%s", err, statement.SQL)
	}
	return answer
}

func UnprobedReads(t testing.TB, keys *IndexKeys, plan json.RawMessage, keyed map[string]string) (forbidden, allowed []string) {
	t.Helper()
	bitmaps := map[string][]BitmapHeapScan{}
	for relation := range keyed {
		bitmaps[relation] = BitmapHeapScans(t, plan, relation)
	}
	for _, node := range Nodes(t, plan) {
		required, isKeyed := keyed[node.Relation]
		switch {
		case node.Type == "Function Scan" || node.Type == "CTE Scan":
			read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) each", node, node.Loops, node.Rows)
			if node.Loops > 1 {
				forbidden = append(forbidden, read+": the batch is read again for each row of what drives it")
				continue
			}
			allowed = append(allowed, read)
		case node.Type == "Materialize" && node.Loops > 1:
			forbidden = append(forbidden, fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) each: a set the plan built once is read again for each row of what drives it",
				node, node.Loops, node.Rows))
		case isKeyed && node.Type != "ModifyTable":
			read := fmt.Sprintf("%s ran %.0f time(s)", node, node.Loops)
			index, cond := node.Index, node.IndexCond
			probe := node.Type == "Index Scan" || node.Type == "Index Only Scan"
			if node.Type == "Bitmap Heap Scan" {
				scan := bitmaps[node.Relation][0]
				bitmaps[node.Relation] = bitmaps[node.Relation][1:]
				if probe = scan.Bitmap.Type == "Bitmap Index Scan" && len(scan.BitmapIndexScans) == 1; probe {
					index, cond = scan.BitmapIndexScans[0].Index, scan.BitmapIndexScans[0].IndexCond
					read += " through " + index
				}
			}
			probe = probe && cond != "" && CondNamesFirstKey(cond, keys.FirstKey(t, index))
			switch {
			case !probe:
				forbidden = append(forbidden, read+": "+node.Relation+" is read other than by a probe of an index's key")
			case node.Loops > 1 && !keyedByOuterRow(cond, node.Alias):
				forbidden = append(forbidden, read+" under "+cond+": the same range of "+index+
					" is read again for each row of what drives it, since its condition names no column of that row")
			case required != AnyIndex && index != required:
				forbidden = append(forbidden, read+": "+node.Relation+" is probed other than through "+required)
			default:
				allowed = append(allowed, read+" under "+cond)
			}
		}
	}
	return forbidden, allowed
}

var (
	qualifiedColumn = regexp.MustCompile(`([a-z_][a-z0-9_]*)\.[a-z_][a-z0-9_]*(\()?`)
	stringLiteral   = regexp.MustCompile(`'(?:[^']|'')*'`)
)

func keyedByOuterRow(cond, alias string) bool {
	for _, match := range qualifiedColumn.FindAllStringSubmatch(stringLiteral.ReplaceAllString(cond, "''"), -1) {
		if match[2] == "" && match[1] != alias {
			return true
		}
	}
	return false
}

func RequireEachRowProbedOnce(
	t testing.TB, ctx context.Context, db Beginner, keys *IndexKeys, keyed map[string]string,
	name string, before []Statement, statement Statement,
) {
	t.Helper()
	for _, mode := range PlanCacheModes {
		forbidden, allowed := UnprobedReads(t, keys, ExplainAfter(t, ctx, db, before, statement, mode, "json"), keyed)
		if len(forbidden) > 0 {
			t.Errorf("%s under %s reads its batch more than once or a table other than by its key:\n  %s\nplan:\n%s",
				name, mode, strings.Join(forbidden, "\n  "), ExplainAfter(t, ctx, db, before, statement, mode, "text"))
			continue
		}
		t.Logf("%s under %s probes each row of its batch once:\n  %s", name, mode, strings.Join(allowed, "\n  "))
	}
}

func RequireTheCheckFails(
	t testing.TB, ctx context.Context, db Beginner, keys *IndexKeys, keyed map[string]string,
	name string, failing []string, before []Statement, control Statement,
) {
	t.Helper()
	for _, mode := range PlanCacheModes {
		plan, err := explainAfter(t, ctx, db, before, control, mode, "json")
		if err != nil {
			t.Errorf("%s, the control, does not plan and run under %s, so it proves nothing: %v\n%s", name, mode, err, control.SQL)
			continue
		}
		forbidden, allowed := UnprobedReads(t, keys, plan, keyed)
		switch {
		case !slices.Contains(failing, mode):
			t.Logf("%s under %s plans, in a mode its control is not held to, and reads:\n  %s", name, mode,
				strings.Join(append(forbidden, allowed...), "\n  "))
		case len(forbidden) == 0:
			t.Errorf("%s, the control, passes the check under %s, so the check cannot tell a quadratic plan from this one:\n%s",
				name, mode, ExplainAfter(t, ctx, db, before, control, mode, "text"))
		default:
			t.Logf("%s under %s plans and fails the check, as the control must:\n  %s", name, mode, strings.Join(forbidden, "\n  "))
		}
	}
}

type Part struct {
	Name, Opens, Closes, Text string
}

func Spliced(t testing.TB, sql string, parts ...Part) string {
	t.Helper()
	spliced := sql
	for _, part := range parts {
		if count := strings.Count(spliced, part.Opens); count != 1 {
			t.Fatalf("the statement holds %q %d times, not once, to put %s as it stood at:\n%s", part.Opens, count, part.Name, sql)
		}
		start := strings.Index(spliced, part.Opens)
		end := strings.Index(spliced[start:], part.Closes)
		if end < 0 {
			t.Fatalf("the statement holds no %q after %q to put %s as it stood before:\n%s", part.Closes, part.Opens, part.Name, sql)
		}
		spliced = spliced[:start] + part.Text + spliced[start+end:]
	}
	if spliced == sql {
		t.Fatalf("the statement with %d part(s) as they stood is the statement's own text: the control controls nothing", len(parts))
	}
	return spliced
}

func Parameter(t testing.TB, sql string, pattern *regexp.Regexp) string {
	t.Helper()
	matches := pattern.FindAllStringSubmatch(sql, -1)
	if len(matches) == 0 {
		t.Fatalf("the statement holds no place %s matches:\n%s", pattern, sql)
	}
	for _, match := range matches[1:] {
		if match[1] != matches[0][1] {
			t.Fatalf("the statement names both %s and %s where %s matches:\n%s", matches[0][1], match[1], pattern, sql)
		}
	}
	return matches[0][1]
}
