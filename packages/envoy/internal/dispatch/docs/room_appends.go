package docs

import (
	"context"
	"errors"
	"fmt"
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
// The gate. Under the same lock, for an append a room cursor gates (appendingCursor),
// appendRoomTx calls gateAppend, which decides which updates of a document whose issue has closed
// are stored: the prefix of the run that observedBeforeClose admits. gateAppend refuses the run
// (ErrIssueClosed) when that prefix is empty. Otherwise appendRoomTx writes the prefix, and once
// the writes pipeline and its commit have returned without error it records the rest of a flush's
// run on the flush (RoomFlush.cut); those classes stay queued, not marked stored.
//
// The report. StoreUpdateStored reports whether a committed transaction holds its update once the
// call returns, and ygo answers a browser's edit 1 only once what the room integrated of it is
// reported stored (Server.AnswerOnceStored). The bytes a frame parks are outside the report: ygo
// hands the room's persistence only what a commit integrated, and the room's appender stores the
// parked bytes on their own (parked_appender.go). The store hold keeps the frame's SyncStatus back
// until they are stored (send_hold.go, "The receipt"). A frame that leaves a part waiting is
// answered 0 (Server.AnswerParkedNotApplied); once that part applies, the room asks the page for
// its state again and answers the resync 1 once it is stored (parked_resync.go).
// StoreUpdateStored reports stored
// when its own append committed, and when another writer's committed transaction holds the
// update: the update's class is marked stored, or a suppression slot whose writer stored it takes
// an update with no class. It reports not stored when the room has failed (its roomFailed
// checks), when the update took a slot its writer discarded, when its instance holds an update the
// store never will (roomCursor.refusalDropped), when the gate refuses the update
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
	admission      *schemaAdmission
	instance       *roomInstance
	guarded        []guardedRange
	landed         []guardedRange
	// refusedCut, where set, is where the append's cut of refused suffixes reports the ones the
	// guarded update held a struct of (cutRefusedGuards, AppendGuardedUpdate).
	refusedCut *[][2]uint64
}

var errSocketProjectAccess = fmt.Errorf("%w: the document socket no longer has project access", ErrServiceUnavailable)

type parkedWriteAdmissionKey struct{}

// checkSocketProjectAccess runs inside the append transaction under the document lock.
// Refuse the entire batch: even another peer's update can depend on the refused bytes.
func checkSocketProjectAccess(ctx context.Context, q store.Queryer, room string, flush *RoomFlush, updates []BrowserUpdate) error {
	var scratch [4]*schemaAdmission
	checked := scratch[:0]
	cursor := roomCursorFrom(ctx)
	if flush != nil {
		cursor = flush.cursor
	}
	check := func(admission *schemaAdmission) error {
		if admission == nil || admission.canWrite == nil || slices.Contains(checked, admission) {
			return nil
		}
		allowed, err := admission.canWrite(ctx, q, room)
		if err != nil || !allowed {
			cursor.dropRefused()
			if err != nil {
				return fmt.Errorf("%w: check the append's project: %w", errSocketProjectAccess, err)
			}
			return errSocketProjectAccess
		}
		checked = append(checked, admission)
		return nil
	}
	if parked, ok := ctx.Value(parkedWriteAdmissionKey{}).(*schemaAdmission); ok {
		return check(parked)
	}
	var instance *roomInstance
	for _, update := range updates {
		if err := check(update.admission); err != nil {
			return err
		}
		if instance == nil {
			instance = update.instance
		}
	}
	if instance != nil {
		instance.unstoredMu.Lock()
		var pending []*schemaAdmission
		for _, admission := range instance.delivery.parkedChecks {
			if !slices.Contains(checked, admission) && !slices.Contains(pending, admission) {
				pending = append(pending, admission)
			}
		}
		instance.unstoredMu.Unlock()
		for _, admission := range pending {
			if err := check(admission); err != nil {
				return err
			}
		}
	}
	return nil
}

// AppendRoomFlush runs appendRoomTx for flush: one transaction, under the document's advisory
// lock, that stores the run of flush's room instance through `through` read off the room's queue
// (Service.flushRun), or the prefix of it the gate admits (gateAppend). The update bytes are not
// passed: the queue holds them. It returns the last version the transaction appended, and zero
// when it appended none or failed, with appendRoomTx's error. StoreUpdateStored calls it, and
// credit is the calling update's credit: appendRoomTx lands it once holdRoom has succeeded, and
// StoreUpdateStored lands it as it returns. A refusal of the run for the delete or the closed
// issue, or a cut of the calling update from it, marks flush's instance under the lock
// (roomCursor.refusalDropped).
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
// that takes the document's session-level advisory lock, begins and reads the gate
// (queueAppendGate); the gate read again under a prune checkpoint's ceiling when the first read
// finds one; the reads gateAppend makes of a replaced history (storedHistoryHolds); once
// gateAppend has passed the run where a room cursor gates it, cutRefusedGuards's read of
// doc_refused_clients when the run holds a guarded update, landedGuardRewrites's read of the rows
// a guarded landing moves (landedGuardRowsStatement, inside appendWrites) when it holds a landing,
// and a pipeline of the writes (appendWrites) and the commit. It takes no pg_advisory_xact_lock:
// the session holds the document's lock already.
//
// Once the writes pipeline and its commit have returned without error, before the unlock, it
// records what it stored: for a flush, the run and its cut on flush (RoomFlush.appendedRun,
// RoomFlush.cut), the versions on the instance's cursor, the stored classes marked stored with
// each credit held and landed (RoomFlush.markStored), the room's shadow dropped if drained
// (dropDrainedShadowLocked) and the batch counted (committed); for given updates, their credits
// held and the versions on ctx's room cursor.
//
// On an error it returns zero and the error of holdRoom, a pipeline, the gate read, gateAppend
// (ErrDocumentDeleted, ErrIssueClosed when it admits no update of the run, ErrRoomBehindHead) or
// appendWrites.
//
// A flush whose run the gate refuses for the delete or the closed issue (ErrDocumentDeleted,
// ErrIssueClosed), or from which it cuts the update whose call runs the flush (RoomFlush.caller),
// marks the room's instance (roomCursor.dropRefused) before the unlock: the update leaves the
// room's queue only when its call returns (StoreUpdateStored), so a writer that takes the
// document's lock the unlock gives back finds the mark when it meets the gate. The mark can also
// be taken with no update dropped: a writer that finds an instance loaded before a delete the
// document has had since marks it too (Service.dropOutlivedInstance), and so does the room's drain
// for an instance whose commit ygo logged unobserved (classifyDrained), under the room's deliver
// and without the document's lock: that commit is never queued, and the drain marks the instance
// before it queues any later class of it, so no writer finds a later class of the instance without
// the mark. Whoever took the mark starts the instance's close: the call of the update the instance
// dropped, when it returns (StoreUpdateStored, appendFailed), the writer that found the instance
// outlived, at once, or the drain, which fails the room at once (failRoom). A run of a marked
// instance - a flush's, or the bytes a commit parked (storeParkedEntry), which are given with the
// instance's cursor - is refused by the gate (errRoomDroppedRefusal) and dropped here: nothing is
// stored, no error is returned and no version is answered, since the instance's close is owed
// already, by the call of the update the instance dropped or by the room's failure. A refusal's
// close does not begin before that call returns, so a run of the marked instance can reach the
// gate, and a writer can take the lock, before the close has begun. The reads of the mark that
// come before this append (StoreUpdateStored, storeParkedEntry) only spare it the connection and
// the lock; this one decides.
// A call with no cursor takes no mark and is not gated: an update no class was recorded for
// names no instance.
//
// A room's batch (flush) first waits out store_delay_ms (awaitStoreDelay).
func (p *PgVersioned) appendRoomTx(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit, given []BrowserUpdate, owes bool) (first persistence.Version, err error) {
	if flush != nil {
		flush.service.awaitStoreDelay(ctx)
	}
	started := time.Now()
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
	// finish calls it before freeRoomLock. Deferred here, it also lands them where a context error
	// of the opening pipeline skips finish. A holdRoom failure returns before this defer and lands
	// nothing here.
	land := func() {
		credit.landed()
		for _, update := range given {
			update.Credit.landed()
		}
	}
	defer land()
	// finish ends the append once the opening pipeline may have taken the session lock, in this
	// order: it lands the credits, attempts a rollback of a transaction still open, calls
	// freeRoomLock, and for a flush adds the round trips counted in trips to the room's figures.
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
			_ = send(rollbackCtx, rollback)
			cancel()
		}
		if p.beforeAppendUnlock != nil {
			p.beforeAppendUnlock(room, conn)
		}
		// The unlock counts as a trip whether or not freeRoomLock sends it.
		trips++
		freeRoomLock(p.logger, conn, room)
		if flush != nil {
			flush.service.appendFigures.roundTrips.Add(uint64(trips))
		}
	}

	opening := &pgx.Batch{}
	opening.Queue(`select pg_advisory_lock(hashtext($1))`, room)
	opening.Queue(`begin`)
	gate := queueAppendGate(opening, room, nil)
	// finish is deferred only once the opening pipeline, which takes the session lock, has
	// answered. On a context error pgx sends nothing or closes the connection, so the session holds
	// no lock to give back and finish is skipped. On another error the lock may be held, since a
	// session-level lock outlives the implicit transaction a later statement's error rolls back,
	// so finish runs.
	open = true
	if err := send(ctx, opening); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			finish()
		}
		return 0, fmt.Errorf("begin document update: %w", err)
	}
	defer finish()
	opened := time.Now()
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
	// The cursor is read once the opening pipeline holds the document's lock (appendingCursor).
	cursor := appendingCursor(ctx, room, flush)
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
	if cursor != nil {
		var replaced bool
		head, admitted, replaced, err = gateAppend(ctx, p.logger, conn, room, cursor, appendBrowser, updates, read, p.maxPendingItems, p.closeMargin)
		if err != nil {
			// The gate refused the run for the mark its instance holds: the update that took it is
			// one the store never takes - the gate refused it and its call dropped it, or ygo logged
			// it unobserved and the drain failed the room (classifyDrained) - so this run is dropped,
			// and it fails no room and starts no close of its own.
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
	if err := checkSocketProjectAccess(ctx, conn, room, flush, updates); err != nil {
		return 0, err
	}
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
	if err := send(ctx, second); err != nil {
		return 0, fmt.Errorf("commit document update: %w", err)
	}
	last := plan.last
	if flush != nil {
		flush.service.holdTimings.recordAppendParts(taking[:admitted], started, opened, time.Now())
	}
	open, stored = false, int64(last)
	if p.afterAppendCommit != nil {
		for version := head + 1; version <= int64(last); version++ {
			p.afterAppendCommit(room, persistence.Version(version))
		}
	}
	if flush == nil {
		for index, update := range updates {
			update.Credit.held(first + persistence.Version(index))
		}
		// The versions this commit stored are recorded on this instance's cursor before the
		// unlock (advanceRoomCursor).
		cursor := roomCursorFrom(ctx)
		for version := head + 1; version <= int64(last); version++ {
			advanceRoomCursor(cursor, persistence.Version(version))
		}
		return first, nil
	}
	flush.appendedRun(taking[:admitted], updates, persistence.Version(head+1))
	flush.cut = taking[admitted:]
	// The update whose call runs this batch, cut from it, is dropped with that call: the instance
	// is marked now, under the document's lock, which finish gives back only once this returns.
	if slices.Contains(flush.cut, flush.caller) {
		flush.cursor.dropRefused()
	}
	advanceRoomCursorThrough(flush.cursor, flush.appended(nil))
	for _, unlanded := range flush.markStored(nil) {
		unlanded.landed()
	}
	state := flush.state
	state.mu.Lock()
	dropped := state.dropDrainedShadowLocked()
	flush.service.unlockState(room, state)
	dropped.release()
	flush.service.appendFigures.committed(len(updates))
	return first, nil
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
// counts for it (finishUpdateClass), the class leaves its instance's unstored updates, which fails
// that instance (failDelivery), and its credit lands. Left counted, the append would keep the
// record's count of appends above zero. StoreUpdateStored calls it when the room has failed.
func (a *servicePersistenceAdapter) dropUpdate(room string, update []byte) {
	class, counted, found := a.service.consumeUpdateClass(room, update)
	if found {
		a.service.finishUpdateClass(room, counted, class)
	}
	class.instance.unlistUnstored(class)
	class.credit.landed()
}

// awaitStoreDelay waits out the delay the safe-delete switches give each batch of a room's edits
// before it is stored (safedeletehooks.Switches.StoreDelay), or until ctx ends: a test measures
// what a slow store costs the delivery of a room's edits with it. Production holds no switches and
// waits for nothing.
func (s *Service) awaitStoreDelay(ctx context.Context) {
	delay := s.safeDeleteHooks.StoreDelay()
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
