package events

func eventWritersFrom(locks, xmax string) string {
	return `
	next as materialized (
		select ` + xmax + `::text::numeric as nx
	), locks as materialized (
		select l.locktype, l.database, l.relation, l.virtualtransaction, l.pid, l.mode, l.granted,
			` + xidWidenedSQL + ` as xid
		from (
			select *, transactionid::text::numeric as x from ` + locks + `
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
}

const oldestWriter = `case when bool_or(xid is null) then 0 else min(xid) end`
