// Package store owns Dispatch's migrated PostgreSQL schema and classed transaction boundary.
// Named statements and typed batches preserve that boundary for owner stores.
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Statement keeps a declaration immutable so execution and static analysis use the same SQL and class.
// Its execution methods accept only transactions opened by this package, including their savepoints;
// Pool.ExecStatement and its siblings run a statement that needs no transaction.
type Statement struct {
	name  string
	sql   string
	class Class
	err   error
}

// NewStatement declares SQL without executing it or replacing the transaction's classifier.
func NewStatement(name, sql string, class Class) Statement {
	return Statement{name: name, sql: sql, class: class}
}

// Name identifies this declaration in transaction observations, including after composition.
func (s Statement) Name() string { return s.name }

// SQL is the declaration's current text, before the transaction binds a snapshot or past-time cut.
func (s Statement) SQL() string { return s.sql }

// Class is the declared class; execution refuses it when the transaction's classifier disagrees.
func (s Statement) Class() Class { return s.class }

// StatementClassError refuses a declaration before its SQL is sent to PostgreSQL.
type StatementClassError struct {
	Name     string
	Declared Class
	Observed Class
}

func (e *StatementClassError) Error() string {
	return fmt.Sprintf("store: statement %q declares %s but the transaction reads %s", e.Name, e.Declared, e.Observed)
}

func (s Statement) validate(class Class) error {
	if s.err != nil {
		return s.err
	}
	if s.name == "" || s.sql == "" {
		return fmt.Errorf("store: statement %q requires a name and SQL", s.name)
	}
	if s.class != class {
		return &StatementClassError{Name: s.name, Declared: s.class, Observed: class}
	}
	return nil
}

func (s Statement) transaction(tx pgx.Tx) (*classedTx, error) {
	classed, ok := tx.(*classedTx)
	if !ok || classed == nil {
		return nil, fmt.Errorf("store: statement %q requires a store transaction", s.name)
	}
	return classed, nil
}

// Exec refuses raw transactions and class mismatches before sending SQL.
// The store transaction retains its normal savepoint, snapshot, observation and commit behavior.
func (s Statement) Exec(ctx context.Context, tx pgx.Tx, args ...any) (pgconn.CommandTag, error) {
	classed, err := s.transaction(tx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	classed.declaration = s
	classed.declared = true
	return classed.Exec(ctx, s.sql, args...)
}

// Query returns the transaction's protected rows; callers must consume or close them before reusing tx.
func (s Statement) Query(ctx context.Context, tx pgx.Tx, args ...any) (pgx.Rows, error) {
	classed, err := s.transaction(tx)
	if err != nil {
		return nil, err
	}
	classed.declaration = s
	classed.declared = true
	return classed.Query(ctx, s.sql, args...)
}

// QueryRow reports boundary and execution failures from the returned row's Scan.
func (s Statement) QueryRow(ctx context.Context, tx pgx.Tx, args ...any) pgx.Row {
	classed, err := s.transaction(tx)
	if err != nil {
		return errRow{err: err}
	}
	classed.declaration = s
	classed.declared = true
	return classed.QueryRow(ctx, s.sql, args...)
}

// QueueRead queues a declared Read on a raw batch that also holds undeclared SQL, so its caller keeps one
// round trip. It returns an error and queues nothing where the declared or the observed class is not Read.
// The transaction observes the item's class without its name.
// It goes once no batch outside an owner store holds undeclared SQL.
func (s Statement) QueueRead(batch *pgx.Batch, args ...any) (Queued, error) {
	class, err := checkedStatementClass(s.sql, args, false, &s)
	if err != nil {
		return Queued{}, err
	}
	if class != Read {
		return Queued{}, fmt.Errorf("store: QueueRead does not take statement %q, which is %s", s.name, class)
	}
	return Queued{query: batch.Queue(s.sql, args...)}, nil
}

// QueueWrite preserves a declared item's identity in a write phase that also holds legacy SQL.
func (s Statement) QueueWrite(batch *WriteBatch, what string, args ...any) Queued {
	queued := batch.Queue(what, s.sql, args...)
	if batch.declarations == nil {
		batch.declarations = make([]statementDeclaration, batch.batch.Len())
	}
	batch.declarations[batch.batch.Len()-1] = statementDeclaration{statement: s, declared: true}
	return queued
}
