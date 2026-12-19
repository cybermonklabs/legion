// Package store holds an owner row wait the stop at it must hold to: one batch of statements that
// write no row, the row's own statement among them, set only from a level's row locks.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OwnerKind is the kind of an owner.
type OwnerKind string

const (
	ownerRowsIssues = "select key from issues where key = any($1)"
	tryBound        = `select set_config('lock_timeout', $1, true)`
)

type ownerLockLevel struct {
	rowLocks map[OwnerKind]string
}

type ownerRowLock struct {
	statement string
	keys      []string
}

var (
	ownerLockShared = &ownerLockLevel{rowLocks: map[OwnerKind]string{"issue": ownerRowsIssues + " for share"}}                      // allowed: a level's row lock that writes no row
	ownerLockStale  = &ownerLockLevel{rowLocks: map[OwnerKind]string{"issue": "update issues set seen = true where key = any($1)"}} // want `^keyedwrite: a level's row lock the rule cannot read as no write, which store\.waitForOwnerRow sends as the row's statement$`
)

// rowLocks names the rows a wait takes, each from a level's row lock or another row's statement.
func rowLocks(level *ownerLockLevel, keys []string, other ownerRowLock, made string) []ownerRowLock {
	return []ownerRowLock{
		{statement: level.rowLocks["issue"], keys: keys}, // allowed: a level's row lock
		{statement: other.statement, keys: keys},         // allowed: another row's statement
		{statement: made, keys: keys},                    // want `^keyedwrite: a row's statement is set from neither a level's row lock \(ownerLockLevel\.rowLocks\) nor another row's statement`
	}
}

// reword sets a row's statement outside its literal.
func reword(row *ownerRowLock) {
	row.statement = "select 1" // want `^keyedwrite: a row's statement or a level's row locks are assigned outside their literal`
}

// waitForOwnerRow sends its tries in one batch each, beside a planted bare statement and a planted
// write in its batch.
func waitForOwnerRow(ctx context.Context, conn *pgxpool.Conn, row ownerRowLock) error { // want `^keyedwrite: store\.waitForOwnerRow makes 2 bare pool statements and queues the row's statement 1 times`
	batch := &pgx.Batch{}
	batch.Queue(tryBound, "100")                       // allowed: a setting, which writes no row
	batch.Queue("delete from issues", nil)             // want `^keyedwrite: store\.waitForOwnerRow queues a statement the rule cannot read as no write, and it is not the row's statement`
	batch.Queue(row.statement, row.keys)               // allowed: the row's own statement
	if err := conn.Exec(ctx, "select 1"); err != nil { // want `^keyedwrite: store\.waitForOwnerRow makes a bare github\.com/jackc/pgx/v5/pgxpool\.Conn\.Exec, which the stop at it`
		return err
	}
	return conn.SendBatch(ctx, batch).Close()
}
