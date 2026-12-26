package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Statement is a declared SQL operation.
type Statement struct {
	sql string
}

// NewStatement declares an operation without executing it.
func NewStatement(name, sql string, class int) Statement { return Statement{sql: sql} }

// Fragment is a declared SQL expression.
type Fragment struct{}

// NewFragment declares an SQL expression.
func NewFragment(name, sql string) Fragment { return Fragment{} }

// Compose supplies a statement's declared expressions.
func (s Statement) Compose(...Fragment) Statement { return s }

// Exec executes an operation without lifting a role default.
func (s Statement) Exec(context.Context, pgx.Tx, ...any) {}

// Query executes a row read without lifting a role default.
func (s Statement) Query(context.Context, pgx.Tx, ...any) {}

// QueryRow executes a single row read without lifting a role default.
func (s Statement) QueryRow(context.Context, pgx.Tx, ...any) {}

// ExecLockWait lifts a role default for an operation.
func (s Statement) ExecLockWait(context.Context, pgx.Tx, ...any) {}

// ExecLockWaitTag lifts a role default and reports the command tag.
func (s Statement) ExecLockWaitTag(context.Context, pgx.Tx, ...any) {}

// QueueLockWait queues an operation with its role-default bracket.
func (s Statement) QueueLockWait(*Batch, string, ...any) {}

// QueueWriteLockWait joins a write phase with its role-default bracket.
func (s Statement) QueueWriteLockWait(*WriteBatch, string, ...any) {}

// Pool runs declared operations outside a transaction.
type Pool struct{}

// Exec runs an operation's text without lifting a role default.
func (*Pool) Exec(context.Context, string, ...any) {}

// ExecStatement runs an operation without lifting a role default.
func (*Pool) ExecStatement(context.Context, Statement, ...any) {}

// QueryStatement reads rows without lifting a role default.
func (*Pool) QueryStatement(context.Context, Statement, ...any) {}

// QueryRowStatement reads a row without lifting a role default.
func (*Pool) QueryRowStatement(context.Context, Statement, ...any) {}

// ExecLockWaitStatement lifts a role default for an operation.
func (*Pool) ExecLockWaitStatement(context.Context, Statement, ...any) {}

// Batch holds declared operations.
type Batch struct{}

// Queue adds an operation without lifting its role default.
func (*Batch) Queue(Statement, ...any) {}
