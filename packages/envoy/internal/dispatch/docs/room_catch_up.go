package docs

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type documentHead struct {
	R string `json:"r"`
	V int64  `json:"v"`
	P string `json:"p"`
}

type remoteUpdateOrigin struct{ slot *suppressSlot }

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
		       coalesce((select ceiling from doc_checkpoints where artifact_id = (select $1::uuid)), max(version), 0) as high
		from doc_updates where artifact_id = (select $1::uuid)
	)`

const catchUpRows = `
	from bounds
	left join doc_updates stored
		on stored.artifact_id = (select $1::uuid) and stored.version > (select $2::bigint) and stored.version <= bounds.high`

const catchUpStatement = catchUpBounds + `
	select bounds.low, bounds.high, stored.version, stored.update,
	       exists (select 1 from doc_guarded_ranges g where g.artifact_id = (select $1::uuid))` + catchUpRows + `
	order by stored.version`

const guardedCatchUpStatement = catchUpBounds + `
	select bounds.low, bounds.high, stored.version, stored.update,
	       (select jsonb_agg(array[g.client, g.clock, g.length]) from doc_guarded_ranges g
	        where g.artifact_id = (select $1::uuid) and g.version <= stored.version
	          and g.version > coalesce((select max(p.version) from doc_updates p where p.artifact_id = (select $1::uuid) and p.version < stored.version), 0)),
	       exists (select 1 from doc_guarded_ranges h where h.artifact_id = (select $1::uuid))` + catchUpRows + `
	order by stored.version`

type storedRow struct {
	version int64
	update  []byte
	markers []byte
}

var guardedRooms sync.Map

func readCatchUp(ctx context.Context, q store.Queryer, room string, through int64) (low, high int64, rows []storedRow, err error) {
	if _, known := guardedRooms.Load(room); !known {
		var guarded bool
		low, high, rows, err = queryCatchUp(ctx, q, catchUpStatement, room, through, func(*storedRow) any { return &guarded })
		if err != nil || !guarded {
			return low, high, rows, err
		}
	}
	var holds bool
	low, high, rows, err = queryCatchUp(ctx, q, guardedCatchUpStatement, room, through, func(row *storedRow) any { return &row.markers }, &holds)
	if err != nil {
		return 0, 0, nil, err
	}
	if holds {
		guardedRooms.Store(room, struct{}{})
	} else {
		guardedRooms.Delete(room)
	}
	return low, high, rows, nil
}

func queryCatchUp(ctx context.Context, q store.Queryer, statement, room string, through int64, fifth func(*storedRow) any, more ...any) (low, high int64, rows []storedRow, err error) {
	result, err := q.Query(ctx, statement, room, through)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("read the document's stored updates past its room: %w", err)
	}
	defer result.Close()
	for result.Next() {
		var version *int64
		var row storedRow
		if err := result.Scan(append([]any{&low, &high, &version, &row.update, fifth(&row)}, more...)...); err != nil {
			return 0, 0, nil, fmt.Errorf("read the document's stored updates past its room: %w", err)
		}
		if version != nil {
			row.version = *version
			rows = append(rows, row)
		}
	}
	if err := result.Err(); err != nil {
		return 0, 0, nil, fmt.Errorf("read the document's stored updates past its room: %w", err)
	}
	return low, high, rows, nil
}

func (s *Service) catchUpRoom(ctx context.Context, q store.Queryer, room string, live *crdt.Doc) (catchUpOutcome, error) {
	instance := s.instanceOf(live)
	if instance == nil {
		return catchUpGone, nil
	}
	pool, background := q.(*store.Pool)
	if background {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, store.ServerTransactionBound)
		defer cancel()
	}
	if err := instance.catchUp.Acquire(ctx, 1); err != nil {
		return 0, err
	}
	defer instance.catchUp.Release(1)
	if s.srv.GetDoc(room) != live {
		return catchUpGone, nil
	}
	through, above := instance.cursor.held()
	var low, high int64
	var rows []storedRow
	var err error
	if background {
		err = runBackgroundTx(ctx, "read the stored updates for a document room", pool.Begin, func(ctx context.Context, tx pgx.Tx) error {
			low, high, rows, err = readCatchUp(ctx, tx, room, through)
			return err
		})
	} else {
		low, high, rows, err = readCatchUp(ctx, q, room, through)
	}
	if s.catchUps.afterRead != nil {
		s.catchUps.afterRead(room)
	}
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if storedHistoryReplaced(through, low, high) {
		return catchUpReplaced, nil
	}
	versions := make([]int64, 0, len(rows))
	updates := make([][]byte, 0, len(rows))
	var guardedParts [][]byte
	var guarded []byte
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, held := slices.BinarySearch(above, row.version); held {
			continue
		}
		versions = append(versions, row.version)
		kept, cut, err := splitGuardedBlob(row.update, row.markers)
		if err != nil {
			err = fmt.Errorf("cut the guarded part of a stored update a catch-up applies: %w", err)
			s.failRoom(room, err)
			return 0, err
		}
		updates = append(updates, kept)
		if len(cut) > 0 {
			guardedParts = append(guardedParts, cut)
		}
	}
	if len(updates) == 0 {
		return catchUpCurrent, nil
	}
	batch, err := mergeUpdates(updates)
	if err == nil && len(guardedParts) > 0 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		guarded, err = mergeUpdates(guardedParts)
	}
	if err != nil {
		err = fmt.Errorf("merge the stored updates a catch-up applies: %w", err)
		s.failRoom(room, err)
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	applied, open, err := s.applyRemoteBatch(room, live, batch, guarded)
	if !open {
		return catchUpGone, nil
	}
	if err != nil {
		err = fmt.Errorf("apply the stored updates a catch-up read: %w", err)
		s.failRoom(room, err)
		return 0, err
	}
	for _, version := range versions {
		instance.hold.add(version)
		advanceRoomCursor(&instance.cursor, persistence.Version(version))
	}
	if pending := live.PendingStats(); pending.Items > 0 || pending.DeleteRanges > 0 {
		s.log().Error("dispatch: a document room holds updates it cannot place after catching up to the stored head",
			"room", room, "versions", versions, "pending_items", pending.Items, "pending_delete_ranges", pending.DeleteRanges)
	}
	if applied == nil {
		return catchUpApplied, nil
	}
	if err := s.broadcastCaughtUp(ctx, room, live, applied); err != nil &&
		!errors.Is(err, websocket.ErrRoomNotFound) && !errors.Is(err, websocket.ErrServerShutdown) && !errors.Is(err, ErrServiceUnavailable) {
		err = fmt.Errorf("broadcast the stored updates a catch-up applied: %w", err)
		s.failInstance(room, instance, err)
		return 0, err
	}
	return catchUpApplied, nil
}

func (s *Service) broadcastCaughtUp(ctx context.Context, room string, live *crdt.Doc, update []byte) error {
	if s.srv.GetDoc(room) != live {
		return websocket.ErrRoomNotFound
	}
	// Once the update is in the room, connected browsers must receive it.
	// Bound acquisition of the provider room, not the fan-out after it is pinned.
	delivery := withResidentRoom(withOwnerVerified(WithoutRecoveryWait(context.WithoutCancel(ctx))))
	pin, cancel := context.WithTimeout(delivery, store.ServerTransactionBound)
	defer cancel()
	var broadcastErr error
	err := s.srv.Apply(pin, room, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if held == live {
			broadcastErr = s.srv.BroadcastUpdate(delivery, room, update)
		}
	})
	if pin.Err() != nil && s.srv.GetDoc(room) != live {
		return websocket.ErrRoomNotFound
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	return broadcastErr
}

func (s *Service) applyRemoteBatch(room string, live *crdt.Doc, batch, guarded []byte) (applied []byte, open bool, err error) {
	release, open := s.srv.holdOpen(room, live)
	if !open {
		return nil, false, nil
	}
	defer release()
	slot := s.prepareSuppressedPersistence(room)
	origin := &remoteUpdateOrigin{slot: slot}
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

func (s *Service) historyReplacedUnderLock(ctx context.Context, room string, live *crdt.Doc) (bool, error) {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false, nil
	}
	var replaced bool
	err := s.inBackgroundTx(ctx, "confirm that a document room's stored history was replaced", func(ctx context.Context, tx pgx.Tx) error {
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		through := cursor.heldThrough()
		var low, high int64
		if err := tx.QueryRow(ctx, `
			select coalesce(min(version), 0), coalesce(max(version), 0) from doc_updates where artifact_id = $1
		`, room).Scan(&low, &high); err != nil {
			return fmt.Errorf("read the document's stored bounds: %w", err)
		}
		replaced = storedHistoryReplaced(through, low, high)
		return nil
	})
	return err == nil && replaced, err
}

func storedHistoryReplaced(through, low, high int64) bool {
	return historyReplaced(through, high, low != 0 && low <= through)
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
	service   *Service
	now       func() time.Time
	decided   func(room string)
	afterRead func(room string)
	ownHead   string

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
	lane.push(func(ctx context.Context) {
		c.mu.Lock()
		delete(c.pending, room)
		c.mu.Unlock()
		c.catchUpFor(ctx, room, c.service.hooks.takeKeptForLoad(c.service, room))
	})
}

func (c *roomCatchUps) headNotified(_ context.Context, payload string) {
	var head documentHead
	if err := json.Unmarshal([]byte(payload), &head); err != nil || head.R == "" {
		c.ownHead = ""
		c.service.log().Warn("dispatch: drop a document head notification that does not decode", "payload", payload, "error", err)
		return
	}
	defer c.noteDecided(head.R)
	if head.P == c.service.processID {
		c.ownHead = head.R
		return
	}
	c.ownHead = ""
	if live := c.service.srv.GetDoc(head.R); live != nil {
		if cursor := c.service.cursorOf(live); cursor != nil && head.V <= cursor.heldThrough() {
			return
		}
	}
	c.request(head.R, catchUpNotified)
}

func (c *roomCatchUps) changed(_ context.Context, room string) {
	defer c.noteDecided(room)
	own := c.ownHead == room
	c.ownHead = ""
	if own {
		return
	}
	c.request(room, catchUpNotified)
}

func (c *roomCatchUps) noteDecided(room string) {
	if c.decided != nil {
		c.decided(room)
	}
}

func (c *roomCatchUps) sweep(ctx context.Context, done func()) {
	c.service.hooks.countListenStand()
	var rooms []string
	c.service.roomLoads.Range(func(room, _ any) bool {
		rooms = append(rooms, room.(string))
		return true
	})
	c.mu.Lock()
	lane := c.lane
	c.mu.Unlock()
	lane.sweepRooms(ctx, rooms, func(ctx context.Context, room string) {
		c.catchUpFor(ctx, room, catchUpSwept)
	}, done, true)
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

func (c *roomCatchUps) catchUp(ctx context.Context, room string) {
	c.catchUpFor(ctx, room, catchUpAsked)
}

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
	turn, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	outcome, err := service.catchUpRoom(turn, service.store.Pool, room, live)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			c.service.log().Warn("dispatch: catch up a document room to the stored head", "room", room, "error", err)
		}
		c.armRetry(room, cause)
	case outcome == catchUpReplaced:
		c.closeReplaced(turn, room, live, cause)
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
	loading, ok := c.loading[room]
	if !ok {
		return true
	}
	if live == nil {
		if instance := loading.instance.Value(); instance != nil && now.Before(loading.until) {
			c.deferred[room] = now.Add(catchUpLoadingWait)
			c.service.hooks.carryCatchUpCause(room, cause)
			return false
		}
	}
	delete(c.loading, room)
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
		c.service.log().Warn("dispatch: close a document room whose stored history was replaced", "room", room, "error", err)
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
	c.deferred[room] = now.Add(catchUpRetryBackoff.Ceiling(c.attempts[room]))
	c.service.hooks.carryCatchUpCause(room, cause)
}

func (c *roomCatchUps) settled(room string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.attempts, room)
	delete(c.deferred, room)
}
