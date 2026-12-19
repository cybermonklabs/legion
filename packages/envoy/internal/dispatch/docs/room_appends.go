package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file stores a room's browser updates in batches on the room-appends pool
// (store.Pool.RoomAppends): one transaction stores a run of the room's queued updates in the
// room's commit order, one row per update. ygo's persistence worker calls StoreUpdateStored with
// an update (StoreUpdateContext is the same call without its report); StoreUpdateStored calls
// AppendRoomFlush, which runs appendRoomTx.
//
// The batch. StoreUpdateStored can wait until roomAppendLinger after the room's observer took
// its update for more of the room's updates, then reads the commit position its batch runs
// through (roomBatchThrough). appendRoomTx reads the run under the document's advisory lock
// (Service.flushRun): the durable classes of the update's room instance queued at a position
// through that one and not marked stored, in the queue's order, which need not be the order of
// the calls.
//
// The gate. Under the same lock, for an append a room cursor gates (resolvedAppendingCursor),
// appendRoomTx calls gateAppend, which decides which updates of a document whose issue has closed
// are stored: the prefix of the run that observedBeforeClose admits. gateAppend refuses the run
// (ErrIssueClosed) when that prefix is empty. Otherwise appendRoomTx writes the prefix, and once
// the writes pipeline and its commit have returned without error it records the rest of a flush's
// run on the flush (RoomFlush.cut); those classes stay queued, not marked stored.
//
// The report. StoreUpdateStored reports whether a committed transaction holds its update once the
// call returns, and ygo answers a browser's edit 1 only once what the room integrated of it is
// reported stored (Server.AnswerOnceStored). The bytes a frame parks are outside the report: ygo
// hands the room's persistence only what a commit integrated, and storeParked stores the parked
// bytes on their own. Their answer stays with Server.AnswerParkedNotApplied, which is off, so ygo
// answers such a frame on the room's integrated commits alone. StoreUpdateStored reports stored
// when its own append committed, and when another writer's committed transaction holds the
// update: the update's class is marked stored, or a suppression slot whose writer stored it takes
// an update with no class. It reports not stored when the room has failed (its roomFailed
// checks), when the update took a slot its writer discarded, when its instance has dropped an
// update the gate refused (roomCursor.refusalDropped), when the gate refuses the update
// (ErrIssueClosed, ErrDocumentDeleted) or cuts it (RoomFlush.cut), and when its append fails or a
// fresh copy cannot decode it, which fail the room (failRoom) before the call returns the error.
// StoreUpdateContext returns only the error, so its nil return is either report.

// roomAppendLinger is how long after the room's observer took an update the update's call can
// wait for more of the room's updates before it runs its batch (roomBatchThrough,
// StoreUpdateStored).
const roomAppendLinger = 50 * time.Millisecond

// roomAppendBatchUpdates and roomAppendBatchBytes cap the run batchRunLocked takes from the update
// whose call runs the batch: after that update, it takes another only while the run stays within
// both. The batch also takes the unstored durable updates of that update's room instance queued
// before it (flushRun), which the caps do not count. queueUpdateClass wakes the waiting lingers
// when the room's queue reaches either.
const (
	roomAppendBatchUpdates = 256
	roomAppendBatchBytes   = 1 << 20
)

// roomCommitTimeout bounds a room batch's writes pipeline and its commit (appendRoomTx), which a
// flush sends holding the room's state. It is far above a batch's commit under load and as long as
// duty.LeaseCall gives one statement, so only a connection that stopped answering meets it.
const roomCommitTimeout = 5 * time.Second

// BrowserUpdate is one update an append stores (appendWrites): its bytes, whether it changes the
// document's rendered content, its browser edit's in-flight credit (nil for none), and Observed,
// when the room's observer took it, which gateAppend judges against the document's issue close in
// a browser's append (appendBrowser, observedBeforeClose). Observed is zero for an update that
// carries no observed time, such as the parked bytes AppendParkedUpdate stores; once the issue has
// closed, gateAppend does not admit such an update to a browser's append. Its fields are exported
// so a test store in another package can hand a batch on.
type BrowserUpdate struct {
	Update         []byte
	ContentChanged bool
	Credit         *UpdateCredit
	Observed       time.Time
	guarded        []guardedRange
	landed         []guardedRange
}

// AppendRoomFlush runs appendRoomTx for flush: one transaction, under the document's advisory
// lock, that stores the run of flush's room instance through `through` read off the room's queue
// (Service.flushRun), or the prefix of it the gate admits (gateAppend). The update bytes are not
// passed: the queue holds them. It returns the last version the transaction appended, and zero
// when it appended none or failed, with appendRoomTx's error. StoreUpdateStored calls it, and
// credit is the calling update's credit: appendRoomTx lands it once holdRoom has succeeded, and
// StoreUpdateStored lands it as it returns. A refusal of the run for the delete or the closed
// issue, or a cut of the calling update from it, marks flush's instance before the next holder
// of the document's lock can meet the gate (roomCursor.refusalDropped, appendRoomTx).
func (p *PgVersioned) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	_, err := p.appendRoomTx(ctx, room, flush, through, credit, nil, true)
	if err != nil || len(flush.versions) == 0 {
		return 0, err
	}
	return flush.versions[len(flush.versions)-1], nil
}

// AppendUpdatesWithCredit validates each of updates on its own (validateUpdate), stores them, or
// the prefix the gate admits (gateAppend), in one appendRoomTx transaction gated on the room
// cursor ctx carries, if any, and returns the version the first was stored at. It returns an
// error before any transaction when updates is empty or one does not validate.
// StoreUpdateStored calls it for an update no class holds.
func (p *PgVersioned) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	return p.appendUpdates(ctx, room, updates, true)
}

// appendUpdates is AppendUpdatesWithCredit with owes, whether the transaction marks the document
// owing a settlement; AppendParkedUpdate calls it with owes false.
func (p *PgVersioned) appendUpdates(ctx context.Context, room string, updates []BrowserUpdate, owes bool) (persistence.Version, error) {
	if len(updates) == 0 {
		return 0, fmt.Errorf("append document updates: no update to append")
	}
	for _, update := range updates {
		if err := validateUpdate(update.Update, p.maxPendingItems); err != nil {
			return 0, err
		}
	}
	return p.appendRoomTx(ctx, room, nil, 0, nil, updates, owes)
}

// appendRoomTx stores a run of room's updates in one transaction and returns the version the
// run's first update was stored at, zero for an empty run, which it does not commit. For a flush
// the run is flush's classes through `through`, read off the room's queue under the document's
// lock (Service.flushRun); otherwise it is given. owes is whether the transaction marks the
// document owing a settlement (appendWrites).
//
// It takes the room's in-process lock and then a connection of the room-appends pool
// (store.Pool.RoomAppends), through holdRoom, and sends on that connection, in order: a pipeline
// that begins the transaction, takes the document's advisory lock for it
// (lockRoomTxStatement) and reads the gate
// (queueAppendGate); the gate read again under a prune checkpoint's ceiling when the first read
// finds one; the reads gateAppend makes of a replaced history (storedHistoryHolds); once
// gateAppend has passed the run where a room cursor gates it, cutRefusedGuards's read of
// doc_refused_clients when the run holds a guarded update, landedGuardRewrites's read of the rows
// a guarded landing moves (landedGuardRowsStatement, inside appendWrites) when it holds a landing,
// and a pipeline of the writes (appendWrites) and the commit. Neither of the opening pipeline's
// first two statements takes a transaction id, so the transaction holds none across the gate's
// decode (INFRA-636).
//
// The commit is the last trip it makes: the lock it holds is the transaction's, which Postgres
// gives back as that transaction ends, so no unlock follows and the connection goes back to its
// pool holding nothing. A transaction still open when the append returns is rolled back instead,
// bounded (duty.LeaseCall), and a connection whose rollback did not answer is closed rather than
// given back, since what its session still holds is unknown.
//
// The lock passing on at the commit is what the run is held across: before the writes pipeline
// goes, a flush locks the room's state (the record flushRun read the queue from) and the run's
// versions are recorded in flight on the cursor the run was gated on (recordInFlight), exactly as
// a live write's commit holds its own (Ledger.takeRoomCursors, commitConsuming). So a writer that
// takes the document's lock the instant the commit drops it waits for those versions
// (roomCursor.resolved) and finds the run marked stored rather than storing it a second time. The
// writes pipeline and its commit go under roomCommitTimeout: every other holder of that state on
// this process waits on them - the drain of the room's updates, a failure of the room, a live
// write's open, a settlement - and on a half-open connection an unbounded commit would hold the
// state until TCP gives the connection up.
//
// Once the writes pipeline and its commit have returned without error, the run lands on the
// cursor (landInFlight) and it records what it stored: for a flush, the run and its cut on flush
// (RoomFlush.appendedRun, RoomFlush.cut), the stored classes marked stored with each credit held
// and landed (RoomFlush.markStored), the room's shadow dropped if drained
// (dropDrainedShadowLocked) and the batch counted (committed), all under the state it took; for
// given updates, their credits held.
//
// On a failed commit, one that met roomCommitTimeout included, a flush fails its room while it
// still holds that state, and every ending that did not land drops the run in a deferred step, so
// no version the store never took is ever held. That step also lets go of a flush's state on every
// ending that has not let go of it, a panic included. It returns zero and the error of holdRoom, a
// pipeline, the gate read, gateAppend (ErrDocumentDeleted, ErrIssueClosed when it admits no update
// of the run, ErrRoomBehindHead) or appendWrites.
//
// A flush whose run the gate refuses for the delete or the closed issue (ErrDocumentDeleted,
// ErrIssueClosed), or from which it cuts the update whose call runs the flush (RoomFlush.caller),
// marks the room's instance (roomCursor.dropRefused) before a writer that takes the document's
// lock next can meet the gate: a refusal while its transaction, which finish rolls back, still
// holds that lock, and a cut once the commit has answered and before the run lands, which a
// writer that took the lock at the commit waits for (roomCursor.resolved). The update leaves the
// room's queue only when its call returns (StoreUpdateStored), so that writer finds the mark when
// it meets the gate. The mark can also be taken with no update dropped: a writer that finds an
// instance loaded before a delete the document has had since marks it too
// (Service.dropOutlivedInstance). Whoever took the mark starts the instance's close: the call of
// the update the instance dropped, when it returns (StoreUpdateStored, appendFailed), or the
// writer that found the instance outlived, at once. A run of an instance that has dropped an
// update the gate refused - a flush's, or the bytes a commit parked (storeParked), which are given
// with the instance's cursor - is refused by the gate (errRoomDroppedRefusal) and dropped here:
// nothing is stored and no error is returned, since the call of the update the instance dropped
// is dropping it already. That close does not begin before that call returns, so a run of the
// marked instance can reach the gate, and a writer can take the lock, before the close has begun.
// The reads of the mark that come before this append (StoreUpdateStored, storeParked) only spare
// it the connection and the lock; this one decides.
// A call with no cursor takes no mark, records no version in flight and is not gated: an update
// no class was recorded for names no instance.
func (p *PgVersioned) appendRoomTx(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit, given []BrowserUpdate, owes bool) (first persistence.Version, err error) {
	conn, ctx, release, err := p.holdRoom(ctx, room, true, func(ctx context.Context) (*pgxpool.Conn, error) {
		appends, err := p.store.Pool.RoomAppends()
		if err != nil {
			return nil, err
		}
		conn, err := appends.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("acquire document append connection: %w", err)
		}
		return conn, nil
	})
	if err != nil {
		return 0, err
	}
	// Deferred first, so it runs last: once the note below is made and the lock, the connection and
	// the in-process lock are all given back.
	defer func() {
		if p.afterAppendRelease != nil {
			p.afterAppendRelease(room)
		}
	}()
	// stored is the last version the transaction committed, -1 while it has committed none.
	// Deferred before release, the compaction note (PgVersioned.noted) runs after it, once the
	// append holds no lock.
	stored := int64(-1)
	defer func() {
		if stored >= 0 {
			p.noted(room, stored)
		}
	}()
	defer release()

	trips := 0
	send := func(ctx context.Context, batch *pgx.Batch) error {
		trips++
		return conn.SendBatch(ctx, batch).Close()
	}
	open := false
	// land lands credit and the credits of given (UpdateCredit.landed, which lands a credit once).
	// finish calls it first. Deferred here, it also lands them where a context error
	// of the opening pipeline skips finish. A holdRoom failure returns before this defer and lands
	// nothing here.
	land := func() {
		credit.landed()
		for _, update := range given {
			update.Credit.landed()
		}
	}
	defer land()
	// finish ends the append once the opening pipeline may have begun its transaction, in this
	// order: it lands the credits, attempts a rollback of a transaction still open, closes the
	// connection where that rollback did not answer, and for a flush adds the round trips counted
	// in trips to the room's figures.
	//
	// The rollback runs under duty.LeaseCall rather than ctx, which may have ended, or an unbounded
	// context, under which a rollback on a half-open connection would hold this call's locks until
	// TCP gives the connection up.
	finish := func() {
		land()
		if open {
			if p.beforeAppendRollback != nil {
				p.beforeAppendRollback(room, conn)
			}
			rollback := &pgx.Batch{}
			rollback.Queue(`rollback`)
			rollbackCtx, cancel := duty.LeaseCall()
			err := send(rollbackCtx, rollback)
			cancel()
			if err != nil {
				closeRoomConnection(p.logger, conn, room, err)
			}
		}
		if flush != nil {
			flush.service.appendFigures.roundTrips.Add(uint64(trips))
		}
	}

	opening := &pgx.Batch{}
	opening.Queue(`begin`)
	opening.Queue(lockRoomTxStatement, room)
	gate := queueAppendGate(opening, room, nil)
	// finish is deferred only once the opening pipeline, which begins the transaction, has
	// answered. On a context error pgx sends nothing or closes the connection, so there is no
	// transaction to roll back and finish is skipped; the lock, had the pipeline taken it, goes
	// with the transaction Postgres ends. On another error the transaction may be open, aborted
	// by that error, so finish runs and rolls it back.
	open = true
	if err := send(ctx, opening); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			finish()
		}
		return 0, fmt.Errorf("begin document update: %w", err)
	}
	defer finish()
	read, err := gate.result()
	if err != nil {
		return 0, err
	}
	var pruneCeiling *int64
	if read.pruneCeiling != nil {
		// A crash left a prune half done. Its deletes are queued with the writes below, since a
		// delete here would assign the transaction an id before the gate's decode
		// (storedHistoryHolds, INFRA-636). This pipeline reads the gate again under the
		// checkpoint's ceiling, the history those deletes leave.
		pruneCeiling = read.pruneCeiling
		rereading := &pgx.Batch{}
		gate = queueAppendGate(rereading, room, pruneCeiling)
		if err := send(ctx, rereading); err != nil {
			return 0, fmt.Errorf("finish the document's prune: %w", err)
		}
		if read, err = gate.result(); err != nil {
			return 0, err
		}
	}
	// The cursor is read once the opening pipeline holds the document's lock
	// (resolvedAppendingCursor), which waits there for the versions another writer's commit left in
	// flight, so the gate reads the committed run and the generation the room loaded.
	gating, err := resolvedAppendingCursor(ctx, room, flush)
	if err != nil {
		return 0, err
	}
	var updates []BrowserUpdate
	var taking []*queuedClass
	if flush != nil {
		updates, taking = flush.service.flushRun(flush, through)
	} else {
		updates = given
	}
	if len(updates) == 0 {
		return 0, nil
	}
	head, admitted := read.latest, len(updates)
	if gating != nil {
		var replaced bool
		head, admitted, replaced, err = gateAppend(ctx, p.logger, conn, room, gating, appendBrowser, updates, read, p.maxPendingItems, p.closeMargin)
		if err != nil {
			// The gate refused the run for the mark its instance holds: the update that took it
			// was refused and dropped before, so this run is dropped as it was, and it fails no
			// room and starts no close of its own.
			if errors.Is(err, errRoomDroppedRefusal) {
				return 0, nil
			}
			if flush != nil && (errors.Is(err, ErrIssueClosed) || errors.Is(err, ErrDocumentDeleted)) {
				// The gate refused the run whole, and its call drops the update (StoreUpdateStored).
				// The instance is marked now, under the document's lock, which finish gives back
				// only once this returns: the refused update stays in the room's queue until that
				// call returns, and a writer that takes the lock from here on reads the queue and
				// finds the mark with it.
				flush.cursor.dropRefused()
			}
			return 0, err
		}
		if replaced {
			p.markRunReplaced(room, roomCursorFrom(ctx), flush)
		}
	}
	// A closed issue's gate admits a prefix of the run (gateAppend, RoomFlush.cut).
	updates = updates[:admitted]
	updates, err = cutRefusedGuards(ctx, conn, room, updates)
	if err != nil || len(updates) == 0 {
		return 0, err
	}
	first = persistence.Version(head + 1)
	// nil tx: this batch commits on its own connection, not in a caller's transaction.
	plan, err := p.appendWrites(ctx, nil, conn, room, head, updates, owes)
	if err != nil {
		return 0, err
	}
	// The transaction's lock passes on at its commit, so from here the run is held as a live
	// write's commit holds its own (Ledger.takeRoomCursors). A flush takes
	// the state it read the queue from, which it holds across the commit so that a writer taking
	// the document's lock the instant the commit drops it finds this run marked stored rather
	// than storing it again (commitConsuming takes it for the same reason); an append of parked
	// bytes or of given updates has no queued class to mark and takes no state. The run's
	// versions then stand in flight on the cursor the run was gated on, so a decision taken under
	// that lock waits for the commit's answer rather than trusting a version the store may never
	// hold.
	var state *roomState
	if flush != nil {
		state = flush.state
		state.mu.Lock()
	}
	run := make([]persistence.Version, 0, int64(plan.last)-head)
	for version := head + 1; version <= int64(plan.last); version++ {
		run = append(run, persistence.Version(version))
	}
	cursor := roomCursorFrom(ctx)
	if flush != nil {
		cursor = flush.cursor
	}
	recordInFlight(cursor, run)
	// landed is set once the commit has answered and the run has landed. Every other ending
	// drops the run here, after a flush has failed its room below, so no version the store never
	// took is ever held and a reader waiting on one finds a flush's room failed. A flush's state
	// goes here too unless the bookkeeping after the landing let go of it (state nil), so a panic
	// on any path leaves the state free. Deferred last, it runs before the rollback finish makes
	// and before the credits land, neither of which may hold a room's state.
	landed := false
	defer func() {
		if !landed {
			dropInFlight(cursor, run)
		}
		if state != nil {
			flush.service.unlockState(room, state)
		}
	}()
	second := &pgx.Batch{}
	// A half-done prune's statements go first, so the rows above the ceiling are deleted before
	// the insert writes rows at the head the ceiling-bounded read gave.
	if pruneCeiling != nil {
		store.QueueExec(second, takePruneCheckpointWhat, takePruneCheckpointStatement, room)
		store.QueueExec(second, finishPruneWhat, finishPruneStatement, room, *pruneCeiling)
	}
	for _, statement := range plan.statements {
		statement.queue(second)
	}
	// The commit ends the writes pipeline, so the transaction holds its id for that one round trip.
	second.Queue(`commit`)
	committing, cancel := context.WithTimeout(ctx, roomCommitTimeout)
	err = send(committing, second)
	cancel()
	if err != nil {
		err = fmt.Errorf("commit document update: %w", err)
		if p.afterAppendCommitFailed != nil {
			p.afterAppendCommitFailed(room, err)
		}
		if flush != nil {
			// The room fails while this call still holds its state, before the deferred step
			// drops the run: a writer waiting on these versions then meets a failed room rather
			// than a room standing where the store may not. Parked bytes and given updates are
			// failed by their callers once this returns (storeParked, StoreUpdateStored).
			flush.service.failRoomLocked(room, state, err)
		}
		return 0, err
	}
	last := plan.last
	open, stored = false, int64(last)
	if p.afterAppendCommit != nil {
		for _, version := range run {
			p.afterAppendCommit(room, version)
		}
	}
	if flush != nil && slices.Contains(taking[admitted:], flush.caller) {
		// The update whose call runs this batch, cut from it, is dropped with that call. The
		// instance is marked before the run lands: a writer that took the document's lock at the
		// commit waits for the run (roomCursor.resolved), and so meets the gate with the mark.
		flush.cursor.dropRefused()
	}
	// The commit made the run durable, so its versions leave the in-flight set for the cursor
	// itself (landInFlight, which advances by each as advanceRoomCursor does).
	landInFlight(cursor, run)
	landed = true
	if flush == nil {
		for index, update := range updates {
			update.Credit.held(first + persistence.Version(index))
		}
		return first, nil
	}
	flush.appendedRun(taking[:admitted], updates, persistence.Version(head+1))
	flush.cut = taking[admitted:]
	// The classes are marked stored under the state this call has held since before the commit,
	// so each credit of that state lands through markStored's locked form and the rest land once
	// the state is released, as a joined transaction's commit lands them (commitConsuming).
	unlanded := flush.markStored(func(held *roomState) bool { return held == flush.state })
	dropped := state.dropDrainedShadowLocked()
	flush.service.unlockState(room, state)
	state = nil
	dropped.release()
	for _, credit := range unlanded {
		credit.landed()
	}
	flush.service.appendFigures.committed(len(updates))
	return first, nil
}

// closeRoomConnection destroys conn rather than giving it back to its pool: it is hijacked out of
// the pool and closed under a bound of its own (duty.LeaseCall), as duty.FreeSessionLock destroys
// a connection whose unlock did not answer. A rollback that did not answer, cause, leaves what
// that connection's session holds unknown - its transaction may still be open, and the document's
// lock with it - and the pool's next caller would inherit it. Closing ends the session, and
// Postgres ends the transaction and drops its locks with it. A failure to close goes to logger,
// the store's (logTo); the caller gives the connection back as usual afterwards, which a
// hijacked connection ignores.
func closeRoomConnection(logger *slog.Logger, conn *pgxpool.Conn, room string, cause error) {
	dead := conn.Hijack()
	closeCtx, cancel := duty.LeaseCall()
	defer cancel()
	if err := dead.Close(closeCtx); err != nil {
		logTo(logger).Error("dispatch: close the room append's connection",
			"room", room, "rollback", cause, "error", err)
	}
}

// roomBatchThrough answers, under room's state lock, the commit position the call for class runs
// its batch through: the position of the last class of the run batchRunLocked takes from class,
// or class's own position when room has no record, its queue no longer holds class, or a
// suppression slot is queued for room (suppressionQueued). With linger, for a run that is not
// full, it answers instead the channel to wait on and how long to wait, until roomAppendLinger
// after class was observed, unless the service is stopping, room is shutting down, the record
// counts an append waiter (appendWaiters) or its appends were asked to go after class was
// observed (appendsFlushed). StoreUpdateStored waits, and then calls it again without linger.
func (s *Service) roomBatchThrough(room string, class *queuedClass, linger bool) (through uint64, wake <-chan struct{}, wait time.Duration) {
	state := s.lockExistingState(room)
	if state == nil {
		return class.seq, nil, 0
	}
	defer s.unlockState(room, state)
	at := slices.Index(state.updateClasses, class)
	if at < 0 || s.suppressionQueued(room) {
		return class.seq, nil, 0
	}
	end, full := batchRunLocked(state.updateClasses, at)
	if linger && !full && state.appendWaiters == 0 && !s.stopping.Load() && !s.shuttingDown(room) && class.observed.After(state.appendsFlushed) {
		if wait = time.Until(class.observed.Add(roomAppendLinger)); wait > 0 {
			return 0, state.appendLinger.wait(), wait
		}
	}
	return state.updateClasses[end-1].seq, nil, 0
}

// askRoomAppends cuts short the lingers of room's appends on the record it finds: it sets the
// record's appendsFlushed to now and counts an append waiter on it until done is called, the two
// marks roomBatchThrough reads, and wakes the lingers waiting on it (appendLinger). With no record
// it changes nothing, and done does nothing. roomQueries.query calls it.
func (s *Service) askRoomAppends(room string) (done func()) {
	state := s.lockExistingState(room)
	if state == nil {
		return func() {}
	}
	state.appendsFlushed = time.Now()
	state.appendWaiters++
	state.appendLinger.wake()
	s.unlockState(room, state)
	return func() {
		state.mu.Lock()
		state.appendWaiters--
		s.unlockState(room, state)
	}
}

// batchRunLocked answers end, where the run a batch for queue[at] takes ends: queue[at:end]. The
// run takes queue[at], then each later class until one that is stored, handed, not durable or of
// another room instance (cursor) than queue[at]'s, or one more would pass roomAppendBatchUpdates
// or roomAppendBatchBytes. full reports that a cap ended the run, or that the run reached the
// queue's end at a cap; a run stopped by a class it may not take reports not full, at a cap or
// not. Its caller holds the queue's state.mu.
func batchRunLocked(queue []*queuedClass, at int) (end int, full bool) {
	cursor := queue[at].cursor
	count, size := 0, 0
	for index := at; index < len(queue); index++ {
		class := queue[index]
		if index > at && (class.stored.Load() || class.handed || !class.durable || class.cursor != cursor) {
			return index, false
		}
		if count == roomAppendBatchUpdates || (count > 0 && size+len(class.update) > roomAppendBatchBytes) {
			return index, true
		}
		count++
		size += len(class.update)
	}
	return len(queue), count == roomAppendBatchUpdates || size >= roomAppendBatchBytes
}

// suppressionQueued is whether a suppression slot is queued for room's persistence. Its caller
// holds room's state.mu, which is taken before suppressMu, as failRoomLocked takes the two.
func (s *Service) suppressionQueued(room string) bool {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	return len(s.suppressed[room]) > 0
}

// warmRoomAppends opens a connection of the room-appends pool (store.Pool.RoomAppends) on a
// goroutine of its own and gives it back to the pool, when the pool holds no connection and no
// other warm-up runs (warmingAppends), so a room's next batch can find one idle rather than dial
// one while its update waits to be durable. It does not wait for the open and drops its error.
// onLoadDocument calls it.
func (s *Service) warmRoomAppends() {
	appends, err := s.store.Pool.RoomAppends()
	if err != nil || appends.Stat().TotalConns() > 0 || !s.warmingAppends.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.warmingAppends.Store(false)
		if conn, err := appends.Acquire(context.Background()); err == nil {
			conn.Release()
		}
	}()
}

// roomAppendBatchSizes are the upper bounds of the batch-size histogram's buckets: 1, 2, 3-4, 5-8,
// and so on to 129-256, roomAppendBatchUpdates. committed counts a larger batch in the last
// bucket: a batch's run also takes the unstored durable updates of its caller's room instance
// queued before its caller's.
var roomAppendBatchSizes = [...]int{1, 2, 4, 8, 16, 32, 64, 128, 256}

type roomAppendFigures struct {
	batches    atomic.Uint64
	updates    atomic.Uint64
	roundTrips atomic.Uint64
	sizes      [len(roomAppendBatchSizes)]atomic.Uint64
}

func (f *roomAppendFigures) committed(size int) {
	f.batches.Add(1)
	f.updates.Add(uint64(size))
	f.sizes[min(sort.SearchInts(roomAppendBatchSizes[:], size), len(f.sizes)-1)].Add(1)
}

// dropUpdate takes a failed room's update, which it does not store, off its record: the class
// consumeUpdateClass finds for update, if any, leaves the queue and ends the append the record
// counts for it (finishUpdateClass), the class leaves its instance's unstored updates, and its
// credit lands. Left counted, the append would keep the record's count of appends above zero.
// StoreUpdateStored calls it when the room has failed.
func (a *servicePersistenceAdapter) dropUpdate(room string, update []byte) {
	class, counted, found := a.service.consumeUpdateClass(room, update)
	if found {
		a.service.finishUpdateClass(room, counted, class)
	}
	class.instance.unlistUnstored(class)
	class.credit.landed()
}
