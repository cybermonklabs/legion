package events

// eventWritersFrom lists the transactions holding RowExclusiveLock on this database's events,
// over locks (one from-item with pg_locks's columns) and xmax (an xid8 expression). A test gives
// it lock rows and an epoch boundary of its own. Every insert takes RowExclusiveLock even under
// a stronger lock; another mode alone draws no event id. A prepared transaction retains the
// preparing backend's virtualtransaction while its locks move and afterwards, so the same join
// dates both backends and prepared transactions, without counting unrelated prepared writes.
//
// locks is materialized so every row comes from one read of pg_locks. Each transaction id is
// widened before the least is taken: a subtransaction past 2^32 has low bits below its parent's.
// A write lock with no id is kept as an undated writer, not silently discarded. next is
// materialized too: pg_current_snapshot copies the running ids and need not run per lock row.
func eventWritersFrom(locks, xmax string) string {
	return eventWritersBeforeXmax + xmax + eventWritersBeforeLocks + locks + eventWritersAfterLocks
}

// eventWritersFrom's text around its two inputs. The production reads (StallHolderSQL,
// oldestEventWriterSQL) join these with their inputs as constant expressions: the write guards
// read a raw batch's or a raw read's text only where it is a compile-time constant
// (internal/dispatch/api, TestEveryWriteTransactionComesFromTheType).
const (
	eventWritersBeforeXmax = `
	next as materialized (
		select `
	eventWritersBeforeLocks = `::text::numeric as nx
	), locks as materialized (
		select l.locktype, l.database, l.relation, l.virtualtransaction, l.pid, l.mode, l.granted,
			` + xidWidenedSQL + ` as xid
		from (
			select *, transactionid::text::numeric as x from `
	eventWritersAfterLocks = `
			where (locktype = 'transactionid' and mode = 'ExclusiveLock' and granted)
				or (locktype = 'relation' and mode = 'RowExclusiveLock' and granted
				and database = (select oid from pg_database where datname = current_database())
				and relation = 'public.events'::regclass)
		) l, next
	), writers as materialized (
		select t.pid, (
			select min(x.xid) from locks x
			where x.virtualtransaction = t.virtualtransaction and x.locktype = 'transactionid'
		) as xid
		from locks t
		where t.locktype = 'relation' and t.pid is distinct from pg_backend_pid()
	)`
)

// The production inputs of eventWritersFrom: the live lock table, and the xmax of the statement's
// own snapshot (stall diagnosis) or of the snapshot the observation took first (snapshot_bounds).
const (
	eventWritersLocks    = "pg_locks"
	stallWritersXmax     = "pg_snapshot_xmax(pg_current_snapshot())"
	observedWritersXmax  = "(select nx::text::xid8 from snapshot_bounds)"
	stallEventWriters    = eventWritersBeforeXmax + stallWritersXmax + eventWritersBeforeLocks + eventWritersLocks + eventWritersAfterLocks
	observedEventWriters = eventWritersBeforeXmax + observedWritersXmax + eventWritersBeforeLocks + eventWritersLocks + eventWritersAfterLocks
)

// oldestWriter is 0 when the lock table lists a writer it cannot date, which proves nothing,
// and null when no writer is open. A caller widens every id before taking this aggregate.
const oldestWriter = `case when bool_or(xid is null) then 0 else min(xid) end`
