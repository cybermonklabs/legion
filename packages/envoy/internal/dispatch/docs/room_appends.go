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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const roomAppendLinger = 50 * time.Millisecond

const (
	roomAppendBatchUpdates = 256
	roomAppendBatchBytes   = 1 << 20
)

const roomCommitTimeout = 5 * time.Second

type BrowserUpdate struct {
	Update         []byte
	ContentChanged bool
	Credit         *UpdateCredit
	Observed       time.Time
	admission      *schemaAdmission
	instance       *roomInstance
	guarded        []guardedRange
	landed         []guardedRange
	refusedCut     *[][2]uint64

	othersMeasured   int64
	unmeasuredCredit *UpdateCredit
}

var errSocketProjectAccess = fmt.Errorf("%w: the document socket no longer has project access", ErrServiceUnavailable)

type parkedEntryKey struct{}

func unplacedUpdate(ctx context.Context, update []byte) BrowserUpdate {
	entry, _ := ctx.Value(parkedEntryKey{}).(parkedBytes)
	return BrowserUpdate{Update: update, othersMeasured: entry.othersMeasured, unmeasuredCredit: entry.credit}
}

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
	if parked, ok := ctx.Value(parkedEntryKey{}).(parkedBytes); ok {
		return check(parked.admission)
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

func (p *PgVersioned) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	_, err := p.appendRoomTx(ctx, room, flush, through, credit, nil, true)
	if err != nil || len(flush.versions) == 0 {
		return 0, err
	}
	return flush.versions[len(flush.versions)-1], nil
}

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

type countedTx struct {
	pgx.Tx
	trips int
}

func (tx *countedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	tx.trips++
	return tx.Tx.SendBatch(ctx, batch)
}

func (tx *countedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.trips++
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx *countedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.trips++
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *countedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.trips++
	return tx.Tx.QueryRow(ctx, sql, args...)
}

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
		slog.Warn("PROBE an append takes its connection", "room", room, "at", time.Now().UTC().Format("15:04:05.000000"), "shared_in_use", p.store.Pool.Use().InUse)
		return conn, nil
	})
	if err != nil {
		return 0, err
	}
	defer p.persistenceSeams.onAppendRelease(room)
	stored := int64(-1)
	defer func() {
		if stored >= 0 {
			p.noted(room, stored)
		}
	}()
	defer func() {
		release()
		slog.Warn("PROBE an append gave its connection back", "room", room, "at", time.Now().UTC().Format("15:04:05.000000"), "shared_in_use", p.store.Pool.Use().InUse)
	}()

	tx := &countedTx{Tx: &roomTx{roomConn: conn.Conn()}}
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
			p.persistenceSeams.onAppendRollback(room, conn)
			rollback := &pgx.Batch{}
			rollback.Queue(`rollback`)
			rollbackCtx, cancel := duty.LeaseCall()
			err := tx.SendBatch(rollbackCtx, rollback).Close()
			cancel()
			if err != nil {
				closeRoomConnection(p.logger, conn, room, err)
			}
		}
		if flush != nil {
			flush.service.appendFigures.roundTrips.Add(uint64(tx.trips))
		}
	}

	opening := &pgx.Batch{}
	opening.Queue(`begin`)
	var locks advisorystore.Batch
	locks.Queue(opening, advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Transaction))
	gate := queueAppendGate(opening, room, nil)
	open = true
	if err := locks.Send(ctx, tx, opening).Close(); err != nil {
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
		pruneCeiling = read.pruneCeiling
		rereading := &pgx.Batch{}
		gate = queueAppendGate(rereading, room, pruneCeiling)
		if err := tx.SendBatch(ctx, rereading).Close(); err != nil {
			return 0, fmt.Errorf("finish the document's prune: %w", err)
		}
		if read, err = gate.result(); err != nil {
			return 0, err
		}
	}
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
		head, admitted, replaced, err = gateAppend(ctx, p.logger, tx, room, gating, appendBrowser, updates, read, p.maxPendingItems, p.closeMargin)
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
	if gating != nil {
		updates = countUnmeasured(updates, gating, head)
	}
	if err := checkSocketProjectAccess(ctx, tx, room, flush, updates); err != nil {
		return 0, err
	}
	updates, err = cutRefusedGuards(ctx, tx, room, updates)
	if err != nil || len(updates) == 0 {
		return 0, err
	}
	owes = owes || slices.ContainsFunc(updates, func(update BrowserUpdate) bool { return update.ContentChanged })
	first = persistence.Version(head + 1)
	plan, err := p.appendWrites(ctx, nil, tx, room, head, updates, owes)
	if err != nil {
		return 0, err
	}
	writes := &pgx.Batch{}
	if pruneCeiling != nil {
		store.QueueExec(writes, takePruneCheckpointWhat, takePruneCheckpointStatement, room)
		store.QueueExec(writes, finishPruneWhat, finishPruneStatement, room, *pruneCeiling)
	}
	for _, statement := range plan.statements {
		statement.queue(writes)
	}
	if err := tx.SendBatch(ctx, writes).Close(); err != nil {
		return 0, fmt.Errorf("write document update: %w", err)
	}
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
	landed := false
	defer func() {
		if !landed {
			dropInFlight(cursor, run)
		}
		if state != nil {
			flush.service.unlockState(room, state)
		}
	}()
	committing, cancel := context.WithTimeout(ctx, roomCommitTimeout)
	tag, err := tx.Exec(committing, `commit`)
	cancel()
	if err == nil && tag.String() == "ROLLBACK" {
		err = pgx.ErrTxCommitRollback
	}
	if err != nil {
		err = fmt.Errorf("commit document update: %w", err)
		p.persistenceSeams.onAppendCommitFailed(room, err)
		if flush != nil {
			flush.service.failRoomLocked(room, state, err)
		}
		return 0, err
	}
	last := plan.last
	if flush != nil {
		flush.service.holdTimings.recordAppendParts(taking[:admitted], started, opened, time.Now())
	}
	open, stored = false, int64(last)
	slog.Warn("PROBE an append is committed", "room", room, "updates", len(run), "at", time.Now().UTC().Format("15:04:05.000000"), "shared_in_use", p.store.Pool.Use().InUse)
	p.persistenceSeams.onAppendCommit(room, run)
	if flush != nil && slices.Contains(taking[admitted:], flush.caller) {
		flush.cursor.dropRefused()
	}
	landInFlight(cursor, run)
	landed = true
	if flush == nil {
		for index, update := range updates {
			update.Credit.held(first + persistence.Version(index))
		}
		p.publishRoomRelay(room, read.generation, first, last, updates)
		return first, nil
	}
	flush.appendedRun(taking[:admitted], updates, persistence.Version(head+1))
	flush.cut = taking[admitted:]
	unlanded := flush.markStored(func(held *roomState) bool { return held == flush.state })
	dropped := state.dropDrainedShadowLocked()
	flush.service.unlockState(room, state)
	state = nil
	dropped.release()
	for _, credit := range unlanded {
		credit.landed()
	}
	flush.service.appendFigures.committed(len(updates))
	p.publishRoomRelay(room, read.generation, first, last, updates)
	return first, nil
}

func closeRoomConnection(logger *slog.Logger, conn *pgxpool.Conn, room string, cause error) {
	dead := conn.Hijack()
	closeCtx, cancel := duty.LeaseCall()
	defer cancel()
	if err := dead.Close(closeCtx); err != nil {
		logTo(logger).Error("dispatch: close the room append's connection",
			"room", room, "rollback", cause, "error", err)
	}
	advisorystore.ReportClosed(dead)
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

func (s *Service) awaitStoreDelay(ctx context.Context) {
	if delay := s.safeDeleteHooks.StoreDelay(); delay > 0 {
		_ = s.clock.Sleep(ctx, delay)
	}
}
