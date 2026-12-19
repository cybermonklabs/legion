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

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Room catch-up is what a process does with the durable change another process announces
// (room_sync.go): it brings its own room of that document up to the stored head, so a room a
// remote write left behind takes that write in and stays open, and only a room whose stored
// history was replaced under it is closed and reloaded. roomCatchUps is the follower that runs it,
// on the lane room sync gives the document-change channels.

// documentHead is a documentHeadChannel payload: the document (R), the head its change left (V),
// the process that made it (P) and the history generation it left (G), the document's room state
// row as the announcing transaction wrote it (doc_room_state, announceDocumentHead). G is a
// pointer because it is optional: the builds before this one announce no generation, and a
// payload without one is one of theirs.
type documentHead struct {
	R string `json:"r"`
	V int64  `json:"v"`
	P string `json:"p"`
	G *int64 `json:"g,omitempty"`
}

// remoteUpdateOrigin tags the Yjs transaction a catch-up applies to a room (catchUpRoom): rows
// another process stored, already durable, which the room's persistence must not store again. It
// carries the suppression slot that holds them from it, finished by the room's update observer
// before ygo's persistence observer hands the update on (onLoadDocument), exactly as a published
// live write's is (liveWriteOrigin). Being non-zero sized keeps each origin distinct, since ygo
// compares origins by interface equality.
type remoteUpdateOrigin struct{ slot *suppressSlot }

// catchUpOutcome is what one catch-up of a room found (catchUpRoom).
type catchUpOutcome int

const (
	// catchUpCurrent: the room already held every stored row; nothing was applied.
	catchUpCurrent catchUpOutcome = iota
	// catchUpApplied: the room took in the stored rows it lacked, as one batch.
	catchUpApplied
	// catchUpReplaced: the stored history is no longer the one the room holds a prefix of
	// (historyReplaced), so no row can bring it up to date: the room is closed and reloaded.
	catchUpReplaced
	// catchUpGone: the room no longer holds the instance asked about, or none at all.
	catchUpGone
)

// catchUpBounds is the bounds of room $1's stored history, which both statements of the
// catch-up's read return on every row: its lowest version, its head (a prune's checkpoint ceiling
// while one stands, as headVersion has it) and its history generation (historyGenerationSQL). The
// generation's lookup alone reads $1 bare: it is one doc_room_state row by its primary key, which
// every plan prices the same whatever the value.
const catchUpBounds = `
	with bounds as (
		select coalesce(min(version), 0) as low,
		       coalesce((select head from doc_room_state where artifact_id = (select $1::uuid)), (select $2::bigint)) as high,
		       ` + historyGenerationSQL + ` as generation
		from doc_updates where artifact_id = (select $1::uuid)
	)`

// catchUpRows joins the bounds to every row of room $1 past $2 up to the head, and gives the
// bounds a row of their own with no version when there is none.
const catchUpRows = `
	from bounds
	left join doc_updates stored
		on stored.artifact_id = (select $1::uuid) and stored.version > (select $2::bigint) and stored.version <= bounds.high`

// catchUpStatement reads, in one statement and so one snapshot, the bounds of room $1's stored
// history (catchUpBounds) and every row past $2, the version the room's instance holds every
// update through, up to the head (catchUpRows). The fifth column, the same on every row, is
// whether room $1 holds any guarded range in this statement's snapshot; its subquery reads no
// column of the rows, so it runs once per read. The sixth is the generation. The rows' guarded
// markers are not joined here, as guardedCatchUpStatement, built from the same two parts, joins
// them: that join's plan costs every catch-up that runs it, and almost no document holds a
// guarded range, so readCatchUp reads the markers only for a room whose snapshot reports one, or
// that guardedRooms names.
//
// Each parameter is read through a subquery of its own, which Postgres runs as an initplan, so no
// plan of the statement can price its reads from the values a catch-up binds: a plan made for
// those values costs what the generic plan costs. Postgres keeps a prepared statement's generic
// plan once it costs less than the average custom plan, which carries a charge for its planning,
// so a session plans the read five times and then keeps one plan for every room and cursor.
// Priced from the bound cursor, a cursor near the head of a long history makes the custom plan
// the cheaper, and a session would plan the read again on every catch-up. A function that sets
// its own plan_cache_mode keeps one plan too, but its call costs a catch-up of one row more than
// the read itself.
const catchUpStatement = catchUpBounds + `
	select bounds.low, bounds.high, stored.version, stored.update,
	       exists (select 1 from doc_guarded_ranges g where g.artifact_id = (select $1::uuid)),
	       bounds.generation` + catchUpRows + `
	order by stored.version`

// guardedCatchUpStatement is catchUpStatement for a room that holds a guarded range: the same
// bounds and rows, read in one snapshot of its own, whose fifth column is, from that snapshot, the
// JSON array of the [client, clock, length] triples of the guarded ranges that name the row, null
// for none (splitGuardedBlob); whose sixth is the generation, as catchUpStatement's is; and whose
// seventh, the same on every row, is whether room $1 holds any guarded range in that snapshot, as
// catchUpStatement's fifth is. A range names the smallest stored row at or above its version, as
// readGuardedCuts resolves it, so a row's ranges are those whose version is above the stored row
// before it and at or below the row itself: two index reads for each row the catch-up returns,
// and none for a range that names a row at or below $2. That form plans in less time than one
// that resolves every range of the room and joins them to the rows, and Postgres plans a prepared
// statement again on each of a connection's first five runs. It reads its parameters as
// catchUpStatement does, each through a subquery of its own, so a session keeps one plan of it
// too.
const guardedCatchUpStatement = catchUpBounds + `
	select bounds.low, bounds.high, stored.version, stored.update,
	       (select jsonb_agg(array[g.client, g.clock, g.length]) from doc_guarded_ranges g
	        where g.artifact_id = (select $1::uuid) and g.version <= stored.version
	          and g.version > coalesce((select max(p.version) from doc_updates p where p.artifact_id = (select $1::uuid) and p.version < stored.version), 0)),
	       bounds.generation,
	       exists (select 1 from doc_guarded_ranges h where h.artifact_id = (select $1::uuid))` + catchUpRows + `
	order by stored.version`

// storedRow is one stored update a catch-up read, with the guarded ranges its snapshot names.
type storedRow struct {
	version int64
	update  []byte
	markers []byte
}

// storedBounds is what one read of a document's stored history says about it beside its rows: the
// lowest stored version and the head (0 for none), and the history generation its room state row
// holds (0 where no row stands). A room's instance is judged against all three
// (storedHistoryReplaced).
type storedBounds struct {
	low        int64
	high       int64
	generation int64
}

// guardedRooms holds each document whose last catch-up read on this process found it holding a
// guarded range. readCatchUp is handed only a querier and the room's id, no Service, so the record
// is the package's, by document id. An entry decides only which statement reads:
// guardedCatchUpStatement reads the bounds and rows catchUpStatement reads, with the markers, so an
// entry whose room no longer holds a range costs that room's catch-up the guarded statement's
// extra reads and never a different result, and the read that finds no range removes it. Nothing
// else removes one: the entry of a document deleted, or of a room closed, while it held a range
// stays as long as the process does, one per such document.
var guardedRooms sync.Map

// readCatchUp reads room's stored history past through, through q: the bounds of the stored
// history with its generation (storedBounds), and the rows past through in version order with the
// markers of the guarded ranges that name each (nil for none). For a room guardedRooms holds, it
// runs guardedCatchUpStatement alone. For any other room it runs catchUpStatement, and when that
// snapshot reports a guarded range it discards what it read and runs guardedCatchUpStatement,
// whose own snapshot gives the bounds, the rows and their markers. Either way the rows and their
// markers come from one statement's snapshot - one in which room holds no guarded range, or the
// one that resolved each range against those very rows - so a range stored or deleted between
// two reads never pairs the markers of one snapshot with the rows of another. The first result is
// closed before the second statement runs, for q can be a transaction on one connection.
func readCatchUp(ctx context.Context, q store.Queryer, room string, through int64) (bounds storedBounds, rows []storedRow, err error) {
	if _, known := guardedRooms.Load(room); !known {
		var guarded bool
		bounds, rows, err = queryCatchUp(ctx, q, catchUpStatement, room, through, func(*storedRow) any { return &guarded })
		if err != nil || !guarded {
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

// queryCatchUp runs statement, catchUpStatement or guardedCatchUpStatement, through q and reads
// its rows, closing the result before it returns: the bounds every row carries, and each row that
// carries a stored version. fifth gives where a row's fifth column is scanned, which the two
// statements fill differently; the sixth is the generation; and more gives where each column
// after it is: guardedCatchUpStatement's seventh, the same on every row.
func queryCatchUp(ctx context.Context, q store.Queryer, statement, room string, through int64, fifth func(*storedRow) any, more ...any) (bounds storedBounds, rows []storedRow, err error) {
	result, err := q.Query(ctx, statement, room, through)
	if err != nil {
		return storedBounds{}, nil, fmt.Errorf("read the document's stored updates past its room: %w", err)
	}
	defer result.Close()
	for result.Next() {
		var version *int64
		var row storedRow
		if err := result.Scan(append([]any{&bounds.low, &bounds.high, &version, &row.update, fifth(&row), &bounds.generation}, more...)...); err != nil {
			return storedBounds{}, nil, fmt.Errorf("read the document's stored updates past its room: %w", err)
		}
		if version != nil {
			row.version = *version
			rows = append(rows, row)
		}
	}
	if err := result.Err(); err != nil {
		return storedBounds{}, nil, fmt.Errorf("read the document's stored updates past its room: %w", err)
	}
	return bounds, rows, nil
}

// catchUpRoom brings live, room's resident instance, up to the stored head: it reads the stored
// rows past the instance's cursor through q (readCatchUp, one snapshot), skips the ones the
// instance already holds - its own browsers' appends and published live writes made while it was
// behind (roomCursor.above) - and applies the rest as one batch, the way publishLiveUpdate applies
// a committed write: a Yjs transaction tagged remoteUpdateOrigin, under a suppression slot so the
// room's persistence does not store again what is already stored, then a broadcast to the room's
// peers. Each applied row then enters the instance's hold (so an upload on this process consumes
// its pending-author rows, as for a reload) and its cursor, which folds whatever the instance
// appended past the gap. The hold and the cursor move after the update is in the document, not
// before: a derived write reads the cursor under the document's advisory lock, which this does not
// hold, and a cursor ahead of the document would let a settlement version text missing the rows
// it says are held.
//
// It writes through srv.GetDoc and roomServer.holdOpen, never Server.Apply, which would load an
// absent room and wait on a failed one: a room that has gone, or that a close holds, is left
// alone (catchUpGone), and the room that replaces it loads at the head. One catch-up of an
// instance runs at a time (roomInstance.catchUp); the caller holds the document's advisory lock
// only when it already did (a settlement, reading through its own transaction), and the follower
// (roomCatchUps) never takes it while it holds that mutex. A history that is no longer the one
// the instance holds a prefix of - a higher generation than the one it loaded, or bounds it
// cannot take in - is reported, not applied (catchUpReplaced), and this closes nothing itself. A
// caller that gets catchUpReplaced answers it one of three ways: it closes the room (the
// follower's catchUpFor, through closeReplaced), it reloads it (a settlement's readLocked), or,
// where it holds the document's advisory lock or only reads the store, it asks the follower for a
// catch-up and leaves the room standing (roomCatchUps.request, as lostAtStoredHead does), since a
// close flushes the room's persistence, whose appends take that lock. A batch that cannot be
// merged, applied or broadcast fails the room, which reloads from the store, and is returned as
// the error.
//
// After a batch the document must have nothing pending: every row past the cursor was applied,
// and each depends only on rows before it, so an item left waiting for a missing dependency is a
// store that holds a state the document never held (plan D3.8). That is logged at ERROR, naming
// the room and the versions, and the room is left as it is.
func (s *Service) catchUpRoom(ctx context.Context, q store.Queryer, room string, live *crdt.Doc) (catchUpOutcome, error) {
	instance := s.instanceOf(live)
	if instance == nil {
		return catchUpGone, nil
	}
	instance.catchUp.Lock()
	defer instance.catchUp.Unlock()
	if s.srv.GetDoc(room) != live {
		return catchUpGone, nil
	}
	through, above := instance.cursor.held()
	bounds, rows, err := readCatchUp(ctx, q, room, through)
	if s.catchUps.afterRead != nil {
		s.catchUps.afterRead(room)
	}
	if err != nil {
		return 0, err
	}
	// What the read saw is committed - a catch-up reads through the pool, or through a caller's
	// transaction before that transaction has written any of this document's history - so it
	// raises the instance's kept room head (roomHeadWatermark), whatever the verdict below is.
	instance.committed.raise(bounds.generation, bounds.high)
	if storedHistoryReplaced(roomStand{through: through, generation: instance.cursor.historyGeneration()}, bounds) {
		return catchUpReplaced, nil
	}
	versions := make([]int64, 0, len(rows))
	updates := make([][]byte, 0, len(rows))
	var guardedParts [][]byte
	var guarded []byte
	for _, row := range rows {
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
		guarded, err = mergeUpdates(guardedParts)
	}
	if err != nil {
		err = fmt.Errorf("merge the stored updates a catch-up applies: %w", err)
		s.failRoom(room, err)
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
	if parks(live) {
		pending := live.PendingStats()
		s.log().Error("dispatch: a document room holds updates it cannot place after catching up to the stored head",
			"room", room, "versions", versions, "pending_items", pending.Items, "pending_delete_ranges", pending.DeleteRanges)
	}
	if applied == nil {
		return catchUpApplied, nil
	}
	if err := s.srv.BroadcastUpdate(withOwnerVerified(WithoutRecoveryWait(ctx)), room, applied); err != nil &&
		!errors.Is(err, websocket.ErrRoomNotFound) && !errors.Is(err, websocket.ErrServerShutdown) && !errors.Is(err, ErrServiceUnavailable) {
		// The room holds what its browsers did not receive; failing it closes them, and they sync
		// the stored document when they reconnect.
		err = fmt.Errorf("broadcast the stored updates a catch-up applied: %w", err)
		s.failRoom(room, err)
		return 0, err
	}
	return catchUpApplied, nil
}

// applyRemoteBatch applies batch to live under a suppression slot of its own, holding the room
// open (holdOpen) so no close retires its persistence worker under the commit. It returns what the
// room recorded for the batch's transaction - nil when the batch changed nothing, whose slot it
// cancels, since a slot left queued holds the worker at the room's next update - and whether the
// room still held live; a room that does not writes nothing.
// The guarded part is restored after the batch commits, under the same open hold. Its landing is
// a commit of its own, outside the batch's suppression slot, so this room stores and relays it.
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

// historyReplacedUnderLock reads, under the document's advisory lock, whether room's stored history
// is replaced under live's cursor (historyReplaced), for the follower to confirm a verdict before
// it closes the room. It reads the bounds and the history generation in one statement, as the
// catch-up it confirms reads them, so its confirmation is made on the same facts and cannot
// overturn a verdict the generation alone decided. Read without the lock the verdict can be this
// process's own write between its record of its versions and its commit - a live write records
// them in flight on the cursor before it commits (Ledger.takeRoomCursors), and so does
// settlement's own repair - which reads as a head below the cursor; under the lock, and once
// those versions have landed or been dropped (roomCursor.resolved), no such write is in flight.
// The follower calls it holding no catch-up mutex, so the lock order (advisory lock, then that
// mutex) holds.
func (s *Service) historyReplacedUnderLock(ctx context.Context, room string, live *crdt.Doc) (bool, error) {
	cursor := s.cursorOf(live)
	if cursor == nil {
		return false, nil
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return false, err
	}
	if err := cursor.resolved(ctx); err != nil {
		return false, err
	}
	var bounds storedBounds
	if err := tx.QueryRow(ctx, `
		select coalesce(min(version), 0), coalesce(max(version), 0), `+historyGenerationSQL+`
		from doc_updates where artifact_id = $1
	`, room).Scan(&bounds.low, &bounds.high, &bounds.generation); err != nil {
		return false, fmt.Errorf("read the document's stored bounds: %w", err)
	}
	return storedHistoryReplaced(cursor.stand(), bounds), nil
}

// storedHistoryReplaced is historyReplaced over the bounds and the generation one read of the
// stored history saw (storedBounds): a room whose instance stands at stand holds a history the
// store no longer has.
func storedHistoryReplaced(stand roomStand, bounds storedBounds) bool {
	return historyReplaced(stand, bounds.high, bounds.generation, bounds.low != 0 && bounds.low <= stand.through)
}

// catchUpRetryInterval is the first wait before a room whose catch-up reached no verdict - a read
// that failed, a close of a replaced history that failed or that something of this process held
// off - is tried again, doubling for each such attempt in a row up to catchUpRetryBackoffMax
// (catchUpRetryBackoff). Nothing else comes back for such a room: the notification that brought
// it here is spent, and a document nobody writes again notifies nobody again. At the ceiling a
// room that keeps getting no answer costs one wake a minute rather than one every interval for
// the life of the process. It adds no jitter, for it is one process re-reading one of its own
// rooms, which nothing else is in step with.
const (
	catchUpRetryInterval   = 2 * time.Second
	catchUpRetryBackoffMax = time.Minute
)

// catchUpRetryBackoff is the wait before the attempt-th try in a row (from 1) of a room whose
// catch-ups reach no verdict, read by attempt (Ceiling(attempt)).
var catchUpRetryBackoff = retry.Backoff{Base: catchUpRetryInterval, Cap: catchUpRetryBackoffMax}

// catchUpLoadingWait is how often, and catchUpLoadingTimeout for how long, a catch-up scheduled for
// a room still loading (keepInstance) looks again for ygo to publish it.
const (
	catchUpLoadingWait    = 10 * time.Millisecond
	catchUpLoadingTimeout = 5 * time.Second
)

// roomCatchUps is the follower: it keeps this process's rooms at the stored head as other
// processes append, on documentChangedChannel's lane (roomSync.handlers), one goroutine that also
// carries documentHeadChannel, so the two channels' notifications are decided in the order they
// arrived. What wakes a catch-up of a room:
//
//   - a documentHeadChannel notification from another process for a head past the room's cursor
//     (headNotified); this process's own (p is its id) and one the room already holds wake none;
//   - a bare documentChangedChannel notification (changed): an old build's write during a roll
//     sends only that, and so does every write as the twin of its documentHeadChannel
//     notification, which is dropped when the head before it was this process's own;
//   - each LISTEN that stands, for every room this process has loaded (sweep): a notification
//     sent while the hub had no connection reached nobody;
//   - each room instance that starts (schedule), whose load can have raced an append;
//   - a retry, for a room whose last catch-up reached no verdict (woke).
//
// Requests coalesce per room: a burst of notifications for one room that arrive before its
// catch-up runs costs that one catch-up, and a catch-up that finds the room at the head ends with
// that one read.
type roomCatchUps struct {
	service *Service
	// now is the clock retries are timed on, the service's; a test moves its own.
	now func() time.Time
	// decided runs after each notification is decided, afterRead after each catch-up's read. Nil
	// outside tests: a test reads them to know a notification was decided and whether it read.
	decided   func(room string)
	afterRead func(room string)
	// ownHead is the room of the last documentHeadChannel notification, when this process sent it:
	// the bare notification right after it is its twin (announceDocumentHead). Only the lane reads
	// and writes it.
	ownHead string

	mu sync.Mutex
	// lane is the lane that runs the catch-ups (attach), nil until room sync is registered.
	lane *roomSyncLane
	// pending holds each room whose catch-up is queued on the lane and has not started: a request
	// for it meanwhile adds nothing.
	pending map[string]bool
	loading map[string]loadingRoom
	// deferred is when each room waiting to be tried again may be, and attempts how many tries in
	// a row reached no verdict for it; a verdict takes the room out of both (settled).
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

// schedule queues a catch-up of live, room's instance still loading (keepInstance). Before room
// sync is registered there is no lane and nothing to queue: the sweep after its first LISTEN
// catches the room up.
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

// request queues one catch-up of room on the lane, unless one is queued already. Before room sync
// is registered there is no lane, and nothing is queued: the sweep after its first LISTEN catches
// up every room this process has loaded. cause is what asks for it: another process's
// notification (headNotified, changed), this process itself (schedule), or the causes of the
// catch-up it is asked again in place of (closeReplaced). The test hooks carry cause to the next
// catch-up of room to start (testHooks.carryCatchUpCause), under c.mu, so a queued one this finds
// pending has not started yet: that one or the one this queues takes cause on, unless another
// catch-up of the room starts first. The one this queues also takes on the causes a catch-up that
// found the room loading kept for that load (testHooks.takeKeptForLoad).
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

// headNotified is documentHeadChannel's handler, and the document's head notification is where
// this process learns what a transaction of any process committed for it: the payload carries the
// room state row that transaction wrote (documentHead), so every payload with a generation raises
// the kept room head of the resident instance, this process's own payload included, before
// anything is decided (Service.raiseResidentRoomHead). The raise moves no cursor: where the room
// stands is what it has applied, and a head another process stored is applied by the catch-up this
// asks for.
//
// What the payload then asks for, against the generation the room loaded:
//
//   - a generation above it: a catch-up, whatever the head, for a prune, a rebuild or a delete
//     replaced the history and its head can stand at or below the room's cursor;
//   - the room's own generation: the head decides - at or below the cursor the room holds it and
//     nothing is asked for, past the cursor a catch-up is;
//   - a generation below it: nothing. The room stands on a history later than the one the payload
//     announces, and a head of that older history says nothing about the one the room holds; the
//     commit that replaced it announced itself, and this process's own reads of the store decide
//     the rest.
//
// A payload with no generation is one of the builds before this one, which announce none, and is
// judged by its head alone. So is one for a document this process holds no room of, which has
// nothing to compare and asks for the catch-up that finds no room.
func (c *roomCatchUps) headNotified(_ context.Context, payload string) {
	var head documentHead
	if err := json.Unmarshal([]byte(payload), &head); err != nil || head.R == "" {
		c.ownHead = ""
		c.service.log().Warn("dispatch: drop a document head notification that does not decode", "payload", payload, "error", err)
		return
	}
	defer c.noteDecided(head.R)
	if head.G != nil {
		c.service.raiseResidentRoomHead(head.R, *head.G, head.V)
	}
	if head.P == c.service.processID {
		c.ownHead = head.R
		return
	}
	c.ownHead = ""
	if live := c.service.srv.GetDoc(head.R); live != nil {
		if cursor := c.service.cursorOf(live); cursor != nil {
			generation := cursor.historyGeneration()
			switch {
			case head.G != nil && *head.G > generation:
				// A history replaced under the room: a catch-up, whatever the head.
			case head.G != nil && *head.G < generation:
				return
			case head.V <= cursor.heldThrough():
				return
			}
		}
	}
	c.request(head.R, catchUpNotified)
}

// changed is documentChangedChannel's handler: the bare artifact id. It is the twin of the
// documentHeadChannel notification right before it when that one was this process's own, and is
// dropped; any other is an old build's write, or a new build's whose head this process had no
// reason to read for - a prune lowering the head reads as a head the room already holds - and
// asks for a catch-up, which a burst coalesces.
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

// sweep catches up every room this process has loaded; it runs after each LISTEN stands
// (roomSync.connected), which the test hooks count (RoomCounters.ListenStands).
// service.roomLoads is every room loaded since its document was last collected (keepInstance), so
// this ranges over every resident room; an entry whose room has gone costs a lookup and no
// database read.
func (c *roomCatchUps) sweep(ctx context.Context) {
	c.service.hooks.countListenStand()
	c.service.roomLoads.Range(func(room, _ any) bool {
		c.catchUpFor(ctx, room.(string), catchUpSwept)
		return true
	})
}

func (c *roomCatchUps) woke(ctx context.Context) {
	for _, room := range c.dueRooms() {
		c.catchUpFor(ctx, room, catchUpAsked)
	}
}

// catchUpCause is what asked for a catch-up: the causes the test hooks record a head for, a
// notification and a LISTEN's sweep (catchUpFor), as a set. A catch-up that does not answer for
// its room carries its causes on to the next catch-up of the room to start, which takes them on
// with its own (testHooks.takeCatchUpCauses); one that carries both records both heads.
type catchUpCause uint8

const (
	catchUpAsked catchUpCause = 0
	// catchUpNotified is one another process's notification asked for (headNotified, changed).
	catchUpNotified catchUpCause = 1 << 0
	// catchUpSwept is the sweep after a LISTEN stands (sweep).
	catchUpSwept catchUpCause = 1 << 1
)

func (c *roomCatchUps) catchUp(ctx context.Context, room string) {
	c.catchUpFor(ctx, room, catchUpAsked)
}

// catchUpFor is one catch-up of room's resident instance on the lane (catchUpRoom, read through
// the pool), cause being what asked for it, and what follows from it: a replaced history closes the
// room (closeReplaced), and a catch-up that reached no verdict is tried again later (armRetry). A
// room with no instance resident has nothing to catch up, but one still loading is looked for
// again shortly (takeLoading).
//
// Where the test hooks are on, it takes on, at its start, the causes carried to the room's next
// catch-up (testHooks.takeCatchUpCauses), which is this one: the lane runs a room's catch-ups one
// at a time. Where it leaves the room to a later try - a retry (armRetry), a look again
// (takeLoading), the catch-up asked again in place of a close (closeReplaced) - it carries them on
// to that try, and where it finds no room while ygo is loading one, before the load has started
// the room's instance, it leaves them to the catch-up that instance schedules
// (testHooks.keepForLoadingRoom). One a notification or a sweep asked for that brought the room to
// the stored head, or found it there, records the head the room then holds through
// (testHooks.recordCaughtUpHead): what carried, to the room's readers, the changes another process
// stored. One that found the room gone (catchUpGone) records nothing: the instance it read is not
// the one the room holds.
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
	outcome, err := service.catchUpRoom(ctx, service.store.Pool, room, live)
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

// closeReplaced closes live, room's instance whose stored history was replaced (catchUpReplaced),
// once a read under the document's lock confirms it (historyReplacedUnderLock), so the next access
// loads the document at the head. A verdict the locked read does not confirm was this process's
// own write in flight, and the room is caught up again instead (request), under cause. The close
// is closeRoomBehindHead's, which an open live write of this process holds off; held off or
// failed, the room is tried again under cause (armRetry).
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
		// Another close or another instance answers for the room now (closeRoomBehindHead).
		c.settled(room)
	}
}

// wakeIn is the lane's clock (roomSyncHandler.nextWake): how long until the earliest room waiting
// to be tried again may be, and zero, never, while none waits.
func (c *roomCatchUps) wakeIn() time.Duration {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var earliest time.Time
	for _, at := range c.deferred {
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	if earliest.IsZero() {
		return 0
	}
	// A time already passed asks for the shortest wait there is, rather than the zero that would
	// read as "never".
	return max(earliest.Sub(now), time.Nanosecond)
}

func (c *roomCatchUps) dueRooms() []string {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var due []string
	for room, at := range c.deferred {
		if !now.Before(at) {
			due = append(due, room)
			delete(c.deferred, room)
		}
	}
	return due
}

// armRetry gives room another try after one that cause asked for reached no verdict, further out
// for each such try in a row (catchUpRetryBackoff). The retry carries cause on
// (testHooks.carryCatchUpCause), so it records the heads that try would have.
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
