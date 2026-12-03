// Package censusstore holds every SQL statement of the table census (tablecensus) and every call
// that runs one, and it is the one package of the census that imports pgx. It is a store package
// as Dispatch's SQL lint defines one, a directory whose name ends in store, so the census's reads
// of the catalog live beside the code that owns them: tablecensus keeps the loop, the lease, the
// lines and the result of a pass, and reads through here.
//
// Each read runs in a short transaction of its own, whose first statement sets the census's bounds
// with set_config(name, value, true), the function form of SET LOCAL: they last until that
// transaction ends, so neither outlives the read on a pooled connection. The reads touch only the
// catalog and the size and statistics functions, and write no row.
package censusstore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// DB is what the census reads through: *store.Pool and *pgxpool.Pool satisfy it.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Bounds is what each transaction of the census sets before its read: how long a statement waits
// for a lock (lock_timeout) and how long it runs (statement_timeout), in Postgres's own units,
// such as "1s" and "1min". A lock_timeout of "0" is no bound, which only a test sets.
type Bounds struct {
	LockTimeout, StatementTimeout string
}

// Table is one table the list read named, with the rows the statistics count in it.
type Table struct {
	OID          uint32
	Schema, Name string
	Live, Dead   int64
}

// Sizes is what a size read answers of one table: its total, its main fork, its indexes and its
// TOAST relation, in bytes, or Gone for a table dropped after the list read named it.
type Sizes struct {
	Total, Heap, Index, Toast int64
	Gone                      bool
}

// setBounds sets the census's lock_timeout ($1) and statement_timeout ($2) for the rest of the
// transaction it runs in: set_config's third argument, true, is SET LOCAL's scope.
const setBounds = `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`

// listTables is the list read: every table of every schema, in the order of their names, with
// the statistics' live and dead rows of each.
const listTables = `
select c.oid, n.nspname, c.relname, coalesce(s.n_live_tup, 0), coalesce(s.n_dead_tup, 0)
from pg_catalog.pg_class c
join pg_catalog.pg_namespace n on n.oid = c.relnamespace
left join pg_catalog.pg_stat_all_tables s on s.relid = c.oid
where c.relkind in ('r', 'p', 'm')
order by n.nspname, c.relname`

// readSizes reads the sizes of the table whose oid is $1: its total, its main fork, its indexes
// and its TOAST relation, each NULL but the TOAST relation's once the table is gone. The TOAST
// relation is read from the table's row as the read runs, since a rewrite gives a table a new one.
const readSizes = `
select pg_total_relation_size(t.oid), pg_relation_size(t.oid), pg_indexes_size(t.oid),
	coalesce(pg_total_relation_size(nullif(
		(select c.reltoastrelid from pg_catalog.pg_class c where c.oid = t.oid), 0::oid)), 0)
from (select $1::oid as oid) t`

// readTotal reads the database's name and its total size.
const readTotal = `select current_database(), pg_database_size(current_database())`

// List reads every table of kind r, p and m in every schema, the system schemas included, with
// its live and dead rows. Its read is the one Query of the census; every other read is a QueryRow.
func List(ctx context.Context, db DB, bounds Bounds) ([]Table, error) {
	var tables []Table
	err := bounded(ctx, db, bounds, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, listTables)
		if err != nil {
			return err
		}
		tables, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Table, error) {
			var listed Table
			err := row.Scan(&listed.OID, &listed.Schema, &listed.Name, &listed.Live, &listed.Dead)
			return listed, err
		})
		return err
	})
	return tables, err
}

// ReadSizes reads the sizes of the table whose oid is oid, by its oid, so a table dropped after
// the list read answers Gone rather than an error.
func ReadSizes(ctx context.Context, db DB, bounds Bounds, oid uint32) (Sizes, error) {
	var total, heap, index *int64
	var sizes Sizes
	err := bounded(ctx, db, bounds, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readSizes, oid).Scan(&total, &heap, &index, &sizes.Toast)
	})
	if err != nil {
		return Sizes{}, err
	}
	if total == nil || heap == nil || index == nil {
		return Sizes{Gone: true}, nil
	}
	sizes.Total, sizes.Heap, sizes.Index = *total, *heap, *index
	return sizes, nil
}

// ReadTotal reads the database's name and its total size in bytes.
func ReadTotal(ctx context.Context, db DB, bounds Bounds) (database string, total int64, err error) {
	err = bounded(ctx, db, bounds, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, readTotal).Scan(&database, &total)
	})
	return database, total, err
}

// bounded runs read in a transaction of its own, which sets bounds first, and commits it.
func bounded(ctx context.Context, db DB, bounds Bounds, read func(tx pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	// After a commit the rollback does nothing. After a statement that failed it ends the
	// aborted transaction, so the connection goes back to its pool ready for the next read.
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, setBounds, bounds.LockTimeout, bounds.StatementTimeout); err != nil {
		return err
	}
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
