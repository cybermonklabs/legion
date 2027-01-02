package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type remoteUpdateOrigin struct {
	slot    *suppressSlot
	through int64
}

type catchUpOutcome int

const (
	catchUpCurrent catchUpOutcome = iota
	catchUpApplied
	catchUpReplaced
	catchUpGone
)

const catchUpBounds = `
	with bounds as (
		select coalesce(min(version), 0) as low,
		       coalesce((select ceiling from doc_checkpoints where artifact_id = (select $1::uuid)), max(version), 0) as high,
		       ` + historyGenerationSQL + ` as generation
		from doc_updates where artifact_id = (select $1::uuid)
	)`

const catchUpRows = `
	from bounds
	left join doc_updates stored
		on stored.artifact_id = (select $1::uuid) and stored.version > (select $2::bigint) and stored.version <= bounds.high`

const catchUpStatement = catchUpBounds + `
	select bounds.low, bounds.high, stored.version, stored.update,
	       (select coalesce(max(g.version), 0) from doc_guarded_ranges g where g.artifact_id = (select $1::uuid)),
	       bounds.generation` + catchUpRows + `
	order by stored.version`

const guardedCatchUpStatement = catchUpBounds + `
	select bounds.low, bounds.high, stored.version, stored.update,
	       (select jsonb_agg(array[g.client, g.clock, g.length]) from doc_guarded_ranges g
	        where g.artifact_id = (select $1::uuid) and g.version <= stored.version
	          and g.version > coalesce((select max(p.version) from doc_updates p where p.artifact_id = (select $1::uuid) and p.version < stored.version), 0)),
	       bounds.generation,
	       exists (select 1 from doc_guarded_ranges h where h.artifact_id = (select $1::uuid))` + catchUpRows + `
	order by stored.version`

type storedRow struct {
	version int64
	update  []byte
	markers []byte
}

type storedBounds struct {
	low        int64
	high       int64
	generation int64
}

var guardedRooms sync.Map

func readCatchUp(ctx context.Context, q store.Queryer, room string, through int64) (bounds storedBounds, rows []storedRow, err error) {
	if _, known := guardedRooms.Load(room); !known {
		var newestGuard int64
		bounds, rows, err = queryCatchUp(ctx, q, catchUpStatement, room, through, func(*storedRow) any { return &newestGuard })
		if err != nil || newestGuard == 0 {
			return bounds, rows, err
		}
	}
	var holds bool
	bounds, rows, err = queryCatchUp(ctx, q, guardedCatchUpStatement, room, through, func(row *storedRow) any { return &row.markers }, &holds)
	if err != nil {
		return storedBounds{}, nil, err
	}
	if holds {
		guardedRooms.Store(room, struct{}{})
	} else {
		guardedRooms.Delete(room)
	}
	return bounds, rows, nil
}

func queryCatchUp(ctx context.Context, q store.Queryer, statement, room string, through int64, fifth func(*storedRow) any, more ...any) (bounds storedBounds, rows []storedRow, err error) {
	bounds, err = eachCatchUp(ctx, q, statement, room, through, fifth, func(_ storedBounds, row storedRow) error {
		if row.version != 0 {
			rows = append(rows, row)
		}
		return nil
	}, more...)
	return bounds, rows, err
}

func eachCatchUp(ctx context.Context, q store.Queryer, statement, room string, through int64, fifth func(*storedRow) any, use func(storedBounds, storedRow) error, more ...any) (bounds storedBounds, err error) {
	result, err := q.Query(ctx, statement, room, through)
	if err != nil {
		return storedBounds{}, fmt.Errorf("read the document's stored updates past its room: %w", err)
	}
	defer result.Close()
	var version *int64
	var row storedRow
	dest := append([]any{&bounds.low, &bounds.high, &version, &row.update, fifth(&row), &bounds.generation}, more...)
	for result.Next() {
		if err := result.Scan(dest...); err != nil {
			return storedBounds{}, fmt.Errorf("read the document's stored updates past its room: %w", err)
		}
		row.version = 0
		if version != nil {
			row.version = *version
		}
		if err := use(bounds, row); err != nil {
			return bounds, err
		}
	}
	if err := result.Err(); err != nil {
		return storedBounds{}, fmt.Errorf("read the document's stored updates past its room: %w", err)
	}
	return bounds, nil
}

func caughtUp(ctx context.Context, q store.Queryer, room string, stand roomStand, doc *crdt.Doc) (bounds storedBounds, added bool, err error) {
	var newestGuard int64
	bounds, err = eachCatchUp(ctx, q, catchUpStatement, room, stand.through, func(*storedRow) any { return &newestGuard }, func(bounds storedBounds, row storedRow) error {
		if newestGuard > stand.through || storedHistoryReplaced(stand, bounds) {
			return errUnfoldable
		}
		if row.version != 0 {
			if err := decodeStoredState(doc, row.update); err != nil {
				return fmt.Errorf("%w: %w", errUnfoldable, err)
			}
		}
		return nil
	})
	if errors.Is(err, errUnfoldable) {
		return bounds, false, nil
	}
	return bounds, err == nil, err
}

func (s *Service) catchUpRoomFromPool(ctx, wait context.Context, rooms store.SeparatePool, room string, live *crdt.Doc) (catchUpOutcome, error) {
	instance := s.instanceOf(live)
	if instance == nil {
		return catchUpGone, nil
	}
	if err := takeCatchUpTurn(wait, instance.catchUpTurn); err != nil {
		return 0, err
	}
	defer instance.catchUpTurn.Release(1)
	for {
		outcome, err := s.catchUpFreeRoom(ctx, wait, rooms, room, live, instance)
		if !errors.Is(err, errCatchUpHeld) {
			return outcome, err
		}
		if err := lockCatchUp(wait, instance.catchUp); err != nil {
			return 0, err
		}
		instance.catchUp.Release(1)
	}
}

var errCatchUpHeld = errors.New("another catch-up of the room holds it")

func (s *Service) catchUpFreeRoomFromPool(ctx context.Context, rooms store.SeparatePool, room string, live *crdt.Doc) (catchUpOutcome, error) {
	instance := s.instanceOf(live)
	if instance == nil {
		return catchUpGone, nil
	}
	if !instance.catchUpTurn.TryAcquire(1) {
		return 0, errCatchUpHeld
	}
	defer instance.catchUpTurn.Release(1)
	return s.catchUpFreeRoom(ctx, ctx, rooms, room, live, instance)
}

func (s *Service) catchUpFreeRoom(ctx, connect context.Context, rooms store.SeparatePool, room string, live *crdt.Doc, instance *roomInstance) (catchUpOutcome, error) {
	bounded, cancel := context.WithTimeout(connect, store.ServerTransactionBound)
	defer cancel()
	tx, err := rooms.Begin(bounded)
	if err != nil {
		return 0, fmt.Errorf("take a connection to read the document's stored updates past its room: %w", err)
	}
	defer rollbackBackgroundTx(bounded, tx)
	if err := store.LimitTransactionToDeadline(bounded, tx); err != nil {
		return 0, fmt.Errorf("set the transaction limit for reading the document's stored updates: %w", err)
	}
	if err := tryCatchUp(connect, instance.catchUp); err != nil {
		return 0, err
	}
	defer instance.catchUp.Release(1)
	return s.catchUpRoomLocked(ctx, room, live, instance, func(through int64) (storedBounds, []storedRow, error) {
		bounds, rows, err := readCatchUp(bounded, tx, room, through)
		if err != nil {
			return storedBounds{}, nil, err
		}
		if err := tx.Commit(bounded); err != nil {
			return storedBounds{}, nil, fmt.Errorf("commit the read of the document's stored updates: %w", err)
		}
		return bounds, rows, nil
	})
}

func (s *Service) catchUpRoom(ctx context.Context, q store.Queryer, room string, live *crdt.Doc) (catchUpOutcome, error) {
	return s.catchUpRoomTaking(ctx, ctx, lockCatchUp, q, room, live)
}

func (s *Service) catchUpRoomTaking(ctx, wait context.Context, take func(context.Context, *semaphore.Weighted) error, q store.Queryer, room string, live *crdt.Doc) (catchUpOutcome, error) {
	instance := s.instanceOf(live)
	if instance == nil {
		return catchUpGone, nil
	}
	if err := take(wait, instance.catchUp); err != nil {
		return 0, err
	}
	defer instance.catchUp.Release(1)
	return s.catchUpRoomLocked(context.WithoutCancel(ctx), room, live, instance, func(through int64) (storedBounds, []storedRow, error) {
		return readCatchUp(ctx, q, room, through)
	})
}

func takeCatchUpTurn(ctx context.Context, turn *semaphore.Weighted) error {
	if err := turn.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("wait for a turn at the room's catch-up: %w", err)
	}
	return nil
}

func lockCatchUp(ctx context.Context, lock *semaphore.Weighted) error {
	if err := lock.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("wait for the room's other catch-up: %w", err)
	}
	return nil
}

func tryCatchUp(_ context.Context, lock *semaphore.Weighted) error {
	if !lock.TryAcquire(1) {
		return errCatchUpHeld
	}
	return nil
}

func (s *Service) catchUpRoomLocked(ctx context.Context, room string, live *crdt.Doc, instance *roomInstance, read func(through int64) (storedBounds, []storedRow, error)) (catchUpOutcome, error) {
	if s.srv.GetDoc(room) != live {
		return catchUpGone, nil
	}
	through, above := instance.cursor.held()
	bounds, rows, err := read(through)
	s.catchUps.noteRead(room)
	if err != nil {
		return 0, err
	}
	instance.committed.raise(bounds.generation, bounds.high)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if storedHistoryReplaced(roomStand{through: through, generation: instance.cursor.historyGeneration()}, bounds) {
		return catchUpReplaced, nil
	}
	return s.applyStoredRows(ctx, room, live, instance, rows, above)
}

func (s *Service) applyStoredRows(ctx context.Context, room string, live *crdt.Doc, instance *roomInstance, rows []storedRow, above []int64) (catchUpOutcome, error) {
	rows = slices.DeleteFunc(rows, func(row storedRow) bool {
		_, held := slices.BinarySearch(above, row.version)
		return held
	})
	if len(rows) == 0 {
		return catchUpCurrent, nil
	}
	updates := make([][]byte, 0, len(rows))
	versions := make([]int64, 0, len(rows))
	for _, row := range rows {
		versions = append(versions, row.version)
		updates = append(updates, row.update)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	batch, guarded, err := cutStoredRows(rows)
	if err != nil {
		err = fmt.Errorf("prepare the stored updates: %w", err)
		s.failRoomOf(store.RoomAttemptFrom(ctx), room, err)
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	applied, open, err := s.applyRemoteBatch(room, live, batch, guarded, slices.Max(versions))
	if !open {
		return catchUpGone, nil
	}
	s.countTakenUpdates(instance.resident, updates...)
	if err != nil {
		err = fmt.Errorf("apply the stored updates: %w", err)
		s.failRoomOf(store.RoomAttemptFrom(ctx), room, err)
		return 0, err
	}
	taken := slices.Max(versions)
	instance.cursor.othersTaken.Store(taken)
	if applied == nil {
		s.observeRoomDoc(room, live)
		instance.cursor.othersMeasured.Store(taken)
	}
	for _, version := range versions {
		instance.hold.add(version)
		advanceRoomCursor(&instance.cursor, persistence.Version(version))
	}
	if parks(live) {
		pending := live.PendingStats()
		s.log().Error("dispatch: a document room holds stored updates it cannot place",
			"room", room, "versions", versions, "pending_items", pending.Items, "pending_delete_ranges", pending.DeleteRanges)
	}
	if applied == nil {
		return catchUpApplied, nil
	}
	target := s.srv.LookupRoom(room)
	if target.Doc() != live {
		return catchUpApplied, nil
	}
	if err := target.BroadcastUpdate(context.WithoutCancel(ctx), applied); err != nil &&
		!errors.Is(err, websocket.ErrRoomNotFound) && !errors.Is(err, websocket.ErrServerShutdown) {
		err = fmt.Errorf("broadcast the applied stored updates: %w", err)
		s.failInstanceOf(store.RoomAttemptFrom(ctx), room, instance, err)
		return 0, err
	}
	return catchUpApplied, nil
}

func (s *Service) applyRemoteBatch(room string, live *crdt.Doc, batch, guarded []byte, through int64) (applied []byte, open bool, err error) {
	release, open := s.srv.holdOpen(room, live)
	if !open {
		return nil, false, nil
	}
	defer release()
	countStoredDecode(len(batch) + len(guarded))
	slot := s.prepareSuppressedPersistence(room)
	origin := &remoteUpdateOrigin{slot: slot, through: through}
	unsubscribe := live.OnUpdate(func(update []byte, updateOrigin any) {
		if updateOrigin == origin {
			applied = append([]byte(nil), update...)
		}
	})
	err = crdt.ApplyUpdateV1(live, batch, origin)
	unsubscribe()
	if applied == nil {
		s.cancelSuppressedPersistence(room, slot)
	}
	if err == nil && len(guarded) > 0 {
		err = live.ApplyGuardedUpdateV1(guarded)
	}
	return applied, true, err
}

func (s *Service) historyReplacedUnderLock(ctx context.Context, room string, live *crdt.Doc) (replaced bool, err error) {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false, nil
	}
	err = s.roomReread.locks.underLock(ctx, "the confirmation that a document room's stored history was replaced", func(tx pgx.Tx) error {
		return lockDocumentRoom(ctx, tx, room)
	}, func(ctx context.Context, tx pgx.Tx) error {
		if err := cursor.resolved(ctx); err != nil {
			return err
		}
		var bounds storedBounds
		if err := tx.QueryRow(ctx, `
			select coalesce(min(version), 0), coalesce(max(version), 0), `+historyGenerationSQL+`
			from doc_updates where artifact_id = $1
		`, room).Scan(&bounds.low, &bounds.high, &bounds.generation); err != nil {
			return fmt.Errorf("read the document's stored bounds: %w", err)
		}
		replaced = storedHistoryReplaced(cursor.stand(), bounds)
		return nil
	})
	return replaced, err
}

func storedHistoryReplaced(stand roomStand, bounds storedBounds) bool {
	return historyReplaced(stand, bounds.high, bounds.generation, bounds.low != 0 && bounds.low <= stand.through)
}

const (
	catchUpRetryInterval   = 2 * time.Second
	catchUpRetryBackoffMax = time.Minute
)

var catchUpRetryBackoff = retry.Backoff{Base: catchUpRetryInterval, Cap: catchUpRetryBackoffMax}

const (
	catchUpLoadingWait    = 10 * time.Millisecond
	catchUpLoadingTimeout = 5 * time.Second
)

type roomCatchUps struct {
	catchUpSeams
	service *Service
	now     func() time.Time

	mu       sync.Mutex
	lane     *roomSyncLane
	pending  map[string]bool
	loading  map[string]loadingRoom
	deferred map[string]time.Time
	attempts map[string]int
}

type loadingRoom struct {
	instance weak.Pointer[crdt.Doc]
	until    time.Time
}

func newRoomCatchUps(service *Service) *roomCatchUps {
	return &roomCatchUps{
		service:  service,
		now:      service.now,
		pending:  map[string]bool{},
		loading:  map[string]loadingRoom{},
		deferred: map[string]time.Time{},
		attempts: map[string]int{},
	}
}

func (c *roomCatchUps) attach(lane *roomSyncLane) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lane = lane
}

func (c *roomCatchUps) schedule(room string, live *crdt.Doc) {
	c.mu.Lock()
	if c.lane == nil {
		c.mu.Unlock()
		return
	}
	c.loading[room] = loadingRoom{instance: weak.Make(live), until: c.now().Add(catchUpLoadingTimeout)}
	c.mu.Unlock()
	c.request(room, catchUpAsked)
}

func (c *roomCatchUps) request(room string, cause catchUpCause) {
	c.mu.Lock()
	if c.lane == nil {
		c.mu.Unlock()
		return
	}
	c.service.hooks.carryCatchUpCause(room, cause)
	if c.pending[room] {
		c.mu.Unlock()
		return
	}
	c.pending[room] = true
	lane := c.lane
	c.mu.Unlock()
	if !lane.push(func(ctx context.Context) {
		c.mu.Lock()
		delete(c.pending, room)
		c.mu.Unlock()
		c.catchUpFor(ctx, room, c.service.hooks.takeKeptForLoad(c.service, room))
	}) {
		c.mu.Lock()
		delete(c.pending, room)
		c.mu.Unlock()
	}
}

func (c *roomCatchUps) woke(ctx context.Context) {
	now := c.now()
	c.mu.Lock()
	room, at := c.earliestDeferredLocked()
	due := !at.IsZero() && !at.After(now)
	if due {
		delete(c.deferred, room)
	}
	c.mu.Unlock()
	if due {
		c.catchUpFor(ctx, room, catchUpAsked)
	}
}

type catchUpCause uint8

const (
	catchUpAsked    catchUpCause = 0
	catchUpNotified catchUpCause = 1 << 0
	catchUpSwept    catchUpCause = 1 << 1
)

func (c *roomCatchUps) catchUpFor(ctx context.Context, room string, cause catchUpCause) {
	service := c.service
	cause |= service.hooks.takeCatchUpCauses(room)
	live := service.srv.GetDoc(room)
	if !c.takeLoading(room, live, cause) {
		return
	}
	if live == nil {
		c.settled(room)
		service.hooks.keepForLoadingRoom(service, room, cause)
		return
	}
	rooms, err := service.store.Pool.Rooms()
	var outcome catchUpOutcome
	if err == nil {
		outcome, err = service.catchUpRoomFromPool(ctx, ctx, rooms, room, live)
	}
	switch {
	case err != nil:
		if ctx.Err() == nil {
			c.service.log().Warn("dispatch: catch up a document room to the stored head", "room", room, "error", err)
		}
		c.armRetry(room, cause)
	case outcome == catchUpReplaced:
		c.closeReplaced(ctx, room, live, cause)
	default:
		c.settled(room)
		if outcome != catchUpGone {
			service.hooks.recordCaughtUpHead(service, room, cause, live)
		}
	}
}

func (c *roomCatchUps) takeLoading(room string, live *crdt.Doc, cause catchUpCause) bool {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if loading, ok := c.loading[room]; ok && live == nil {
		if instance := loading.instance.Value(); instance != nil && now.Before(loading.until) {
			c.deferLocked(room, now.Add(catchUpLoadingWait), cause)
			return false
		}
	}
	delete(c.loading, room)
	delete(c.deferred, room)
	return true
}

func (c *roomCatchUps) closeReplaced(ctx context.Context, room string, live *crdt.Doc, cause catchUpCause) {
	service := c.service
	replaced, err := service.historyReplacedUnderLock(ctx, room, live)
	if err != nil {
		if ctx.Err() == nil {
			c.service.log().Warn("dispatch: confirm a document room's stored history was replaced", "room", room, "error", err)
		}
		c.armRetry(room, cause)
		return
	}
	if !replaced {
		c.settled(room)
		c.request(room, cause)
		return
	}
	closed, err := service.closeRoomBehindHead(ctx, room, live)
	switch {
	case errors.Is(err, errRoomCloseHeldOff):
		c.armRetry(room, cause)
	case err != nil:
		if ctx.Err() == nil {
			c.service.log().Warn("dispatch: close a document room whose stored history was replaced", "room", room, "error", err)
		}
		c.armRetry(room, cause)
	case closed:
		c.settled(room)
		c.service.log().Info("dispatch: closed a document room whose stored history was replaced", "room", room)
	default:
		c.settled(room)
	}
}

func (c *roomCatchUps) wakeIn() time.Duration {
	c.mu.Lock()
	_, earliest := c.earliestDeferredLocked()
	c.mu.Unlock()
	return roomSyncDelay(c.now(), earliest)
}

func (c *roomCatchUps) earliestDeferredLocked() (string, time.Time) {
	var room string
	var earliest time.Time
	for id, at := range c.deferred {
		if earliest.IsZero() || at.Before(earliest) {
			room, earliest = id, at
		}
	}
	return room, earliest
}

func (c *roomCatchUps) armRetry(room string, cause catchUpCause) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempts[room]++
	c.deferLocked(room, now.Add(catchUpRetryBackoff.Ceiling(c.attempts[room])), cause)
}

func (c *roomCatchUps) deferLocked(room string, until time.Time, cause catchUpCause) {
	c.deferred[room] = until
	c.service.hooks.carryCatchUpCause(room, cause)
	if c.lane != nil {
		c.lane.signal()
	}
}

func (c *roomCatchUps) settled(room string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.attempts, room)
}
