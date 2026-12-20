package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The test hooks let a test of several server processes (cmd/dispatch's multiprocess suite) see
// and steer what one process's rooms do: which rooms it holds, how often a room failed, compacted
// waiting for the document lock or was closed by the service, what another process's
// notifications carried to its rooms, when the settlement resumption armed a document's
// settlement, a room's persistence held back, and an agent's open write parked at a named point.
// A service built without Deps.TestHooks holds none of this: s.hooks is nil, every seam below is a
// nil check, and every exported hook answers ErrTestHooksOff.

var (
	// ErrTestHooksOff refuses a test hook on a service built without Deps.TestHooks.
	ErrTestHooksOff = errors.New("document test hooks are off")
	// ErrLiveWritePausePoint refuses a pause at a point a live write has no seam for.
	ErrLiveWritePausePoint = errors.New("unknown live write pause point")
	// ErrLiveWritePauseArmed refuses a pause armed for a document and point already armed.
	ErrLiveWritePauseArmed = errors.New("a live write pause is already armed for this document and point")
	// ErrLiveWritePauseNotArmed refuses a wait for, or a release of, a pause nobody armed.
	ErrLiveWritePauseNotArmed = errors.New("no live write pause is armed for this document and point")
)

// LiveWritePausePoint names where an open live write of a document parks for a test.
type LiveWritePausePoint string

const (
	// PauseAfterFirstAppend parks a write right after its transaction's first append to the
	// document, while that transaction holds the document's advisory lock (applyLive).
	PauseAfterFirstAppend LiveWritePausePoint = "after-first-append"
	// PauseAfterCommit parks a write once its transaction has committed, before its publish
	// applies it to the room (publishLiveWrite).
	PauseAfterCommit LiveWritePausePoint = "after-commit"
)

const (
	// MaxAwarenessClientsPerSocketForTest and MaxAwarenessClientsPerRoomForTest are the awareness
	// client bounds of a document socket (maxAwarenessClientsPerSocket, awareness_limit.go) and
	// of a room (maxAwarenessClientsPerRoom, awareness_relay.go), for the multiprocess suite: it
	// runs the built binaries, so it reads neither constant, and it reads what a room holds
	// through RoomCounters.AwarenessClients.
	MaxAwarenessClientsPerSocketForTest = maxAwarenessClientsPerSocket
	MaxAwarenessClientsPerRoomForTest   = maxAwarenessClientsPerRoom
)

type RoomCounters struct {
	RoomFailures int64 `json:"room_failures"`
	// LockWaitingCompactions counts the compactions of a failed room, the one compaction that
	// waits for the document's lock rather than leaving a busy room for later
	// (servicePersistenceAdapter.Compact).
	LockWaitingCompactions int64 `json:"lock_waiting_compactions"`
	// RoomCloses counts the rooms of the document the service closed (roomServer.closeHeld): a
	// room whose stored history was replaced, a room of an issue that closed or reopened, a failed
	// room's eviction, a room live at shutdown. ygo's retirement of an idle room is not the
	// service's close and is not counted.
	RoomCloses int64 `json:"room_closes"`
	// NotifiedHead is the highest version of the document this process's room held every update
	// through (roomCursor.heldThrough) after a catch-up that carried another process's
	// notification (roomCatchUps.headNotified, changed) brought the room to the stored head or
	// found it there; 0 before any. A notification's cause goes to the next catch-up of the room
	// to start (roomCatchUps.request): the one its request queued, or another that started first,
	// such as a sweep's. A catch-up that leaves the room to a later try - a try that reached no
	// verdict, a look again for a room still loading, a replaced history the locked read did not
	// confirm (roomCatchUps.closeReplaced) - carries its causes on the same way, and one that found
	// no room while ygo was loading one leaves them to the catch-up that room's instance schedules
	// (keepForLoadingRoom). A room instance's start (schedule) and its retries raise neither this
	// nor SweptHead, except where they carry such a cause.
	NotifiedHead int64 `json:"notified_head"`
	// SweptHead is NotifiedHead for the sweep each LISTEN that stands runs (roomCatchUps.sweep):
	// what carries a change whose notification was sent while this process's listener had no
	// connection, and so reached nobody here. A catch-up that carries both causes raises both.
	SweptHead int64 `json:"swept_head"`
	// ListenStands counts the LISTENs this process's listener has stood up, each followed by the
	// sweep (roomSync.connected): the first as room sync starts, and one more for each redial. It
	// is the process's count, the same whatever the document.
	ListenStands int64 `json:"listen_stands"`
	// NotifiedIssueCloses counts the notifications that the document's issue closed or reopened
	// which this process's issue-open lane applied to the document (issueOpenChanged), each of
	// which closes its room of the document when one is resident here (setRoomIssueOpen). The
	// recheck after a LISTEN (recheckResidentIssues) and the append gate's close of a room whose
	// append it refused (refuseClosedIssueAppend) are not counted.
	NotifiedIssueCloses int64 `json:"notified_issue_closes"`
	// RecheckedIssueCloses counts the closes of this process's room of the document that the
	// recheck after a LISTEN made (recheckResidentIssues, setRoomIssueOpen), each for an issue
	// that closed or reopened while the room's record still held its earlier state: what carries
	// a close or a reopen whose notification was sent while this process's listener had no
	// connection, and so reached nobody here. A recheck that finds the record matching the issue
	// closes nothing and is not counted.
	RecheckedIssueCloses int64 `json:"rechecked_issue_closes"`
	// RelayedAwareness is, per awareness client, what this process's rooms of the document took
	// of that client from another process's notification (awarenessRelay.received, touched): a
	// state each time a room added or updated the client, a removal each time it took the client
	// away. An entry a room dropped as stale changed nothing and is not counted, and nor is a
	// change a room made itself - a local peer's frame or departure - except one: Expired counts
	// a room's removal, with no notification, of a client it had taken a state of from another
	// process: its expiry of that client (awarenessExpiry), or a local peer's frame that removes
	// it. It is empty, never nil, in what RoomCounters answers.
	RelayedAwareness map[uint64]RelayedAwarenessChanges `json:"relayed_awareness"`
	// SettlementResumptions holds the time of each settlement-resumption pass of this process that
	// armed the document's owed settlement (resumeOwedSettlements), on the service's clock, oldest
	// first.
	SettlementResumptions []time.Time `json:"settlement_resumptions"`
	// AwarenessClients is how many client entries this process's room of the document holds now
	// - the clients present and the tombstones of the ones that left, whoever sent them - which
	// is what maxAwarenessClientsPerRoom bounds. It is 0 when no room of the document is
	// resident here. Unlike the counters above it is a gauge, read as the hook answers.
	AwarenessClients int `json:"awareness_clients"`
}

type RelayedAwarenessChanges struct {
	States int64 `json:"states"`
	// Removals counts the times a room took the client away.
	Removals int64 `json:"removals"`
	// Expired counts the times a room took the client away with no notification, after taking a
	// state of it from another process's: the room's expiry of a client it stopped hearing from
	// (awarenessExpiry), or a frame of a local peer that removes the client, which ygo applies for
	// any client a peer names (a browser's provider sends such a removal once its own timeout for
	// the client passes). A room's closes and its peers' departures remove only this process's own
	// clients. It is what carries a removal whose notification was sent while this process's
	// listener had no connection, and so reached nobody here.
	Expired int64 `json:"expired"`
}

type awarenessChange int

const (
	relayedState awarenessChange = iota
	relayedRemoval
	ownRemoval
)

type testHooks struct {
	mu       sync.Mutex
	counters map[string]*RoomCounters
	// listenStands is RoomCounters.ListenStands, the process's own count.
	listenStands int64
	// catchUpCauses holds, for each room, the causes the next catch-up of the room to start takes
	// on (roomCatchUps.catchUpFor, carryCatchUpCause): those of the requests made since the last
	// one started (roomCatchUps.request), and those of a catch-up that left the room to a later try
	// - a retry (armRetry), a look again (takeLoading), a catch-up asked again in place of a close
	// (closeReplaced).
	catchUpCauses map[string]catchUpCause
	// forLoads holds, for each room ygo is loading, the causes of a catch-up that found no room
	// before the load started the room's instance, and the load's record they wait for
	// (keepForLoadingRoom). A catch-up a request queues takes them on while that record is still
	// the room's: the one the load's instance schedules (roomCatchUps.schedule), or one a
	// notification asks for while it loads. Once the load has ended without an instance, its
	// record is gone or a later load's stands, and the catch-up drops them (takeKeptForLoad): no
	// catch-up they asked for carries the change to the next room.
	forLoads map[string]keptForLoad
	// holds is, per document, the time until which its rooms' appends of browser updates wait.
	holds  map[string]time.Time
	pauses map[livePauseKey]*livePause
	// taskProgress is the task progress worker's state (testhooks_task_progress.go).
	taskProgress *taskProgressWorker
	// diagSeq numbers the row 1638 diagnostic's held writes and snapshots (diagSeqNext).
	diagSeq int64
	// watchConns holds, per held room, the unpooled connection diagOpenWatchConn opened for the
	// watcher of the room's next append round trip (diagWatchRoundTrip).
	watchConns map[string]*pgx.Conn
}

// keptForLoad is what a catch-up that found no room while ygo loaded one kept for that load
// (keepForLoadingRoom): the load's record (roomLoad), held weakly, and the catch-up's causes.
type keptForLoad struct {
	load  weak.Pointer[roomLoad]
	cause catchUpCause
}

type livePauseKey struct {
	artifactID string
	point      LiveWritePausePoint
}

// livePause is one armed pause: the first write to reach its point parks there (parked closes)
// until the test releases it (released closes).
type livePause struct {
	taken    bool
	parked   chan struct{}
	released chan struct{}
}

func newTestHooks() *testHooks {
	return &testHooks{
		counters:      make(map[string]*RoomCounters),
		catchUpCauses: make(map[string]catchUpCause),
		forLoads:      make(map[string]keptForLoad),
		holds:         make(map[string]time.Time),
		pauses:        make(map[livePauseKey]*livePause),
		taskProgress:  newTaskProgressWorker(),
	}
}

// ResidentRooms lists the documents this process holds a room of now, sorted.
func (s *Service) ResidentRooms() []string {
	rooms := s.srv.Rooms()
	slices.Sort(rooms)
	return rooms
}

// AskBlockAttributes is, for each ask block of the live document artifactID, by block id, every
// attribute but the id the block holds in the live tree (loadTree): the tree a socket's browser
// edits, which no rendering filters, so an attribute the server writes there - `invalid`, and the
// ones the roll window keeps in step while another build serves (rollWindowAskAttributes) - and
// one a browser put on the block both read here. A block repeating an earlier block's id is left
// out. A document with no stored state holds none.
func (s *Service) AskBlockAttributes(ctx context.Context, artifactID string) (map[string]map[string]any, error) {
	if s.hooks == nil {
		return nil, ErrTestHooksOff
	}
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	blocks := map[string]map[string]any{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		id := node.ID()
		if _, repeated := blocks[id]; !pmdoc.TypeWaitsOnPerson(node.Type) || repeated {
			return true
		}
		attributes := maps.Clone(node.Attrs.Block)
		if attributes == nil {
			attributes = make(pmdoc.BlockValues)
		}
		blocks[id] = attributes
		return true
	})
	return blocks, nil
}

// RoomCounters reads what this process did with artifactID's rooms and owed settlement since it
// started, and how many awareness client entries its room of the document holds now. Its
// RelayedAwareness and SettlementResumptions are copies, empty rather than nil when none was
// counted.
func (s *Service) RoomCounters(artifactID string) (RoomCounters, error) {
	h := s.hooks
	if h == nil {
		return RoomCounters{}, ErrTestHooksOff
	}
	h.mu.Lock()
	var counted RoomCounters
	if counters := h.counters[artifactID]; counters != nil {
		counted = *counters
	}
	counted.ListenStands = h.listenStands
	relayed := make(map[uint64]RelayedAwarenessChanges, len(counted.RelayedAwareness))
	maps.Copy(relayed, counted.RelayedAwareness)
	counted.RelayedAwareness = relayed
	h.mu.Unlock()
	counted.SettlementResumptions = append([]time.Time{}, counted.SettlementResumptions...)
	clients, err := s.heldAwarenessClients(artifactID)
	if err != nil {
		return RoomCounters{}, err
	}
	counted.AwarenessClients = clients
	return counted, nil
}

// heldAwarenessClients is how many client entries this process's room of artifactID holds now,
// the tombstones of the clients that left included: the clients a full awareness update of the
// room encodes. A document with no room here holds none.
func (s *Service) heldAwarenessClients(artifactID string) (int, error) {
	aw, resident := s.srv.GetAwareness(artifactID)
	if !resident {
		return 0, nil
	}
	entries, err := decodeAwarenessEntries(aw.EncodeUpdate(nil))
	if err != nil {
		return 0, fmt.Errorf("read the awareness of the room of %s: %w", artifactID, err)
	}
	return len(entries), nil
}

// HoldRoomPersistence makes every append of a browser update from this process's rooms of
// artifactID that starts within duration from now wait until duration has passed. The room
// applies and broadcasts each such update meanwhile; only its store waits.
func (s *Service) HoldRoomPersistence(artifactID string, duration time.Duration) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds[artifactID] = time.Now().Add(duration)
	s.diagOpenWatchConn(artifactID, duration)
	return nil
}

// ArmLiveWritePause makes the next live write of artifactID to reach point park there until
// ReleaseLiveWritePause. AwaitLiveWriteParked says when it has.
func (s *Service) ArmLiveWritePause(artifactID string, point LiveWritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if point != PauseAfterFirstAppend && point != PauseAfterCommit {
		return ErrLiveWritePausePoint
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := livePauseKey{artifactID: artifactID, point: point}
	if h.pauses[key] != nil {
		return ErrLiveWritePauseArmed
	}
	h.pauses[key] = &livePause{parked: make(chan struct{}), released: make(chan struct{})}
	return nil
}

// AwaitLiveWriteParked waits until a write has parked at the pause armed for artifactID and
// point, or ctx ends.
func (s *Service) AwaitLiveWriteParked(ctx context.Context, artifactID string, point LiveWritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	pause := h.pauses[livePauseKey{artifactID: artifactID, point: point}]
	h.mu.Unlock()
	if pause == nil {
		return ErrLiveWritePauseNotArmed
	}
	select {
	case <-pause.parked:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ReleaseLiveWritePause disarms the pause armed for artifactID and point and lets the write
// parked there, if one is, go on. It reports whether a write had parked.
func (s *Service) ReleaseLiveWritePause(artifactID string, point LiveWritePausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := livePauseKey{artifactID: artifactID, point: point}
	pause := h.pauses[key]
	if pause == nil {
		return false, ErrLiveWritePauseNotArmed
	}
	delete(h.pauses, key)
	close(pause.released)
	return pause.taken, nil
}

func (h *testHooks) countRoomFailure(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.countersLocked(artifactID).RoomFailures++
}

func (h *testHooks) countLockWaitingCompaction(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.countersLocked(artifactID).LockWaitingCompactions++
}

func (h *testHooks) countRoomClose(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.countersLocked(artifactID).RoomCloses++
}

func (h *testHooks) recordCaughtUpHead(s *Service, artifactID string, cause catchUpCause, live *crdt.Doc) {
	if h == nil || cause == catchUpAsked {
		return
	}
	cursor := s.cursorOf(live)
	if cursor == nil {
		return
	}
	head := cursor.heldThrough()
	h.mu.Lock()
	defer h.mu.Unlock()
	counters := h.countersLocked(artifactID)
	if cause&catchUpNotified != 0 {
		counters.NotifiedHead = max(counters.NotifiedHead, head)
	}
	if cause&catchUpSwept != 0 {
		counters.SweptHead = max(counters.SweptHead, head)
	}
}

func (h *testHooks) carryCatchUpCause(room string, cause catchUpCause) {
	if h == nil || cause == catchUpAsked {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.catchUpCauses[room] |= cause
}

func (h *testHooks) takeCatchUpCauses(room string) catchUpCause {
	if h == nil {
		return catchUpAsked
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cause := h.catchUpCauses[room]
	delete(h.catchUpCauses, room)
	return cause
}

// keepForLoadingRoom keeps cause, the causes of a catch-up of room that found no room, for the
// load of room ygo is running (forLoads), where ygo holds a room of room (Service.roomHeld): ygo
// hands out no document of a room it is still loading, and a load that had scheduled its
// instance's catch-up (keepInstance, roomCatchUps.schedule) would have been looked for again
// (takeLoading), so that catch-up is still to come. The load is named by the record it began
// before it read the store (beginRoomLoad). The catch-up the load's instance schedules takes cause
// on (takeKeptForLoad), and carries it through its own look again while ygo has not published the
// room, so it records the heads this catch-up would have. A room ygo does not hold has gone, and
// cause goes with it; so does cause where no load's record stands yet, since that load reads the
// store after this. Without the hooks it keeps nothing and asks ygo nothing.
func (h *testHooks) keepForLoadingRoom(s *Service, room string, cause catchUpCause) {
	if h == nil || cause == catchUpAsked || !s.roomHeld(room) {
		return
	}
	value, ok := s.roomLoads.Load(room)
	if !ok {
		return
	}
	load := weak.Make(value.(*roomLoad))
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := h.forLoads[room]
	if kept.load != load {
		kept = keptForLoad{load: load}
	}
	kept.cause |= cause
	h.forLoads[room] = kept
}

// takeKeptForLoad takes room's causes kept for a load (keepForLoadingRoom) out of forLoads, and
// returns them while that load's record is still the room's (Service.roomLoads): the load is the
// one whose instance this catch-up catches up, or it is still loading. A load that ended without
// an instance dropped its record (failRoomLoad, onLoadDocument), or ygo dropped its room and the
// next load's record replaced it (beginRoomLoad): that load's causes go then, carried by no
// catch-up of the room that follows.
func (h *testHooks) takeKeptForLoad(s *Service, room string) catchUpCause {
	if h == nil {
		return catchUpAsked
	}
	h.mu.Lock()
	kept, ok := h.forLoads[room]
	delete(h.forLoads, room)
	h.mu.Unlock()
	if !ok {
		return catchUpAsked
	}
	if value, ok := s.roomLoads.Load(room); ok && weak.Make(value.(*roomLoad)) == kept.load {
		return kept.cause
	}
	return catchUpAsked
}

func (h *testHooks) countListenStand() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listenStands++
}

func (h *testHooks) countNotifiedIssueClose(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.countersLocked(artifactID).NotifiedIssueCloses++
}

func (h *testHooks) countRecheckedIssueClose(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.countersLocked(artifactID).RecheckedIssueCloses++
}

// countAwarenessChange counts change, which a room of artifactID's awareness made to client
// (RoomCounters.RelayedAwareness). A removal the room made itself counts, as Expired, only for a
// client the hooks have counted a relayed state of: the room's expiry of that client, or a local
// peer's frame that removes it. This process's own clients take no entry.
func (h *testHooks) countAwarenessChange(artifactID string, client uint64, change awarenessChange) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	counters := h.countersLocked(artifactID)
	changes := counters.RelayedAwareness[client]
	switch change {
	case relayedState:
		changes.States++
	case relayedRemoval:
		changes.Removals++
	case ownRemoval:
		if changes.States == 0 {
			return
		}
		changes.Expired++
	}
	if counters.RelayedAwareness == nil {
		counters.RelayedAwareness = make(map[uint64]RelayedAwarenessChanges)
	}
	counters.RelayedAwareness[client] = changes
}

func (h *testHooks) countSettlementResumption(artifactIDs []string, at time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, artifactID := range artifactIDs {
		counters := h.countersLocked(artifactID)
		counters.SettlementResumptions = append(counters.SettlementResumptions, at)
	}
}

func (h *testHooks) countersLocked(artifactID string) *RoomCounters {
	counters := h.counters[artifactID]
	if counters == nil {
		counters = &RoomCounters{}
		h.counters[artifactID] = counters
	}
	return counters
}

// awaitPersistenceHold waits out a hold HoldRoomPersistence put on artifactID's appends, or
// until ctx ends.
func (h *testHooks) awaitPersistenceHold(ctx context.Context, artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	until := h.holds[artifactID]
	h.mu.Unlock()
	wait := time.Until(until)
	if wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// parkLiveWrite parks the calling write of artifactID at point when a pause is armed there and
// no write has taken it yet, until the test releases it, and logs the park and the release to
// logger, the writing service's (logTo).
func (h *testHooks) parkLiveWrite(logger *slog.Logger, artifactID string, point LiveWritePausePoint) {
	if h == nil {
		return
	}
	h.mu.Lock()
	pause := h.pauses[livePauseKey{artifactID: artifactID, point: point}]
	if pause == nil || pause.taken {
		h.mu.Unlock()
		return
	}
	pause.taken = true
	h.mu.Unlock()
	logTo(logger).Info("dispatch: test hook parked a live document write", "room", artifactID, "point", string(point))
	close(pause.parked)
	<-pause.released
	logTo(logger).Info("dispatch: test hook released a live document write", "room", artifactID, "point", string(point))
}

// The row 1638 diagnostic: lines that start "dispatch row1638-diag:", written only under the test
// hooks. They time each step of an append of a held room's browser updates, read the process's
// pools at those steps and where a flush's wait ends, and snapshot what the test's database is
// doing from a connection of their own. Each is a log line or runs apart from its caller, so a
// test's verdict does not depend on them.

const diagTimeLayout = "15:04:05.000000"

func diagMS(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func diagClock(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(diagTimeLayout)
}

func (h *testHooks) diagSeqNext() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.diagSeq++
	return h.diagSeq
}

func (h *testHooks) holdArmed(room string) (until time.Time, armed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	until, armed = h.holds[room]
	return until, armed
}

func diagPoolStat(stat *pgxpool.Stat) string {
	if stat == nil {
		return "unopened"
	}
	return fmt.Sprintf("total=%d acquired=%d idle=%d constructing=%d max=%d acquires=%d empty_acquires=%d empty_acquire_wait_ms=%.3f acquire_ms=%.3f canceled_acquires=%d new_conns=%d",
		stat.TotalConns(), stat.AcquiredConns(), stat.IdleConns(), stat.ConstructingConns(), stat.MaxConns(),
		stat.AcquireCount(), stat.EmptyAcquireCount(), diagMS(stat.EmptyAcquireWaitTime()), diagMS(stat.AcquireDuration()),
		stat.CanceledAcquireCount(), stat.NewConnsCount())
}

// diagPools is the process's shared, document-rooms and room-appends pools' counts, as log
// attributes.
func (s *Service) diagPools() []any {
	if s.store == nil || s.store.Pool == nil {
		return nil
	}
	rooms, appends := s.store.Pool.RoomPoolStats()
	return []any{"pool_shared", diagPoolStat(s.store.Pool.Stat()), "pool_rooms", diagPoolStat(rooms), "pool_room_appends", diagPoolStat(appends)}
}

// diagAskerFlushEnded logs where this process's wait for the other processes' answers to its
// flush of room ended; where it gave up, it also snapshots the database and samples its pools
// every 50 ms for 1.5 s.
func (s *Service) diagAskerFlushEnded(room, kind string, missing []string, waited time.Duration) {
	if s.hooks == nil || kind != roomQueryFlush {
		return
	}
	outcome := "answered"
	if len(missing) > 0 {
		outcome = "gave up"
	}
	s.log().Info("dispatch row1638-diag: asker flush wait ended",
		append([]any{"room", room, "outcome", outcome, "missing", missing, "waited_ms", diagMS(waited)}, s.diagPools()...)...)
	if len(missing) == 0 {
		return
	}
	s.diagSnapshot("asker flush gave up", room)
	go func() {
		started := time.Now()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for range 30 {
			<-tick.C
			s.log().Info("dispatch row1638-diag: asker pool sample",
				append([]any{"room", room, "since_give_up_ms", diagMS(time.Since(started))}, s.diagPools()...)...)
		}
	}()
}

// diagAnswererFlushEnded logs where this process's wait to answer another process's flush of a
// room it holds a persistence hold for ended, and snapshots the database.
func (s *Service) diagAnswererFlushEnded(room, asker string, waiting int, err error) {
	if s.hooks == nil {
		return
	}
	if _, armed := s.hooks.holdArmed(room); !armed {
		return
	}
	outcome := "stored"
	if err != nil {
		outcome = "not stored"
	}
	s.log().Info("dispatch row1638-diag: answerer flush wait ended",
		append([]any{"room", room, "asker", asker, "outcome", outcome, "waiting", waiting}, s.diagPools()...)...)
	s.diagSnapshot("answerer flush wait ended", room)
}

type heldWriteTraceKey struct{}

// heldWriteTrace logs the steps of one append of a held room's browser updates
// (StoreUpdateStored, appendRoomTx).
type heldWriteTrace struct {
	service *Service
	room    string
	write   int64
	holdEnd time.Time
	last    time.Time
}

// traceHeldWrite starts the trace of an append of room's updates whose persistence hold has
// just been waited out, where a hold was armed for room, and logs its first step.
func (s *Service) traceHeldWrite(ctx context.Context, room string) context.Context {
	if s.hooks == nil {
		return ctx
	}
	until, armed := s.hooks.holdArmed(room)
	if !armed {
		return ctx
	}
	now := time.Now()
	trace := &heldWriteTrace{service: s, room: room, write: s.hooks.diagSeqNext(), holdEnd: now, last: now}
	trace.step("hold ended", "hold_until", diagClock(&until), "after_hold_until_ms", diagMS(now.Sub(until)))
	return context.WithValue(ctx, heldWriteTraceKey{}, trace)
}

func heldWriteTraceFrom(ctx context.Context) *heldWriteTrace {
	trace, _ := ctx.Value(heldWriteTraceKey{}).(*heldWriteTrace)
	return trace
}

func (t *heldWriteTrace) step(name string, attrs ...any) {
	if t == nil {
		return
	}
	now := time.Now()
	args := append([]any{"room", t.room, "write", t.write, "since_hold_end_ms", diagMS(now.Sub(t.holdEnd)), "since_last_step_ms", diagMS(now.Sub(t.last))}, attrs...)
	t.last = now
	t.service.log().Info("dispatch row1638-diag: held write "+name, append(args, t.service.diagPools()...)...)
}

// committed logs the append's commit and snapshots the database.
func (t *heldWriteTrace) committed(first, last int64) {
	if t == nil {
		return
	}
	t.step("committed", "versions", fmt.Sprintf("%d..%d", first, last))
	t.service.diagSnapshot("held write committed", t.room)
}

// diagSnapshot logs, from a connection of its own that it opens and closes, what the test's
// database is doing: every other backend of the database (pg_stat_activity), every lock not
// granted with the backends that block it (pg_blocking_pids), and every lock on room's document
// lock key. It runs apart, so its caller waits for none of it.
func (s *Service) diagSnapshot(event, room string) {
	if s.hooks == nil || s.store == nil || s.store.Pool == nil {
		return
	}
	asked := time.Now()
	logger := s.log().With("room", room, "event", event, "snapshot", s.hooks.diagSeqNext())
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, err := s.diagConnect(ctx, "row1638-diag")
		if err != nil {
			logger.Info("dispatch row1638-diag: snapshot failed", "asked", diagClock(&asked), "error", err)
			return
		}
		defer diagCloseConn(conn)
		logger.Info("dispatch row1638-diag: snapshot connected", "asked", diagClock(&asked), "connect_ms", diagMS(time.Since(asked)))
		backends, err := diagActivity(ctx, conn, logger)
		if err != nil {
			logger.Info("dispatch row1638-diag: snapshot failed", "part", "pg_stat_activity", "error", err)
		}
		ungranted, err := diagUngrantedLocks(ctx, conn, logger)
		if err != nil {
			logger.Info("dispatch row1638-diag: snapshot failed", "part", "ungranted pg_locks", "error", err)
		}
		roomLocks, err := diagRoomLocks(ctx, conn, logger, room)
		if err != nil {
			logger.Info("dispatch row1638-diag: snapshot failed", "part", "room lock", "error", err)
		}
		logger.Info("dispatch row1638-diag: snapshot done", "backends", backends, "ungranted_locks", ungranted, "room_locks", roomLocks, "since_asked_ms", diagMS(time.Since(asked)))
	}()
}

// diagConnect opens an unpooled connection to the process's database, named application, with
// none of the pool's tracing.
func (s *Service) diagConnect(ctx context.Context, application string) (*pgx.Conn, error) {
	config := s.store.Pool.Config().ConnConfig
	config.Tracer = nil
	if config.RuntimeParams == nil {
		config.RuntimeParams = map[string]string{}
	}
	config.RuntimeParams["application_name"] = application
	return pgx.ConnectConfig(ctx, config)
}

func diagCloseConn(conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = conn.Close(closing)
}

// diagOpenWatchConn opens, as a persistence hold of room is armed, the unpooled connection the
// watcher of the room's next append round trip samples on (diagWatchRoundTrip), so the watcher
// opens no connection inside the round trip it watches. It runs apart from the hold's caller,
// and closes the connection 5 s after the hold ends unless a watcher has taken it.
func (s *Service) diagOpenWatchConn(room string, duration time.Duration) {
	if s.hooks == nil || s.store == nil || s.store.Pool == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		started := time.Now()
		conn, err := s.diagConnect(ctx, "row1638-diag-watch")
		if err != nil {
			s.log().Info("dispatch row1638-diag: watch connection failed", "room", room, "error", err)
			return
		}
		s.log().Info("dispatch row1638-diag: watch connection opened", "room", room, "pid", conn.PgConn().PID(), "connect_ms", diagMS(time.Since(started)))
		h := s.hooks
		h.mu.Lock()
		if h.watchConns == nil {
			h.watchConns = make(map[string]*pgx.Conn)
		}
		old := h.watchConns[room]
		h.watchConns[room] = conn
		h.mu.Unlock()
		if old != nil {
			diagCloseConn(old)
		}
		time.AfterFunc(duration+5*time.Second, func() {
			h.mu.Lock()
			kept := h.watchConns[room] == conn
			if kept {
				delete(h.watchConns, room)
			}
			h.mu.Unlock()
			if kept {
				diagCloseConn(conn)
			}
		})
	}()
}

func (h *testHooks) takeWatchConn(room string) *pgx.Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	conn := h.watchConns[room]
	delete(h.watchConns, room)
	return conn
}

// watchRoundTrip starts the watcher of the append's first round trip on backend pid, the
// pipeline that takes the document's advisory lock, begins and reads the gate (appendRoomTx),
// and returns the func to call once that round trip has returned.
func (t *heldWriteTrace) watchRoundTrip(pid uint32) func() {
	if t == nil || t.service.store == nil || t.service.store.Pool == nil {
		return func() {}
	}
	done := make(chan struct{})
	go t.service.diagWatchRoundTrip(t.room, t.write, pid, time.Now(), done)
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

// diagWatchRoundTrip waits 20 ms after sent for done; if the round trip has not returned by
// then, it samples backend pid on an unpooled connection every 20 ms until done, for at most
// 5 s: the backend's pg_stat_activity row, pg_blocking_pids, and each blocker's row.
func (s *Service) diagWatchRoundTrip(room string, write int64, pid uint32, sent time.Time, done <-chan struct{}) {
	logger := s.log().With("room", room, "write", write, "pid", pid)
	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	connection := "opened ahead"
	conn := s.hooks.takeWatchConn(room)
	if conn == nil {
		opening := time.Now()
		var err error
		if conn, err = s.diagConnect(ctx, "row1638-diag-watch"); err != nil {
			logger.Info("dispatch row1638-diag: round trip watch failed", "since_sent_ms", diagMS(time.Since(sent)), "error", err)
			return
		}
		connection = fmt.Sprintf("opened now in %.3f ms", diagMS(time.Since(opening)))
	}
	defer diagCloseConn(conn)
	logger.Info("dispatch row1638-diag: round trip watch started", "sent", diagClock(&sent), "since_sent_ms", diagMS(time.Since(sent)),
		"connection", connection, "watcher_pid", conn.PgConn().PID())
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for sample := 1; ; sample++ {
		if err := diagSampleBackend(ctx, conn, logger, pid, sent, sample); err != nil {
			logger.Info("dispatch row1638-diag: round trip sample failed", "sample", sample, "since_sent_ms", diagMS(time.Since(sent)), "error", err)
		}
		select {
		case <-done:
			logger.Info("dispatch row1638-diag: round trip watch ended", "returned_after_ms", diagMS(time.Since(sent)), "samples", sample)
			return
		case <-tick.C:
		}
		if time.Since(sent) > 5*time.Second {
			logger.Info("dispatch row1638-diag: round trip watch gave up", "since_sent_ms", diagMS(time.Since(sent)), "samples", sample)
			return
		}
	}
}

// diagSampleBackend logs backend pid's pg_stat_activity row and the backends that block it
// (pg_blocking_pids), each with its own row.
func diagSampleBackend(ctx context.Context, conn *pgx.Conn, logger *slog.Logger, pid uint32, sent time.Time, sample int) error {
	var state, waitType, wait, query string
	var xactStart, queryStart *time.Time
	var blockers []int32
	err := conn.QueryRow(ctx, `select coalesce(state, ''), coalesce(wait_event_type, ''), coalesce(wait_event, ''),
		left(coalesce(query, ''), 80), xact_start, query_start, pg_blocking_pids(pid)
		from pg_stat_activity where pid = $1`, int32(pid)).Scan(&state, &waitType, &wait, &query, &xactStart, &queryStart, &blockers)
	taken := time.Now()
	if errors.Is(err, pgx.ErrNoRows) {
		logger.Info("dispatch row1638-diag: round trip sample", "sample", sample, "since_sent_ms", diagMS(taken.Sub(sent)), "state", "no row")
		return nil
	}
	if err != nil {
		return err
	}
	logger.Info("dispatch row1638-diag: round trip sample", "sample", sample, "since_sent_ms", diagMS(taken.Sub(sent)),
		"state", state, "wait_event_type", waitType, "wait_event", wait, "query", query,
		"xact_start", diagClock(xactStart), "query_start", diagClock(queryStart), "blocked_by", fmt.Sprint(blockers))
	if len(blockers) == 0 {
		return nil
	}
	rows, err := conn.Query(ctx, `select pid, coalesce(application_name, ''), coalesce(state, ''), xact_start, query_start,
		coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(coalesce(query, ''), 80)
		from pg_stat_activity where pid = any($1) order by pid`, blockers)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var blocker int32
		var application string
		var blockerState, blockerWaitType, blockerWait, blockerQuery string
		var blockerXact, blockerQueryStart *time.Time
		if err := rows.Scan(&blocker, &application, &blockerState, &blockerXact, &blockerQueryStart, &blockerWaitType, &blockerWait, &blockerQuery); err != nil {
			return err
		}
		logger.Info("dispatch row1638-diag: round trip blocker", "sample", sample, "blocker", blocker, "application_name", application,
			"state", blockerState, "xact_start", diagClock(blockerXact), "query_start", diagClock(blockerQueryStart),
			"wait_event_type", blockerWaitType, "wait_event", blockerWait, "query", blockerQuery)
	}
	return rows.Err()
}

func diagActivity(ctx context.Context, conn *pgx.Conn, logger *slog.Logger) (int, error) {
	rows, err := conn.Query(ctx, `select pid, coalesce(application_name, ''), coalesce(state, ''), xact_start, query_start,
		coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(coalesce(query, ''), 80)
		from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() order by pid`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var pid int32
		var application, state, waitType, wait, query string
		var xactStart, queryStart *time.Time
		if err := rows.Scan(&pid, &application, &state, &xactStart, &queryStart, &waitType, &wait, &query); err != nil {
			return count, err
		}
		count++
		logger.Info("dispatch row1638-diag: snapshot activity", "pid", pid, "application_name", application, "state", state,
			"xact_start", diagClock(xactStart), "query_start", diagClock(queryStart), "wait_event_type", waitType, "wait_event", wait, "query", query)
	}
	return count, rows.Err()
}

func diagUngrantedLocks(ctx context.Context, conn *pgx.Conn, logger *slog.Logger) (int, error) {
	rows, err := conn.Query(ctx, `select l.pid, l.locktype, l.mode, coalesce(l.relation::int8, 0), coalesce(l.classid::int8, 0),
		coalesce(l.objid::int8, 0), pg_blocking_pids(l.pid)
		from pg_locks l
		where not l.granted and (l.database is null or l.database = (select oid from pg_database where datname = current_database()))
		order by l.pid`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var pid int32
		var lockType, mode string
		var relation, classID, objID int64
		var blockers []int32
		if err := rows.Scan(&pid, &lockType, &mode, &relation, &classID, &objID, &blockers); err != nil {
			return count, err
		}
		count++
		logger.Info("dispatch row1638-diag: snapshot ungranted lock", "pid", pid, "locktype", lockType, "mode", mode,
			"relation", relation, "classid", classID, "objid", objID, "blocked_by", fmt.Sprint(blockers))
	}
	return count, rows.Err()
}

// diagRoomLocks logs each lock, granted or not, on the advisory lock key an append takes for
// room (pg_advisory_lock(hashtext(room)), appendRoomTx).
func diagRoomLocks(ctx context.Context, conn *pgx.Conn, logger *slog.Logger, room string) (int, error) {
	rows, err := conn.Query(ctx, `select l.pid, l.granted, l.mode
		from pg_locks l
		where l.locktype = 'advisory' and l.objsubid = 1
		and ((l.classid::int8 << 32) | l.objid::int8) = hashtext($1)::int8
		and l.database = (select oid from pg_database where datname = current_database())
		order by l.granted desc, l.pid`, room)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var pid int32
		var granted bool
		var mode string
		if err := rows.Scan(&pid, &granted, &mode); err != nil {
			return count, err
		}
		count++
		logger.Info("dispatch row1638-diag: snapshot room lock", "pid", pid, "granted", granted, "mode", mode)
	}
	return count, rows.Err()
}
