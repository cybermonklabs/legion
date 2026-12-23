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

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
	RoomFailures           int64                              `json:"room_failures"`
	LockWaitingCompactions int64                              `json:"lock_waiting_compactions"`
	RoomCloses             int64                              `json:"room_closes"`
	NotifiedHead           int64                              `json:"notified_head"`
	SweptHead              int64                              `json:"swept_head"`
	ListenStands           int64                              `json:"listen_stands"`
	NotifiedIssueCloses    int64                              `json:"notified_issue_closes"`
	RecheckedIssueCloses   int64                              `json:"rechecked_issue_closes"`
	RelayedAwareness       map[uint64]RelayedAwarenessChanges `json:"relayed_awareness"`
	SettlementResumptions  []time.Time                        `json:"settlement_resumptions"`
	AwarenessClients       int                                `json:"awareness_clients"`
	FlushReleasedHolds     int64                              `json:"flush_released_holds"`
}

type RelayedAwarenessChanges struct {
	States   int64 `json:"states"`
	Removals int64 `json:"removals"`
	Expired  int64 `json:"expired"`
}

type awarenessChange int

const (
	relayedState awarenessChange = iota
	relayedRemoval
	ownRemoval
)

type testHooks struct {
	mu            sync.Mutex
	counters      map[string]*RoomCounters
	listenStands  int64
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
	holds map[string]time.Time
	// flushHolds is, per document whose hold another process's flush query ends
	// (HoldRoomPersistenceUntilFlush), the channel that query closes (releaseFlushHold).
	flushHolds map[string]chan struct{}
	pauses     map[livePauseKey]*livePause
	// socketPauses are the armed pauses of document sockets' token steps (testhooks.go).
	socketPauses map[socketPauseKey]*livePause
	// writePauses are the armed pauses of writes of caller content (write_pauses.go).
	writePauses map[writePauseKey]*livePause
	// taskProgress is the task progress worker's state (testhooks_task_progress.go).
	taskProgress *taskProgressWorker
	// answers is, per document, the hold's record of each SyncStatus it decided
	// (testhooks_hold_verdicts.go).
	answers map[string]*answerLog
}

type keptForLoad struct {
	load  weak.Pointer[roomLoad]
	cause catchUpCause
}

type livePauseKey struct {
	artifactID string
	point      LiveWritePausePoint
}

type livePause struct {
	taken    bool
	parked   chan struct{}
	released chan struct{}
}

// armPause arms a pause in pauses under key, or answers armed where one is armed there already.
func armPause[K comparable](h *testHooks, pauses map[K]*livePause, key K, armed error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if pauses[key] != nil {
		return armed
	}
	pauses[key] = &livePause{parked: make(chan struct{}), released: make(chan struct{})}
	return nil
}

// awaitPause waits until a caller has parked at the pause armed in pauses under key, or ctx ends.
// It answers notArmed where no pause is armed there.
func awaitPause[K comparable](ctx context.Context, h *testHooks, pauses map[K]*livePause, key K, notArmed error) error {
	h.mu.Lock()
	pause := pauses[key]
	h.mu.Unlock()
	if pause == nil {
		return notArmed
	}
	select {
	case <-pause.parked:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releasePause disarms the pause armed in pauses under key and lets the caller parked there, if
// one is, go on, and reports whether one had parked. It answers notArmed where no pause is armed
// there.
func releasePause[K comparable](h *testHooks, pauses map[K]*livePause, key K, notArmed error) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pause := pauses[key]
	if pause == nil {
		return false, notArmed
	}
	delete(pauses, key)
	close(pause.released)
	return pause.taken, nil
}

// takePause takes the pause armed in pauses under key for the caller, when one is armed there and
// no caller has taken it yet, and answers it; nil where there is none to take.
func takePause[K comparable](h *testHooks, pauses map[K]*livePause, key K) *livePause {
	h.mu.Lock()
	defer h.mu.Unlock()
	pause := pauses[key]
	if pause == nil || pause.taken {
		return nil
	}
	pause.taken = true
	return pause
}

// hold parks the caller that took p (takePause) until the test releases it or ctx ends.
func (p *livePause) hold(ctx context.Context) {
	close(p.parked)
	select {
	case <-p.released:
	case <-ctx.Done():
	}
}

func newTestHooks() *testHooks {
	return &testHooks{
		counters:      make(map[string]*RoomCounters),
		catchUpCauses: make(map[string]catchUpCause),
		forLoads:      make(map[string]keptForLoad),
		holds:         make(map[string]time.Time),
		flushHolds:    make(map[string]chan struct{}),
		pauses:        make(map[livePauseKey]*livePause),
		socketPauses:  make(map[socketPauseKey]*livePause),
		writePauses:   make(map[writePauseKey]*livePause),
		taskProgress:  newTaskProgressWorker(),
		answers:       make(map[string]*answerLog),
	}
}

// ResidentRooms lists the documents this process holds a room of now, sorted.
func (s *Service) ResidentRooms() []string {
	rooms := s.srv.Rooms()
	slices.Sort(rooms)
	return rooms
}

// ConnectedActors is each distinct actor this process's room of artifactID registered a connection
// as (connectedActors), in actor-key order: the actor authorize registered for each document
// socket (SocketCaller.Actor), as the room's readers of its connections read it. None where the
// process holds no state of the room.
func (s *Service) ConnectedActors(artifactID string) []model.Actor {
	return s.connectedActors(artifactID)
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
// applies each such update meanwhile, and sends it to no socket before its store (send_hold.go).
func (s *Service) HoldRoomPersistence(artifactID string, duration time.Duration) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds[artifactID] = time.Now().Add(duration)
	delete(h.flushHolds, artifactID)
	return nil
}

// HoldRoomPersistenceUntilFlush is HoldRoomPersistence whose hold also ends as a flush query for
// artifactID from another process reaches this process, once that query has read the room's
// not-yet-stored updates for its answer (releaseFlushHold): a test that needs an update still
// unstored when the other process asks for it holds it until that ask, not for a span it guesses.
// duration bounds the hold where no such query comes.
func (s *Service) HoldRoomPersistenceUntilFlush(artifactID string, duration time.Duration) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds[artifactID] = time.Now().Add(duration)
	h.flushHolds[artifactID] = make(chan struct{})
	return nil
}

func (h *testHooks) releaseFlushHold(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	flushed := h.flushHolds[artifactID]
	if flushed == nil {
		return
	}
	if time.Now().Before(h.holds[artifactID]) {
		h.countersLocked(artifactID).FlushReleasedHolds++
	}
	delete(h.flushHolds, artifactID)
	delete(h.holds, artifactID)
	close(flushed)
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
	return armPause(h, h.pauses, livePauseKey{artifactID: artifactID, point: point}, ErrLiveWritePauseArmed)
}

// AwaitLiveWriteParked waits until a write has parked at the pause armed for artifactID and
// point, or ctx ends.
func (s *Service) AwaitLiveWriteParked(ctx context.Context, artifactID string, point LiveWritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	return awaitPause(ctx, h, h.pauses, livePauseKey{artifactID: artifactID, point: point}, ErrLiveWritePauseNotArmed)
}

// ReleaseLiveWritePause disarms the pause armed for artifactID and point and lets the write
// parked there, if one is, go on. It reports whether a write had parked.
func (s *Service) ReleaseLiveWritePause(artifactID string, point LiveWritePausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	return releasePause(h, h.pauses, livePauseKey{artifactID: artifactID, point: point}, ErrLiveWritePauseNotArmed)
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

func (h *testHooks) awaitPersistenceHold(ctx context.Context, artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	until := h.holds[artifactID]
	flushed := h.flushHolds[artifactID]
	h.mu.Unlock()
	wait := time.Until(until)
	if wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-flushed:
	case <-ctx.Done():
	}
}

func (h *testHooks) parkLiveWrite(logger *slog.Logger, artifactID string, point LiveWritePausePoint) {
	if h == nil {
		return
	}
	pause := takePause(h, h.pauses, livePauseKey{artifactID: artifactID, point: point})
	if pause == nil {
		return
	}
	logTo(logger).Info("dispatch: test hook parked a live document write", "room", artifactID, "point", string(point))
	pause.hold(context.Background())
	logTo(logger).Info("dispatch: test hook released a live document write", "room", artifactID, "point", string(point))
}
