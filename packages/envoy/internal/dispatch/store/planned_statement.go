package store

import (
	"context"
	"encoding/json"
	"fmt"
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
	tx          *classedTx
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
// bound, and plans each later statement for any argument too (plan_cache_mode). Since planning runs the
// statement too, it takes only a read, in a transaction that began read-only. The plan and each run are
// judged and recorded as the statement is without its constants.
func (p *Pool) PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*PlannedStatement, error) {
	return p.conn.PlanTxStatement(ctx, tx, bound, sql, args, open...)
}

func (c baseConn) PlanTxStatement(ctx context.Context, tx pgx.Tx, bound time.Duration, sql string, args []any, open ...int) (*PlannedStatement, error) {
	opened, ok := tx.(*classedTx)
	if !ok {
		return nil, fmt.Errorf("store: a %T plans no statement ahead", tx)
	}
	if !opened.state.readOnly {
		return nil, &RefusedMethodError{Method: "a statement planned ahead in a transaction that did not begin read-only"}
	}
	if class := statementClasses.of(sql).class; class != Read {
		return nil, &RefusedMethodError{Method: fmt.Sprintf("a statement of the class %s planned ahead", class)}
	}
	text, err := withConstants(sql, args, open)
	if err != nil {
		return nil, err
	}
	if _, err := opened.Exec(ctx, plansForAnyArgument, milliseconds(bound)); err != nil {
		return nil, err
	}
	_, _, sent, err := opened.record(ctx, sql, args)
	if err != nil {
		return nil, err
	}
	defer sent()
	conn := opened.inner.Conn()
	planned := &PlannedStatement{tx: opened, tracer: conn.Config().Tracer, sql: sql, args: slices.Clone(args), open: open}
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
	if p.description, err = p.conn().PgConn().Prepare(ctx, "", text, nil); err != nil {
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
// statement timeout of bound. A named statement sets that timeout whatever the connection's query mode
// is, because in every other mode it would end the planned statement. The pool's tracer gets the text
// and every argument, as for a statement that pgx sends. Once the transaction ended, it answers
// pgx.ErrTxClosed.
func (p *PlannedStatement) Query(ctx context.Context, bound time.Duration, values ...any) (pgx.Rows, error) {
	if _, err := p.tx.Exec(ctx, "select "+boundedBy, pgx.QueryExecModeCacheStatement, milliseconds(bound)); err != nil {
		return nil, err
	}
	for at, number := range p.open {
		p.args[number-1] = values[at]
	}
	_, _, sent, err := p.tx.record(ctx, p.sql, p.args)
	if err != nil {
		return nil, err
	}
	defer sent()
	if p.tracer != nil {
		ctx = p.tracer.TraceQueryStart(ctx, p.conn(), pgx.TraceQueryStartData{SQL: p.sql, Args: p.args})
	}
	rows, err := p.send(ctx, values)
	if err != nil {
		p.trace(ctx, pgx.TraceQueryEndData{Err: err})
		return nil, err
	}
	return p.tx.state.attempt.rows(&tracedRows{Rows: rows, conn: p.conn(), end: func(tag pgconn.CommandTag, err error) {
		p.trace(ctx, pgx.TraceQueryEndData{CommandTag: tag, Err: err})
	}}), nil
}

func (p *PlannedStatement) conn() *pgx.Conn { return p.tx.inner.Conn() }

func milliseconds(bound time.Duration) string {
	return strconv.FormatInt(StatementTimeout(bound).Milliseconds(), 10)
}

func (p *PlannedStatement) send(ctx context.Context, values []any) (pgx.Rows, error) {
	var builder pgx.ExtendedQueryBuilder
	if err := builder.Build(p.conn().TypeMap(), p.description, values); err != nil {
		return nil, fmt.Errorf("store: encode the open arguments of statement %q: %w", p.sql, err)
	}
	reader := p.conn().PgConn().ExecPrepared(ctx, "", builder.ParamValues, builder.ParamFormats, builder.ResultFormats)
	return pgx.RowsFromResultReader(p.conn().TypeMap(), reader), nil
}

func (p *PlannedStatement) trace(ctx context.Context, data pgx.TraceQueryEndData) {
	if p.tracer != nil {
		p.tracer.TraceQueryEnd(ctx, p.conn(), data)
	}
}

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
	return replaceParameters(sql, len(args), func(number int) string { return constants[number-1] })
}

func constantOf(arg any) (string, error) {
	switch value := arg.(type) {
	case nil:
		return "null", nil
	case string:
		return QuoteLiteral(value), nil
	case []byte:
		return constantOfBytes(value), nil
	case json.RawMessage:
		return constantOfBytes(value), nil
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
		if value == nil {
			return "null", nil
		}
		return "array[" + QuoteLiterals(value) + "]::text[]", nil
	}
	return "", fmt.Errorf("a %T has no constant", arg)
}

func constantOfBytes(value []byte) string {
	if value == nil {
		return "null"
	}
	return QuoteLiteral(string(value))
}
