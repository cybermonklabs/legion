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
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	Store                  *store.Store
	Persistence            VersionedStore
	Events                 *events.Broker
	Identity               identity.Identity
	Origins                text.Origins
	Settle                 time.Duration
	MarkWait               time.Duration
	UnrecordedMarkTTL      time.Duration
	MaxLiveRooms           int
	MaxDocConnections      int
	DeferBlockIndexBlocks  int
	TestHooks              bool
	SafeDeleteHooks        *safedeletehooks.Switches
	EditNoticeQuiet        time.Duration
	ShutdownDrainDeadline  clock.Deadline
	PeerWriteDeadline      clock.Deadline
	CloseFrameDeadline     clock.Deadline
	StoreDeliveryLimit     time.Duration
	PeerWriteQueueBytes    int64
	RoomQueryDeadline      clock.Deadline
	Clock                  clock.Clock
	BuildCommit            string
	RoomIdleTimeout        time.Duration
	CloseMargin            time.Duration
	Logger                 *slog.Logger
	Dedicated              func(ctx context.Context, applicationName string) (*pgx.Conn, error)
	Horizon                *store.PurposePool
	Budget                 store.Budget
	SettlementResumePeriod time.Duration
	// kept for one release: decisions-step
	NoCompactionQueue bool
}

// a settlement reads (storeParkedEntry). AppendRoomUpdatesTx appends such a run inside a durable
type VersionedStore interface {
	persistence.VersionedPersistence
	AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error)
	AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (first persistence.Version, err error)
	AppendParkedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error)
	AppendGuardedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, [][2]uint64, error)
	AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *RoomFlush, updates []BrowserUpdate) (first persistence.Version, stored int, err error)
	AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error)
	RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, seed []byte) (RebuildReport, error)
	Head(ctx context.Context, room string) (persistence.Version, error)
	DocumentStamp(ctx context.Context, room string) (DocumentStamp, error)
	DocumentStamps(ctx context.Context, rooms []string) ([]DocumentStamp, error)
	LoadDocument(ctx context.Context, room string) (LoadedDocument, error)
	compactRoom(ctx context.Context, room string, rule compactRule, wait bool) (compactResult, error)
	pgVersioned() *PgVersioned
}

type Service struct {
	srv                         *roomServer
	store                       *store.Store
	persistence                 VersionedStore
	pools                       documentPools
	dedicated                   func(ctx context.Context, applicationName string) (*pgx.Conn, error)
	horizonPool                 *store.PurposePool
	owned                       []*store.PurposePool
	events                      *events.Broker
	identity                    identity.Identity
	origins                     text.Origins
	formGate                    atomic.Pointer[FormGate]
	settle                      time.Duration
	resumePeriod                time.Duration
	markWait                    time.Duration
	unrecordedMarkTTL           time.Duration
	editNoticeQuiet             time.Duration
	shutdownDrain               clock.Deadline
	clock                       clock.Clock
	excerptClock                clock.Clock
	buildCommit                 string
	markingRule                 int
	blockIndexBound             int
	horizonOnce                 sync.Once
	eventHorizon                *events.Horizon
	objectPassFinished          atomic.Int64
	maxPendingItems             int
	afterEditNoticeIDs          func(ids []string)
	afterEditNoticeRead         func(artifactID string)
	rooms                       sync.Map
	shutdownRooms               sync.Map
	nextConnection              atomic.Uint64
	stopping                    atomic.Bool
	quiescing                   atomic.Bool
	afterSettleWarm             func(room string)
	afterSettleLock             func(room string)
	beforeAwarenessWatch        func(room string, aw *awareness.Awareness)
	beforeAwarenessRecord       func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAwarenessAnswerRecord func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	beforeAwarenessResolve      func(room string, batch map[uint64]awarenessEntry)
	beforeSettleStart           func(room string)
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
	afterSettleVersionRead      func(room string)
	afterSettleVersionWrite     func(room string) error
	afterBlockIndexWrite        func(artifactID string) error
	afterExcerptRead            func(artifactID string)
	afterExcerptLock            func(artifactID string)
	taskProgressTest            *taskProgressTest
	beforeSettleCommit          func(room string)
	beforeObserveUpdate         func(room string)
	afterCreditUpdate           func(room string)
	afterLiveCommit             func(room string)
	beforeFlushMeasure          func(room string)
	afterBackfillRead           func(room string)
	afterPublishRefused         func(room string)
	afterStateLookup            func(room string)
	beforeCloseBehindHeadLock   func(room string)
	afterRoomCloseReserved      func(room string)
	afterRoomClosePinned        func(room string)
	afterRoomClosed             func(room string)
	beforeFailedEviction        func(room string)
	awaitingCloseFrames         func(room string)
	beforeRefusedAppendClose    func(room string)
	beforeParkedAppend          func(room string)
	awaitingParkedAppends       func()
	betweenCloseSnapshotReads   func(room string)
	settlementWoke              func(room string)
	admissionRendered           func(room string)
	afterSocketIssueRead        func(room string)
	afterLoadDeletesRead        func(room string)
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
	conditionalGates            sync.Map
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
	appendFigures               roomAppendFigures
	holdTimings                 holdTimings
	settlementWakeups           atomic.Uint64
	warmingAppends              atomic.Bool
	hooks                       *testHooks
	safeDeleteHooks             *safedeletehooks.Switches
	storeDelivery               time.Duration
	compactions                 *compactionQueue
	processID                   string
	roomSyncSender              *roomSyncSender
	catchUps                    *roomCatchUps
	awarenessRelay              *awarenessRelay
	roomQueries                 *roomQueries
	hostname                    string
	logger                      *slog.Logger
	beforePeerApply             func(room string)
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
	if owner.IssueKey == nil {
		if err := store.LockOwnerAndRead(ctx, tx, store.ArtifactOwner(artifactID), `
			select exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null),
				exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
			from artifacts a where a.id = $1 and a.issue_key is null
		`, []any{artifactID}, &owner.Removed, &owner.Retired); err != nil {
			return artifactOwner{}, false, fmt.Errorf("lock and read document artifact: %w", err)
		}
	} else if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(*owner.IssueKey), `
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
	err := s.srv.Apply(ctx, room, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		unsubscribe := doc.OnUpdate(func(update []byte, updateOrigin any) {
			if updateOrigin == origin {
				updates = append(updates, append([]byte(nil), update...))
			}
		})
		defer unsubscribe()
		mutationErr = mutate(doc)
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
	slot := s.prepareSuppressedPersistence(room)
	origin := &identityClosureOrigin{slot: slot}
	updates, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		if want != nil && doc != want {
			return errRoomReplaced
		}
		release, open := s.srv.holdOpen(room, doc)
		if !open {
			return errRoomReplaced
		}
		defer release()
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
	if deps.Store != nil && deps.Dedicated == nil {
		panic("docs.New: Deps.Dedicated is required with a Store: it dials the room sync's NOTIFY sender from the process's listener pool (cmd/dispatch passes a dial of store.Dedicated on its own, going/eval's seed one on its seed's listener pool, a test storetest.Dedicated)")
	}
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
	readBudget := readBudgetFor(debug.SetMemoryLimit(-1))
	processID := uuid.NewString()
	persist := deps.Persistence
	var owned []*store.PurposePool
	if persist == nil {
		pg := newPgVersioned(deps.Store, deps.Budget)
		pg.processID = processID
		pg.closeMargin = cmp.Or(deps.CloseMargin, closeMargin)
		pg.logger = deps.Logger
		persist = pg
		owned = append(owned, pg.pools.compaction, pg.pools.roomAppends, pg.pools.rooms)
	}
	horizonPool := deps.Horizon
	if deps.Store != nil && horizonPool == nil {
		horizonPool = store.NewPurposePool(deps.Store.Pool, events.HorizonPurpose)
		owned = append(owned, horizonPool)
	}
	service := &Service{
		store:             deps.Store,
		persistence:       persist,
		pools:             persist.pgVersioned().pools,
		dedicated:         deps.Dedicated,
		horizonPool:       horizonPool,
		owned:             owned,
		processID:         processID,
		events:            deps.Events,
		identity:          deps.Identity,
		origins:           deps.Origins,
		settle:            settle,
		resumePeriod:      deps.SettlementResumePeriod,
		markWait:          markWait,
		now:               time.Now,
		markTimer:         markTimerOn(deps.Clock),
		timers:            make(map[uint64]clock.Timer),
		unrecordedMarkTTL: unrecordedMarkTTL,
		editNoticeQuiet:   editNoticeQuiet,
		clock:             serviceClock,
		excerptClock:      deps.Clock,
		shutdownDrain:     deps.ShutdownDrainDeadline,
		buildCommit:       deps.BuildCommit,
		markingRule:       refs.BlockIndexMarkingRule,
		blockIndexBound:   blockIndexBound,
		reads:             newDocumentReads(readBudget),
		roomCap:           roomCap,
		connectionCap:     connectionCap,
		maxPendingItems:   maxUpdateItems,
		logger:            deps.Logger,
		safeDeleteHooks:   deps.SafeDeleteHooks,
		storeDelivery:     cmp.Or(deps.StoreDeliveryLimit, documentStoreDeliveryLimit),
	}
	service.log().Info("dispatch: document rooms' limits", "read_budget_bytes", readBudget,
		"max_live_rooms", roomCap, "max_doc_connections", connectionCap)
	service.catchUps = newRoomCatchUps(service)
	service.roomSyncSender = newRoomSyncSender(service)
	service.awarenessRelay = newAwarenessRelay(service)
	service.roomQueries = newRoomQueries(service)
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
	if deps.TestHooks {
		service.hooks = newTestHooks()
	}
	service.compactions = startCompactionQueue(serviceClock, service.compactionStep)
	if deps.NoCompactionQueue {
		service.compactions.shutDown()
	}
	note := service.noteStoredUpdates
	persist.pgVersioned().noteStored.Store(&note)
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
	rooms, roomAppends := s.RoomPoolStats()
	figures.Pools = RoomPoolFigures{RoomAppends: poolFigures(roomAppends), Rooms: poolFigures(rooms)}
	return figures
}

// RoomPools is the rooms pool and the room-appends pool of the store the service loads and appends
// through (RoomsPurpose, RoomAppendsPurpose): a caller that counts the connections in use beside
// the shared pool's counts these (store.ConnectionUseOf), as cmd/dispatch's shutdown does.
func (s *Service) RoomPools() (rooms, roomAppends *store.PurposePool) {
	return s.pools.rooms, s.pools.roomAppends
}

// RoomPoolStats is the rooms and the room-appends pools' Stat (RoomPools), each nil while its pool
// has not been opened: reading them opens neither, so a reader of the room figures costs no
// connection.
func (s *Service) RoomPoolStats() (rooms, roomAppends *pgxpool.Stat) {
	return s.pools.rooms.Stat(), s.pools.roomAppends.Stat()
}

// PoolStats reports the rooms, room-appends and compaction pools' statistics.
// An unopened pool reports nil; reading its statistics opens no pool or connection.
func (s *Service) PoolStats() (rooms, roomAppends, compaction *pgxpool.Stat) {
	_, _ = s.pools.compaction.Open()
	return s.pools.rooms.Stat(), s.pools.roomAppends.Stat(), s.pools.compaction.Stat()
}

// CompactionPool returns the pool used for document compaction.
func (s *Service) CompactionPool() *store.PurposePool { return s.pools.compaction }

// ClosePools closes the purpose pools New declared itself (Service.owned) - the document pools of
// the store it built, and the event horizon pool where Deps gave none - together
// (store.ClosePurposePools): none takes new work once the close begins, and it returns once every
// connection of each in use has come back. A pool the caller handed it is the caller's to close.
// Shutdown calls it once its drain is done; a caller that drains with Drain, so that the requests
// it still serves keep reading documents, calls it once nothing it serves can use them, before the
// shared pool closes (cmd/dispatch's closePool). Closing twice does nothing more.
func (s *Service) ClosePools() {
	store.ClosePurposePools(s.owned...)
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

// ShutdownDrainBudget bounds the part of Drain that waits on document work - each room's durable
// appends landing, and the settlements owed - inside whatever deadline its caller
// passes. It is sized 5 s short of the document service's own budget (cmd/dispatch's
// documentShutdownTimeout), so a burst of writes still landing when Drain begins - not only the
// ones already queued - has room to finish: the live durableAppends counter waits for every append
// a room's writer records, whenever Drain's scan found the room, not just the ones it already
// held. A settlement it cuts short, and the close of its room's editors that follows it, get what
// is left of the caller's deadline, so a caller's deadline has to exceed it. The budget runs on
// Deps.Clock, the real clock in production. Deps.ShutdownDrainDeadline, which only a test process
// sets, ends the drain at that wall-clock moment instead, measured and armed on the wall clock
// whatever Deps.Clock is, as socketWriteTimeout arms the socket deadlines.
const ShutdownDrainBudget = 9 * time.Second

// Shutdown stops the service: it drains it (Drain), then closes the pools it declared
// (ClosePools). A drain that ends in an error can leave a worker holding a connection of those
// pools, and closing a pool waits for every connection of it in use, so the pools then close
// behind Shutdown's return, once their connections have come back.
func (s *Service) Shutdown(ctx context.Context) error {
	if shutdownStartedHook != nil {
		shutdownStartedHook(s)
	}
	defer func() {
		if shutdownServiceHook != nil {
			shutdownServiceHook(s)
		}
	}()
	if err := s.Drain(ctx); err != nil {
		go s.ClosePools()
		return err
	}
	s.ClosePools()
	return nil
}

// Drain stops queued settlements and runs one worker per loaded room inside the drain budget:
// it waits for the room's durable appends to land, reads whether the room's document owes a
// settlement, settles it if so, and closes the editors connected to the room once that settlement
// has returned. Drain then joins the settlements and evictions already running and flushes
// ygo's document persistence workers. It leaves the service's pools open (ClosePools).
//
// Each room spends the budget on its own work alone: a room whose append is slow to store, or
// whose editor keeps sending updates, leaves only its own settlement to the next process, never
// another room's, and Drain returns that room's drain error. A room with an editor connected
// is settled while it is still loaded and only then closed: ygo's CloseRoom evicts the room as it
// closes its peers, and a settlement does not load a room during shutdown, so a room closed first
// would leave its settlement to the next process. An edit made while its room settles is left to
// that process too. The one load Drain makes is for a document whose settlement this process
// had armed when Drain found it: a cold write (publishLiveWrite) arms one with no room
// resident, and its timer would have loaded the room when it fired, so Drain's settlement of
// that document loads the room in the timer's place (settleRoomWithin's mayLoad).
//
// A settlement the budget cuts short is not lost. Its database work is cancelled and its
// transaction rolls back, and the pending-settlement row the document's updates wrote
// (markSettlementPending) arms it again on the room's next load (onLoadDocument) or at the next
// resumption (RunSettlementResumption). For each document that owed a settlement Drain logs
// whether it settled or was left to resume; once the caller's deadline has passed it cannot read
// that back, and its error names those documents.
//
// The compaction queue takes no note and starts no compaction once Drain begins, and drops the
// documents it held, which a later process compacts. A compaction already running finishes within
// ctx, and is cancelled once ctx ends; either way Drain returns only after the queue's worker
// has, so nothing of it outlives the store's pools, which its caller closes next.
func (s *Service) Drain(ctx context.Context) error {
	defer func() {
		_ = s.awarenessRelay.Close()
		s.roomSyncSender.close()
	}()
	s.compactions.shutDown()
	defer s.compactions.awaitStopped(ctx)
	type loadedRoom struct {
		name       string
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
		loaded = append(loaded, loadedRoom{
			name: name, generation: state.roomGeneration, connected: len(state.connected) > 0,
			armed: s.isSettleTimerArmed(state.settle),
		})
		state.mu.Unlock()
		return true
	})
	s.stopAllSettleTimers()
	drainClock := s.clock
	if !s.shutdownDrain.IsZero() {
		drainClock = clock.Real()
	}
	drainCtx, cancelDrain := s.shutdownDrain.WithTimeout(drainClock, ctx, ShutdownDrainBudget)
	defer cancelDrain()
	rooms := make([]string, 0, len(loaded))
	for _, room := range loaded {
		rooms = append(rooms, room.name)
	}
	var (
		mu       sync.Mutex
		owed     = make(map[string]bool, len(loaded))
		drainErr error
		workers  duty.Work
	)
	for _, room := range loaded {
		workers.Go(func() {
			settles := false
			if err := s.waitForDurableAppends(drainCtx, room.name); err != nil {
				s.log().Warn("dispatch: stop document settlement before durable append drain", "room", room.name, "error", err)
				mu.Lock()
				drainErr = err
				mu.Unlock()
			} else if owes, err := settlementPending(drainCtx, s.store.Pool, room.name); err != nil {
				s.log().Warn("dispatch: read whether the document owes a settlement before shutdown", "room", room.name, "error", err)
				settles = true
			} else {
				mu.Lock()
				owed[room.name] = owes
				mu.Unlock()
				settles = owes
			}
			if settles {
				s.followUpSettlement(room.name, s.settleRoomWithin(drainCtx, room.name, room.generation, room.armed))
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

func (s *Service) Quiesce(ctx context.Context) error {
	defer s.compactions.pause(ctx)()
	s.quiescing.Store(true)
	defer s.quiescing.Store(false)
	s.stopAllSettleTimers()
	var firstErr error
	s.rooms.Range(func(key, value any) bool {
		room := key.(string)
		state := value.(*roomState)
		state.mu.Lock()
		state.roomGeneration = s.nextRoomGeneration()
		s.stopSettleTimer(state.settle)
		state.settleFailures = 0
		state.lastActor = nil
		state.unsettled = false
		state.mu.Unlock()
		if err := s.evictRoom(ctx, room, state); err != nil && firstErr == nil {
			firstErr = err
		}
		return true
	})
	s.waitSettles(ctx)
	s.waitEvictions(ctx)
	s.rooms.Range(func(key, value any) bool {
		room := key.(string)
		state := value.(*roomState)
		state.mu.Lock()
		if !state.released && s.srv.GetDoc(room) == nil && state.settling == 0 && !s.isSettleTimerArmed(state.settle) {
			state.lastActor = nil
			state.unsettled = false
		}
		s.unlockState(room, state)
		return true
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}

func (s *Service) scheduleSettle(room string) {
	if s.stopping.Load() || s.quiescing.Load() || s.shuttingDown(room) {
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
	if s.stopping.Load() || s.quiescing.Load() || s.shuttingDown(room) || state.failed != nil {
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
	due := s.clock.Now().Add(delay)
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
	state.settle, state.settleDue = timer, due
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
	counted := state.roomGeneration == generation
	fails := counted && state.settleFailures+1 >= maxSettleFailures
	switch {
	case errors.Is(err, errRoomReplaced):
		s.log().Info("dispatch: document settlement wrote nothing into a replaced room", "room", room, "error", err)
	default:
		s.log().Error("dispatch: settle document", "room", room, "error", LoggedError(err))
	}
	if !counted {
		return
	}
	state.settleFailures++
	if fails {
		s.failRoomLocked(room, state, fmt.Errorf("document settlement failed %d times: %w", state.settleFailures, err))
		return
	}
	s.scheduleSettleLocked(room, state)
}

func ArtifactVersionEventPayload(
	artifactID, name string,
	version model.Version,
	diff *string,
	changes model.ReferenceChanges,
) map[string]any {
	payload := map[string]any{"artifact_id": artifactID, "name": name, "version": version}
	if diff != nil {
		payload["diff"] = *diff
	}
	model.NameReferenceChanges(payload, changes)
	return payload
}

func stampBlockIDs(doc *crdt.Doc, origin any, at func()) (*pmdoc.Node, int, []stampedAsk, error) {
	minted := 0
	var stamped []stampedAsk
	tree, err := rewriteLiveWith(doc, origin, func(live *pmdoc.Node) bool {
		if at != nil {
			at()
		}
		before := askBlockOrder(live)
		minted = pmdoc.EnsureBlockIDsCount(live)
		if minted > 0 && len(before) > 0 {
			stamped = stampedAskBlocks(before, askBlockOrder(live))
		}
		return minted > 0
	}, writeJudged)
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
	case settleEnded, settleRoomFailed, settleReloaded:
	}
}

func (s *Service) commitSettlement(ctx context.Context, tx pgx.Tx, ledger *Ledger, room string, committed authorCapture, ended func(error)) (advanced bool, err error) {
	captures := []roomCapture{{room: room, capture: committed}}
	var appended []persistence.Version
	if flush := ledger.flushFor(room); flush != nil {
		appended = flush.appended(nil)
		advanceRoomCursorThrough(flush.cursor, appended)
		advanced = len(appended) > 0
		captures = append(captures, flushCapture(flush))
	}
	ledger.flushes = nil
	if s.beforeSettleCommit != nil {
		s.beforeSettleCommit(room)
	}
	s.safeDeleteHooks.AwaitSettlementCommit(ctx, room)
	if err := s.commitConsuming(ctx, tx, captures, ended); err != nil {
		return advanced, err
	}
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
	closed, err = s.closeReservedRoom(ctx, reservation)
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

func (s *Service) closeRoomInstance(ctx context.Context, room string, live *crdt.Doc) (closed bool, err error) {
	if s.srv.GetDoc(room) != live {
		return false, nil
	}
	var closeErr error
	err = s.srv.Apply(withOwnerVerified(WithoutRecoveryWait(ctx)), room, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if held != live {
			return
		}
		if s.afterRoomClosePinned != nil {
			s.afterRoomClosePinned(room)
		}
		closed, closeErr = s.srv.closeInstance(room, live)
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return false, err
	}
	return closed, closeErr
}

func currentUpdateCursor(ctx context.Context, q store.Queryer, artifactID string) (int64, error) {
	var cursor int64
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("read document update cursor: %w", err)
	}
	return cursor, nil
}

func currentHeadAndDeletes(ctx context.Context, q store.Queryer, artifactID string) (head, deletes int64, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0), (select coalesce(max(d.delete_count), 0) from artifact_deletions d where d.artifact_id = $1)
		from doc_updates where artifact_id = $1
	`, artifactID).Scan(&head, &deletes); err != nil {
		return 0, 0, fmt.Errorf("read document update cursor: %w", err)
	}
	return head, deletes, nil
}

func transactionHead(ctx context.Context, tx pgx.Tx, artifactID string) (int64, error) {
	if pending := pendingRoomOf(ctx, tx, artifactID); pending != nil {
		return pending.head, nil
	}
	return currentUpdateCursor(ctx, tx, artifactID)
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

func referenceSource(event model.Event, artifactID string) (string, string, bool) {
	switch event.Type {
	case "artifact.version":
		return "artifact", artifactID, true
	case "ask.opened":
		if opened, ok := event.Payload.(model.AskEventPayload); ok {
			return "ask", opened.Ask.ID, true
		}
	case "ask.edited":
		if edit, ok := event.Payload.(model.AskEditEventPayload); ok {
			return "ask", edit.Ask.ID, true
		}
	}
	return "", "", false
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
		_, minted, stampRenamed, err := stampBlockIDs(doc, origin, nil)
		report.Stamped = minted
		renamed = stampRenamed
		return err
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
		s.discardSuppressedPersistence(artifactID, slot)
		s.failRoom(artifactID, err)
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
	tx, err := s.store.Pool.Begin(storeCtx)
	if err != nil {
		return abandon(fmt.Errorf("begin document transaction: %w", err))
	}
	defer tx.Rollback(storeCtx)
	if err := lockDocumentRoom(storeCtx, tx, artifactID); err != nil {
		return abandon(fmt.Errorf("lock document room: %w", err))
	}
	if err := ledger.storeRepair(storeCtx, tx, artifactID, cursor, update); err != nil {
		return abandon(fmt.Errorf("append identity update: %w", err))
	}
	if err := recordStampedAskAuthors(storeCtx, tx, artifactID, renamed, carried); err != nil {
		return abandon(err)
	}
	if _, err := s.commitSettlement(storeCtx, tx, ledger, artifactID, authorCapture{}, nil); err != nil {
		return abandon(fmt.Errorf("commit identity update: %w", err))
	}
	s.finishSuppressedPersistence(slot, update)
	return report
}

func (s *Service) stopAccepting() {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	s.stopping.Store(true)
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

type roomIssueState struct {
	room string
	open bool
}

const issueDocumentsStatement = `
	select a.id::text, i.closed_at is null
	from artifacts a join issues i on i.key = a.issue_key
	where a.issue_key = $1 and a.kind = 'doc'`

const residentIssuesStatement = `
	select a.id::text, coalesce(i.closed_at is null, true)
	from artifacts a left join issues i on i.key = a.issue_key
	where a.id = any($1::uuid[]) and a.kind = 'doc'`

func (s *Service) readRoomIssueStates(ctx context.Context, sql string, arg any) ([]roomIssueState, error) {
	rows, err := s.store.Pool.Query(ctx, sql, arg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (roomIssueState, error) {
		var state roomIssueState
		err := row.Scan(&state.room, &state.open)
		return state, err
	})
}

func (s *Service) issueOpenChanged(ctx context.Context, issueKey string) {
	states, err := s.readRoomIssueStates(ctx, issueDocumentsStatement, issueKey)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: read the open state of an issue's documents", "issue", issueKey, "error", err)
		}
		return
	}
	for _, state := range states {
		s.setRoomIssueOpen(ctx, state.room, state.open, true)
		s.hooks.countNotifiedIssueClose(state.room)
	}
}

func (s *Service) documentRemoved(ctx context.Context, artifactID string) {
	if err := s.CloseDeletedRoom(ctx, artifactID); err != nil && ctx.Err() == nil {
		s.log().Error("dispatch: close the editor room of a removed document", "artifact", artifactID, "error", err)
	}
}

// clears it. A document that build restored keeps its room unless it is still retired. A room of a
// document marked deleted has every socket closed first, each with its own code, before the room's
// eviction ends them (closeDeletedRoomSockets). Every close
func (s *Service) CloseDeletedRoom(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.roomHeld(artifactID) {
		return nil
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the close of a deleted document's room: %w", err)
	}
	defer tx.Rollback(ctx)
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	case !owner.Removed && !owner.Retired:
		return nil
	case owner.Removed:
		s.closeDeletedRoomSockets(artifactID)
	}
	return s.Evict(ctx, artifactID)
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

func (s *Service) recheckResidentIssues(ctx context.Context) {
	rooms := s.residentLoadedRooms()
	if len(rooms) == 0 {
		return
	}
	states, err := s.readRoomIssueStates(ctx, residentIssuesStatement, rooms)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: read the open state of the resident documents' issues", "rooms", len(rooms), "error", err)
		}
		return
	}
	for _, state := range states {
		s.setRoomIssueOpen(ctx, state.room, state.open, false)
	}
}

const residentArtifactsStatement = `select a.id::text from artifacts a where a.id = any($1::uuid[]) and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)`

func (s *Service) recheckRemovedRooms(ctx context.Context) {
	rooms := s.residentLoadedRooms()
	if len(rooms) == 0 {
		return
	}
	rows, err := s.store.Pool.Query(ctx, residentArtifactsStatement, rooms)
	var held []string
	if err == nil {
		held, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		if ctx.Err() == nil {
			s.log().Error("dispatch: read which of the resident documents still exist", "rooms", len(rooms), "error", err)
		}
		return
	}
	if len(held) == len(rooms) {
		return
	}
	stands := make(map[string]struct{}, len(held))
	for _, room := range held {
		stands[room] = struct{}{}
	}
	for _, room := range rooms {
		if _, there := stands[room]; !there {
			s.documentRemoved(ctx, room)
		}
	}
}

func (s *Service) refuseClosedIssueAppend(room string, instance *roomInstance) {
	s.closeRefusedAppend(room, instance, appendCloseIssue, fmt.Errorf("%w: the document's issue is closed", errStoreDropped))
}

func (s *Service) refuseDeletedDocumentAppend(room string, instance *roomInstance) {
	s.closeRefusedAppend(room, instance, appendCloseDelete, fmt.Errorf("%w: the document is deleted", errStoreDropped))
}

const (
	appendCloseNone uint32 = iota
	appendCloseIssue
	appendCloseDelete
	appendCloseAccess
)

func (s *Service) closeRefusedAppend(room string, instance *roomInstance, refusal uint32, cause error) {
	if instance == nil && refusal == appendCloseAccess {
		return
	}
	if refusal == appendCloseDelete {
		instance.failDeliveryForDelete(cause, s.safeDeleteHooks.EarlierPageClosedWith4410())
	} else {
		instance.failDelivery(cause)
	}
	if instance != nil && !instance.refusedAppendClose.CompareAndSwap(appendCloseNone, refusal) {
		return
	}
	if refusal == appendCloseIssue {
		state := s.lockExistingState(room)
		if state == nil {
			return
		}
		closed := state.closed
		s.unlockState(room, state)
		if !closed {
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
		if instance == nil {
			ctx := poolguard.WithTransactionTracking(context.Background())
			if refusal == appendCloseIssue {
				s.setRoomIssueOpen(ctx, room, false, true)
			} else {
				s.documentRemoved(ctx, room)
			}
			return
		}
		s.awaitCloseFrames(room, instance)
		if refusal == appendCloseIssue {
			s.closeRefusedAppendRoom(poolguard.WithTransactionTracking(context.Background()), room, instance)
		} else {
			s.evictRefusedInstance(room, instance)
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

func (s *Service) evictRefusedInstance(room string, instance *roomInstance) {
	var state *roomState
	err := s.srv.closeOwned(room,
		func() bool {
			if s.instanceOf(s.srv.GetDoc(room)) != instance {
				return false
			}
			state = s.invalidateForEviction(room)
			return true
		},
		func(err error) error { return s.forgetEvicted(room, state, err) })
	if err != nil {
		s.log().Error("dispatch: close the editor room whose append was refused", "room", room, "error", err)
	}
}

func (s *Service) closeRefusedAppendRoom(ctx context.Context, room string, instance *roomInstance) {
	var (
		snapshot closeSnapshot
		recorded bool
	)
	err := s.srv.closeOwned(room,
		func() bool {
			if s.instanceOf(s.srv.GetDoc(room)) != instance {
				return false
			}
			if !recorded {
				row := s.readCloseRowFacts(ctx, room)
				if s.betweenCloseSnapshotReads != nil {
					s.betweenCloseSnapshotReads(room)
				}
				if state := s.lockExistingState(room); state != nil {
					alreadyClosed := state.closed
					state.recordIssueLocked(issueRead{open: false, at: time.Now()})
					snapshot = s.closeRecordLocked(state, alreadyClosed)
					snapshot.row = row
					recorded = true
					s.unlockState(room, state)
				}
			}
			return true
		},
		func(err error) error { return err })
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room of an issue that closed or reopened; its browsers keep the admission they had",
			"room", room, "error", err)
	}
	if recorded {
		s.persistClosedLastActor(ctx, room, snapshot)
	}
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
		closed, err := s.closeRoomBehindHead(poolguard.WithTransactionTracking(context.Background()), room, live)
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

func (s *Service) setRoomIssueOpen(ctx context.Context, room string, open, notified bool) {
	var row settlementRowFacts
	if !open {
		row = s.readCloseRowFacts(ctx, room)
		if s.betweenCloseSnapshotReads != nil {
			s.betweenCloseSnapshotReads(room)
		}
	}
	state := s.lockExistingState(room)
	if state == nil {
		if notified {
			s.closeRoomForIssue(ctx, room)
		}
		return
	}
	matched := state.closed == !open
	state.recordIssueLocked(issueRead{open: open, at: time.Now()})
	if !notified && matched {
		s.unlockState(room, state)
		return
	}
	var (
		snapshot  closeSnapshot
		reopenSeq uint64
		reopened  bool
	)
	if open {
		state.closed = false
		if state.lastActor == nil {
			reopened, reopenSeq = true, state.creditSeq.Load()
		}
	} else {
		snapshot = s.closeRecordLocked(state, matched)
		snapshot.row = row
	}
	s.unlockState(room, state)
	if reopened {
		s.restoreLastActor(ctx, room, reopenSeq)
	}
	if !open {
		s.persistClosedLastActor(ctx, room, snapshot)
	}
	s.closeRoomForIssue(ctx, room)
	if !notified {
		s.hooks.countRecheckedIssueClose(room)
	}
}

type closeSnapshot struct {
	lastActor *model.Actor
	creditSeq uint64
	row       settlementRowFacts
}

func (s *Service) closeRecordLocked(state *roomState, alreadyClosed bool) closeSnapshot {
	if !alreadyClosed {
		state.roomGeneration = s.nextRoomGeneration()
		state.settleFailures = 0
		s.stopSettleTimer(state.settle)
	}
	return closeSnapshot{lastActor: state.lastActor, creditSeq: state.creditSeq.Load()}
}

const closeRowFactsTimeout = 2 * time.Second

func (s *Service) readCloseRowFacts(ctx context.Context, room string) settlementRowFacts {
	readCtx, cancel := context.WithTimeout(ctx, closeRowFactsTimeout)
	defer cancel()
	row, err := readSettlementRowFacts(readCtx, s.store.Pool, room)
	if err != nil {
		s.log().Error("dispatch: read a closing document's pending settlement for its latest edit source", "room", room, "error", err)
		return settlementRowFacts{}
	}
	return row
}

func (s *Service) persistClosedLastActor(ctx context.Context, room string, snapshot closeSnapshot) {
	persisted := snapshot.lastActor == nil
	if snapshot.lastActor != nil {
		written, err := s.persistLastActor(ctx, room, snapshot)
		if err != nil {
			s.log().Error("dispatch: record closing document's latest edit source", "room", room, "error", err)
		} else {
			persisted = written
		}
	}
	if persisted {
		s.lastActorPersisted(room, snapshot.creditSeq)
	}
}

func (s *Service) closeRoomForIssue(ctx context.Context, room string) {
	if err := s.srv.closeRoom(ctx, room, true); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room of an issue that closed or reopened; its browsers keep the admission they had",
			"room", room, "error", err)
	}
}

func (s *Service) restoreLastActor(ctx context.Context, room string, creditSeq uint64) {
	owed, lastActor, err := readOwedSettlement(ctx, s.store.Pool, room)
	if err != nil {
		s.log().Error("dispatch: restore a reopened document's latest edit source", "room", room, "error", err)
		return
	}
	if !owed || lastActor == nil {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	if !state.closed && state.lastActor == nil && state.creditSeq.Load() == creditSeq {
		state.lastActor = lastActor
		state.unsettled = true
	}
	s.unlockState(room, state)
}

func (s *Service) lastActorPersisted(room string, creditSeq uint64) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	if state.closed && state.creditSeq.Load() == creditSeq {
		state.lastActor = nil
		state.unsettled = false
	}
	s.unlockState(room, state)
}

func (s *Service) Evict(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.evictRoom(ctx, artifactID, s.invalidateForEviction(artifactID))
}

func (s *Service) evictFailed(room string, state *roomState) error {
	return s.srv.closeOwned(room,
		func() bool {
			state.mu.Lock()
			defer state.mu.Unlock()
			return !state.released
		},
		func(err error) error { return s.forgetEvicted(room, state, err) })
}

func (s *Service) invalidateForEviction(room string) *roomState {
	state := s.lockExistingState(room)
	if state != nil {
		state.roomGeneration = s.nextRoomGeneration()
		state.settleFailures = 0
		s.stopSettleTimer(state.settle)
		s.unlockState(room, state)
	}
	return state
}

func (s *Service) evictRoom(ctx context.Context, room string, state *roomState) error {
	return s.forgetEvicted(room, state, s.srv.closeRoom(ctx, room, true))
}

func (s *Service) forgetEvicted(room string, state *roomState, err error) error {
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		return fmt.Errorf("evict live document: %w", err)
	}
	if s.afterRoomClosed != nil {
		s.afterRoomClosed(room)
	}
	if state != nil {
		state.mu.Lock()
		if !state.released {
			if state.failed != nil {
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
	state.roomGeneration = s.nextRoomGeneration()
	s.stopSettleTimer(state.settle)
	s.purgeSuppressedPersistence(room)
	failed := s.liveInstance(room)
	failed.failDelivery(cause)
	state.shadow = nil
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		if s.beforeFailedEviction != nil {
			s.beforeFailedEviction(room)
		}
		s.awaitCloseFrames(room, failed)
		if err := s.evictFailed(room, state); err != nil {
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
		return nil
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
