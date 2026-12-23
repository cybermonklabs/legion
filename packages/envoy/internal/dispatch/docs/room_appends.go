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

const roomAppendLinger = 50 * time.Millisecond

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
	guarded        []guardedRange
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
	defer func() {
		if p.afterAppendRelease != nil {
			p.afterAppendRelease(room)
		}
	}()
	// Deferred before release, the compaction note and the landings' move run once the append holds no lock.
	stored := int64(-1)
	var landings []guardLanding
	defer func() {
		if stored >= 0 {
			p.noted(room, stored)
		}
		if len(landings) > 0 {
			flush.service.moveLandedLater(room, landings)
		}
	}()
	defer release()

	trips := 0
	send := func(ctx context.Context, batch *pgx.Batch) error {
		trips++
		return conn.SendBatch(ctx, batch).Close()
	}
	open := false
	land := func() {
		credit.landed()
		for _, update := range given {
			update.Credit.landed()
		}
	}
	defer land()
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
	// reopened says the gate's history check ended the read transaction (heldHistoryHolds below),
	// so the writes begin one of their own, with the gate's read (regateWrites).
	reopened := false
	if cursor != nil {
		var replaced bool
		head, admitted, replaced, err = gateAppendChecking(room, cursor, appendBrowser, updates, read, p.closeMargin, func(latest int64, run []BrowserUpdate) (bool, error) {
			// The check decodes the whole stored document, so it runs with no transaction open.
			// The read phase wrote nothing, so ending its transaction here gives up nothing the
			// writes below need; the session keeps the document's lock.
			rollback := &pgx.Batch{}
			rollback.Queue(`rollback`)
			if err := send(ctx, rollback); err != nil {
				return false, fmt.Errorf("end the document update's read before its history check: %w", err)
			}
			open, reopened = false, true
			return p.heldHistoryHolds(ctx, room, latest, run)
		})
		if err == nil && reopened {
			open = true
			head, admitted, err = regateWrites(ctx, send, room, cursor, updates[:admitted], pruneCeiling, head, p.closeMargin)
		}
		if err != nil {
			if errors.Is(err, errRoomDroppedRefusal) {
				return 0, nil
			}
			if flush != nil && (errors.Is(err, ErrIssueClosed) || errors.Is(err, ErrDocumentDeleted)) {
				flush.cursor.dropRefused()
			}
			return 0, err
		}
		if replaced {
			p.markRunReplaced(room, roomCursorFrom(ctx), flush)
		}
	}
	updates = updates[:admitted]
	updates, err = cutRefusedGuards(ctx, conn, room, updates)
	if err != nil || len(updates) == 0 {
		return 0, err
	}
	first = persistence.Version(head + 1)
	plan, err := p.appendWrites(ctx, nil, room, head, updates, owes)
	if err != nil {
		return 0, err
	}
	second := &pgx.Batch{}
	if pruneCeiling != nil {
		store.QueueExec(second, takePruneCheckpointWhat, takePruneCheckpointStatement, room)
		store.QueueExec(second, finishPruneWhat, finishPruneStatement, room, *pruneCeiling)
	}
	for _, statement := range plan.statements {
		statement.queue(second)
	}
	second.Queue(`commit`)
	if err := send(ctx, second); err != nil {
		return 0, fmt.Errorf("commit document update: %w", err)
	}
	last := plan.last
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
		cursor := roomCursorFrom(ctx)
		for version := head + 1; version <= int64(last); version++ {
			advanceRoomCursor(cursor, persistence.Version(version))
		}
		return first, nil
	}
	flush.appendedRun(taking[:admitted], updates, persistence.Version(head+1))
	flush.cut = taking[admitted:]
	if slices.Contains(flush.cut, flush.caller) {
		flush.cursor.dropRefused()
	}
	advanceRoomCursorThrough(flush.cursor, flush.appended(nil))
	for _, unlanded := range flush.markStored(nil) {
		unlanded.landed()
	}
	landings = flush.landings()
	state := flush.state
	state.mu.Lock()
	dropped := state.dropDrainedShadowLocked()
	flush.service.unlockState(room, state)
	dropped.release()
	flush.service.appendFigures.committed(len(updates))
	return first, nil
}

// regateWrites begins the writes' transaction of a run whose history check ended the read's
// (appendRoomTx), reading the gate in the same round trip, and judges the run again on that read
// (gateAppendChecking): an issue's close takes no lock of the document's, so it can commit while
// the history is decoded. The history was checked through checked, where the document's lock
// keeps the head, so a read of any other head refuses the run.
func regateWrites(ctx context.Context, send func(context.Context, *pgx.Batch) error, room string, cursor documentCursor,
	run []BrowserUpdate, ceiling *int64, checked int64, margin time.Duration) (latest int64, admitted int, err error) {
	writes := &pgx.Batch{}
	writes.Queue(`begin`)
	gate := queueAppendGate(writes, room, ceiling)
	if err := send(ctx, writes); err != nil {
		return 0, 0, fmt.Errorf("begin the document update's writes: %w", err)
	}
	read, err := gate.result()
	if err != nil {
		return 0, 0, err
	}
	latest, admitted, _, err = gateAppendChecking(room, cursor, appendBrowser, run, read, margin, func(head int64, _ []BrowserUpdate) (bool, error) {
		return head == checked, nil
	})
	return latest, admitted, err
}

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

func (s *Service) suppressionQueued(room string) bool {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	return len(s.suppressed[room]) > 0
}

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

func (a *servicePersistenceAdapter) dropUpdate(room string, update []byte) {
	class, counted, found := a.service.consumeUpdateClass(room, update)
	if found {
		a.service.finishUpdateClass(room, counted, class)
	}
	class.instance.unlistUnstored(class)
	class.credit.landed()
}
