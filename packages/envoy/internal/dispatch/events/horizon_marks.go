package events

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Mark is one observation of the event log that a reader keeps for itself: Newest, the newest id
// its snapshot saw, Log, the identity of the log that this snapshot saw, and Xid, the transaction
// id the observation took after that snapshot.
type Mark struct {
	Newest int64
	Log    string
	Xid    uint64
}

// markSQL is one mark's statement: the newest event, its created_at and the log's identity, as the
// statement's snapshot sees them, and the transaction id pg_current_xact_id assigns while the
// statement runs, after that snapshot was taken.
var markSQL = `
	select coalesce(newest.id, 0), newest.created_at, pg_current_xact_id()::text, ` + eventLogIdentitySQL + `
	from (select 1) one
	left join lateral (select id, created_at from public.events order by id desc limit 1) newest on true
`

// Mark takes one observation now and answers it, without recording it among the observations H is
// proven from, and without waiting on any transaction. It consumes one transaction id.
//
// A mark bounds the ids a writer can still hold open (WriterFloor): a transaction whose own id
// came after Xid drew every event id it holds after the mark's snapshot, by the writer invariant,
// and so above Newest. That holds only while the log the mark saw stands: a reset restarts the ids
// at 1, and a writer of the new log draws ids at or below Newest after the mark. Log is what tells
// the two logs apart (WriterFloor).
//
// It waits for its connection on ctx, so a caller that leaves first has sent nothing and leaves
// no wait for a connection behind. Its batch then runs on a goroutine of its own, on ctx's values
// without its cancellation or deadline, as an observation's does (observe), so no caller's
// cancellation reaches markSQL: once ctx ends, Mark returns ctx's error at once, and the batch
// runs on to its end, closes its results, releases its connection and drops its answer.
func (h *Horizon) Mark(ctx context.Context) (Mark, error) {
	conn, err := h.acquire(ctx)
	if err != nil {
		return Mark{}, fmt.Errorf("mark the event log: %w", err)
	}
	type answer struct {
		mark Mark
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		mark, err := h.mark(ctx, conn)
		answered <- answer{mark, err}
	}()
	select {
	case got := <-answered:
		return got.mark, got.err
	case <-ctx.Done():
		return Mark{}, fmt.Errorf("mark the event log: %w", ctx.Err())
	}
}

// mark sends Mark's batch on conn, on caller's values without its end, reads its answer and releases conn.
func (h *Horizon) mark(caller context.Context, conn HorizonConn) (Mark, error) {
	defer releaseHorizonConn(caller, conn)
	ctx := context.WithoutCancel(caller)
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`set local synchronous_commit = off`)
	batch.Queue(markSQL)
	batch.Queue(`commit`)
	results := conn.SendBatch(ctx, batch)
	var mark Mark
	var newestAt *time.Time
	var xidText string
	_, err := results.Exec()
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		err = results.QueryRow().Scan(&mark.Newest, &newestAt, &xidText, &mark.Log)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = knownEventLog(mark.Log)
	}
	if err != nil {
		return Mark{}, fmt.Errorf("mark the event log: %w", err)
	}
	if mark.Xid, err = strconv.ParseUint(xidText, 10, 64); err != nil {
		return Mark{}, fmt.Errorf("mark the event log: parse transaction id %q: %w", xidText, err)
	}
	return mark, nil
}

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

// WriterFloor answers the highest id at or below which no event can still be open, read from the
// marks given, the newest first, and from H: the Newest of the first mark older than every
// transaction that holds a write lock on events in this database now (oldestEventWriterSQL), or H
// when no mark is, so H is the floor too when no mark is given. A transaction holding an event id
// that is not yet final drew it after it took its transaction id and holds its lock on events
// until it ends. If it drew that id before a mark's snapshot, at or below the mark's Newest, it
// took its transaction id before the mark, below the mark's Xid, and holds its lock now; so once
// no such transaction is older than the mark, every id at or below the mark's Newest is final.
// ok is false when no mark qualified, so the floor is H alone.
//
// A mark and H each count only while the log they are of stands: its identity is the one read after
// the event writers. One from before a reset of the log is passed over.
func (h *Horizon) WriterFloor(ctx context.Context, marks ...Mark) (floor int64, ok bool, err error) {
	var newestMark uint64
	for _, mark := range marks {
		newestMark = max(newestMark, mark.Xid)
	}
	var compared any
	if newestMark > 0 {
		compared = strconv.FormatUint(newestMark, 10)
	}
	batch := &pgx.Batch{}
	batch.Queue(oldestEventWriterSQL, compared)
	batch.Queue(eventLogIdentityQuery)
	results := h.db.SendBatch(ctx, batch)
	var oldestText *string
	var log string
	err = results.QueryRow().Scan(&oldestText)
	if err == nil {
		err = results.QueryRow().Scan(&log)
	}
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = knownEventLog(log)
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the oldest transaction that can write the event log: %w", err)
	}
	oldest, err := parseOldestEventWriter(oldestText)
	if err != nil {
		return 0, false, fmt.Errorf("read the oldest transaction that can write the event log: %w", err)
	}
	if safe, of := h.ProvenLog(); of == log {
		floor = safe
	}
	for _, mark := range marks {
		if mark.Log == log && oldest > mark.Xid {
			return max(floor, mark.Newest), true, nil
		}
	}
	return floor, false, nil
}
