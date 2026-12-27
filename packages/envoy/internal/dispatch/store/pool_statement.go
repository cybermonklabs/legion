package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PoolStatementError refuses a declaration that a typed Pool entry does not take, before any SQL runs.
type PoolStatementError struct {
	Entry string
	Name  string
	Class Class
	// CommitStep reports a Write whose context carries a commit step, which only a transaction runs.
	CommitStep bool
}

func (e *PoolStatementError) Error() string {
	if e.CommitStep {
		return fmt.Sprintf("store: Pool.%s refuses statement %q: a %s whose context carries a commit step runs in a transaction, or it commits without that step", e.Entry, e.Name, e.Class)
	}
	return fmt.Sprintf("store: Pool.%s does not take statement %q, which is %s", e.Entry, e.Name, e.Class)
}

type bareCall struct {
	sql         string
	args        []any
	entry       string
	declaration Statement
}

func (c bareCall) check(ctx context.Context) (RanStatement, error) {
	if c.entry == "" {
		class, err := checkedClass(c.sql, c.args, false)
		return RanStatement{SQL: c.sql, Class: class}, err
	}
	class, err := checkedStatementClass(c.sql, c.args, false, &c.declaration)
	statement := RanStatement{Name: c.declaration.name, SQL: c.sql, Class: class}
	if err != nil {
		return statement, err
	}
	if class != Read && class != Write && class != Lock {
		return statement, &PoolStatementError{Entry: c.entry, Name: statement.Name, Class: class}
	}
	if writes(class) && len(beforeCommitSteps(ctx)) != 0 {
		return statement, &PoolStatementError{Entry: c.entry, Name: statement.Name, Class: class, CommitStep: true}
	}
	return statement, nil
}

// ExecStatement runs a declared Read, Write or Lock on its own, outside a transaction, as Exec runs its SQL.
// A Write whose context carries a commit step is refused: open a transaction for it.
func (p *Pool) ExecStatement(ctx context.Context, statement Statement, args ...any) (pgconn.CommandTag, error) {
	return bareCall{sql: statement.sql, args: args, entry: "ExecStatement", declaration: statement}.Exec(ctx, p)
}

// QueryStatement is ExecStatement for rows, which hold their connection until the caller closes them.
func (p *Pool) QueryStatement(ctx context.Context, statement Statement, args ...any) (pgx.Rows, error) {
	return bareCall{sql: statement.sql, args: args, entry: "QueryStatement", declaration: statement}.Query(ctx, p)
}

// QueryRowStatement is ExecStatement for one row; its Scan reports each refusal and failure.
func (p *Pool) QueryRowStatement(ctx context.Context, statement Statement, args ...any) pgx.Row {
	return bareCall{sql: statement.sql, args: args, entry: "QueryRowStatement", declaration: statement}.QueryRow(ctx, p)
}

// ExecLockWaitStatement takes a declared Lock outside a transaction, with the session's default
// statement_timeout lifted for it alone, as ExecLockWait does. The lock is released when the call returns.
// At a historical cut it refuses before it sends anything.
func (p *Pool) ExecLockWaitStatement(ctx context.Context, statement Statement, args ...any) error {
	const entry = "ExecLockWaitStatement"
	if err := refuseAtCut(ctx, entry); err != nil {
		return err
	}
	ran, err := bareCall{sql: statement.sql, args: args, entry: entry, declaration: statement}.check(ctx)
	if err != nil {
		return err
	}
	if ran.Class != Lock {
		return &PoolStatementError{Entry: entry, Name: ran.Name, Class: ran.Class}
	}
	var batch Batch
	statement.QueueLockWait(&batch, "", args...)
	return p.sendBatch(ctx, &batch.batch, batch.declarations).Close()
}
