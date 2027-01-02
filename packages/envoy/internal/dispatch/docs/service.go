package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
)

var (
	ErrIssueClosed        = errors.New("issue is closed")
	ErrServiceUnavailable = errors.New("document service unavailable")
	// ErrEarlierPageRefused refuses a write of text from an earlier page (webcaps.EarlierPage) made
	// at a count of deletes below the document's: the document has been deleted since, and the
	// page's code cannot see a delete, so its text can predate one. Nothing is written, and the page
	// keeps what it sent. The page reads EarlierPageRefusedMessage. A count above the document's is
	// ErrEarlierPageCountNotRead.
	ErrEarlierPageRefused = errors.New("an earlier page's text was refused: the document has been deleted since")
	// ErrEarlierPageCountNotRead refuses a write of text from an earlier page that names a count of
	// deletes above the document's. No read of the document printed that count, so the refusal does
	// not say the document was deleted. Nothing is written, and the page keeps what it sent. The page
	// reads EarlierPageCountNotReadMessage.
	ErrEarlierPageCountNotRead = errors.New("an earlier page's text was refused: it names a count of deletes above the document's")
	// ErrDocumentDeletedSinceRead refuses a write of caller content made at a count of deletes
	// below the document's, from any caller but an earlier page (ErrEarlierPageRefused): the
	// document has been deleted since the caller read the text it wrote against, and maybe
	// restored, so the write can carry what the delete took away. Nothing is written, and the
	// caller keeps what it sent. The caller reads DocumentDeletedSinceReadMessage. A count above
	// the document's is DeleteCountNotReadError.
	ErrDocumentDeletedSinceRead = errors.New("the write was refused: the document has been deleted since its text was read")
	errRoomReloading            = fmt.Errorf("%w: the document's room is reloading", ErrServiceUnavailable)
)

// EarlierPageRefusedMessage is what an earlier page reads, beside EARLIER_PAGE_REFUSED, when its
// write of text is made at a count of deletes below the document's (ErrEarlierPageRefused), or when
// its document socket is refused for a document deleted at least once.
const EarlierPageRefusedMessage = "This page was built before a document could be deleted and restored, and this document has been deleted since: nothing was written. Reload the page; what you typed stays in this browser."

// EarlierPageCountNotReadMessage is what an earlier page reads, beside EARLIER_PAGE_REFUSED, when
// its write of text names a count of deletes above the document's (ErrEarlierPageCountNotRead).
const EarlierPageCountNotReadMessage = "This page was built before a document could be deleted and restored, and this change names a count of deletes above the document's own, which no read of the document printed: nothing was written. Reload the page; what you typed stays in this browser."

// DocumentDeletedSinceReadMessage is what a caller reads, beside DOCUMENT_DELETED_SINCE_READ, when
// its write is refused for a document deleted since it read the text (ErrDocumentDeletedSinceRead).
const DocumentDeletedSinceReadMessage = "This document has been deleted since the text this change was made on was read, and may have been restored: nothing was written. Read the document again and make the change on what it holds now."

const maxSettleFailures = 3

const (
	maxRoomConnections = 1_000
	roomIdleTimeout    = time.Minute
)

const DefaultSettle = 2 * time.Second

type Deps struct {
	faultDeps
	Store                  *store.Store
	Persistence            VersionedStore
	Events                 *events.Broker
	Identity               identity.Identity
	Origins                text.Origins
	Settle                 time.Duration
	MarkWait               time.Duration
	UnrecordedMarkTTL      time.Duration
	MaxDocConnections      int
	OpenDocumentsLimit     int64
	DeferBlockIndexBlocks  int
	BlockIndexBatch        int
	TestHooks              TestHooks
	Rooms                  roombus.Transport
	RoomSeal               envoybus.RoomSeal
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
	ProcessID              string
	RoomIdleTimeout        time.Duration
	CloseMargin            time.Duration
	IssueSettleBudget      time.Duration
	Logger                 *slog.Logger
	Metrics                *metrics.Registry
	SettlementResumePeriod time.Duration
	RoomIdleClock          clock.Clock
}

type VersionedStore interface {
	persistence.VersionedPersistence
	AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error)
	AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (first persistence.Version, err error)
	AppendParkedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error)
	AppendGuardedUpdate(ctx context.Context, room string, update []byte, message *messageRecord) (persistence.Version, [][2]uint64, error)
	AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *RoomFlush, updates []BrowserUpdate) (first persistence.Version, stored []BrowserUpdate, err error)
	AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error)
	RebuildSource(ctx context.Context, room string) (RebuildSource, error)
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
// The readers of an open document's rendering share one build, by a flight of its own (residentRead)
// and not by singleflight: a reader finds that no build runs and takes its snapshot in one view of
// the document, and builds from it after that view. singleflight's Do would hold the view for the
// whole build, and its DoChan would take the snapshot in a later view.
type Service struct {
	issueSeams
	serviceSeams
	blockIndexSeams
	srv                 *roomServer
	store               *store.Store
	persistence         VersionedStore
	events              *events.Broker
	identity            identity.Identity
	origins             text.Origins
	formGate            atomic.Pointer[FormGate]
	settle              time.Duration
	resumePeriod        time.Duration
	markWait            time.Duration
	writerWait          time.Duration
	writerGrace         time.Duration
	unrecordedMarkTTL   time.Duration
	editNoticeQuiet     time.Duration
	shutdownDrain       clock.Deadline
	issueSettleBudget   time.Duration
	settlementLimits    settlementLimits
	clock               clock.Clock
	excerptClock        clock.Clock
	roomIdleClock       clock.Clock
	buildCommit         string
	markingRule         int
	blockIndexBound     int
	blockBatchSize      int
	excerptBatchSize    int
	blockPassRun        time.Duration
	blockPasses         blockPasses
	formsDutyIdle       time.Duration
	horizonOnce         sync.Once
	eventHorizon        *events.Horizon
	maxPendingItems     int
	historySizeLimit    time.Duration
	roomItemLimit       int
	rooms               sync.Map
	shutdownRooms       sync.Map
	nextConnection      atomic.Uint64
	stopping            atomic.Bool
	quiesce             quiesceState
	taskProgressTest    *taskProgressTest
	markTimer           func(time.Duration) (<-chan time.Time, func() bool)
	now                 func() time.Time
	settles             duty.Work
	evictions           duty.Work
	parkedAppends       duty.Work
	refusals            duty.Work
	pageApplies         sync.Map
	recordsMessageFacts bool
	gateMu              sync.Mutex
	nextSettleTimer     atomic.Uint64
	roomGenerations     atomic.Uint64
	timerMu             sync.Mutex
	timers              map[uint64]clock.Timer
	settleLines         *settleLines
	closeLines          *settleLines
	settleIssueWait     time.Duration
	serving             context.Context
	leave               context.CancelFunc
	spaceWaits          context.Context
	endSpaceWaits       context.CancelFunc
	suppressMu          sync.Mutex
	suppressed          map[string][]*suppressSlot
	serviceOrigins      sync.Map
	rebuilding          sync.Map
	preloads            sync.Map
	schemaAdmissions    schemaAdmissions
	schemaRechecks      schemaRecheckCounts
	renderings          sync.Map
	renderPaths         renderPathCounts
	commitHooks         commitHooks
	forkTrees           forkTreeCounts
	instances           sync.Map
	clients             sync.Map
	roomLoads           sync.Map
	reads               *documentReads
	connectionCap       int
	roomSlots           roomSlots
	limitTurn           chan struct{}
	limitCloses         atomic.Int64
	busy                busyRefusals
	residentRooms       atomic.Int64
	connections         atomic.Int64
	documentSockets     sync.Map
	schemaSwitches      atomic.Uint64
	residentBytes       atomic.Int64
	metered             roomMetrics
	blockIndexMetered   blockIndexMetrics
	scopes              scopeMetrics
	appendFigures       roomAppendFigures
	holdTimings         holdTimings
	settlementWakeups   atomic.Uint64
	warmingAppends      atomic.Bool
	hooks               *testHooks
	safeDeleteHooks     *safedeletehooks.Switches
	storeDelivery       time.Duration
	compactions         *compactionQueue
	processID           string
	catchUps            *roomCatchUps
	awarenessRelay      *awarenessRelay
	roomAnswerWait      func() time.Duration
	roomBus             *roombus.Bus
	roomSeal            envoybus.RoomSeal
	unsealed            sync.Once
	roomFaults          *roombus.Faults
	roomReread          *roomReread
	roomOwners          *roomowner.Owners
	rebuildCloses       rebuildCloses
	roomQuestionHistory roomQuestionHistory
	hostname            string
	logger              *slog.Logger
	readsBehind         chan struct{}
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

// documentWork says how far a step under a document's lock got (underDocumentLock).
type documentWork int

const (
	// documentLeft: nothing of the step is stored.
	documentLeft documentWork = iota
	// documentPart: the step is stored, and another one has more to do.
	documentPart
	// documentDone: the step is stored, and the document needs no other.
	documentDone
)

// underDocumentLock runs work as one background step that holds the lock of the document's owner,
// and commits unless work answers documentLeft. A document that is gone has no work.
func (s *Service) underDocumentLock(ctx context.Context, step, artifactID string, work func(ctx context.Context, tx pgx.Tx, owner artifactOwner, open bool) (documentWork, error)) error {
	var owner artifactOwner
	var open, gone bool
	var got documentWork
	return s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: step, Subject: artifactID,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			owner, open, err = lockArtifactOwner(ctx, tx, artifactID)
			if gone = errors.Is(err, pgx.ErrNoRows); gone {
				return nil
			}
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if gone {
				return tx.Rollback(ctx)
			}
			if got, err = work(ctx, tx, owner, open); err != nil || got != documentLeft {
				return err
			}
			return tx.Rollback(ctx)
		},
		Completes: func() bool { return gone || got == documentDone },
	})
}

//carry:part suppress_slot.go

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
	roomIdleClock := deps.RoomIdleClock
	if roomIdleClock == nil {
		roomIdleClock = clock.Real()
	}
	roomLimit := cmp.Or(deps.OpenDocumentsLimit, roomLimitFor(memorybudget.Limit()))
	connectionCap := deps.MaxDocConnections
	if connectionCap <= 0 {
		connectionCap = maxRoomConnections
	}
	blockIndexBound := deps.DeferBlockIndexBlocks
	if blockIndexBound <= 0 {
		blockIndexBound = deferBlockIndexBlocks
	}
	blockBatchSize := deps.BlockIndexBatch
	if blockBatchSize <= 0 {
		blockBatchSize = defaultBlockBatchSize
	}
	readsBehind := int32(store.DocumentChecksPoolSize)
	if deps.Store != nil {
		readsBehind = deps.Store.Pool.Sizes().DocumentChecks
	}
	readBudget := readBudgetFor(memorybudget.StartGoLimit())
	processID := cmp.Or(deps.ProcessID, uuid.NewString())
	persist := deps.Persistence
	if persist == nil {
		pg := NewPgVersioned(deps.Store)
		pg.processID = processID
		pg.closeMargin = cmp.Or(deps.CloseMargin, closeMargin)
		pg.logger = deps.Logger
		persist = pg
	}
	service := &Service{
		store:             deps.Store,
		persistence:       persist,
		processID:         processID,
		events:            deps.Events,
		identity:          deps.Identity,
		origins:           deps.Origins,
		settle:            settle,
		blockBatchSize:    blockBatchSize,
		excerptBatchSize:  referenceExcerptWrites,
		blockPassRun:      defaultBlockPassRun,
		resumePeriod:      deps.SettlementResumePeriod,
		markWait:          markWait,
		writerWait:        coldReadTimeout + publishedLossTimeout,
		writerGrace:       store.IdleTransactionTimeout / 3,
		now:               time.Now,
		markTimer:         markTimerOn(deps.Clock),
		timers:            make(map[uint64]clock.Timer),
		settleLines:       newSettleLines(1),
		closeLines:        newSettleLines(deletedRoomClosePlaces),
		settleIssueWait:   settleIssueWait,
		unrecordedMarkTTL: unrecordedMarkTTL,
		editNoticeQuiet:   editNoticeQuiet,
		clock:             serviceClock,
		excerptClock:      deps.Clock,
		roomIdleClock:     roomIdleClock,
		shutdownDrain:     deps.ShutdownDrainDeadline,
		issueSettleBudget: cmp.Or(deps.IssueSettleBudget, issueSettleBudget),
		settlementLimits:  defaultSettlementLimits,
		buildCommit:       deps.BuildCommit,
		markingRule:       refs.BlockIndexMarkingRule,
		blockIndexBound:   blockIndexBound,
		reads:             newDocumentReads(readBudget),
		readsBehind:       make(chan struct{}, readsBehind),
		roomSlots:         roomSlots{limit: roomLimit},
		limitTurn:         make(chan struct{}, 1),
		connectionCap:     connectionCap,
		maxPendingItems:   maxUpdateItems,
		roomItemLimit:     maxUpdateItems,
		logger:            deps.Logger,
		safeDeleteHooks:   deps.SafeDeleteHooks,
		storeDelivery:     cmp.Or(deps.StoreDeliveryLimit, documentStoreDeliveryLimit),
		taskProgressTest:  &taskProgressTest{},
		historySizeLimit:  historySizeLimit,

		recordsMessageFacts: recordNewMessageFacts,
	}
	service.serving, service.leave = context.WithCancel(context.Background())
	service.spaceWaits, service.endSpaceWaits = context.WithCancel(context.Background())
	service.log().Info("dispatch: document rooms' limits", "read_budget_bytes", readBudget,
		"open_documents_limit_bytes", roomLimit, "open_documents_limit_set", deps.OpenDocumentsLimit > 0,
		"max_doc_connections", connectionCap)
	service.metered.register(deps.Metrics, service)
	service.blockIndexMetered.register(deps.Metrics)
	service.scopes.register(deps.Metrics)
	transport := deps.Rooms
	if transport == nil {
		transport = roombus.Unreachable()
	}
	service.roomSeal = deps.RoomSeal
	service.roomFaults = deps.roomFaults(deps.TestHooks)
	service.roomBus = roombus.New(transport, processID, roombus.Options{
		Faults: service.roomFaults, Metrics: deps.Metrics, Logger: deps.Logger, Clock: serviceClock,
	})
	service.roomOwners = roomowner.New(processID, service.probeRoomOwner)
	pg := persist.pgVersioned()
	pg.processID, pg.owners, pg.roomBus = processID, service.roomOwners, service.roomBus
	pg.openHere = func(room string) bool { return service.srv.GetDoc(room) != nil }
	pg.headCommitted = service.headCommitted
	service.catchUps = newRoomCatchUps(service)
	service.awarenessRelay = newAwarenessRelay(service)
	pg.openElsewhere = service.awarenessRelay.hearsRemote
	service.roomAnswerWait = func() time.Duration { return roomQueryWait }
	service.roomReread = newRoomReread(service)
	if end := deps.RoomQueryDeadline; !end.IsZero() {
		service.roomAnswerWait = func() time.Duration {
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
	srv.MaxPendingItems, srv.MaxPendingDeleteRanges = service.maxPendingItems, maxWaitingDeletions
	srv.MaxMessageBytes = maxMessageBytes
	srv.PeerWriteQueueSize = peerWriteQueueFrames
	srv.PeerWriteQueueBytes = cmp.Or(deps.PeerWriteQueueBytes, peerWriteQueueBytes)
	srv.PeerWriteTimeout = socketWriteTimeout(deps.PeerWriteDeadline, peerWriteTimeout)
	srv.CloseFrameTimeout = socketWriteTimeout(deps.CloseFrameDeadline, 0)
	srv.RoomIdleTimeout = deps.RoomIdleTimeout
	if srv.RoomIdleTimeout <= 0 {
		srv.RoomIdleTimeout = roomIdleTimeout
	}
	srv.ManualIdleSweep = true
	srv.AwarenessExpiry = awarenessExpiry
	srv.MaxAwarenessClientsPerRoom = maxAwarenessClientsPerRoom
	srv.MaxAwarenessBytesPerRoom = maxAwarenessBytesPerRoom

	service.srv = newRoomServer(srv)
	service.srv.beforeClose = service.removeLocalAwareness
	service.srv.countClosesOf(service)
	service.srv.afterUse = func(room string) {
		service.noteRoomUse(room)
		service.closeOverLimit()
	}
	if err := srv.AttachRelay(service.awarenessRelay); err != nil {
		panic(fmt.Sprintf("dispatch: attach the document awareness relay: %v", err))
	}
	srv.Authorize = admittedConfig
	srv.OnTokenAuthContext = service.authorizeSchemaVersion
	srv.OnInject = service.allowInject
	srv.OnStateAnswer = service.refuseReplacedHistory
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

	service.serviceSeams.runAfterNew(service)

	return service
}

func socketWriteTimeout(end clock.Deadline, production time.Duration) time.Duration {
	span, bounded := end.Within(clock.Real(), production)
	if !bounded {
		return math.MaxInt64
	}
	return span
}

//carry:part room_figures.go

//carry:part shutdown.go

//carry:part settlement_timer.go

func (s *Service) settlementWokeUp(room string) {
	s.settlementWakeups.Add(1)
	s.serviceSeams.runSettlementWoke(room)
}

func (s *Service) nextRoomGeneration() uint64 {
	return s.roomGenerations.Add(1)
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

//carry:part settlement_write.go

//carry:part settlement_version_credit.go

//carry:part settlement_write.go

//carry:part room_close.go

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

//carry:part settlement_write.go

//carry:part settlement_timer.go

//carry:part shutdown.go

//carry:part issue_closed_rooms.go

//carry:part room_close.go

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

//carry:part room_close.go

//carry:part issue_closed_rooms.go

//carry:part room_close.go

//carry:part issue_closed_rooms.go

//carry:part room_close.go

//carry:part room_recovery.go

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

//carry:part shutdown.go

var _ API = (*Service)(nil)
