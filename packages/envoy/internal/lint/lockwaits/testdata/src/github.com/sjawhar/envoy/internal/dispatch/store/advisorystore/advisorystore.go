// Package advisorystore stands in for the advisory lock registry, whose files the rule does not
// read: its take paths lift the default around every take that waits.
package advisorystore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ownerWriteLock is the write phase's owner lock, a statement of a row.
const ownerWriteLock = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock` // allowed: the registry is outside the rule

// Take is one take of a row's lock.
type Take struct {
	sql  string
	args []any
}

// OwnerWrite is the write phase's take of an owner's lock.
func OwnerWrite(key string) Take { return Take{sql: ownerWriteLock, args: []any{key}} }

// ownerTry is a try of the owner lock of each row of a select, over the select's column id: a
// fragment for the select's where.
const ownerTry = `pg_try_advisory_xact_lock(1, hashtext(id))`

// OwnerTry is the try of each row's owner lock, for the where of a select of the caller's.
func OwnerTry() Take { return Take{sql: ownerTry} }

// Embed gives the take a statement of the caller's that embeds its row's statement.
func (t Take) Embed(sql string, args ...any) Take {
	t.sql, t.args = sql, args
	return t
}

// Fragment is the take's statement as its row holds it, for a statement that embeds it.
func (t Take) Fragment() (string, []any) { return t.sql, t.args }

// Exec sends the take.
func (t Take) Exec(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, t.sql, t.args...)
	return err
}
