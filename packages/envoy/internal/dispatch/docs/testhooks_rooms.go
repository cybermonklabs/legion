package docs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The test hooks let a test of several server processes (cmd/dispatch's multiprocess suite) see
// and steer what one process's rooms do: which rooms it holds, how often a room failed, compacted
// waiting for the document lock or was closed by the service, what another process's
// notifications carried to its rooms, when the settlement resumption armed a document's
// settlement, a room's persistence held back, an agent's open write parked at a named point, and
// a pass of the schema-admission re-check run now.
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
	holds         map[string]time.Time
	pauses        map[livePauseKey]*livePause
	unloadable    string
	fallbackReads int
	// loadHolds is, per document, the hold HoldRoomLoad armed on the next load of its room.
	loadHolds map[string]*loadHold
	// droppingNotices is the documents whose notices this process drops (DropDocumentNotices),
	// and droppedNotices how many of each document's notices it has dropped.
	droppingNotices map[string]bool
	droppedNotices  map[string]int
	// taskProgress is the task progress worker's state (testhooks_task_progress.go).
	taskProgress *taskProgressWorker
}

// loadHold is one armed hold of a room's load: the first load to reach it waits there (held
// closes) until the test releases it (released closes).
type loadHold struct {
	taken    bool
	held     chan struct{}
	released chan struct{}
	release  sync.Once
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
		counters:        make(map[string]*RoomCounters),
		catchUpCauses:   make(map[string]catchUpCause),
		forLoads:        make(map[string]keptForLoad),
		holds:           make(map[string]time.Time),
		pauses:          make(map[livePauseKey]*livePause),
		loadHolds:       make(map[string]*loadHold),
		droppingNotices: make(map[string]bool),
		droppedNotices:  make(map[string]int),
		taskProgress:    newTaskProgressWorker(),
	}
}

// DropDocumentNotices makes this process drop every notice of artifactID it hears while drop is
// set, as a notice lost between processes is: the head of the document's stored history
// (documentHeadChannel), its changed twin (documentChangedChannel), its removal
// (documentRemovedChannel) and a change of its editor rows (documentEditorsChannel). A dropped
// notice reaches neither the room's catch-up or close nor the document's watches (WatchDocument).
// Setting drop false lets the next notices through.
func (s *Service) DropDocumentNotices(artifactID string, drop bool) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if drop {
		h.droppingNotices[artifactID] = true
	} else {
		delete(h.droppingNotices, artifactID)
	}
	return nil
}

// DroppedDocumentNotices is how many notices of artifactID this process has dropped
// (DropDocumentNotices).
func (s *Service) DroppedDocumentNotices(artifactID string) (int, error) {
	h := s.hooks
	if h == nil {
		return 0, ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.droppedNotices[artifactID], nil
}

// dropDocumentNotice reports whether a notice of artifactID is to be dropped
// (DropDocumentNotices), and counts it when it is.
func (h *testHooks) dropDocumentNotice(artifactID string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.droppingNotices[artifactID] {
		return false
	}
	h.droppedNotices[artifactID]++
	return true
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
	return nil
}

// HoldRoomLoad makes the next load of artifactID's room on this process wait in its load hook
// (onLoadDocument), before it reads anything, until release is called. held closes once a load
// waits there: a document socket that started that load has been admitted and registered
// (authorize), and has not joined the room. release may be called more than once, and a test
// that arms a hold releases it before it ends, since a load held past the test holds its
// socket and the service's Shutdown with it.
func (s *Service) HoldRoomLoad(artifactID string) (held <-chan struct{}, release func(), err error) {
	h := s.hooks
	if h == nil {
		return nil, nil, ErrTestHooksOff
	}
	hold := &loadHold{held: make(chan struct{}), released: make(chan struct{})}
	h.mu.Lock()
	h.loadHolds[artifactID] = hold
	h.mu.Unlock()
	return hold.held, func() {
		hold.release.Do(func() {
			h.mu.Lock()
			if h.loadHolds[artifactID] == hold {
				delete(h.loadHolds, artifactID)
			}
			h.mu.Unlock()
			close(hold.released)
		})
	}, nil
}

// UnloadDocumentReadsForTest makes reads of one artifact fail to load and reports how many
// times they entered the stored-markdown fallback.
func (s *Service) UnloadDocumentReadsForTest(artifactID string) (fallbacks func() int, err error) {
	h := s.hooks
	if h == nil {
		return nil, ErrTestHooksOff
	}
	h.mu.Lock()
	h.unloadable, h.fallbackReads = artifactID, 0
	h.mu.Unlock()
	return func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.fallbackReads
	}, nil
}

func (h *testHooks) unloadDocumentRead(artifactID string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unloadable != "" && h.unloadable == artifactID
}

func (h *testHooks) countStoredAskedText(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unloadable == artifactID {
		h.fallbackReads++
	}
}

// RecheckSchemaAdmission runs one pass of RunSchemaAdmission now, on the caller's goroutine, and
// answers how many writable document sockets it closed (recheckSchemaAdmissions). It is the pass
// the ticker makes every live window of the registry, which reports nowhere: without it a test
// that needs a pass to have run waits a whole window and cannot tell that the pass ended. A pass
// the ticker runs meanwhile closes no socket this one closed (schemaAdmissions.revokeUnless). A
// socket this pass closed is still closing when it returns: its close frame and its provider's
// reconnect follow.
func (s *Service) RecheckSchemaAdmission(ctx context.Context) (int, error) {
	if s.hooks == nil {
		return 0, ErrTestHooksOff
	}
	return s.recheckSchemaAdmissions(ctx)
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

// awaitLoadHold holds the calling load of room while HoldRoomLoad armed a hold on it that no
// load has taken yet, until the test releases it.
func (h *testHooks) awaitLoadHold(room string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	hold := h.loadHolds[room]
	if hold == nil || hold.taken {
		h.mu.Unlock()
		return
	}
	hold.taken = true
	h.mu.Unlock()
	close(hold.held)
	<-hold.released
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

// failingHijackWriter is the writer of a document socket's request while a test has set
// Service.failHijackedWrites: the connection its Hijack hands out fails its first write, which
// is the upgrade's 101 answer (processHeaderWriter), so the upgrade fails after the provider has
// taken the connection, as a client that went away mid-handshake makes it fail.
type failingHijackWriter struct {
	http.ResponseWriter
}

func (w *failingHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &failingFirstWriteConn{Conn: conn}, buffered, nil
}

// Unwrap gives http.ResponseController the writer underneath.
func (w *failingHijackWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// failingFirstWriteConn is a hijacked connection whose first write fails and writes nothing.
// failed is set by that write, which the upgrade makes before it hands the connection to any
// other goroutine.
type failingFirstWriteConn struct {
	net.Conn
	failed bool
}

// errHijackedWriteFailed is the failure of a hijacked connection's first write that a test asked
// for (Service.failHijackedWrites).
var errHijackedWriteFailed = errors.New("the test fails the hijacked connection's first write")

func (c *failingFirstWriteConn) Write(p []byte) (int, error) {
	if !c.failed {
		c.failed = true
		return 0, errHijackedWriteFailed
	}
	return c.Conn.Write(p)
}
