package docs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/poolguard"
)

var (
	ErrIssueClosed        = errors.New("issue is closed")
	ErrServiceUnavailable = errors.New("document service unavailable")
	// ErrEarlierPageRefused refuses a write of text from an earlier page (webcaps.EarlierPage) to a
	// document whose count of deletes is above 0: the page's code cannot see a delete, so its text
	// can predate one. Nothing is written, and the page keeps what it sent. The page reads
	// EarlierPageRefusedMessage.
	ErrEarlierPageRefused = errors.New("an earlier page's text was refused: the document has been deleted since")
	// ErrDocumentDeletedSinceRead refuses a write of caller content made at a count of deletes
	// other than the document's, from any caller but an earlier page (ErrEarlierPageRefused): the
	// document has been deleted since the caller read the text it wrote against, and maybe
	// restored, so the write can carry what the delete took away. Nothing is written, and the
	// caller keeps what it sent. The caller reads DocumentDeletedSinceReadMessage.
	ErrDocumentDeletedSinceRead = errors.New("the write was refused: the document has been deleted since its text was read")
	errRoomReloading            = fmt.Errorf("%w: the document's room is reloading", ErrServiceUnavailable)
)

// EarlierPageRefusedMessage is what an earlier page reads, beside EARLIER_PAGE_REFUSED, when its
// write of text, or its document socket, is refused for a document deleted since
// (ErrEarlierPageRefused).
const EarlierPageRefusedMessage = "This page was built before a document could be deleted and restored, and this document has been deleted since: nothing was written. Reload the page; what you typed stays in this browser."

// DocumentDeletedSinceReadMessage is what a caller reads, beside DOCUMENT_DELETED_SINCE_READ, when
// its write is refused for a document deleted since it read the text (ErrDocumentDeletedSinceRead).
const DocumentDeletedSinceReadMessage = "This document has been deleted since the text this change was made on was read, and may have been restored: nothing was written. Read the document again and make the change on what it holds now."

const maxSettleFailures = 3

const (
	maxLiveRooms       = 1_000
	maxRoomConnections = 1_000
	roomIdleTimeout    = time.Minute
)

const DefaultSettle = 2 * time.Second

type Deps struct {
	Store                         *store.Store
	Persistence                   VersionedStore
	Events                        *events.Broker
	Identity                      identity.Identity
	Origins                       text.Origins
	Settle                        time.Duration
	MarkWait                      time.Duration
	UnrecordedMarkTTL             time.Duration
	MaxLiveRooms                  int
	MaxDocConnections             int
	DeferBlockIndexBlocks         int
	DocumentDeleteFile            string
	TestHooks                     TestHooks
	Rooms                         roombus.Transport
	RoomFaults                    roombus.FaultSettings
	SafeDeleteHooks               *safedeletehooks.Switches
	EditNoticeQuiet               time.Duration
	ShutdownDrainDeadline         clock.Deadline
	ShutdownLeavesOwedSettlements bool
	PeerWriteDeadline             clock.Deadline
	CloseFrameDeadline            clock.Deadline
	StoreDeliveryLimit            time.Duration
	PeerWriteQueueBytes           int64
	RoomQueryDeadline             clock.Deadline
	Clock                         clock.Clock
	BuildCommit                   string
	RoomIdleTimeout               time.Duration
	CloseMargin                   time.Duration
	IssueSettleBudget             time.Duration
	Logger                        *slog.Logger
	Metrics                       *metrics.Registry
	SettlementResumePeriod        time.Duration
	// kept for one release: decisions-step
	NoCompactionQueue bool
}

type VersionedStore interface {
	persistence.VersionedPersistence
	AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error)
	AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (first persistence.Version, err error)
	AppendParkedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error)
	AppendGuardedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, [][2]uint64, error)
	AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *RoomFlush, updates []BrowserUpdate) (first persistence.Version, stored int, err error)
	AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error)
	RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error)
	Head(ctx context.Context, room string) (persistence.Version, error)
	DocumentStamp(ctx context.Context, room string) (DocumentStamp, error)
	DocumentStamps(ctx context.Context, rooms []string) ([]DocumentStamp, error)
	LoadDocument(ctx context.Context, room string) (LoadedDocument, error)
	LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error)
	LoadRoom(ctx context.Context, room string) (StoredLoad, error)
	historyHead(ctx context.Context, room string) (historyHead, error)
	compactRoom(ctx context.Context, room string, rule compactRule, wait bool) (compactResult, error)
	pgVersioned() *PgVersioned
}

// Service reads and writes the documents, and holds the rooms of those that are open.
//
// The readers of an open document's rendering share one build, by a flight of its own and not by
// singleflight: a reader finds that no build runs and takes its snapshot in one view of the document,
// and builds from it after that view. singleflight's Do would hold the view for the whole build, and
// its DoChan would take the snapshot in a later view.
type Service struct {
	settleSeams
	issueSeams
	srv                         *roomServer
	store                       *store.Store
	persistence                 VersionedStore
	events                      *events.Broker
	identity                    identity.Identity
	origins                     text.Origins
	formGate                    atomic.Pointer[FormGate]
	settle                      time.Duration
	resumePeriod                time.Duration
	markWait                    time.Duration
	writerWait                  time.Duration
	writerGrace                 time.Duration
	unrecordedMarkTTL           time.Duration
	editNoticeQuiet             time.Duration
	shutdownDrain               clock.Deadline
	issueSettleBudget           time.Duration
	leaveOwedOnStop             bool
	clock                       clock.Clock
	excerptClock                clock.Clock
	buildCommit                 string
	markingRule                 int
	blockIndexBound             int
	formsDutyIdle               time.Duration
	horizonOnce                 sync.Once
	eventHorizon                *events.Horizon
	objectPassFinished          atomic.Int64
	maxPendingItems             int
	roomItemLimit               int
	afterEditNoticeIDs          func(ids []string)
	afterEditNoticeRead         func(artifactID string)
	rooms                       sync.Map
	shutdownRooms               sync.Map
	nextConnection              atomic.Uint64
	stopping                    atomic.Bool
	evictionRetriesDone         chan struct{}
	quiesce                     quiesceState
	afterSettleWarm             func(room string)
	beforeAwarenessWatch        func(room string, aw *awareness.Awareness)
	beforeAwarenessRecord       func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAwarenessAnswerRecord func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAwarenessResolve      func(room string, batch map[uint64]awarenessEntry)
	afterReadWarm               func(room string)
	afterMarkMiss               func(room string)
	afterCaptureAuthorsTake     func(room string)
	afterForkAuthorsTake        func(room string)
	beforeCaptureMeasure        func(room string)
	afterCaptureFork            func(room string)
	afterForkRead               func(room string)
	afterAnchorRefresh          func(artifactID string, refreshed int)
	checkRendering              func(at string, write *liveWrite)
	beforePublish               func(write *liveWrite)
	afterSettleAuthorsTake      func(room string)
	afterSettleRead             func(room string)
	afterSettleTreeRead         func(room string, read *pmdoc.Node)
	beforeSettleVersionRender   func(room string, read *pmdoc.Node, reused bool)
	afterSettleReconcile        func(room string)
	afterSettleItemsCounted     func()
	afterSettleVersionRead      func(room string)
	afterBlockIndexWrite        func(artifactID string) error
	afterExcerptRead            func(artifactID string)
	afterExcerptLock            func(artifactID string)
	beforeIndexCheck            func(owner string)
	afterLiveChange             func()
	afterAskedRead              func(artifactID string)
	taskProgressTest            *taskProgressTest
	beforeSettleCommit          func(room string)
	afterSettleStamp            func(room string)
	afterSettleCommitFailed     func(room string)
	beforeObserveUpdate         func(room string)
	afterCreditUpdate           func(room string)
	afterLiveCommit             func(room string)
	beforeFlushMeasure          func(room string)
	afterBackfillRead           func(room string)
	afterPublishRefused         func(room string)
	afterStateLookup            func(room string)
	beforeCloseBehindHeadLock   func(room string)
	afterRoomCloseReserved      func(room string)
	beforeRoomClosePin          func(room string)
	afterRoomClosePinned        func(room string)
	afterRoomClosed             func(room string)
	beforeFailedEviction        func(room string)
	excerptWaiting              func(at time.Time, ok bool)
	awaitingCloseFrames         func(room string)
	beforeRefusedAppendClose    func(room string)
	beforeParkedAppend          func(room string)
	awaitingParkedAppends       func()
	whileComputing              func()
	settlementWoke              func(room string)
	admissionRendered           func(room string)
	afterSocketIssueRead        func(room string)
	afterLoadDeletesRead        func(room string)
	afterLoadRendered           func(room string)
	afterLoadDeletesVerified    func(room string)
	afterSocketAdmitted         func(room string)
	afterSocketPreload          func(room string, loaded *persistence.LoadResult)
	beforeUnloadEndsLoad        func(room string)
	retireEntered               func(room string)
	afterRetireReserved         func(room string)
	afterRetireLeft             func(room string)
	awaitingRetirement          func(room string)
	bootstrapping               func(room string, state []byte)
	inServiceTransaction        func(txn *crdt.Transaction)
	markTimer                   func(time.Duration) (<-chan time.Time, func() bool)
	now                         func() time.Time
	settles                     duty.Work
	evictions                   duty.Work
	parkedAppends               duty.Work
	refusals                    duty.Work
	pageApplies                 sync.Map
	pageCheckJudged             func(crdt.InsertedItem)
	afterGuardedRefusal         func(room string, won []crdt.ID, err error)
	gateMu                      sync.Mutex
	nextSettleTimer             atomic.Uint64
	roomGenerations             atomic.Uint64
	timerMu                     sync.Mutex
	timers                      map[uint64]clock.Timer
	suppressMu                  sync.Mutex
	suppressed                  map[string][]*suppressSlot
	serviceOrigins              sync.Map
	editGates                   sync.Map
	rebuilding                  sync.Map
	preloads                    sync.Map
	schemaAdmissions            schemaAdmissions
	schemaRechecks              schemaRecheckCounts
	renderings                  sync.Map
	renderPaths                 renderPathCounts
	commitHooks                 commitHooks
	forkTrees                   forkTreeCounts
	instances                   sync.Map
	roomLoads                   sync.Map
	reads                       *documentReads
	roomCap                     int
	connectionCap               int
	roomSlots                   roomSlots
	residentRooms               atomic.Int64
	connections                 atomic.Int64
	documentSockets             sync.Map
	schemaSwitches              atomic.Uint64
	residentBytes               atomic.Int64
	metered                     roomMetrics
	appendFigures               roomAppendFigures
	holdTimings                 holdTimings
	settlementWakeups           atomic.Uint64
	warmingAppends              atomic.Bool
	hooks                       *testHooks
	safeDeleteHooks             *safedeletehooks.Switches
	documentDeleteFile          string
	storeDelivery               time.Duration
	compactions                 *compactionQueue
	processID                   string
	roomSyncSender              *roomSyncSender
	catchUps                    *roomCatchUps
	awarenessRelay              *awarenessRelay
	roomQueries                 *roomQueries
	roomBus                     *roombus.Bus
	roomFaults                  *roombus.Faults
	roomReread                  *roomReread
	roomOwners                  *roomowner.Owners
	roomQuestionHistory         roomQuestionHistory
	hostname                    string
	logger                      *slog.Logger
	beforePeerApply             func(room string)
	readsBehind                 chan struct{}
	beforeRowsBehindRead        func(room string)
	beforeRowsBehindDecode      func(room string)

	afterConditionalEditAdmission func(artifactID string)
}

func (s *Service) log() *slog.Logger {
	if s == nil {
		return logTo(nil)
	}
	return logTo(s.logger)
}

func logTo(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

type artifactOwner struct {
	IssueKey *string
	Project  string
	Slug     string
	Name     string
	Retired  bool
	Primary  bool
	Removed  bool
	lock     store.OwnerLock
}

func lockArtifactOwner(ctx context.Context, tx pgx.Tx, artifactID string) (artifactOwner, bool, error) {
	ledger := queueFor(ctx, tx)
	if held, locked := ledger.heldOwner(artifactID); locked {
		return held.owner, held.open, nil
	}
	owner, registered := ledger.registeredOwner(artifactID)
	if !registered {
		if err := tx.QueryRow(ctx, `
			select issue_key, coalesce(project_key, ''), slug, name, is_primary
			from artifacts where id = $1
		`, artifactID).Scan(&owner.IssueKey, &owner.Project, &owner.Slug, &owner.Name, &owner.Primary); err != nil {
			return artifactOwner{}, false, fmt.Errorf("load document owner: %w", err)
		}
	}
	open := true
	var err error
	if owner.IssueKey == nil {
		if owner.lock, err = store.HoldOwnerAndRead(ctx, tx, store.ArtifactOwner(artifactID), `
			select exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null),
				exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
			from artifacts a where a.id = $1 and a.issue_key is null
		`, []any{artifactID}, &owner.Removed, &owner.Retired); err != nil {
			return artifactOwner{}, false, fmt.Errorf("lock and read document artifact: %w", err)
		}
	} else if owner.lock, err = store.HoldOwnerAndRead(ctx, tx, store.IssueOwner(*owner.IssueKey), `
		select closed_at is null,
			not exists (select 1 from artifacts a where a.id = $2
				and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)),
			exists (select 1 from artifact_retirements r where r.artifact_id = $2)
		from issues where key = $1
	`, []any{*owner.IssueKey, artifactID}, &open, &owner.Removed, &owner.Retired); err != nil {
		return artifactOwner{}, false, fmt.Errorf("lock and read document issue: %w", err)
	}
	ledger.holdOwner(artifactID, owner, open)
	return owner, open, nil
}

type suppressSlot struct {
	ready     chan struct{}
	update    []byte
	canceled  bool
	discarded bool
	consumed  bool
	committed []byte
	instance  *roomInstance
}

type identityClosureOrigin struct{ slot *suppressSlot }

func (s *Service) recordSuppressedCommit(slot *suppressSlot, update []byte) {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	slot.committed = append([]byte(nil), update...)
}

func (s *Service) prepareSuppressedPersistence(room string) *suppressSlot {
	slot := &suppressSlot{ready: make(chan struct{})}
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	if s.suppressed == nil {
		s.suppressed = make(map[string][]*suppressSlot)
	}
	s.suppressed[room] = append(s.suppressed[room], slot)
	return slot
}

func (s *Service) applyCaptured(ctx context.Context, room string, origin any, mutate func(*crdt.Doc) error) ([][]byte, error) {
	var updates [][]byte
	var mutationErr error
	err := s.whileRoomLoads(ctx, room, func() error {
		return s.srv.Apply(ctx, room, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
			unsubscribe := doc.OnUpdate(func(update []byte, updateOrigin any) {
				if updateOrigin == origin {
					updates = append(updates, append([]byte(nil), update...))
				}
			})
			defer unsubscribe()
			mutationErr = mutate(doc)
		})
	})
	if mutationErr != nil {
		return updates, mutationErr
	}
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return nil, err
	}
	return updates, nil
}

var errRoomReplaced = errors.New("document room was replaced")

func (s *Service) applySuppressed(ctx context.Context, room string, want *crdt.Doc, mutate func(doc *crdt.Doc, origin any) error) (*suppressSlot, []byte, error) {
	return s.applyHeld(ctx, room, want, func(doc *crdt.Doc, origin any) error {
		release, open := s.srv.holdOpen(room, doc)
		if !open {
			return errRoomReplaced
		}
		defer release()
		return mutate(doc, origin)
	})
}

func (s *Service) applyHeld(ctx context.Context, room string, want *crdt.Doc, mutate func(doc *crdt.Doc, origin any) error) (*suppressSlot, []byte, error) {
	if want != nil && s.srv.GetDoc(room) != want {
		return nil, nil, errRoomReplaced
	}
	slot := s.prepareSuppressedPersistence(room)
	origin := &identityClosureOrigin{slot: slot}
	updates, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		if want != nil && doc != want {
			return errRoomReplaced
		}
		return mutate(doc, origin)
	})
	if len(updates) == 0 {
		s.cancelSuppressedPersistence(room, slot)
		return nil, nil, err
	}
	if err == nil && len(updates) > 1 {
		err = fmt.Errorf("a repair wrote %d updates, want one", len(updates))
	}
	return slot, updates[0], err
}

func (s *Service) finishSuppressedPersistence(slot *suppressSlot, update []byte) {
	s.suppressMu.Lock()
	if slot.canceled || slot.update != nil {
		s.suppressMu.Unlock()
		return
	}
	slot.update = append([]byte(nil), update...)
	close(slot.ready)
	took := slot.instance
	s.suppressMu.Unlock()
	if took != nil {
		took.unlistRepair(slot)
	}
}

func (s *Service) discardSuppressedPersistence(room string, slots ...*suppressSlot) {
	for _, slot := range slots {
		s.discardSuppressedSlot(room, slot)
	}
}

func (s *Service) discardSuppressedSlot(room string, slot *suppressSlot) {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	if slot == nil || slot.consumed || slot.canceled {
		return
	}
	for _, candidate := range s.suppressed[room] {
		if candidate == slot {
			slot.canceled = true
			slot.discarded = true
			close(slot.ready)
			return
		}
	}
}

func (s *Service) consumeSuppressedPersistence(room string, update []byte) (taken, discarded bool) {
	for {
		s.suppressMu.Lock()
		slots := s.suppressed[room]
		if len(slots) == 0 {
			s.suppressMu.Unlock()
			return false, false
		}
		slot := slots[0]
		for _, candidate := range slots {
			if bytes.Equal(candidate.committed, update) || bytes.Equal(candidate.update, update) {
				slot = candidate
				break
			}
		}
		ready := slot.ready
		s.suppressMu.Unlock()

		<-ready

		s.suppressMu.Lock()
		at := -1
		for index, queued := range s.suppressed[room] {
			if queued == slot {
				at = index
				break
			}
		}
		if at < 0 {
			s.suppressMu.Unlock()
			continue
		}
		if slot.canceled {
			if !bytes.Equal(slot.committed, update) {
				s.suppressMu.Unlock()
				return false, false
			}
			s.consumeSlotLocked(room, at)
			discarded = slot.discarded
			s.suppressMu.Unlock()
			return discarded, discarded
		}
		if !bytes.Equal(slot.update, update) {
			s.suppressMu.Unlock()
			return false, false
		}
		s.consumeSlotLocked(room, at)
		s.suppressMu.Unlock()
		return true, false
	}
}

func (s *Service) consumeSlotLocked(room string, at int) {
	slots := s.suppressed[room]
	slots[at].consumed = true
	switch {
	case len(slots) == 1:
		delete(s.suppressed, room)
	case at == 0:
		s.suppressed[room] = slots[1:]
	default:
		copy(slots[at:], slots[at+1:])
		slots[len(slots)-1] = nil
		s.suppressed[room] = slots[:len(slots)-1]
	}
}

func (s *Service) cancelSuppressedPersistence(room string, slot *suppressSlot) {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	if slot == nil || slot.consumed {
		return
	}
	slots := s.suppressed[room]
	for index, candidate := range slots {
		if candidate == slot {
			slots = append(slots[:index], slots[index+1:]...)
			break
		}
	}
	if len(slots) == 0 {
		delete(s.suppressed, room)
	} else {
		s.suppressed[room] = slots
	}
	if !slot.canceled && slot.update == nil {
		slot.canceled = true
		close(slot.ready)
	}
}

func (s *Service) purgeSuppressedPersistence(room string) {
	s.suppressMu.Lock()
	defer s.suppressMu.Unlock()
	for _, slot := range s.suppressed[room] {
		if !slot.canceled && slot.update == nil {
			slot.canceled = true
			close(slot.ready)
		}
	}
	delete(s.suppressed, room)
}

var newServiceHook func(*Service)

var shutdownStartedHook func(*Service)

var shutdownServiceHook func(*Service)

func New(deps Deps) *Service {
	settle := deps.Settle
	if settle <= 0 {
		settle = DefaultSettle
	}
	markWait := deps.MarkWait
	if markWait <= 0 {
		markWait = time.Second
	}
	unrecordedMarkTTL := deps.UnrecordedMarkTTL
	if unrecordedMarkTTL <= 0 {
		unrecordedMarkTTL = time.Minute
	}
	editNoticeQuiet := deps.EditNoticeQuiet
	if editNoticeQuiet <= 0 {
		editNoticeQuiet = defaultEditNoticeQuiet
	}
	serviceClock := deps.Clock
	if serviceClock == nil {
		serviceClock = clock.Real()
	}
	if deps.Events == nil {
		deps.Events = events.NewBroker()
	}
	roomCap := deps.MaxLiveRooms
	if roomCap <= 0 {
		roomCap = maxLiveRooms
	}
	connectionCap := deps.MaxDocConnections
	if connectionCap <= 0 {
		connectionCap = maxRoomConnections
	}
	blockIndexBound := deps.DeferBlockIndexBlocks
	if blockIndexBound <= 0 {
		blockIndexBound = deferBlockIndexBlocks
	}
	readsBehind := int32(store.DocumentChecksPoolSize)
	if deps.Store != nil {
		readsBehind = deps.Store.Pool.Sizes().DocumentChecks
	}
	readBudget := readBudgetFor(debug.SetMemoryLimit(-1))
	processID := uuid.NewString()
	persist := deps.Persistence
	if persist == nil {
		pg := NewPgVersioned(deps.Store)
		pg.processID = processID
		pg.closeMargin = cmp.Or(deps.CloseMargin, closeMargin)
		pg.logger = deps.Logger
		persist = pg
	}
	service := &Service{
		store:               deps.Store,
		persistence:         persist,
		processID:           processID,
		events:              deps.Events,
		identity:            deps.Identity,
		origins:             deps.Origins,
		settle:              settle,
		resumePeriod:        deps.SettlementResumePeriod,
		markWait:            markWait,
		writerWait:          coldReadTimeout + publishedLossTimeout,
		writerGrace:         store.IdleTransactionTimeout / 3,
		now:                 time.Now,
		markTimer:           markTimerOn(deps.Clock),
		timers:              make(map[uint64]clock.Timer),
		unrecordedMarkTTL:   unrecordedMarkTTL,
		editNoticeQuiet:     editNoticeQuiet,
		clock:               serviceClock,
		excerptClock:        deps.Clock,
		shutdownDrain:       deps.ShutdownDrainDeadline,
		issueSettleBudget:   cmp.Or(deps.IssueSettleBudget, issueSettleBudget),
		leaveOwedOnStop:     deps.ShutdownLeavesOwedSettlements,
		buildCommit:         deps.BuildCommit,
		markingRule:         refs.BlockIndexMarkingRule,
		blockIndexBound:     blockIndexBound,
		reads:               newDocumentReads(readBudget),
		readsBehind:         make(chan struct{}, readsBehind),
		roomCap:             roomCap,
		connectionCap:       connectionCap,
		maxPendingItems:     maxUpdateItems,
		roomItemLimit:       maxUpdateItems,
		logger:              deps.Logger,
		safeDeleteHooks:     deps.SafeDeleteHooks,
		documentDeleteFile:  deps.DocumentDeleteFile,
		evictionRetriesDone: make(chan struct{}),
		storeDelivery:       cmp.Or(deps.StoreDeliveryLimit, documentStoreDeliveryLimit),
	}
	service.log().Info("dispatch: document rooms' limits", "read_budget_bytes", readBudget,
		"max_live_rooms", roomCap, "max_doc_connections", connectionCap)
	service.metered.register(deps.Metrics, service)
	transport := deps.Rooms
	if transport == nil {
		transport = roombus.Unreachable()
	}
	service.roomFaults = deps.roomFaults()
	service.roomBus = roombus.New(transport, processID, roombus.Options{
		Faults: service.roomFaults, Metrics: deps.Metrics, Logger: deps.Logger, Clock: serviceClock,
	})
	service.roomOwners = roomowner.New(processID, service.roomBus.Probe)
	pg := persist.pgVersioned()
	pg.processID, pg.owners, pg.roomBus = processID, service.roomOwners, service.roomBus
	pg.openHere = func(room string) bool { return service.srv.GetDoc(room) != nil }
	service.catchUps = newRoomCatchUps(service)
	service.roomSyncSender = newRoomSyncSender(service)
	service.awarenessRelay = newAwarenessRelay(service)
	service.roomQueries = newRoomQueries(service)
	service.roomReread = newRoomReread(service)
	if end := deps.RoomQueryDeadline; !end.IsZero() {
		service.roomQueries.waitEach = func() time.Duration {
			span, bounded := end.Within(clock.Real(), roomQueryWait)
			if !bounded {
				return math.MaxInt64
			}
			return span
		}
	}
	switch hostname, err := os.Hostname(); {
	case err != nil:
		service.log().Warn("dispatch: read the host name the document sockets name their process by", "error", err)
	case strings.ContainsFunc(hostname, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		service.log().Warn("dispatch: the host name holds bytes a header cannot carry; document sockets name no process", "hostname", hostname)
	default:
		service.hostname = hostname
	}
	service.hooks = deps.TestHooks.state()
	service.parkCompactions(pg)
	service.compactions = startCompactionQueue(serviceClock, service.compactionStep)
	if deps.NoCompactionQueue {
		service.compactions.shutDown()
	}
	note := service.noteStoredUpdates
	persist.pgVersioned().noteStored.Store(&note)
	persist.pgVersioned().roomSyncSends.Store(service.metered.syncSends)
	adapter := &servicePersistenceAdapter{store: persist, service: service}
	srv := websocket.NewServerWithPersistence(adapter)
	srv.HocuspocusFraming = true
	srv.Logger = deps.Logger
	srv.PersistCoalesceWindow = -1
	srv.AnswerOnceStored = true
	srv.AnswerParkedNotApplied = true
	srv.RelayIntegratedOnly = true
	srv.CompactEvery = 200
	srv.MaxPendingItems = service.maxPendingItems
	srv.MaxMessageBytes = maxMessageBytes
	srv.PeerWriteQueueSize = peerWriteQueueFrames
	srv.PeerWriteQueueBytes = cmp.Or(deps.PeerWriteQueueBytes, peerWriteQueueBytes)
	srv.PeerWriteTimeout = socketWriteTimeout(deps.PeerWriteDeadline, peerWriteTimeout)
	srv.CloseFrameTimeout = socketWriteTimeout(deps.CloseFrameDeadline, 0)
	srv.RoomIdleTimeout = deps.RoomIdleTimeout
	if srv.RoomIdleTimeout <= 0 {
		srv.RoomIdleTimeout = roomIdleTimeout
	}
	srv.AwarenessExpiry = awarenessExpiry
	srv.MaxAwarenessClientsPerRoom = maxAwarenessClientsPerRoom
	srv.MaxAwarenessBytesPerRoom = maxAwarenessBytesPerRoom

	service.srv = newRoomServer(srv)
	service.srv.beforeClose = service.removeLocalAwareness
	service.srv.afterClose = func(room string) { service.hooks.countRoomClose(room) }
	if err := srv.AttachRelay(service.awarenessRelay); err != nil {
		panic(fmt.Sprintf("dispatch: attach the document awareness relay: %v", err))
	}
	srv.Authorize = service.authorize
	srv.OnTokenAuthContext = service.authorizeSchemaVersion
	srv.OnInject = service.allowInject
	srv.OnPeerUpdate = service.onPeerUpdate
	srv.OnPeerSend = service.onPeerSend
	srv.OnPeerJoin = service.joinDelivery
	srv.OnPeerLeave = func(ctx context.Context, _ string) {
		connection, _ := ctx.Value(connectionContextKey{}).(*connectionState)
		if connection != nil && connection.page != nil {
			connection.page.leave()
		}
	}
	srv.OnLoadDocument = service.onLoadDocument
	srv.OnRoomReady = service.onRoomReady
	srv.OnFirstPeer = service.takeUpSettlementRoom
	srv.OnLastPeer = service.settleLastPeer
	srv.OnUnloadDocument = service.releaseUnloadedRoom

	if newServiceHook != nil {
		newServiceHook(service)
	}

	return service
}

func socketWriteTimeout(end clock.Deadline, production time.Duration) time.Duration {
	span, bounded := end.Within(clock.Real(), production)
	if !bounded {
		return math.MaxInt64
	}
	return span
}

type RoomFigures struct {
	ResidentRooms      int64                        `json:"resident_rooms"`
	RoomRecords        int                          `json:"room_records"`
	Connections        int64                        `json:"connections"`
	PendingUpdates     int                          `json:"pending_updates"`
	LargestAppendQueue int                          `json:"largest_append_queue"`
	PendingUpdateBytes int                          `json:"pending_update_bytes"`
	DurableAppends     int64                        `json:"durable_appends"`
	AppendBatches      uint64                       `json:"append_batches"`
	AppendedUpdates    uint64                       `json:"appended_updates"`
	AppendRoundTrips   uint64                       `json:"append_round_trips"`
	BatchSizes         map[string]uint64            `json:"batch_sizes"`
	Pools              RoomPoolFigures              `json:"pools"`
	ReadCache          ReadCacheFigures             `json:"read_cache"`
	Preloads           int                          `json:"preloads"`
	ResidentBytes      int64                        `json:"resident_bytes"`
	SettlementWakeups  uint64                       `json:"settlement_wakeups"`
	HoldMs             map[string]map[string]uint64 `json:"hold_ms"`
}

type RoomPoolFigures struct {
	RoomAppends PoolFigures `json:"room_appends"`
	Rooms       PoolFigures `json:"rooms"`
}

type PoolFigures struct {
	Acquired          int32 `json:"acquired"`
	Idle              int32 `json:"idle"`
	EmptyAcquires     int64 `json:"empty_acquires"`
	AcquireDurationNS int64 `json:"acquire_duration_ns"`
}

type ReadCacheFigures struct {
	Bytes   int64 `json:"bytes"`
	Entries int   `json:"entries"`
	Budget  int64 `json:"budget"`
}

func (s *Service) RoomFigures() RoomFigures {
	figures := RoomFigures{
		ResidentRooms:     s.residentRooms.Load(),
		Connections:       s.connections.Load(),
		AppendBatches:     s.appendFigures.batches.Load(),
		AppendedUpdates:   s.appendFigures.updates.Load(),
		AppendRoundTrips:  s.appendFigures.roundTrips.Load(),
		BatchSizes:        make(map[string]uint64, len(roomAppendBatchSizes)),
		ReadCache:         s.reads.figures(),
		ResidentBytes:     s.residentBytes.Load(),
		SettlementWakeups: s.settlementWakeups.Load(),
		HoldMs:            s.holdTimings.figures(),
	}
	lower := 1
	for index, upper := range roomAppendBatchSizes {
		label := strconv.Itoa(upper)
		if lower < upper {
			label = strconv.Itoa(lower) + "-" + label
		}
		figures.BatchSizes[label] = s.appendFigures.sizes[index].Load()
		lower = upper + 1
	}
	s.rooms.Range(func(_, value any) bool {
		state := value.(*roomState)
		state.mu.Lock()
		if !state.released {
			figures.RoomRecords++
			figures.PendingUpdates += state.pendingUpdates
			figures.LargestAppendQueue = max(figures.LargestAppendQueue, state.pendingUpdates)
			figures.PendingUpdateBytes += state.queuedBytes
			figures.DurableAppends += state.durableAppends.Load()
		}
		state.mu.Unlock()
		return true
	})
	s.preloads.Range(func(_, _ any) bool {
		figures.Preloads++
		return true
	})
	if s.store != nil && s.store.Pool != nil {
		rooms, roomAppends := s.store.Pool.RoomPoolStats()
		figures.Pools = RoomPoolFigures{RoomAppends: poolFigures(roomAppends), Rooms: poolFigures(rooms)}
	}
	return figures
}

func poolFigures(stat *pgxpool.Stat) PoolFigures {
	if stat == nil {
		return PoolFigures{}
	}
	return PoolFigures{
		Acquired:          stat.AcquiredConns(),
		Idle:              stat.IdleConns(),
		EmptyAcquires:     stat.EmptyAcquireCount(),
		AcquireDurationNS: stat.AcquireDuration().Nanoseconds(),
	}
}

const ShutdownDrainBudget = 9 * time.Second

const (
	shutdownReleaseReserve = 2 * time.Second
	shutdownFlushReserve   = 500 * time.Millisecond
	shutdownReleaseLimit   = 5 * time.Second
	shutdownFlushLimit     = 2 * time.Second
)

func (s *Service) Shutdown(ctx context.Context) error {
	if shutdownStartedHook != nil {
		shutdownStartedHook(s)
	}
	defer func() {
		if shutdownServiceHook != nil {
			shutdownServiceHook(s)
		}
	}()
	defer s.giveUpRooms(ctx)
	drainClock := s.clock
	if !s.shutdownDrain.IsZero() {
		drainClock = clock.Real()
	}
	if end, bounded := ctx.Deadline(); bounded {
		var stop context.CancelFunc
		ctx, stop = drainClock.WithTimeout(ctx, time.Until(end)-shutdownReleaseReserve)
		defer stop()
	}
	s.compactions.shutDown()
	defer s.compactions.awaitStopped(ctx)
	type loadedRoom struct {
		name       string
		state      *roomState
		generation uint64
		connected  bool
		armed      bool
	}
	var loaded []loadedRoom
	s.rooms.Range(func(key, value any) bool {
		name := key.(string)
		state := value.(*roomState)
		s.shutdownRooms.Store(name, struct{}{})
		state.mu.Lock()
		state.retained++
		loaded = append(loaded, loadedRoom{
			name: name, state: state, generation: state.roomGeneration, connected: len(state.connected) > 0,
			armed: s.isSettleTimerArmed(state.settle),
		})
		state.mu.Unlock()
		return true
	})
	s.stopAllSettleTimers()
	drainCtx, cancelDrain := s.shutdownDrain.WithTimeout(drainClock, ctx, ShutdownDrainBudget)
	defer cancelDrain()
	var rooms []string
	if !s.leaveOwedOnStop {
		rooms = make([]string, 0, len(loaded))
		for _, room := range loaded {
			rooms = append(rooms, room.name)
		}
	}
	owed := make(map[string]bool, len(rooms))
	var (
		mu       sync.Mutex
		drainErr error
		workers  duty.Work
	)
	for _, room := range loaded {
		workers.Go(func() {
			defer func() {
				room.state.mu.Lock()
				room.state.retained--
				s.unlockState(room.name, room.state)
			}()
			if err := s.waitForDurableAppends(drainCtx, room.name); err != nil {
				s.log().Warn("dispatch: stop document settlement before durable append drain", "room", room.name, "error", err)
				mu.Lock()
				drainErr = err
				mu.Unlock()
			} else if !s.leaveOwedOnStop {
				owes, err := settlementPending(drainCtx, s.store.Pool, room.name)
				if err != nil {
					s.log().Warn("dispatch: read whether the document owes a settlement before shutdown", "room", room.name, "error", err)
					owes = true
				} else {
					mu.Lock()
					owed[room.name] = owes
					mu.Unlock()
				}
				if owes {
					s.followUpSettlement(room.name, s.settleRoomWithin(drainCtx, room.name, room.generation, room.armed))
				}
			}
			if room.connected {
				if err := s.srv.closeRoom(ctx, room.name, true); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
					s.log().Warn("dispatch: close document peers before shutdown", "room", room.name, "error", err)
				}
			}
		})
	}
	_ = workers.WaitContext(ctx)
	if err := ctx.Err(); err != nil {
		s.stopAccepting()
		mu.Lock()
		defer mu.Unlock()
		return settlementsUnconfirmed(err, owed, rooms)
	}
	s.waitSettles(drainCtx)
	s.stopAccepting()
	s.waitSettles(ctx)
	s.waitEvictions(ctx)
	_ = s.refusals.WaitContext(ctx)
	if err := ctx.Err(); err != nil {
		return settlementsUnconfirmed(err, owed, rooms)
	}
	s.reportShutdownSettlements(ctx, owed, rooms, drainCtx.Err() != nil)
	if drainErr != nil {
		return drainErr
	}
	err := s.srv.Shutdown(ctx)
	if s.awaitingParkedAppends != nil {
		s.awaitingParkedAppends()
	}
	return errors.Join(err, s.parkedAppends.WaitContext(ctx))
}

func (s *Service) giveUpRooms(ctx context.Context) {
	limit := shutdownReleaseLimit
	if end, bounded := ctx.Deadline(); bounded {
		limit = min(limit, time.Until(end)-shutdownFlushReserve)
	}
	releasing, cancelRelease := context.WithTimeout(ctx, limit)
	defer cancelRelease()
	var closing duty.Work
	closing.Go(func() { _ = s.awarenessRelay.Close() })
	if s.store != nil {
		if err := s.roomOwners.ReleaseAll(releasing, s.store.Pool); err != nil {
			s.log().Warn("dispatch: give up the document rooms at shutdown", "error", err)
		}
	}
	s.compactions.awaitStopped(releasing)
	_ = closing.WaitContext(releasing)
	flushing, cancel := context.WithTimeout(ctx, shutdownFlushLimit)
	defer cancel()
	s.roomBus.Flush(flushing)
	s.roomSyncSender.close()
}

func (s *Service) roomsOwingSettlement(ctx context.Context, rooms []string) (map[string]bool, error) {
	pending := make(map[string]bool)
	if len(rooms) == 0 {
		return pending, nil
	}
	rows, err := s.store.Pool.Query(ctx, `
		select artifact_id::text from doc_settlements_pending where artifact_id::text = any($1)
	`, rooms)
	if err != nil {
		return nil, fmt.Errorf("read pending document settlements: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var room string
		if err := rows.Scan(&room); err != nil {
			return nil, fmt.Errorf("scan pending document settlement: %w", err)
		}
		pending[room] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pending document settlements: %w", err)
	}
	return pending, nil
}

func (s *Service) reportShutdownSettlements(ctx context.Context, owed map[string]bool, rooms []string, budgetEnded bool) {
	left, err := s.roomsOwingSettlement(ctx, rooms)
	if err != nil {
		s.log().Warn("dispatch: read the documents left owing a settlement at shutdown", "error", err)
		return
	}
	for _, room := range rooms {
		switch {
		case left[room]:
			s.log().Warn("dispatch: document settlement left to resume after shutdown",
				"room", room, "shutdown_budget_ended", budgetEnded)
		case owed[room]:
			s.log().Info("dispatch: document settled before shutdown", "room", room)
		}
	}
}

func settlementsUnconfirmed(cause error, owed map[string]bool, rooms []string) error {
	named := make([]string, 0, len(rooms))
	for _, room := range rooms {
		if owes, read := owed[room]; !read || owes {
			named = append(named, room)
		}
	}
	if len(named) == 0 {
		return cause
	}
	sort.Strings(named)
	return fmt.Errorf("document settlement unconfirmed at shutdown for %s; one that did not commit resumes from its pending-settlement row: %w",
		strings.Join(named, ", "), cause)
}

func (s *Service) scheduleSettle(room string) {
	if s.stopping.Load() || s.quiesce.active() || s.shuttingDown(room) {
		return
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	s.scheduleSettleLocked(room, state)
}

func (s *Service) scheduleSettleLocked(room string, state *roomState) {
	s.scheduleSettleAfterLocked(room, state, s.settle)
}

func (s *Service) scheduleSettleAfterLocked(room string, state *roomState, delay time.Duration) {
	if s.stopping.Load() || s.quiesce.active() || s.shuttingDown(room) || state.failed != nil {
		return
	}
	if state.liveWriter != nil {
		state.settleDeferred = true
		return
	}
	admitted := s.admit(&s.settles)
	if !admitted {
		return
	}
	state.roomGeneration = s.nextRoomGeneration()
	generation := state.roomGeneration
	s.stopSettleTimer(state.settle)
	timerID := s.nextSettleTimer.Add(1)
	s.registerSettleTimer(timerID)
	owner, record := weak.Make(s), weak.Make(state)
	state.settleDue.arm(s.clock, delay)
	timer := s.clock.AfterFunc(delay, func() {
		s := owner.Value()
		if s == nil {
			return
		}
		defer s.settles.Done()
		defer func() {
			s.unregisterSettleTimer(timerID)
			s.releaseIfUnused(room)
			s.retireSettlementRoom(room)
		}()
		state := record.Value()
		if current, _ := s.rooms.Load(room); state == nil || current != state {
			s.scheduleSettle(room)
			return
		}
		s.settleRoom(room, generation)
	})
	state.settle = timer
	s.attachSettleTimer(timerID, timer)
}

func (s *Service) registerSettleTimer(timerID uint64) {
	s.timerMu.Lock()
	s.timers[timerID] = nil
	s.timerMu.Unlock()
}

func (s *Service) attachSettleTimer(timerID uint64, timer clock.Timer) {
	s.timerMu.Lock()
	if _, found := s.timers[timerID]; found {
		s.timers[timerID] = timer
	}
	s.timerMu.Unlock()
}

func (s *Service) unregisterSettleTimer(timerID uint64) {
	s.timerMu.Lock()
	delete(s.timers, timerID)
	s.timerMu.Unlock()
}

func (s *Service) stopSettleTimer(timer clock.Timer) bool {
	if !s.takeSettleTimer(timer) {
		return false
	}
	s.settles.Done()
	return true
}

func (s *Service) takeOverSettlementLocked(state *roomState) bool {
	stopped := s.stopSettleTimer(state.settle)
	return stopped || s.isSettleTimerArmed(state.settle) || state.settling > 0
}

func (s *Service) takeSettleTimer(timer clock.Timer) bool {
	if timer == nil {
		return false
	}
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	for timerID, armed := range s.timers {
		if armed != timer {
			continue
		}
		if !timer.Stop() {
			return false
		}
		delete(s.timers, timerID)
		return true
	}
	return false
}

func (s *Service) stopAllSettleTimers() {
	s.timerMu.Lock()
	timers := make([]clock.Timer, 0, len(s.timers))
	for _, timer := range s.timers {
		if timer != nil {
			timers = append(timers, timer)
		}
	}
	s.timerMu.Unlock()
	for _, timer := range timers {
		s.stopSettleTimer(timer)
	}
}

func (s *Service) isSettleTimerArmed(timer clock.Timer) bool {
	if timer == nil {
		return false
	}
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	for _, armed := range s.timers {
		if armed == timer {
			return true
		}
	}
	return false
}

func (s *Service) scheduleSettleAfterAppend(room string) {
	if s.stopping.Load() || s.shuttingDown(room) {
		return
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	if s.isSettleTimerArmed(state.settle) {
		return
	}
	s.scheduleSettleLocked(room, state)
}

func (s *Service) rearmSettle(room string) {
	if s.stopping.Load() || s.shuttingDown(room) {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	defer s.unlockState(room, state)
	if !s.isSettleTimerArmed(state.settle) && state.settling == 0 {
		return
	}
	s.scheduleSettleLocked(room, state)
}

func (s *Service) settleAfter(artifactID string, delay time.Duration) {
	if s.stopping.Load() || s.shuttingDown(artifactID) {
		return
	}
	state := s.lockState(artifactID)
	defer s.unlockState(artifactID, state)
	s.scheduleSettleAfterLocked(artifactID, state, delay)
}

func (s *Service) settlementWokeUp(room string) {
	s.settlementWakeups.Add(1)
	if s.settlementWoke != nil {
		s.settlementWoke(room)
	}
}

func (s *Service) nextRoomGeneration() uint64 {
	return s.roomGenerations.Add(1)
}

func (s *Service) retrySettle(room string, generation uint64, err error) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	s.retrySettleLocked(room, state, generation, err)
}

func (s *Service) retrySettleLocked(room string, state *roomState, generation uint64, err error) {
	replaced := errors.Is(err, errRoomReplaced)
	if replaced {
		s.log().Info("dispatch: document settlement wrote nothing into a replaced room", "room", room, "error", err)
	} else {
		s.log().Error("dispatch: settle document", "room", room, "error", LoggedError(err))
	}
	if state.roomGeneration != generation {
		return
	}
	if !replaced {
		state.settleFailures++
		if state.settleFailures >= maxSettleFailures {
			s.failRoomLocked(room, state, fmt.Errorf("document settlement failed %d times: %w", state.settleFailures, err))
			return
		}
	}
	s.scheduleSettleLocked(room, state)
}

func ArtifactVersionEventPayload(
	artifactID, name string,
	version model.Version,
	diff *string,
	changes model.ReferenceChanges,
) model.ArtifactVersionEventPayload {
	return model.ArtifactVersionEventPayload{
		ArtifactID: artifactID, Name: name, Version: version, Diff: diff,
		ReferenceChangesPayload: model.NewReferenceChangesPayload(changes),
	}
}

func (s *Service) stampBlockIDs(ctx context.Context, doc *crdt.Doc, origin any, at func()) (*pmdoc.Node, int, []stampedAsk, error) {
	return stampBlockIDsWith(doc, at, nil, func(rewrite liveRewrite) error {
		return s.transactWithinItemLimit(ctx, doc, rewrite, origin)
	})
}

func stampBlockIDsWith(doc *crdt.Doc, at func(), mint func() string, transact func(rewrite liveRewrite) error) (*pmdoc.Node, int, []stampedAsk, error) {
	minted := 0
	var stamped []stampedAsk
	tree, err := rewriteLiveWith(doc, func(live *pmdoc.Node) bool {
		if at != nil {
			at()
		}
		minted, stamped = stampAskBlockIDsWith(live, mint)
		return minted > 0
	}, writeJudged, transact)
	return tree, minted, stamped, err
}

type settlementVersionCredit struct {
	capture    authorCapture
	state      *roomState
	authors    []model.Actor
	actor      model.Actor
	kept       bool
	askSources askBlockSources
}

func (credit settlementVersionCredit) versionActor() model.Actor {
	if credit.kept {
		return SettlementActor
	}
	return credit.actor
}

type settlementRead struct {
	tree    *pmdoc.Node
	point   roomPoint
	through uint64
}

func (s *Service) readSettlementTree(state *roomState, doc *crdt.Doc, room string, afterTake func(room string), followUp bool) (settlementRead, error) {
	through := state.creditSeq.Load()
	if afterTake != nil {
		afterTake(room)
	}
	tree, point, settles, err := s.treePoint(room, doc)
	if settles && followUp {
		s.scheduleSettle(room)
	}
	if err != nil {
		return settlementRead{}, err
	}
	return settlementRead{tree: tree, point: point, through: through}, nil
}

func (s *Service) settlementCredit(ctx context.Context, tx pgx.Tx, state *roomState, room string, read settlementRead) (settlementVersionCredit, error) {
	owed, err := transactionPendingAuthors(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	bound := s.readCreditBound(ctx, room, read.through, read.point)
	recorded, recordedKept, err := readSettlementEditSource(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	durableLatest, err := transactionLastPerson(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return settlementAuthors(state, owed, recorded, recordedKept, durableLatest, bound), nil
}

func settlementAuthors(state *roomState, owed map[string]model.Actor, recorded *model.Actor, recordedKept bool, durableLatest *model.Actor, bound creditBound) settlementVersionCredit {
	capture := captureAuthors(state, owed, durableLatest, nil, nil, bound)
	credit := settlementVersionCredit{capture: capture, state: state, authors: actorSlice(capture.authors)}
	latest := owedUpdates{lastActor: recorded}
	for _, record := range capture.inflight {
		latest.fold(record.lastActor, record.authors)
	}
	if latest.lastActor != nil {
		if _, found := capture.authors[actorKey(*latest.lastActor)]; found || len(credit.authors) == 0 {
			credit.actor = *latest.lastActor
			credit.kept = !found && !latest.credited && recordedKept
			return credit
		}
	}
	credit.actor = SettlementActor
	return credit
}

func (credit settlementVersionCredit) consumeAskAuthorsLocked(blockIDs []string) {
	for _, blockID := range blockIDs {
		delete(credit.state.askAuthors, blockID)
	}
}

type settleNext int

const (
	settleEnded settleNext = iota
	settleRetry
	settleOutOfBudget
	settleRefusedInShutdown
	settleRoomFailed
	settleReloaded
	settleOvertaken
)

type settleOutcome struct {
	next       settleNext
	err        error
	generation uint64
}

func (s *Service) settleRoom(room string, generation uint64) {
	s.followUpSettlement(room, s.settleRoomWithin(context.Background(), room, generation, false))
}

func (s *Service) followUpSettlement(room string, outcome settleOutcome) {
	switch outcome.next {
	case settleRetry:
		s.retrySettle(room, outcome.generation, outcome.err)
	case settleOutOfBudget:
		s.log().Warn("dispatch: document settlement stopped at the shutdown budget", "room", room, "error", outcome.err)
	case settleRefusedInShutdown:
		s.log().Warn("dispatch: skip shutdown document settlement that has to write into its room", "room", room, "error", outcome.err)
	case settleOvertaken:
		s.log().Info("dispatch: a block schema install overtook a document settlement, which stored no version; its next pass settles the document under the installed schema", "room", room)
		s.settleAgain(room, outcome.generation)
	case settleEnded, settleRoomFailed, settleReloaded:
	}
}

func (s *Service) settleAgain(room string, generation uint64) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	if state.roomGeneration == generation {
		s.scheduleSettleLocked(room, state)
	}
}

func (s *Service) commitSettlement(ctx context.Context, tx pgx.Tx, ledger *Ledger, room string, committed authorCapture, ended func(error)) (advanced bool, err error) {
	captures := []roomCapture{{room: room, capture: committed}}
	var appended []persistence.Version
	var inFlight []inFlightRun
	exposedRepair := false
	defer func() {
		resolveInFlightRuns(inFlight, false)
		if err != nil && s.afterSettleCommitFailed != nil {
			s.afterSettleCommitFailed(room)
		}
	}()
	if flush := ledger.flushFor(room); flush != nil {
		appended = flush.appended(nil)
		advanced = len(appended) > 0
		exposedRepair = len(flush.repairs) > 0
		if advanced {
			inFlight = recordInFlightRun(inFlight, flush.cursor, appended, inFlightHeld)
		}
		captures = append(captures, flushCapture(flush))
	}
	ledger.flushes = nil
	if s.beforeSettleCommit != nil {
		s.beforeSettleCommit(room)
	}
	s.safeDeleteHooks.AwaitSettlementCommit(ctx, room)
	if err = s.commitConsuming(ctx, tx.Commit, captures, ended); err != nil {
		if !exposedRepair && store.CommitStoredNothing(err) {
			return false, err
		}
		if advanced {
			s.failRoom(room, fmt.Errorf("commit document updates and repairs: %w", err))
		}
		return advanced, err
	}
	resolveInFlightRuns(inFlight, true)
	inFlight = nil
	ledger.publishSignals()
	if advanced {
		s.noteStoredUpdates(room, int64(appended[len(appended)-1]))
	}
	return advanced, nil
}

func (s *Service) reloadReplacedRoom(ctx context.Context, room string, state *roomState, generation uint64, live *crdt.Doc, refusal error) {
	if s.shuttingDown(room) {
		s.log().Warn("dispatch: skip shutdown document settlement from a room whose stored history was replaced; the next process settles it",
			"room", room, "error", refusal)
		return
	}
	leftOpen := func(reason string) {
		s.log().Info("dispatch: left open a document room its settlement found on a replaced stored history",
			"room", room, "reason", reason, "error", refusal)
	}
	state.mu.Lock()
	if s.stopping.Load() || state.failed != nil {
		s.unlockState(room, state)
		return
	}
	if state.liveWriter != nil {
		state.settleDeferred = true
		s.unlockState(room, state)
		leftOpen("a live write of this process is open on it, and arms the settlement when it ends")
		return
	}
	if state.roomGeneration != generation {
		s.unlockState(room, state)
		leftOpen("the room's generation moved since the settlement read it, and what moved it settles the document")
		return
	}
	if state.pendingUpdates > 0 || state.durableAppends.Load() > 0 {
		s.scheduleSettleLocked(room, state)
		s.unlockState(room, state)
		leftOpen("an update of this room's has not been stored yet; the settlement is armed again")
		return
	}
	reservation, reserved := s.reserveRoomCloseLocked(room, state, live)
	s.unlockState(room, state)
	if !reserved {
		leftOpen("the room it read was retired, replaced or reserved by another close; the settlement is armed again")
		s.scheduleSettle(room)
		return
	}
	reservation.owesSettlement = true
	closed, err := s.closeReservedRoom(ctx, reservation)
	switch {
	case errors.Is(err, websocket.ErrRoomInUse):
		leftOpen("another caller is inside the room, which ygo closes no room under; the settlement is armed again")
	case err != nil:
		s.log().Warn("dispatch: close a document room its settlement found on a replaced stored history; the settlement is armed again",
			"room", room, "error", err)
	case closed:
		s.log().Info("dispatch: closed a document room its settlement found on a replaced stored history; settling it again from the store",
			"room", room, "error", refusal)
	default:
		leftOpen("the room it read was retired or replaced before the close reached it; the settlement is armed again")
	}
}

var errRoomCloseHeldOff = errors.New("the close of the room is held off")

func (s *Service) closeRoomBehindHead(ctx context.Context, room string, live *crdt.Doc) (closed bool, err error) {
	if s.beforeCloseBehindHeadLock != nil {
		s.beforeCloseBehindHeadLock(room)
	}
	state := s.lockState(room)
	if state.failed != nil {
		s.unlockState(room, state)
		return false, nil
	}
	if state.openLiveWriteLocked() || (state.reloading && state.reservedFor != live) {
		s.unlockState(room, state)
		return false, errRoomCloseHeldOff
	}
	reservation, reserved := s.reserveRoomCloseLocked(room, state, live)
	s.unlockState(room, state)
	if !reserved {
		return false, nil
	}
	closeCtx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	closed, err = s.closeReservedRoom(closeCtx, reservation)
	if err != nil && reservation.state.failure() != nil {
		return false, nil
	}
	if errors.Is(err, websocket.ErrRoomInUse) {
		return false, errRoomCloseHeldOff
	}
	return closed, err
}

type roomCloseReservation struct {
	room           string
	state          *roomState
	live           *crdt.Doc
	owesSettlement bool
}

func (s *Service) reserveRoomCloseLocked(room string, state *roomState, live *crdt.Doc) (roomCloseReservation, bool) {
	if state.reloading || state.released || state.failed != nil || s.srv.GetDoc(room) != live {
		return roomCloseReservation{}, false
	}
	state.reloading = true
	state.reservedFor = live
	state.roomGeneration = s.nextRoomGeneration()
	state.settleFailures = 0
	return roomCloseReservation{
		room:           room,
		state:          state,
		live:           live,
		owesSettlement: s.takeOverSettlementLocked(state),
	}, true
}

func (s *Service) closeReservedRoom(ctx context.Context, reservation roomCloseReservation) (closed bool, err error) {
	if s.afterRoomCloseReserved != nil {
		s.afterRoomCloseReserved(reservation.room)
	}
	closed, err = s.closeRoomInstance(ctx, reservation.room, reservation.live)
	if s.afterRoomClosed != nil {
		s.afterRoomClosed(reservation.room)
	}
	state := reservation.state
	state.mu.Lock()
	if !state.released {
		state.reloading = false
	}
	state.reservedFor = nil
	s.unlockState(reservation.room, state)
	if reservation.owesSettlement {
		s.scheduleSettle(reservation.room)
	}
	return closed, err
}

func (s *Service) refuseRoomClose(ctx context.Context, room string) error {
	if err := s.refuseUnavailableRoom(ctx, room); err != nil {
		return err
	}
	return s.roomFailure(room)
}

func (s *Service) withRoomCloseHold(ctx context.Context, room string, target websocket.RoomHandle, close func(*websocket.RoomHold) error) error {
	if err := s.refuseRoomClose(ctx, room); err != nil {
		return err
	}
	return target.WithHold(ctx, close)
}

func (s *Service) closeRoomInstance(ctx context.Context, room string, live *crdt.Doc) (closed bool, err error) {
	target := s.srv.LookupRoom(room)
	if live == nil || target.Doc() != live {
		return false, nil
	}
	err = s.withRoomCloseHold(ctx, room, target, func(held *websocket.RoomHold) error {
		if s.afterRoomClosePinned != nil {
			s.afterRoomClosePinned(room)
		}
		var err error
		closed, err = s.srv.closeInstance(ctx, room, target, held)
		return err
	})
	if errors.Is(err, websocket.ErrRoomNotFound) {
		return false, nil
	}
	return closed, err
}

type historyHead struct {
	head       int64
	generation int64
}

func currentHistoryHead(ctx context.Context, q store.Queryer, artifactID string) (stored historyHead, deletes int64, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0), `+historyGenerationSQL+`,
			(select coalesce(max(d.delete_count), 0) from artifact_deletions d where d.artifact_id = $1)
		from doc_updates where artifact_id = $1
	`, artifactID).Scan(&stored.head, &stored.generation, &deletes); err != nil {
		return historyHead{}, 0, fmt.Errorf("read document update cursor, history generation and deletes: %w", err)
	}
	return stored, deletes, nil
}

func transactionHistoryHead(ctx context.Context, tx pgx.Tx, artifactID string) (historyHead, error) {
	if pending := pendingRoomOf(ctx, tx, artifactID); pending != nil {
		return pending.historyHead(), nil
	}
	stored, _, err := currentHistoryHead(ctx, tx, artifactID)
	return stored, err
}

func (s *Service) lockSettlementCursor(ctx context.Context, tx pgx.Tx, room string) error {
	if !s.shuttingDown(room) {
		return lockDocumentRoom(ctx, tx, room)
	}
	var previous string
	wait := &pgx.Batch{}
	wait.Queue(`savepoint shutdown_settlement_lock`)
	wait.Queue(`select current_setting('lock_timeout')`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&previous)
	})
	wait.Queue(`select set_config('lock_timeout', '100ms', true)`)
	wait.Queue(`select pg_advisory_xact_lock(hashtext($1))`, room)
	err := tx.SendBatch(ctx, wait).Close()
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		if _, err := tx.Exec(ctx, `rollback to savepoint shutdown_settlement_lock`); err != nil {
			return fmt.Errorf("leave the document cursor lock's wait during shutdown: %w", err)
		}
		if _, err := tx.Exec(ctx, `release savepoint shutdown_settlement_lock`); err != nil {
			return fmt.Errorf("release the document cursor lock's wait during shutdown: %w", err)
		}
		return errors.New("document cursor lock remained held during shutdown")
	}
	if err != nil {
		return fmt.Errorf("lock document cursor during shutdown: %w", err)
	}
	restore := &pgx.Batch{}
	restore.Queue(`select set_config('lock_timeout', $1, true)`, previous)
	restore.Queue(`release savepoint shutdown_settlement_lock`)
	if err := tx.SendBatch(ctx, restore).Close(); err != nil {
		return fmt.Errorf("restore lock_timeout after the document cursor lock: %w", err)
	}
	return nil
}

func (s *Service) ScheduleSettlement(artifactID string) {
	s.scheduleSettle(artifactID)
}

func (s *Service) SettleNow(artifactID string) {
	s.settleAfter(artifactID, 0)
}

type BlockIDBackfill struct {
	ArtifactID string
	Stamped    int
	Skipped    string
	Err        error
}

func (s *Service) BackfillBlockIDs(ctx context.Context) ([]BlockIDBackfill, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	rows, err := s.store.Pool.Query(ctx, `select a.id::text from artifacts a where a.kind = 'doc'
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) order by a.id`)
	if err != nil {
		return nil, fmt.Errorf("list documents: %w", err)
	}
	var artifactIDs []string
	for rows.Next() {
		var artifactID string
		if err := rows.Scan(&artifactID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan document: %w", err)
		}
		artifactIDs = append(artifactIDs, artifactID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate documents: %w", err)
	}
	rows.Close()

	result := make([]BlockIDBackfill, 0, len(artifactIDs))
	for _, artifactID := range artifactIDs {
		result = append(result, s.backfillBlockIDs(ctx, artifactID))
	}
	return result, nil
}

func (s *Service) backfillBlockIDs(ctx context.Context, artifactID string) BlockIDBackfill {
	report := BlockIDBackfill{ArtifactID: artifactID}
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		report.Err = fmt.Errorf("recover document: %w", err)
		return report
	}
	if s.stopping.Load() {
		report.Skipped = "service stopping"
		return report
	}

	backfillCtx := withOwnerVerified(ctx)
	var renamed []stampedAsk
	var cursor *roomCursor
	slot, update, err := s.applySuppressed(backfillCtx, artifactID, nil, func(doc *crdt.Doc, origin any) error {
		cursor = s.cursorOf(doc)
		read, err := s.liveTree(doc)
		if err != nil {
			return err
		}
		if pmdoc.BlockIDRepairCount(read) == 0 {
			return nil
		}
		if s.afterBackfillRead != nil {
			s.afterBackfillRead(artifactID)
		}
		_, minted, stampRenamed, err := s.stampBlockIDs(backfillCtx, doc, origin, nil)
		if err != nil {
			return err
		}
		report.Stamped, renamed = minted, stampRenamed
		return nil
	})
	if slot == nil {
		if err != nil {
			var removed bool
			if s.store.Pool.QueryRow(ctx, documentRemovedStatement, artifactID).Scan(&removed) == nil && removed {
				report.Skipped = "document deleted"
				return report
			}
			report.Err = fmt.Errorf("stamp document: %w", err)
		}
		return report
	}
	state := s.lockState(artifactID)
	carried := state.recordStampedAskBlocks(renamed)
	s.unlockState(artifactID, state)
	abandon := func(err error) BlockIDBackfill {
		s.failRoom(artifactID, err)
		s.discardSuppressedPersistence(artifactID, slot)
		if errors.Is(err, ErrDocumentDeleted) {
			report.Stamped, report.Skipped = 0, "document deleted"
			return report
		}
		report.Err = err
		return report
	}
	if err != nil {
		return abandon(fmt.Errorf("stamp document: %w", err))
	}
	if err := s.srv.BroadcastUpdate(backfillCtx, artifactID, update); err != nil {
		return abandon(fmt.Errorf("broadcast identity update: %w", err))
	}
	ledger := &Ledger{service: s, ownTx: true}
	defer ledger.Discard()
	storeCtx := withRoomCursor(withLedger(ctx, ledger), cursor)
	tx, err := s.store.Pool.BeginInTurn(storeCtx, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := lockArtifactOwner(ctx, tx, artifactID)
		return err
	})
	if err != nil {
		return abandon(fmt.Errorf("begin document transaction: %w", err))
	}
	defer tx.Rollback(storeCtx)
	if err := lockDocumentRoom(storeCtx, tx, artifactID); err != nil {
		return abandon(fmt.Errorf("lock document room: %w", err))
	}
	if err := cursor.resolved(storeCtx); err != nil {
		return abandon(fmt.Errorf("wait for the room's versions in flight: %w", err))
	}
	if err := s.roomFailure(artifactID); err != nil {
		return abandon(err)
	}
	if err := ledger.storeRepair(storeCtx, tx, artifactID, cursor, update); err != nil {
		return abandon(fmt.Errorf("append identity update: %w", err))
	}
	if err := recordStampedAskAuthors(storeCtx, tx, artifactID, renamed, carried); err != nil {
		return abandon(err)
	}
	stamped, err := s.committedTree(storeCtx, tx, artifactID, nil)
	if err != nil {
		return abandon(err)
	}
	ledger.openQueue(tx)
	if err := s.refreshSettledAnchors(storeCtx, tx, artifactID, stamped, SettlementActor); err != nil {
		return abandon(err)
	}
	if err := ledger.writes.Send(storeCtx); err != nil {
		return abandon(err)
	}
	if _, err := s.commitSettlement(storeCtx, tx, ledger, artifactID, authorCapture{}, nil); err != nil {
		return abandon(fmt.Errorf("commit identity update: %w", err))
	}
	s.finishSuppressedPersistence(slot, update)
	ledger.publishEvents()
	return report
}

func (s *Service) stopAccepting() {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	if !s.stopping.Swap(true) && s.evictionRetriesDone != nil {
		close(s.evictionRetriesDone)
	}
	s.settles.Stop()
	s.evictions.Stop()
	s.refusals.Stop()
}

func (s *Service) admit(group *duty.Work) bool {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	return group.Begin(1)
}

func (s *Service) waitSettles(ctx context.Context) {
	_ = s.settles.WaitContext(ctx)
}

func (s *Service) waitEvictions(ctx context.Context) {
	_ = s.evictions.WaitContext(ctx)
}

// CloseDeletedRoom rechecks removal or retirement under the owner lock and closes only the room
// that it finds live there. A room whose instance a cut close marked is evicted after a restore.
func (s *Service) CloseDeletedRoom(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.roomHeld(artifactID) {
		return nil
	}
	var owner artifactOwner
	var missing bool
	return s.roomReread.locks.underLock(ctx, "the close of a deleted document's room", func(tx pgx.Tx) error {
		var err error
		owner, _, err = lockArtifactOwner(ctx, tx, artifactID)
		missing = errors.Is(err, pgx.ErrNoRows)
		if missing {
			return nil
		}
		return err
	}, func(ctx context.Context, _ pgx.Tx) error {
		live := s.srv.GetDoc(artifactID)
		if live == nil {
			return nil
		}
		instance := s.instanceOf(live)
		stands := !missing && !owner.Removed && !owner.Retired
		if stands && !instance.markedDeleted() {
			return nil
		}
		if !stands && !missing && owner.Removed {
			if !owner.Retired && s.keepOpenFlagSockets(instance) {
				return nil
			}
			s.closeDeletedRoomSockets(ctx, artifactID, instance)
		}
		return s.evictDeletedRoom(ctx, artifactID, live)
	})
}

func (s *Service) residentLoadedRooms() []string {
	var rooms []string
	s.roomLoads.Range(func(key, _ any) bool {
		if room := key.(string); s.srv.GetDoc(room) != nil {
			rooms = append(rooms, room)
		}
		return true
	})
	return rooms
}

func (s *Service) refuseClosedIssueAppend(room string, instance *roomInstance, started time.Time) {
	s.closeRefusedAppend(room, instance, appendCloseIssue, fmt.Errorf("%w: the document's issue is closed", errStoreDropped), started)
}

func (s *Service) refuseDeletedDocumentAppend(room string, instance *roomInstance) {
	s.closeRefusedAppend(room, instance, appendCloseDelete, fmt.Errorf("%w: the document is deleted", errStoreDropped), time.Time{})
}

const (
	appendCloseNone uint32 = iota
	appendCloseIssue
	appendCloseDelete
	appendCloseAccess
)

func (s *Service) closeRefusedAppend(room string, instance *roomInstance, refusal uint32, cause error, started time.Time) {
	if instance == nil && refusal == appendCloseAccess {
		return
	}
	var target websocket.RoomHandle
	if instance != nil {
		if refusal == appendCloseDelete {
			instance.failDeliveryForDelete(cause, s.safeDeleteHooks.EarlierPageClosedWith4410())
		} else {
			instance.failDelivery(cause)
		}
		if !instance.refusedAppendClose.CompareAndSwap(appendCloseNone, refusal) {
			return
		}
		target = s.srv.LookupRoom(room)
		if live := target.Doc(); live == nil || s.instanceOf(live) != instance {
			return
		}
	}
	if refusal == appendCloseIssue {
		if !s.roomClosed(room) {
			s.log().Info("dispatch: closing a document room whose issue closed before this process heard of it", "room", room)
		}
	}
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		if refusal != appendCloseAccess && s.beforeRefusedAppendClose != nil {
			s.beforeRefusedAppendClose(room)
		}
		ctx := poolguard.WithTransactionTracking(context.Background())
		if instance == nil {
			if refusal == appendCloseIssue {
				s.closeRefusedAppendRoom(ctx, room, nil, started)
			} else {
				s.documentRemoved(ctx, room)
			}
			return
		}
		frameCtx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
		s.awaitCloseFrames(frameCtx, room, instance)
		cancel()
		if refusal == appendCloseIssue {
			s.closeRefusedAppendRoom(ctx, room, instance, started)
		} else {
			s.evictRefusedInstance(ctx, room, target)
		}
	}()
}

func (s *Service) dropOutlivedInstance(room string, instance *roomInstance, deletes int64) bool {
	if instance == nil || !instance.cursor.outlivedDelete(deletes) {
		return false
	}
	instance.cursor.dropRefused()
	s.refuseDeletedDocumentAppend(room, instance)
	return true
}

func (s *Service) evictRefusedInstance(ctx context.Context, room string, target websocket.RoomHandle) {
	err := s.retryRoomEviction(ctx, func(attempt context.Context) error {
		var eviction roomEvictionState
		return s.srv.closeOwned(attempt, room, target, func() bool {
			var owned bool
			eviction, owned = s.invalidateForEviction(room, target)
			return owned
		}, func(err error) error { return s.forgetEvicted(room, eviction, err) })
	})
	if err != nil {
		s.log().Error("dispatch: close the editor room whose append was refused", "room", room, "error", err)
		return
	}
	if s.srv.LookupRoom(room) == target {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	var owed bool
	if err := s.queryFrom(ctx).QueryRow(ctx, `
		select exists (
			select from doc_settlements_pending p
			where p.artifact_id = $1
				and not exists (
					select from artifact_deletions d where d.artifact_id = p.artifact_id and d.deleted_at is not null
				)
				and not exists (
					select from artifact_retirements r where r.artifact_id = p.artifact_id
				)
		)
	`, room).Scan(&owed); err != nil {
		s.log().Error("dispatch: read whether the refused editor room still owes a settlement", "room", room, "error", err)
		return
	}
	if owed {
		s.scheduleSettle(room)
	}
}

func (s *Service) closeRefusedAppendRoom(ctx context.Context, room string, instance *roomInstance, started time.Time) {
	var change issueRoomChange
	record := sync.OnceFunc(func() {
		if state := s.lockExistingState(room); state != nil {
			change = s.recordIssueChangeLocked(state, issueRead{open: false, at: started})
			s.unlockState(room, state)
		}
	})
	if instance == nil {
		record()
		if err := s.awaitSettlement(ctx, room); err != nil {
			s.log().Warn("dispatch: wait for a document's settlement before its room closes", "room", room, "error", err)
		}
	}
	owns := func(held *crdt.Doc) bool { return instance == nil || s.instanceOf(held) == instance }
	err := s.retryRoomEviction(ctx, func(attempt context.Context) error {
		return s.closePinnedRoom(attempt, room, owns, record)
	})
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room whose append was refused", "room", room, "error", err)
	}
	change.cancel()
}

func (s *Service) closeRoomOnReplacedHistory(room string, instance *roomInstance) {
	admitted := s.admit(&s.evictions)
	if !admitted {
		return
	}
	go func() {
		defer s.evictions.Done()
		live := s.srv.GetDoc(room)
		if live == nil || s.instanceOf(live) != instance {
			return
		}
		if state := s.lockExistingState(room); state != nil {
			closing := state.closed
			s.unlockState(room, state)
			if closing {
				return
			}
		}
		ctx := poolguard.WithTransactionTracking(context.Background())
		closed, err := s.closeRoomBehindHead(ctx, room, live)
		for wait := time.Duration(0); errors.Is(err, errRoomCloseHeldOff) && !s.stopping.Load(); {
			wait = roomInUseBackoff.Next(wait)
			if err = clock.Real().Sleep(ctx, wait); err == nil {
				closed, err = s.closeRoomBehindHead(ctx, room, live)
			}
		}
		switch {
		case err != nil:
			if s.srv.GetDoc(room) == live {
				s.failRoom(room, fmt.Errorf("%w: room %s took a browser's update on a stored history replaced under it, and its close did not go through: %w",
					ErrRoomBehindHead, room, err))
			}
		case closed:
			s.log().Info("dispatch: closed a document room whose browser's update was stored on a history replaced under it", "room", room)
		}
	}()
}

type issueRoomChange struct {
	open    bool
	changed bool
	revoked []connectionIssueAdmission
}

func (s *Service) recordIssueChangeLocked(state *roomState, read issueRead) issueRoomChange {
	closed := state.closed
	state.recordIssueLocked(read)
	change := issueRoomChange{open: !state.closed, changed: closed != state.closed}
	for id, admission := range state.issueAdmissions {
		if admission.open != change.open {
			delete(state.issueAdmissions, id)
			change.revoked = append(change.revoked, admission)
		}
	}
	if change.changed && !change.open {
		state.roomGeneration = s.nextRoomGeneration()
		state.settleFailures = 0
		s.stopSettleTimer(state.settle)
	}
	return change
}

func (change issueRoomChange) closesRoom() bool {
	return change.changed || len(change.revoked) > 0
}

var errIssueAdmissionRevoked = errors.New("the document's issue closed or reopened")

func (change issueRoomChange) cancel() {
	for _, admission := range change.revoked {
		if admission.cancel != nil {
			admission.cancel(storeHoldClose{cause: errIssueAdmissionRevoked})
		}
	}
}

func (s *Service) setRoomIssueOpen(ctx context.Context, room string, read issueRead, notified bool) {
	load := s.currentLoad(room)
	s.issueSeams.beforeWake(room)
	state := s.lockExistingState(room)
	if state == nil {
		s.issueSeams.afterMissingRecord(room)
		if notified {
			s.closeRoomForIssue(ctx, room, load)
		}
		return
	}
	change := s.recordIssueChangeLocked(state, read)
	s.unlockState(room, state)
	if !change.closesRoom() {
		return
	}
	s.closeRoomForIssue(ctx, room, load)
	change.cancel()
	if !notified {
		s.hooks.countRecheckedIssueClose(room)
	}
}

func (s *Service) awaitSettlement(ctx context.Context, room string) error {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	settling := state.settling > 0
	s.unlockState(room, state)
	if !settling {
		return nil
	}
	return s.waitRoomSettlement(ctx, room)
}

func (s *Service) closePinnedRoom(ctx context.Context, room string, owns func(held *crdt.Doc) bool, beforeClose func()) error {
	return s.srv.closeWhenFree(ctx, room, func() error {
		if s.beforeRoomClosePin != nil {
			s.beforeRoomClosePin(room)
		}
		target := s.srv.LookupRoom(room)
		if target == (websocket.RoomHandle{}) {
			return websocket.ErrRoomNotFound
		}
		err := target.WithHold(ctx, func(held *websocket.RoomHold) error {
			doc := target.Doc()
			if doc == nil || !owns(doc) {
				return nil
			}
			if s.afterRoomClosePinned != nil {
				s.afterRoomClosePinned(room)
			}
			if s.srv.LookupRoom(room) != target {
				return nil
			}
			beforeClose()
			closed, err := s.srv.closeWithin(ctx, room, target, held)
			if closed {
				return nil
			}
			return err
		})
		if errors.Is(err, websocket.ErrRoomInUse) && s.stopping.Load() {
			return ErrServiceUnavailable
		}
		return err
	})
}

func (s *Service) closeRoomForIssue(ctx context.Context, room string, load *roomLoad) {
	if load == nil {
		return
	}
	if err := s.awaitSettlement(ctx, room); err != nil {
		s.log().Warn("dispatch: wait for a document's settlement before its room closes", "room", room, "error", err)
	}
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	owns := func(*crdt.Doc) bool { return s.currentLoad(room) == load }
	if err := s.closePinnedRoom(ctx, room, owns, func() {}); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room of an issue that closed or reopened",
			"room", room, "error", err)
	}
}

func (s *Service) Evict(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	eviction, _ := s.invalidateForEviction(artifactID, websocket.RoomHandle{})
	return s.evictRoom(ctx, artifactID, eviction)
}

func (s *Service) evictFailed(ctx context.Context, room string, eviction roomEvictionState, target websocket.RoomHandle) error {
	ownsFailure := func() bool {
		eviction.state.mu.Lock()
		defer eviction.state.mu.Unlock()
		return !eviction.state.released && eviction.ownsFailureLocked()
	}
	gone := func() bool {
		return target == (websocket.RoomHandle{}) || s.srv.LookupRoom(room) != target
	}
	if gone() {
		if !ownsFailure() {
			return nil
		}
		return s.forgetEvicted(room, eviction, nil)
	}
	err := s.srv.closeOwned(ctx, room, target, ownsFailure,
		func(err error) error { return s.forgetEvicted(room, eviction, err) })
	if err != nil && gone() && ownsFailure() {
		return s.forgetEvicted(room, eviction, nil)
	}
	return err
}

var removedRoomBackoff = retry.Backoff{Base: time.Second, Cap: 30 * time.Second}

func (s *Service) retryRoomEviction(ctx context.Context, close func(context.Context) error) error {
	var delay time.Duration
	for {
		attempt, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
		err := close(attempt)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || s.stopping.Load() || ctx.Err() != nil {
			return err
		}
		delay = removedRoomBackoff.Next(delay)
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
			if s.stopping.Load() {
				return err
			}
		case <-s.evictionRetriesDone:
			timer.Stop()
			return err
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

type roomEvictionState struct {
	state      *roomState
	failedDone <-chan struct{}
}

func (e roomEvictionState) ownsFailureLocked() bool {
	return e.failedDone != nil && e.state.failed != nil && e.state.failedDone == e.failedDone
}

func (s *Service) invalidateForEviction(room string, expected websocket.RoomHandle) (roomEvictionState, bool) {
	state := s.lockExistingState(room)
	if state != nil {
		defer s.unlockState(room, state)
	}
	if expected != (websocket.RoomHandle{}) && s.srv.LookupRoom(room) != expected {
		return roomEvictionState{}, false
	}
	if state == nil {
		return roomEvictionState{}, true
	}
	state.roomGeneration = s.nextRoomGeneration()
	state.settleFailures = 0
	s.stopSettleTimer(state.settle)
	return roomEvictionState{state: state, failedDone: state.failedDone}, true
}

func (s *Service) evictRoom(ctx context.Context, room string, eviction roomEvictionState) error {
	return s.forgetEvicted(room, eviction, s.srv.closeRoom(ctx, room, true))
}

func (s *Service) forgetEvicted(room string, eviction roomEvictionState, err error) error {
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		return fmt.Errorf("evict live document: %w", err)
	}
	if s.afterRoomClosed != nil {
		s.afterRoomClosed(room)
	}
	if state := eviction.state; state != nil {
		state.mu.Lock()
		if !state.released {
			if eviction.ownsFailureLocked() {
				s.handOverFailedRoomLocked(room, state)
			} else {
				s.releaseIfUnusedLocked(room, state)
			}
		}
		state.mu.Unlock()
	}
	return nil
}

func (s *Service) delayObserver() {
	if delay := s.safeDeleteHooks.ObserverDelay(); delay > 0 {
		time.Sleep(delay)
	}
}

func (s *Service) failRoom(room string, cause error) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	s.failRoomLocked(room, state, cause)
}

func (s *Service) failRoomLocked(room string, state *roomState, cause error) {
	if state.failed != nil {
		return
	}
	s.log().Warn("dispatch: a document room failed", "room", room, "error", roomFailureClass(cause), roomFailureSQLState(cause))
	state.failed = cause
	s.hooks.countRoomFailure(room)
	state.failedDone = make(chan struct{})
	done := state.failedDone
	eviction := roomEvictionState{state: state, failedDone: done}
	target := s.srv.LookupRoom(room)
	state.roomGeneration = s.nextRoomGeneration()
	s.stopSettleTimer(state.settle)
	failed := s.instanceOf(target.Doc())
	failed.failDelivery(cause)
	s.purgeSuppressedPersistence(room)
	state.shadow = nil
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		if s.beforeFailedEviction != nil {
			s.beforeFailedEviction(room)
		}
		frameCtx, cancel := context.WithTimeout(context.Background(), store.ServerTransactionBound)
		s.awaitCloseFrames(frameCtx, room, failed)
		cancel()
		err := s.retryRoomEviction(context.Background(), func(ctx context.Context) error {
			return s.evictFailed(ctx, room, eviction, target)
		})
		if err != nil {
			s.log().Warn("dispatch: a failed document room's eviction failed", "room", room, "error", err)
		}
		close(done)
	}()
}

func (s *Service) awaitRoomRecovery(ctx context.Context, room string) error {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	failure := state.failed
	done := state.failedDone
	s.unlockState(room, state)
	if failure == nil {
		return nil
	}
	if ledgerFrom(ctx).inTransaction() {
		s.log().Warn("dispatch: refuse a transaction's operation on a failed document room",
			"room", room, "error", roomFailureClass(failure), roomFailureSQLState(failure))
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, failure)
	}
	if ctx.Value(withoutRecoveryWait{}) != nil {
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, failure)
	}
	select {
	case <-done:
		return s.roomFailure(room)
	case <-ctx.Done():
		return ctx.Err()
	}
}

type withoutRecoveryWait struct{}

func WithoutRecoveryWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutRecoveryWait{}, true)
}

func (s *Service) queryFrom(ctx context.Context) store.Queryer {
	if tx, ok := txFromContext(ctx); ok {
		return tx
	}
	return s.store.Pool
}

func (s *Service) issueOpen(ctx context.Context, q store.Queryer, artifactID string) (bool, error) {
	var open bool
	if err := q.QueryRow(ctx, `
		select coalesce(i.closed_at is null, true)
		from artifacts a left join issues i on i.key = a.issue_key
		left join artifact_deletions d on d.artifact_id = a.id
		where a.id = $1 and a.kind = 'doc' and d.deleted_at is null
	`, artifactID).Scan(&open); err != nil {
		return false, fmt.Errorf("check document issue: %w", err)
	}
	return open, nil
}

func readLiveDeletes(ctx context.Context, q store.Queryer, artifactID string) (int64, error) {
	deletes, marked, err := readDeletes(ctx, q, artifactID)
	switch {
	case err != nil:
		return 0, err
	case marked:
		return 0, fmt.Errorf("read the live document's count of deletes: the document is marked deleted: %w", pgx.ErrNoRows)
	}
	return deletes, nil
}

func (s *Service) waitForPendingUpdates(ctx context.Context, room string) error {
	return s.waitForRoomIdle(ctx, room, (*roomState).pendingLocked)
}

func (s *Service) waitForDurableAppends(ctx context.Context, room string) error {
	return s.waitForRoomIdle(ctx, room, (*roomState).appendingLocked)
}

func (s *Service) waitForRoomIdle(ctx context.Context, room string, busy func(*roomState) bool) error {
	for flushed := false; ; flushed = true {
		state := s.lockExistingState(room)
		if state == nil {
			return nil
		}
		if !flushed {
			state.appendsFlushed = time.Now()
			state.appendLinger.wake()
		}
		if !busy(state) {
			s.unlockState(room, state)
			return nil
		}
		idle := state.idle.wait()
		state.appendWaiters++
		state.appendLinger.wake()
		s.unlockState(room, state)
		var err error
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-idle:
		}
		state.mu.Lock()
		state.appendWaiters--
		s.unlockState(room, state)
		if err != nil {
			return err
		}
		s.settlementWokeUp(room)
	}
}

func (s *Service) shuttingDown(room string) bool {
	_, ok := s.shutdownRooms.Load(room)
	return ok
}

var _ API = (*Service)(nil)
