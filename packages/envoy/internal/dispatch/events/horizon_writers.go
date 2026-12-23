package events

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

const oldestWriter = `case when bool_or(xid is null) then 0 else min(xid) end`
