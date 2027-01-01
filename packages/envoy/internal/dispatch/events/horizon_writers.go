package events

import (
	"fmt"
	"math"
	"strconv"
)

// oldestEventWriterSQL answers the oldest transaction id held by an event writer of this
// database (eventWritersFrom), widened to the 64-bit id marks and observations carry; 0 when
// the lock table lists an undated writer, and null when there is none.
//
// An insert into events locks the table, RowExclusiveLock, before it draws the row's id from
// events_id_seq, and keeps that lock until its transaction ends, and Broker.Append takes its
// transaction id before the insert (the writer invariant). So a transaction holding an event id
// that is not yet final holds both now, and one that holds a transaction id alone (a read in a
// transaction, a write to another table, an operator's open session, a transaction in another
// database) holds no event id: any it draws later is drawn after this read's snapshot, above
// every id that snapshot sees. That is what lets an observation (take) and WriterFloor pass such a
// transaction.
//
// $1 is the highest transaction id its caller compares the answer with (as text, or null for the
// observer's own id, pg_current_xact_id_if_assigned). The read first takes the oldest transaction
// id any backend of this database holds, from pg_stat_activity's backend_xid, which every role
// can read, and any prepared transaction of this database. Every event writer holds an id at or
// above it, so when it is above $1 it answers that: every comparison the caller makes with it then
// comes out as it would with the oldest event writer's own id. Only otherwise does it read the
// event writers (eventWritersFrom), and pg_locks with them, the one part of the read whose cost
// grows with the locks held on the whole instance. The first step reads backends before prepared
// transactions: a writer that prepares is listed in pg_prepared_xacts before its backend clears
// its id, so it is listed by one of those reads. The second step takes a fresh copy of pg_locks,
// where the preparing backend's and the prepared transaction's locks have the same
// virtualtransaction throughout their transfer. Thus a writer that prepares between the two
// steps is still dated, without counting a prepared transaction that holds no event id.
// pg_stat_activity is read fresh here: a transaction caches its first read of it, and neither
// caller reads it earlier in the transaction. A backend stores its transaction id before a later
// id is handed out. Ids are widened before the least is taken, including subtransaction ids
// across an epoch boundary (eventWritersFrom).
var oldestEventWriterSQL = `
	with snapshot_bounds as materialized (
		select pg_snapshot_xmax(pg_current_snapshot())::text::numeric as nx
	), prepared as (
		select transaction::text::numeric as x from pg_prepared_xacts where database = current_database()
	), holder as (
		select min(` + xidWidenedSQL + `) as oldest
		from (
			select backend_xid::text::numeric as x from pg_stat_activity
			where datid = (select oid from pg_database where datname = current_database())
				and pid <> pg_backend_pid() and backend_xid is not null
			union all
			select x from prepared
		) held, snapshot_bounds
	), writer as (
		with` + eventWritersFrom("pg_locks", "(select nx::text::xid8 from snapshot_bounds)") + `
		select ` + oldestWriter + ` as oldest from writers
	)
	select (case
		when holder.oldest is null
			or holder.oldest > coalesce($1::text::numeric, pg_current_xact_id_if_assigned()::text::numeric)
			then holder.oldest
		else (select oldest from writer)
	end)::text
	from holder
`

// xidWidenedSQL widens x, a 32-bit transaction id, to the 64-bit id it stands for, against nx, the
// 64-bit xmax of the statement's snapshot.
const xidWidenedSQL = `x + 4294967296 * (floor(nx / 4294967296)
		+ case
			when x - mod(nx, 4294967296) > 2147483648 then -1
			when mod(nx, 4294967296) - x > 2147483648 then 1
			else 0
		end)`

// noEventWriter is what parseOldestEventWriter answers when no event writer is open: above every
// transaction id, so "every event writer is newer than x" reads oldest > x either way.
const noEventWriter = math.MaxUint64

// parseOldestEventWriter reads oldestEventWriterSQL's answer: the oldest transaction id an event
// writer of this database holds, or noEventWriter when it answered null.
func parseOldestEventWriter(text *string) (uint64, error) {
	if text == nil {
		return noEventWriter, nil
	}
	oldest, err := strconv.ParseUint(*text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse the oldest event writer's transaction id %q: %w", *text, err)
	}
	return oldest, nil
}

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
