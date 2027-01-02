//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	ErrTestHooksOff           = errors.New("document test hooks are off")
	ErrLiveWritePausePoint    = errors.New("unknown live write pause point")
	ErrLiveWritePauseArmed    = errors.New("a live write pause is already armed for this document and point")
	ErrLiveWritePauseNotArmed = errors.New("no live write pause is armed for this document and point")
	ErrCommitAnswerLost       = errors.New("a test hook lost the answer of this commit, which landed")
)

type LiveWritePausePoint string

const (
	PauseAfterFirstAppend LiveWritePausePoint = "after-first-append"
	PauseAfterCommit      LiveWritePausePoint = "after-commit"
	PauseBeforeLock       LiveWritePausePoint = "before-lock"
)

const (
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
}

type RelayedAwarenessChanges struct {
	States   int64 `json:"states"`
	Removals int64 `json:"removals"`
	Expired  int64 `json:"expired"`
}

type testHooks struct {
	roomLimitHeld int64

	mu               sync.Mutex
	counters         map[string]*RoomCounters
	listenStands     int64
	catchUpCauses    map[string]catchUpCause
	forLoads         map[string]keptForLoad
	holds            map[string]persistenceHold
	recoveryHolds    map[string]func()
	pauses           map[livePauseKey]*livePause
	lostAnswers      map[string]bool
	socketPauses     map[socketPauseKey]*livePause
	writePauses      map[writePauseKey]*livePause
	compactionPauses map[compactionPauseKey]*livePause
	taskProgress     *taskProgressWorker
	answers          map[string]*answerLog
}

type persistenceHold struct {
	until    time.Time
	released chan struct{}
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

func armPause[K comparable](h *testHooks, pauses map[K]*livePause, key K, armed error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if pauses[key] != nil {
		return armed
	}
	pauses[key] = &livePause{parked: make(chan struct{}), released: make(chan struct{})}
	return nil
}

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

func (p *livePause) hold(ctx context.Context) {
	close(p.parked)
	select {
	case <-p.released:
	case <-ctx.Done():
	}
}

func newTestHooks() *testHooks {
	return &testHooks{
		counters:         make(map[string]*RoomCounters),
		catchUpCauses:    make(map[string]catchUpCause),
		forLoads:         make(map[string]keptForLoad),
		holds:            make(map[string]persistenceHold),
		recoveryHolds:    make(map[string]func()),
		pauses:           make(map[livePauseKey]*livePause),
		lostAnswers:      make(map[string]bool),
		socketPauses:     make(map[socketPauseKey]*livePause),
		writePauses:      make(map[writePauseKey]*livePause),
		compactionPauses: make(map[compactionPauseKey]*livePause),
		taskProgress:     newTaskProgressWorker(),
		answers:          make(map[string]*answerLog),
	}
}

// HoldFailedEviction has the next failed room of artifactID wait for hold before it is evicted, so
// that it comes back only then. A nil hold disarms it.
func (s *Service) HoldFailedEviction(artifactID string, hold func()) error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	if hold == nil {
		delete(s.hooks.recoveryHolds, artifactID)
		return nil
	}
	s.hooks.recoveryHolds[artifactID] = hold
	return nil
}

func (h *testHooks) awaitEvictionHold(room string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	hold := h.recoveryHolds[room]
	delete(h.recoveryHolds, room)
	h.mu.Unlock()
	if hold != nil {
		hold()
	}
}

func (s *Service) ResidentRooms() []string {
	rooms := s.srv.Rooms()
	slices.Sort(rooms)
	return rooms
}

// HoldRoomLimit takes the whole limit on this process's open documents while full is set, as
// documents in use would, and gives it back when it is not.
func (s *Service) HoldRoomLimit(full bool) error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	var held int64
	if full {
		held = s.roomSlots.limit
	}
	s.roomSlots.chargeLocked(&s.hooks.roomLimitHeld, held)
	s.closeOverLimitLocked()
	return nil
}

// CloseUnusedAfter runs one pass of the closer of unused documents as of step from now. To that pass
// every unused document looks as old as step, one used a moment ago too.
func (s *Service) CloseUnusedAfter(step time.Duration) error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	s.closeIdleRooms(s.roomIdleClock.Now().Add(step))
	return nil
}

// CloseUnusedAfterHooksOff is CloseUnusedAfter for a test process whose test hooks are off, as the
// memory tests run their servers so that no hook's state is in the heap they read: one pass of the
// closer of unused documents, as of step from now.
func (s *Service) CloseUnusedAfterHooksOff(step time.Duration) {
	s.closeIdleRooms(s.roomIdleClock.Now().Add(step))
}

func (s *Service) ConnectedActors(artifactID string) []model.Actor {
	return s.connectedActors(artifactID)
}

func (s *Service) AskBlockAttributes(ctx context.Context, artifactID string) (map[string]pmdoc.BlockValues, error) {
	if s.hooks == nil {
		return nil, ErrTestHooksOff
	}
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	blocks := map[string]pmdoc.BlockValues{}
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

func (s *Service) HoldRoomPersistence(artifactID string, duration time.Duration) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	hold := h.holds[artifactID]
	if hold.released == nil {
		hold.released = make(chan struct{})
	}
	hold.until = time.Now().Add(duration)
	h.holds[artifactID] = hold
	return nil
}

func (s *Service) ReleaseRoomPersistenceHold(artifactID string) error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	s.hooks.releasePersistenceHold(artifactID)
	return nil
}

func (h *testHooks) releasePersistenceHold(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	hold, held := h.holds[artifactID]
	if !held {
		return
	}
	delete(h.holds, artifactID)
	close(hold.released)
}

func (s *Service) ArmLiveWritePause(artifactID string, point LiveWritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if point != PauseAfterFirstAppend && point != PauseAfterCommit && point != PauseBeforeLock {
		return ErrLiveWritePausePoint
	}
	return armPause(h, h.pauses, livePauseKey{artifactID: artifactID, point: point}, ErrLiveWritePauseArmed)
}

func (s *Service) AwaitLiveWriteParked(ctx context.Context, artifactID string, point LiveWritePausePoint) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	return awaitPause(ctx, h, h.pauses, livePauseKey{artifactID: artifactID, point: point}, ErrLiveWritePauseNotArmed)
}

func (s *Service) ReleaseLiveWritePause(artifactID string, point LiveWritePausePoint) (bool, error) {
	h := s.hooks
	if h == nil {
		return false, ErrTestHooksOff
	}
	return releasePause(h, h.pauses, livePauseKey{artifactID: artifactID, point: point}, ErrLiveWritePauseNotArmed)
}

// HoldWriterForTest keeps artifactID's writer busy until release, as a write does that has not its
// document's turn (store.Pool.BeginInTurn).
func (s *Service) HoldWriterForTest(artifactID string) (release func(), err error) {
	state := s.lockState(artifactID)
	defer s.unlockState(artifactID, state)
	if state.liveWriter != nil {
		return nil, fmt.Errorf("document %s has a writer already", artifactID)
	}
	write := &liveWrite{artifactID: artifactID, state: state, published: make(chan struct{}), done: make(chan struct{})}
	state.liveWriter = write
	return sync.OnceFunc(func() { s.finishLiveWrite(write) }), nil
}

// LoseNextCommitAnswer lets the next commit of a write to artifactID land, and gives the write
// ErrCommitAnswerLost, as a connection that breaks between the two does.
func (s *Service) LoseNextCommitAnswer(artifactID string) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lostAnswers[artifactID] = true
	return nil
}

func (h *testHooks) loseAnswer(rooms []string, commit func(context.Context) error) func(context.Context) error {
	if h == nil {
		return commit
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, room := range rooms {
		if h.lostAnswers[room] {
			delete(h.lostAnswers, room)
			return func(ctx context.Context) error {
				if err := commit(ctx); err != nil {
					return err
				}
				return ErrCommitAnswerLost
			}
		}
	}
	return commit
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
	hold := h.holds[artifactID]
	h.mu.Unlock()
	wait := time.Until(hold.until)
	if wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-hold.released:
	case <-ctx.Done():
	}
}

func (h *testHooks) parkBeforeLock(logger *slog.Logger, artifactID string) {
	h.parkLiveWrite(logger, artifactID, PauseBeforeLock)
}

func (h *testHooks) parkAfterFirstAppend(logger *slog.Logger, artifactID string) {
	h.parkLiveWrite(logger, artifactID, PauseAfterFirstAppend)
}

func (h *testHooks) parkAfterCommit(logger *slog.Logger, artifactID string) {
	h.parkLiveWrite(logger, artifactID, PauseAfterCommit)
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

type resolutionWaits struct{ waiting atomic.Int64 }

func (w *resolutionWaits) begin() { w.waiting.Add(1) }

func (w *resolutionWaits) end() { w.waiting.Add(-1) }

func (cursor *roomCursor) resolutionWaiters() int {
	if cursor == nil {
		return 0
	}
	return int(cursor.resolutionWaits.waiting.Load())
}

type frameCount struct {
	frames          int
	framesBeforeEnd int
}

func (c *frameCount) admit() { c.frames++ }

func (c *frameCount) keepAtEnd() { c.framesBeforeEnd = c.frames }

func (e *socketEnd) framesWrittenBeforeEnd() (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.framesBeforeEnd, e.ended
}
