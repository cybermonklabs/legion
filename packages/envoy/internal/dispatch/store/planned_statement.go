package store

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PlansAhead leads the text that a tracer sees while a connection plans a statement before its last
// arguments are known. The arguments that are known stand in PostgreSQL's text alone.
const PlansAhead = "/* planned before its last arguments are known */ "

const plansForAnyArgument = `select set_config('plan_cache_mode', 'force_generic_plan', true), ` + boundedBy

const boundedBy = `set_config('statement_timeout', $1, true)`

// PlannedStatement is a statement that its transaction's connection has parsed and planned before
// some of its arguments are known. It is the connection's unnamed statement, so none stays prepared
// after it, and the next text that the connection parses without a name, or its next simple query,
// ends it.
type PlannedStatement struct {
	conn        *pgx.Conn
	tracer      pgx.QueryTracer
	sql         string
	args        []any
	open        []int
	description *pgconn.StatementDescription
}

// PlanTxStatement plans a statement on a transaction opened on this pool, without the arguments whose
// numbers open names. Every other argument stands in the text as a constant, so the plan is the one
// that the statement gets with all of them. It runs the statement once with the open arguments null,
// because PostgreSQL plans it only then; with them null it must read next to nothing. Planning waits
// for a lock on a table of the statement, so it has a bound of its own. The transaction keeps that
// bound, and plans each later statement for any argument too (plan_cache_mode).
func (p *Pool) PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*PlannedStatement, error) {
	return p.conn.PlanTxStatement(ctx, tx, bound, sql, args, open...)
}

func (c baseConn) PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*PlannedStatement, error) {
	tx, err := pooledTx(tx, func() error { return requireStatementRules(ctx, sql) })
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, plansForAnyArgument, milliseconds(bound)); err != nil {
		return nil, err
	}
	conn := tx.Conn()
	if conn.PgConn().ParameterStatus("standard_conforming_strings") != "on" || conn.PgConn().ParameterStatus("client_encoding") != "UTF8" {
		return nil, fmt.Errorf("store: a statement planned ahead quotes its arguments, which needs standard_conforming_strings and UTF8")
	}
	text, err := withConstants(sql, args, open)
	if err != nil {
		return nil, err
	}
	planned := &PlannedStatement{conn: conn, tracer: conn.Config().Tracer, sql: sql, args: slices.Clone(args), open: open}
	if planned.tracer != nil {
		ctx = planned.tracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: PlansAhead + sql})
	}
	err = planned.plan(ctx, text)
	planned.trace(ctx, pgx.TraceQueryEndData{Err: err})
	if err != nil {
		return nil, err
	}
	return planned, nil
}

func (p *PlannedStatement) plan(ctx context.Context, text string) error {
	var err error
	if p.description, err = p.conn.PgConn().Prepare(ctx, "", text, nil); err != nil {
		return err
	}
	rows, err := p.send(ctx, make([]any, len(p.open)))
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

// Query runs the statement with its open arguments, in the order in which open named them, under a
// statement timeout of bound. The pool's tracer gets the text and every argument, as for a statement
// that pgx sends.
func (p *PlannedStatement) Query(ctx context.Context, bound time.Duration, values ...any) (pgx.Rows, error) {
	if _, err := p.conn.Exec(ctx, "select "+boundedBy, milliseconds(bound)); err != nil {
		return nil, err
	}
	for at, number := range p.open {
		p.args[number-1] = values[at]
	}
	p.tracer = nil
	if p.tracer != nil {
		ctx = p.tracer.TraceQueryStart(ctx, p.conn, pgx.TraceQueryStartData{SQL: p.sql, Args: p.args})
	}
	rows, err := p.send(ctx, values)
	if err != nil {
		p.trace(ctx, pgx.TraceQueryEndData{Err: err})
		return nil, err
	}
	return &plannedRows{Rows: rows, ctx: ctx, statement: p}, nil
}

func milliseconds(bound time.Duration) string {
	return strconv.FormatInt(StatementTimeout(bound).Milliseconds(), 10)
}

func (p *PlannedStatement) send(ctx context.Context, values []any) (pgx.Rows, error) {
	var builder pgx.ExtendedQueryBuilder
	if err := builder.Build(p.conn.TypeMap(), p.description, values); err != nil {
		return nil, fmt.Errorf("store: encode the open arguments of statement %q: %w", p.sql, err)
	}
	reader := p.conn.PgConn().ExecPrepared(ctx, "", builder.ParamValues, builder.ParamFormats, builder.ResultFormats)
	return pgx.RowsFromResultReader(p.conn.TypeMap(), reader), nil
}

func (p *PlannedStatement) trace(ctx context.Context, data pgx.TraceQueryEndData) {
	if p.tracer != nil {
		p.tracer.TraceQueryEnd(ctx, p.conn, data)
	}
}

type plannedRows struct {
	pgx.Rows
	ctx       context.Context
	statement *PlannedStatement
	closed    bool
}

func (r *plannedRows) Close() {
	r.Rows.Close()
	if !r.closed {
		r.closed = true
		r.statement.trace(r.ctx, pgx.TraceQueryEndData{CommandTag: r.CommandTag(), Err: r.Err()})
	}
}

func (r *plannedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *plannedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.Close()
	}
	return err
}

func (r *plannedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.Close()
	}
	return values, err
}

var argumentNumbers = regexp.MustCompile(`\$([0-9]+)`)

func withConstants(sql string, args []any, open []int) (string, error) {
	constants := make([]string, len(args))
	for at, arg := range args {
		if place := slices.Index(open, at+1); place >= 0 {
			constants[at] = "$" + strconv.Itoa(place+1)
			continue
		}
		constant, err := constantOf(arg)
		if err != nil {
			return "", fmt.Errorf("store: argument %d of a statement planned ahead: %w", at+1, err)
		}
		constants[at] = constant
	}
	var unknown string
	text := argumentNumbers.ReplaceAllStringFunc(sql, func(param string) string {
		number, err := strconv.Atoi(param[1:])
		if err != nil || number < 1 || number > len(constants) {
			unknown = param
			return param
		}
		return constants[number-1]
	})
	if unknown != "" {
		return "", fmt.Errorf("store: a statement planned ahead has %d arguments and names %s", len(args), unknown)
	}
	return text, nil
}

func constantOf(arg any) (string, error) {
	switch value := arg.(type) {
	case nil:
		return "null", nil
	case string:
		return QuoteLiteral(value), nil
	case []byte:
		return QuoteLiteral(string(value)), nil
	case json.RawMessage:
		return QuoteLiteral(string(value)), nil
	case bool:
		return strconv.FormatBool(value), nil
	case int:
		return "(" + strconv.Itoa(value) + ")", nil
	case float64:
		return "(" + strconv.FormatFloat(value, 'g', -1, 64) + ")", nil
	case *time.Time:
		if value == nil {
			return "null", nil
		}
		return QuoteLiteral(value.UTC().Format(time.RFC3339Nano)), nil
	case []string:
		return "array[" + QuoteLiterals(value) + "]::text[]", nil
	}
	return "", fmt.Errorf("a %T has no constant", arg)
}
