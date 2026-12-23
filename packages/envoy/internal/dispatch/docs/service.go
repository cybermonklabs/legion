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

	"github.com/sjawhar/envoy/internal/clock"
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
	// ErrIssueClosed rejects a document mutation after its issue is closed.
	ErrIssueClosed = errors.New("issue is closed")
	// ErrServiceUnavailable reports a room that could not load or persist durably.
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
	// errRoomReloading refuses a transaction the writer slot of a room a close has reserved
	// because its stored history was replaced under it (reserveRoomCloseLocked, openLiveWrite):
	// the caller's retry meets the reloaded room.
	errRoomReloading = fmt.Errorf("%w: the document's room is reloading", ErrServiceUnavailable)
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

// DefaultSettle is the settle delay of a service whose Deps.Settle names none (zero or less): how
// long a room's settlement waits after its last flushed edit (Deps.Settle).
const DefaultSettle = 2 * time.Second

// Deps configures the live document service. MaxLiveRooms and MaxDocConnections are its room and
// connection caps (cmd/dispatch's DISPATCH_MAX_LIVE_ROOMS and DISPATCH_MAX_DOC_CONNECTIONS); zero
// is the default, 1,000 each.
type Deps struct {
	Store                 *store.Store
	Persistence           VersionedStore
	Events                *events.Broker
	Identity              identity.Identity
	Origins               text.Origins
	Settle                time.Duration
	MarkWait              time.Duration
	UnrecordedMarkTTL     time.Duration
	MaxLiveRooms          int
	MaxDocConnections     int
	DeferBlockIndexBlocks int
	// TestHooks keeps the state the test hooks read and steer (testhooks_rooms.go); cmd/dispatch
	// sets it under DISPATCH_TEST_HOOKS=1. Without it every hook answers ErrTestHooksOff.
	TestHooks bool
	// SafeDeleteHooks are the switches a test turns a check of a document's safe delete off with,
	// or slows the store with; cmd/dispatch hands the API the same one. Nil, production's, reads
	// every check on and no delay.
	SafeDeleteHooks *safedeletehooks.Switches
	// EditNoticeQuiet is how long a document stays quiet after a person's last settled version
	// before its edit notice goes (recordEditNotice, RunEditNotices); zero means 30 s.
	EditNoticeQuiet time.Duration
	// ShutdownDrainDeadline is the end a test gives the drain Shutdown spends on document work, in
	// place of ShutdownDrainBudget (9 s) after it began; the zero value is production's. Only a
	// test sets another: its give-up, for a row whose settlement at shutdown waits on a step of the
	// row's own. It is a wall-clock moment (clock.Deadline), so Shutdown measures and arms
	// it on the wall clock whatever Clock is.
	ShutdownDrainDeadline clock.Deadline
	// PeerWriteDeadline is the end a test gives ygo's deadline on each write to a document socket
	// (Server.PeerWriteTimeout), in place of peerWriteTimeout from the write's start; the
	// zero value is production's, and a deployment leaves it zero. ygo counts the deadline from
	// each write, so a moment becomes the span from New to it (socketWriteTimeout), which ends
	// every later write's deadline no sooner than that moment. A test hands its give-up, so a page
	// a loaded machine is slow to read for keeps its socket until the test would give up on it.
	PeerWriteDeadline clock.Deadline
	// CloseFrameDeadline is the end a test gives ygo's deadline on the close frame sent to a socket
	// whose request context was cancelled with a cause (Server.CloseFrameTimeout), the
	// admission-revoked close among them (schemaAdmission.cancel), in place of the fork's one
	// second; the zero value is production's, and a deployment leaves it zero. It becomes a span
	// as PeerWriteDeadline does, and that span also bounds the close a refused socket gets before
	// anything of the document is sent (closeRefusedSocket), in place of its own one second. A test
	// hands its give-up, so a close that waits behind a message a loaded machine is slow to send,
	// or that the machine is slow to write, still goes out, where the second would end the socket
	// with no close frame.
	CloseFrameDeadline clock.Deadline
	// StoreDeliveryLimit is how long a document message may wait for the store to hold the edits
	// it carries before every socket of its room is closed (documentStoreDeliveryLimit); zero is
	// production's, and only a test sets another.
	StoreDeliveryLimit time.Duration
	// PeerWriteQueueBytes is the bytes of messages one document socket may have queued and held
	// for the store (Server.PeerWriteQueueBytes), past which ygo closes it; zero is production's
	// peerWriteQueueBytes, and only a test sets another, so a few held messages reach it.
	PeerWriteQueueBytes int64
	// RoomQueryDeadline is the end a test gives each room query this process asks, and each flush
	// of another process's it answers (roomQueries.answerWait), in place of roomQueryWait; the zero
	// value is production's, and a deployment leaves it zero. A test hands its give-up: an answer
	// that crosses Postgres twice on a loaded machine can take longer than that latency budget,
	// which TestAMemberThatNeverAnswersCostsTheWaitAndAWarn holds. The bound is read again at each
	// ask and answer as the span from that moment on the wall clock to the deadline, and for no end
	// it is the longest span a duration holds.
	RoomQueryDeadline clock.Deadline
	// Clock is the clock a room query's wait, its flush answer's timeout and an answer's send
	// bound run on (roomQueries), the awareness relay's send bound (roomSyncSendTimeout,
	// relayClock), a conditional edit's release bound (conditionalEditReleaseTimeout), a published
	// write's loss check (publishedLossTimeout, recordPublishedLoss), VerifyMark's wait for a mark
	// (MarkWait, markTimerOn), a cold read's fold (coldReadTimeout), the compaction queue's waits
	// (compactionQueue), an issue's settlement budget at its close (SettleIssueDocuments),
	// Shutdown's drain budget (ShutdownDrainBudget) and each room's settlement timer
	// (scheduleSettleAfterLocked); nil means the real clock. A test hands a clocktest fake and
	// moves it past the wait; with a fake, every settlement waits until the test moves the fake
	// past its delay. It is also, when set, the clock the reference excerpt reconciliation reads
	// the moment it stamps and judges a document's retry at (excerptMoment): nil, as production
	// leaves it, hands those statements no moment, so the database's own now() does both; a Clock
	// that is set, clock.Real() included, puts them on that clock.
	Clock clock.Clock
	// BuildCommit is the commit this process's binary was built from (cmd/dispatch's buildCommit),
	// the empty string for an unstamped build. The block-index tick keys its build's event cursor
	// on it, and compares it with the commit of every live server process to report whether
	// another build serves beside this one (readEventsAfterCursor).
	BuildCommit string
	// RoomIdleTimeout is how long an idle room stays resident before ygo's idle sweeper evicts it
	// (Server.RoomIdleTimeout); zero means roomIdleTimeout, a minute. The sweeper runs on the real
	// clock, which nothing a test hands the service reaches, so a test whose verdict needs a room
	// to leave residency only through a close it asked for hands a window that never ends.
	RoomIdleTimeout time.Duration
	// CloseMargin is how long after an issue's close the append gate of the store New builds still
	// stores a browser update a room observed (observedBeforeClose); zero, which every deployment
	// leaves it, is closeMargin. It reaches the store New builds alone, not a Persistence the
	// caller hands. Only a test sets it: one that stands for a process whose room takes a browser's
	// update after a close it never hears of gives a margin past any run, so whether the update is
	// stored is not decided by how long a loaded machine takes between the close and the update.
	CloseMargin time.Duration
	// Logger is where the service writes its lines; nil means each line goes to the handler
	// slog.Default() has when the line is written. It also reaches the store New builds (not a
	// Persistence the caller hands, which keeps its builder's), the ygo server's lines
	// (Server.Logger) and the lease lines of the service's duty loops.
	Logger *slog.Logger
	// NoCompactionQueue builds the service with its compaction queue shut as New starts it, as
	// Shutdown leaves it: no load or commit of the service notes a document there, so the service
	// schedules no compaction of its own, on its clock or at its Shutdown (SchedulesCompaction). A
	// compaction commits on a transaction of its own, on the compaction pool, which no caller's
	// rollback reaches, so a caller that must write nothing sets it: cmd/dispatch's decisions step
	// under --dry-run, whose own transactions roll back, and whose step refuses a dry run through a
	// service that schedules compaction (ErrDryRunSchedulesCompaction). A room's close and a
	// compaction sweep the caller runs still compact (servicePersistenceAdapter.Compact,
	// RunCompactionSweep), so such a caller holds no room and runs no sweep: the dry run forks each
	// document it writes from the store (coldFork).
	// kept for one release: decisions-step
	NoCompactionQueue bool
}

// VersionedStore is Dispatch's transactional extension of ygo's durable room
// store. AppendRoomFlush is the one way a room's own persistence reaches the store for an update
// its update observer classified: in one transaction, on a connection of the room-appends pool and
// under the document's advisory lock, it stores every update of the room instance through the
// commit position the room's batch runs through that no writer has stored yet, in the room's
// commit order (flushRun), each with the class and the in-flight credit the observer recorded for
// it (UpdateCredit, taken and landed under that lock), and each gated on what the observer
// recorded with it (BrowserUpdate). AppendUpdatesWithCredit stores updates of a room the same
// way, from the updates it is handed rather than the room's queue, which is what the room's
// persistence does with an update no class was recorded for. AppendParkedUpdate stores a room's
// parked bytes the same way, with no class, no credit and no settlement owed: they change nothing
// a settlement reads (storeParkedEntry). AppendRoomUpdatesTx appends such a run inside a durable
// writer's transaction, gated on the flush, and answers the first version it stored with how many
// of the run it stored, since the gate stores a prefix of a browser's run and refuses the rest; a
// flush left short that way fails, and its transaction stores nothing of the run
// (flushThrough). Document writes that join an API transaction use AppendUpdateTx, classifying
// the update the way the room's update observer classifies a live one. RebuildTx replaces an
// unreadable history inside the rebuild's transaction, through the same persistence boundary as
// its preflight load, and only while its head is still the one that load read. Load, ygo's, is a
// room's load. Head is the version Load would fold up to now, which says whether a state loaded
// earlier is still the stored one. DocumentStamp names the stored state a read of the document
// meets now, DocumentStamps each of several documents' in one batch, and LoadDocument is that
// state decoded once with the stamp it was read under, which a read of a document no room holds
// caches its rendering by (coldRead). compactRoom is the compaction every path Dispatch compacts a
// document on runs (a room's close, the compaction queue, the compaction sweep), under the tail
// rule; Compact, ygo's, is the keep-N rule only.
// pgVersioned is the PgVersioned the store is or wraps, which New hands the Service's
// per-process values: its process id (Service.ProcessID), which every content-changing write's
// announcement names (announceDocumentHead), and its note of each append and load
// (noteStoredUpdates); a store that wraps a PgVersioned by embedding it passes them on with no
// code of its own.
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

// Service owns live Yjs documents and their durable Dispatch versions.
type Service struct {
	srv                         *roomServer
	store                       *store.Store
	persistence                 VersionedStore
	events                      *events.Broker
	identity                    identity.Identity
	origins                     text.Origins
	formGate                    atomic.Pointer[FormGate]
	settle                      time.Duration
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
	// beforeAwarenessResolve is given the batch a flush of a room has taken, before the flush
	// reads the room for the states of the clients that batch holds no state of yet
	// (awarenessRelay.flush, awarenessRelay.resolve). Nil outside tests; tests use it to count
	// the batches a client's state is carried in, since each batch still carrying that client
	// when the flush packs it offers the state to the notification size check once
	// (awarenessRelay.awarenessNotifications).
	beforeAwarenessResolve func(room string, batch map[uint64]awarenessEntry)
	// beforeSettleStart runs as a settlement starts (settleRoomWithin), before it compares the
	// room's generation under the state lock: after its timer fired, while the timer is still
	// registered, or after settleLastPeer took the timer and counted the settlement running. Nil
	// outside tests; tests use it to open a write in that window.
	beforeSettleStart func(room string)
	// afterReadWarm runs after a version capture or VerifyMark has warmed a room - VerifyMark's once
	// the Apply that warmed it has returned, since no close retires a room an Apply is inside - and
	// before the version takes its document lock and reads it. Nil outside tests; tests use it to
	// evict the warmed room or edit it in that window.
	afterReadWarm func(room string)
	// afterMarkMiss runs each time a look of VerifyMark has missed the mark and the call is about
	// to wait for the room's next update or its wait (markTimer). Nil outside tests; tests use it
	// to write the mark only once the call has looked and missed, so the call can find it only
	// through the update's wake.
	afterMarkMiss func(room string)
	// afterCaptureAuthorsTake runs after a room-backed version capture has bounded the in-flight
	// credits it lists and before it reads the room. Nil outside tests; tests use it to edit the
	// room in that window.
	afterCaptureAuthorsTake func(room string)
	// afterCaptureFork runs once a version's capture of the calling transaction's own write
	// (captureWrite) has taken its authors and checked the write against what the room committed
	// since the write read it (refuseLostWrite), and before it renders the write's fork. Nil
	// outside tests; tests use it to edit the room in that window.
	afterCaptureFork func(room string)
	// afterForkRead runs once an operation of a transaction holds its write's fork (forkLive),
	// under the document's advisory lock, before the operation runs on it: at the transaction's
	// one read of the document, and again at each later operation, which takes the fork that read
	// left. Nil outside tests; tests use it to edit the room after the fork read it, and take the
	// first call where they want that window alone.
	afterForkRead func(room string)
	// afterAnchorRefresh runs as soon as an anchor refresh has decided which rows it refreshes
	// (refreshAnchors), with the document it ran on and the number of rows whose anchor it writes.
	// Its writes are queued, so a transaction refused before its write phase refreshes rows no
	// reader of its events ever sees; this hook says what the refresh found whichever way the
	// transaction ends. Nil outside tests; the margin-equivalence test counts each operation's
	// refreshes with it.
	afterAnchorRefresh func(artifactID string, refreshed int)
	// checkRendering runs where a write's rendering (liveWrite.tree, markdown, offsets) is to
	// describe its fork, at names where: "fork" once forkLive has brought the fork up to date,
	// "margin", "docTree" and "capture" as a margin write (applyMargin) or a read joined to the
	// write's transaction takes the rendering in place of reading the fork (reuseRendering), and
	// "commit" as the commit hands the fork to the room's shadow (Ledger.commit), the last point
	// the fork is the write's own: the room's worker measures on the shadow the browser updates
	// the transaction's advisory lock held back (roomShadow.measure), whether the write's publish
	// has begun or not. Nil outside tests; tests use it to compare the rendering with a fresh read
	// and render of the fork.
	checkRendering func(at string, write *liveWrite)
	// beforePublish runs as a committed write's publish begins (publishLiveWrite), after the
	// pause armed there (PauseAfterCommit) and before the publish releases the fork. Nil outside
	// tests; tests use it to read the write and its room as the publish finds them.
	beforePublish func(write *liveWrite)
	// afterSettleAuthorsTake runs after a settlement has bounded the in-flight credits it lists
	// and before it reads the tree it will version. Nil outside tests; tests use it to edit the
	// room in that window.
	afterSettleAuthorsTake func(room string)
	// afterSettleRead runs after settleRoom has read the document and before it stamps block ids
	// into the room. Nil outside tests; tests use it to edit the room in that window.
	afterSettleRead func(room string)
	// afterSettleTreeRead runs as soon as settleRoom has read the tree it settles
	// (readSettlementTree), before anything renders or changes that tree. Nil outside tests; tests
	// use it to record the tree as read.
	afterSettleTreeRead func(room string, read *pmdoc.Node)
	// beforeSettleVersionRender runs once a settlement has decided whether its version takes the
	// rendering it made of read, the tree it read (reused), or renders the tree it versions again,
	// and before either. Nil outside tests; tests use it to require read unchanged since
	// afterSettleTreeRead whenever its rendering is reused.
	beforeSettleVersionRender func(room string, read *pmdoc.Node, reused bool)
	// afterSettleReconcile runs after settleRoom has reconciled the document's ask blocks with
	// their rows and before it writes their repairs into the room. Nil outside tests; tests use it
	// to edit the room in that window.
	afterSettleReconcile func(room string)
	// afterSettleVersionRead runs after a settlement that wrote into the room has read the tree
	// its version is rendered from, and before it renders it. Nil outside tests; tests use it to
	// edit the room while the version renders.
	afterSettleVersionRead func(room string)
	// afterSettleVersionWrite runs once a settlement that is writing a version has queued it
	// (writeVersionTx) and the delete of the pending authors it lists, and before it queues that
	// version's own event; the write phase has not run. Nil outside tests; tests return an error from
	// it to force the settlement to abandon after its version write, before its commit.
	afterSettleVersionWrite func(room string) error
	// afterBlockIndexWrite runs inside the block-index tick's transaction once that tick has
	// written one document's node, its tuples and its projection rows, and before its commit.
	// Nil outside tests; tests return an error from it to kill that transaction and find that
	// none of the three survived it.
	afterBlockIndexWrite func(artifactID string) error
	// afterExcerptRead runs in reconcileReferenceExcerpts once it has read one document outside a
	// transaction and cut its excerpts, and before it opens the transaction that takes the
	// document owner's lock to record them. Nil outside tests; tests use it to commit a newer
	// version in that window.
	afterExcerptRead func(artifactID string)
	// afterExcerptLock runs in recordReconciledExcerpts inside the recording transaction right
	// after lockArtifactOwner has taken the document owner's lock and before it checks the latest
	// version or records the excerpts. Nil outside tests; tests use it to start a concurrent
	// version write and observe it waiting on the owner lock.
	afterExcerptLock func(artifactID string)
	// taskProgressTest drives the task progress reconciliation's rounds and batches in a test:
	// the first retry wait, bounds other than the server's, and hooks that park a batch or watch
	// its transactions (taskProgressTest). Nil outside tests.
	taskProgressTest *taskProgressTest
	// beforeSettleCommit runs once a settlement's room has taken in the versions the settlement
	// appended and before the settlement's transaction commits (commitSettlement). Nil outside
	// tests; tests use it to find the room ahead of the store's head in that window.
	beforeSettleCommit func(room string)
	// beforeObserveUpdate runs in a room's update observer, which ygo runs once the update's
	// transaction has released the document, before the observer drains the room's update log -
	// delivering its own update and every other committed before it that no drainer has reached
	// yet. A repair's observer does not run it. Nil outside tests; tests use it to hold an
	// observer before it delivers anything: the held update stays undelivered unless another
	// transaction's observer, or an exact read (readPoint), reaches the log first, which delivers
	// it in commit order (roomRendering).
	beforeObserveUpdate func(room string)
	// afterCreditUpdate runs in a room's update observer once its drain of the update log has
	// delivered a content change, credited its authors and recorded each update's class, outside
	// the room's deliver, and before it arms the room's settlement. Nil outside tests; tests use
	// it to hold that window, in which the observer's own update is credited and pending
	// (queueUpdateClass) but not handed to persistence, whose observer runs after this one.
	afterCreditUpdate func(room string)
	// afterLiveCommit runs once a transaction's writes to a document have committed and the
	// document's advisory lock is gone with them, before the publish applies them to the room.
	// Nil outside tests; tests use it to append from the room in the window the lock's next
	// holder takes - the window the commit's cursors must already stand at the head for
	// (Ledger.takeRoomCursors).
	afterLiveCommit func(room string)
	// beforeFlushMeasure runs once a flush has copied the room's shadow window and the classes it
	// is to store under the state's lock and released that lock, and before it measures them on
	// the shadow (Service.flushThrough, storedClasses). Nil outside tests; tests use it to drop
	// and release the shadow in that window.
	beforeFlushMeasure func(room string)
	// afterBackfillRead runs after the block-id backfill has read a document that needs stamping
	// and before it stamps it. Nil outside tests; tests use it to edit the room in that window.
	afterBackfillRead func(room string)
	// afterPublishRefused runs when a committed write's publish is refused by its room, before
	// the publish decides whether to fail that room. Nil outside tests; tests use it to let the
	// refused room's recovery finish in that window.
	afterPublishRefused func(room string)
	// afterStateLookup runs when a state lookup (lookUpState) has found a document's state and
	// before it takes the state's lock. Nil outside tests; tests use it to release the state in
	// that window.
	afterStateLookup func(room string)
	// beforeCloseBehindHeadLock runs at the start of a close of a room whose stored history was
	// replaced, before it takes the room's state lock (closeRoomBehindHead). Nil outside tests;
	// tests use it to open a write in the window before the locked check that decides the close.
	beforeCloseBehindHeadLock func(room string)
	// afterRoomCloseReserved runs once a close of a room whose stored history was replaced has
	// reserved the room (reserveRoomCloseLocked) and released its state lock, before the close.
	// Nil outside tests; tests use it to open a write, or to retire and reload the room, in that
	// window.
	afterRoomCloseReserved func(room string)
	// afterRoomClosePinned runs once that close holds the room it checked in a Server.Apply, before
	// it closes it (closeRoomInstance). Nil outside tests.
	afterRoomClosePinned func(room string)
	// afterRoomClosed runs once a forced close has closed the room and before the service settles
	// the room's record (closeReservedRoom, and evictRoom and evictFailed through forgetEvicted,
	// evictFailed's with the close gate still held): the window in which a browser's connect, the
	// room that connect loads, and an edit typed in it reach that record. Nil outside tests.
	afterRoomClosed func(room string)
	// beforeFailedEviction runs on a failed room's eviction goroutine (failRoomLocked) before it
	// closes the room (evictFailed). Nil outside tests; tests use it to close and reload the room
	// another way first.
	beforeFailedEviction func(room string)
	// awaitingCloseFrames runs on a close of a failed instance's room, or of a deleted document's
	// room, once it begins to wait for the close frames of that instance's sockets
	// (awaitClosedSockets). Nil outside tests; a test uses it to hold a close frame until the close
	// is waiting for it.
	awaitingCloseFrames func(room string)
	// beforeRefusedAppendClose runs on the goroutine the append gate's refusal of an append starts,
	// to a closed issue's document (refuseClosedIssueAppend) or to a deleted document
	// (refuseDeletedDocumentAppend), with the refused instance's mark taken and before the close
	// runs. Nil outside tests; tests use it to count the closes those paths start and to hold one
	// while they make the room load again or restore its document.
	beforeRefusedAppendClose func(room string)
	// beforeParkedAppend runs on the goroutine of the room's appender of parked bytes
	// (storeParkedEntry), after it read the instance's mark clear and before the append that takes
	// the document's lock. Nil outside tests; tests use it to hold the bytes there while the
	// instance's persistence takes the mark, which the append then has to read under the lock.
	beforeParkedAppend func(room string)
	// awaitingParkedAppends runs in Shutdown once ygo's Shutdown has returned, as it begins to wait
	// for the rooms' appenders of parked bytes. Nil outside tests; a test uses it to tell a
	// Shutdown that waits for a held appender from one that returned.
	awaitingParkedAppends func()
	// betweenCloseSnapshotReads runs in a close for a closed issue between the two readings its
	// snapshot is made of: the document's pending-settlement row, read first, and the room's
	// record, read after it (setRoomIssueOpen, closeRefusedAppendRoom, closeSnapshot). Nil
	// outside tests; tests use it to commit a settlement of the document inside that gap, the
	// one window in which a writer of the row can reach the record's reading and the row's
	// alike.
	betweenCloseSnapshotReads func(room string)
	// settlementWoke runs at each wake of a wait for a room's appends: each time the room's idle
	// signal wakes waitForPendingUpdates or waitForDurableAppends - a settlement's waits, and
	// Shutdown's drain, which waits through the second. Nil outside tests; tests count the wake-ups
	// a room whose appends lag costs.
	settlementWoke func(room string)
	// admissionRendered runs at each render of a whole document that admitting a socket makes:
	// ServeHTTP's check of the tree it loaded against the Proof schema (admitDocument), and
	// onLoadDocument's check of a room it loads without a socket's rendered tree. Nil outside
	// tests; tests count the renders one socket open costs.
	admissionRendered func(room string)
	// afterSocketIssueRead runs in a document socket's admission (ServeHTTP) once it has read the
	// document's issue and recorded the read on the room's state (holdForAdmission), and before it
	// loads the document's tree (loadTree). Nil outside tests; tests use it to close the issue
	// while the socket loads.
	afterSocketIssueRead func(room string)
	// afterLoadDeletesRead runs in a room's load (onLoadDocument) once it has read the document's
	// count of deletes (readLiveDeletes), which the instance records. Nil outside tests; tests hold
	// the load there while a delete and its restore commit, which the load's own read of the count
	// again then finds moved (afterLoadDeletesVerified).
	afterLoadDeletesRead func(room string)
	// afterLoadDeletesVerified runs in a room's load once the count it read is read again and
	// found unmoved, and before the room holds state or is published. Nil outside tests; tests
	// hold the load there while a delete and its restore commit, which leaves an instance that
	// recorded the count before them, the window the join's checks cover.
	afterLoadDeletesVerified func(room string)
	// afterSocketAdmitted runs in a document socket's admission (ServeHTTP) once its admission has
	// read the document and decided it, and before the socket is held where the schema switch
	// closes it (holdDocumentSocket). Nil outside tests; tests run a switch there, the gap the
	// count of switches covers (schemaSwitches).
	afterSocketAdmitted func(room string)
	// afterSocketPreload runs in a cold document socket's admission (ServeHTTP) once it has offered
	// the durable state it loaded to the room's load (offerPreload), and before it hands the socket
	// to ygo. Nil outside tests; tests use it to hold two cold sockets of one room until both have
	// offered theirs, and to watch what becomes of each one's state.
	afterSocketPreload func(room string, loaded *persistence.LoadResult)
	// beforeUnloadEndsLoad runs in ygo's OnUnloadDocument (releaseUnloadedRoom) before the unload
	// reads which load of the room to end. Nil outside tests; tests use it to hold one room's
	// unload there while a later room of the same name loads and unloads in full. The rule it
	// pins: the unload chooses its load only from what it reads under roomSlots.mu, after this
	// point (roomUnloaded). An unload that chose from a read made before it - ygo's live document,
	// at 849c00dd - left a load counted for good, and the either-order test held here fails on
	// that order.
	beforeUnloadEndsLoad func(room string)
	// retireEntered runs once a retirement of the room a late departure's settlement loaded is
	// inside the room (its own Server.Apply), before it takes the room's close gate
	// (retireSettlementRoom). Nil outside tests; tests use it to hold two retirements inside one
	// room at once.
	retireEntered func(room string)
	// afterRetireReserved runs once a retirement of the room a late departure's settlement loaded
	// has taken its reservation on the room's record (reserveRetirement), before ygo's close of the
	// room. Nil outside tests; tests use it to open a write in that window.
	afterRetireReserved func(room string)
	// afterRetireLeft runs once a retirement that reserved the room's record has left the room
	// (its Server.Apply returned), before it ends the reservation (endRetirement). Nil outside
	// tests; tests use it to hold a second retirement against that reservation.
	afterRetireLeft func(room string)
	// awaitingRetirement runs as a writer, a settlement or another retirement finds a retirement's
	// reservation on the room's record and is about to wait for it (awaitRetirement). Nil outside
	// tests; tests use it to see the wait.
	awaitingRetirement func(room string)
	// bootstrapping runs as a room's load hook decodes state, the stored state its load read, into
	// the room's document (bootstrapLoadedState). Nil outside tests; tests use it to count the
	// decodes a room's load makes and to see which state each decodes.
	bootstrapping func(room string, state []byte)
	// inServiceTransaction runs first in every transaction a service mutation makes through
	// Server.Apply (serviceTransact). Nil outside tests; tests use it to change the live document
	// between the mutation's read of it and its write, where a peer's update can land: Apply runs
	// the mutation outside the document's lock and takes the lock for each transaction alone.
	inServiceTransaction func(txn *crdt.Transaction)
	// markTimer arms the wait VerifyMark gives a browser's update, markWait long, set in New
	// (markTimerOn): a wall timer (wallMarkTimer) where Deps.Clock is nil, else a timer on that
	// clock. Tests replace it, as they replace now, to read the duration it was armed with and to
	// fire it themselves.
	markTimer func(time.Duration) (<-chan time.Time, func() bool)
	// now is the clock the unrecorded-mark sweep ages marks by (sweepUnrecordedMarks), and the
	// block-index tick times its object pass by (objectPassInterval).
	now func() time.Time
	// settles counts the settlements Shutdown joins: each armed settlement timer holds one unit
	// from its arming until its callback returns or a stop releases it (scheduleSettleAfterLocked,
	// stopSettleTimer), and a settlement run in a timer's place takes that timer's unit over
	// (takeSettleTimer), or one of its own when it took none (settleOwedNow).
	settles duty.Work
	// evictions counts the evictions Shutdown joins: a failed room's (failRoomLocked) and the
	// closes the append gate's refusals and a replaced history start (refuseClosedIssueAppend,
	// closeRoomOnReplacedHistory). They flush the room through the store, so shutdown joins them
	// before it closes.
	evictions duty.Work
	// parkedAppends counts the rooms' appenders of parked bytes (handOffParked), which Shutdown
	// waits for once ygo's Shutdown has ended the read loops that hand bytes off. It is never
	// stopped: an appender a read loop or a releaser of held messages (awaitQueuedParked) starts
	// while that wait runs is counted, and the wait waits for it too.
	parkedAppends duty.Work
	// refusals counts the durable rewrites after a guarded landing refused page content
	// (refuseGuardedLater). They run outside the document goroutine and every lock, and Shutdown
	// joins them before the store goes.
	refusals duty.Work
	// pageApplies holds the transaction origins ygo uses for page applies now inside onPeerUpdate.
	// The room's judged-origin predicate reads it under the document lock, so it calls nothing.
	pageApplies sync.Map
	// pageCheckJudged sees each item the page membership check visits; nil outside tests.
	pageCheckJudged func(crdt.InsertedItem)
	// afterGuardedRefusal runs after a guarded refusal's transaction; nil outside tests.
	afterGuardedRefusal func(room string, won []crdt.ID, err error)
	// gateMu makes the stop of admission one moment: stopAccepting stores stopping and stops
	// settles, evictions and refusals under it, and every new admission of each takes its Begin
	// under it, so an admission comes wholly before that stop, counted, or wholly after it,
	// refused by every group, and no admission succeeds once a reader of stopping can see it set.
	//
	// Lock order: a room's mu is taken BEFORE this - failRoomLocked and
	// scheduleSettleAfterLocked both run under it - so nothing may take a room's mu while
	// holding this one. Shutdown therefore holds it around the stop alone, never across the
	// rooms.Range that locks each room.
	gateMu          sync.Mutex
	nextSettleTimer atomic.Uint64
	// roomGenerations is where every roomState.roomGeneration is drawn from (nextRoomGeneration),
	// so no two states of the service ever stand at one generation.
	roomGenerations atomic.Uint64
	timerMu         sync.Mutex
	// timers reserve their ID before creating an immediate timer, whose callback
	// can run before the clock's AfterFunc returns the Timer to its caller.
	timers     map[uint64]clock.Timer
	suppressMu sync.Mutex
	suppressed map[string][]*suppressSlot
	// serviceOrigins holds the transaction origins of the service's own in-flight Server.Apply
	// calls (see serviceTransact), so a room's update observer can tell a service mutation from
	// a browser peer's edit. Every other origin a live document reports, but a published live
	// write's (liveWriteOrigin), is a connected peer.
	serviceOrigins   sync.Map
	conditionalGates sync.Map
	// rebuilding names the documents a rebuild holds (RebuildDocument): their rooms refuse
	// loads and injections until the rebuild's transaction ends (Ledger.endRebuilds).
	rebuilding sync.Map
	// preloads holds, per room, the durable state a document socket's admission check decoded
	// (*preloadedDocument), for the room load that socket makes next (takePreload).
	preloads sync.Map
	// schemaAdmissions holds each document socket's schema admission, from authorize until the
	// socket ends: the token's answer reads it (authorizeSchemaVersion), and so does the re-check
	// that closes a socket the live fleet no longer admits (RunSchemaAdmission).
	schemaAdmissions schemaAdmissions
	// schemaRechecks counts the re-check's passes and the sockets they closed
	// (recheckSchemaAdmissions); the test hooks serve it (SchemaRechecks).
	schemaRechecks schemaRecheckCounts
	// schemaRecheckWindow is the re-check's period (schemaRecheckPeriod); zero, which New leaves
	// it, means the registry's live window, processes.LiveWindow. Only a test sets it, before it
	// starts RunSchemaAdmission, to see the ticker's passes in milliseconds: a test that wrote
	// processes.LiveWindow instead would change the window under every test beside it.
	schemaRecheckWindow time.Duration
	// renderings holds, for each resident room document, a weak pointer to the rendering state its
	// room keeps (weak.Pointer[roomRendering]), which classifies its commits and feeds its
	// resident reads, keyed by a weak pointer to that document (keepRendering).
	renderings sync.Map
	// renderPaths counts how the renderings the rooms' commit notes and the document writes need
	// were had (renderPathCounts); every room counts on it (keepRendering).
	renderPaths renderPathCounts
	// commitHooks are the test hooks of the rooms' commit notes, deliveries and queued classes
	// (commitHooks); every room reads them (keepRendering).
	commitHooks commitHooks
	// forkTrees counts the trees read off write transactions' forks and the reads that taking the
	// write's rendering in their place avoided (forkTreeCounts).
	forkTrees forkTreeCounts
	// instances lists, for each resident room document, what that instance records about the
	// durable history behind it (*roomInstance): the updates whose writes can have recorded a
	// pending author, and the durable version the instance stands at, keyed by a weak pointer to
	// the document (keepInstance). roomLoads holds what each room's load records between its read
	// of the store (servicePersistenceAdapter.LoadDoc) and the instance the hook ygo calls next on
	// the same goroutine starts (onLoadDocument): the head that read saw, the state it read, which
	// that hook decodes into the room's document (bootstrapLoadedState), and every version this process
	// appended while the load ran, which reaches no instance of its own (roomLoad).
	instances sync.Map
	roomLoads sync.Map
	// reads holds the renderings of the documents cold reads served, each under the stored state
	// it was rendered from (coldRead), within the budget New gives it from the Go memory limit
	// (readBudgetFor).
	reads *documentReads
	// roomCap and connectionCap are the most room places and socket connections a document socket
	// may find before it is refused (reserveRoom, reserveConnection): Deps.MaxLiveRooms and
	// Deps.MaxDocConnections, else maxLiveRooms and maxRoomConnections. roomSlots holds the room
	// places, residentRooms counts the rooms ygo holds from each one's OnLoadDocument to its
	// OnUnloadDocument, and connections the sockets registered on the room records and the sockets
	// that reserved a connection (reserveConnection, removeConnection), so neither cap walks the
	// rooms.
	roomCap       int
	connectionCap int
	roomSlots     roomSlots
	residentRooms atomic.Int64
	connections   atomic.Int64
	// documentSockets holds the close of every document socket this process is serving, keyed by
	// the record the socket holds (holdDocumentSocket): the schema switch closes them all
	// (CloseDocumentSockets), and each socket forgets its own as it ends.
	documentSockets sync.Map
	// schemaSwitches counts the schema switches this process has run (CloseDocumentSockets). A
	// socket's admission reads it before it reads the document and again once the socket is
	// held, so a switch between the two, whose close found nothing to close, closes the socket
	// all the same (ServeHTTP).
	schemaSwitches atomic.Uint64
	// residentBytes is the encoded bytes the loads ygo holds took, each load's own history and
	// every update the room it left behind has committed since (residentLoad), for the room
	// figures: loaded state only. The bytes a commit parks after the load - structs and deletions
	// waiting for an edit the room has not received, which sit in ygo's pending queue inside the
	// room's document until they integrate or the room unloads - are not counted; parked rows
	// already stored are part of the history a later load decodes, and count there. ygo bounds
	// the parked ones per room by Server.MaxPendingItems, which this service sets to
	// maxUpdateItems (1<<20; New, below, and persistence.go), refusing an update that would park
	// more items, or more delete ranges, than that (ygo v1.55.1-sami.1
	// provider/websocket/server.go:1246-1248): a count, not bytes.
	// Each load's bytes are counted against that load's token, and each unload of a name ends the
	// name's oldest token, so a room that loaded again before an earlier room of the same name
	// reported its unload keeps its own; two ended rooms that unload out of order each end the
	// other's, and the total is exact once both have run (roomUnloaded).
	residentBytes atomic.Int64
	// appendFigures counts what the rooms' browser append transactions did (room_appends.go), for
	// the room figures, as settlementWakeups counts the wakes of the waits for a room's appends
	// (settlementWoke).
	appendFigures roomAppendFigures
	// holdTimings is the store wait's parts (hold_timings.go), which RoomFigures serves as HoldMs.
	holdTimings       holdTimings
	settlementWakeups atomic.Uint64
	// warmingAppends is set while warmRoomAppends opens a connection of the room-appends pool, so
	// rooms that load together open one, not one each.
	warmingAppends atomic.Bool
	// hooks is the test hooks' state (testhooks_rooms.go), nil unless Deps.TestHooks is set.
	hooks *testHooks
	// safeDeleteHooks is Deps.SafeDeleteHooks: nil, production's, reads every check of a
	// document's safe delete on and no store delay.
	safeDeleteHooks *safedeletehooks.Switches
	// storeDelivery is how long a document message waits for the store before its room's sockets
	// close (Deps.StoreDeliveryLimit, documentStoreDeliveryLimit; send_hold.go).
	storeDelivery time.Duration
	// compactions is the queue of the documents this service compacts, whose worker New starts,
	// Shutdown stops and Quiesce pauses (compactionQueue), and which New shuts at once where
	// Deps.NoCompactionQueue says so. Every committed append and every load notes its room there;
	// noteStoredUpdates names them.
	compactions *compactionQueue
	// processID names this process to the other envoy-dispatch processes on its database: it is
	// minted once, when the service is built at boot, and is what the room-sync listener's
	// connection carries as its application_name (roomSyncMembers) and what this process stamps
	// on what it sends them (room_sync.go), its default store's announcements included
	// (PgVersioned.processID).
	processID string
	// roomSyncSender is this process's NOTIFY connection to those processes, opened at its first
	// send and closed by Shutdown (roomSyncSender).
	roomSyncSender *roomSyncSender
	// catchUps brings this process's rooms up to the stored head when another process appends
	// (roomCatchUps), on the room-sync lane RegisterRoomSync runs.
	catchUps *roomCatchUps
	// awarenessRelay carries this process's rooms' awareness to the other processes and is ygo's
	// relay (awareness_relay.go); the other processes' reaches it on room sync's awareness lane.
	awarenessRelay *awarenessRelay
	// roomQueries asks the other processes about a document room and answers their questions
	// (room_query.go), on room sync's query and answer lanes.
	roomQueries *roomQueries
	// hostname names this process on each document socket's upgrade (ProcessHeader), read once
	// when the service is built; empty when the host would not say, and then no header is sent.
	hostname string
	// logger is Deps.Logger as New was handed it, nil included: every line of the service goes
	// through log, which reads the default at the line when it is nil, and whatever writes later
	// on the service's behalf keeps this and never log's answer.
	logger          *slog.Logger
	beforePeerApply func(room string)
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
	// instance is the room instance that listed the slot's repair among those its document
	// messages wait for (Service.listRepair), which forgets it once the repair's writer has
	// committed it (finishSuppressedPersistence); nil for a slot no instance listed.
	instance *roomInstance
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
	// The instance's own lock is taken after suppressMu is let go: listRepair takes them the other
	// way round.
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

// New constructs the ygo server used by Dispatch's document API and websocket
// endpoint.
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
		store:             deps.Store,
		persistence:       persist,
		processID:         processID,
		events:            deps.Events,
		identity:          deps.Identity,
		origins:           deps.Origins,
		settle:            settle,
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
	// kept for one release: decisions-step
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
	// A frame whose apply leaves part of it past the store - a guarded insert not yet judged, or
	// a deletion parked in the ordinary pending queue - is answered 0, so the page keeps its rows:
	// a landing can still refuse a guarded part, and a 1 would delete a row whose edit the room
	// has not applied. Once the part lands the room asks the frame's sender
	// for its state again, and that state's 1 deletes the rows; a refused part gets the refusal
	// (parked_resync.go).
	srv.AnswerParkedNotApplied = true
	// A page frame's relay carries what its own apply integrated. A part it guards waits for
	// its predecessor and reaches other pages only in the separate judged landing commit.
	srv.RelayIntegratedOnly = true
	srv.CompactEvery = 200
	srv.MaxPendingItems = service.maxPendingItems
	srv.MaxMessageBytes = maxMessageBytes
	srv.PeerWriteQueueSize = peerWriteQueueFrames
	// Held messages count against the bytes too (Server.OnPeerSend), so a socket that stops
	// reading while the store holds its messages is closed at the same bound.
	srv.PeerWriteQueueBytes = cmp.Or(deps.PeerWriteQueueBytes, peerWriteQueueBytes)
	// The deadline on each write to a socket: what the slowest reader the budget admits needs to
	// drain it (peerWriteTimeout), unless a test hands an end of its own (Deps.PeerWriteDeadline).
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
	// Every document message waits in the socket's own ordered list until the store holds the
	// edits it carries (send_hold.go). The server keeps ygo's default SlowPeerDisconnect: with
	// SlowPeerResync it would write a slow socket the room's state past this hook.
	srv.OnPeerSend = service.onPeerSend
	// Each socket is one of its room instance's as soon as it joins, so the instance's failure
	// closes it however quiet it has been (send_hold.go).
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

// RoomFigures is what the document rooms of one Service hold and what their work costs, as the
// loopback profiler's /debug/vars serves it (cmd/dispatch publishes it as dispatch_rooms), so an
// operator can read room memory and append cost from a running process:
//
//   - ResidentRooms, the rooms ygo holds (the loads among reserveRoom's places), RoomRecords, the
//     room records the service keeps, and Connections, the sockets registered on them and the
//     sockets that reserved a connection while they are admitted (reserveConnection's count);
//   - PendingUpdates, the updates the rooms' persistence has yet to take, PendingUpdateBytes, the
//     bytes of the updates the rooms' queues hold, and DurableAppends, the appends not landed;
//   - AppendBatches, AppendedUpdates and AppendRoundTrips, what the rooms' browser append
//     transactions committed and the round trips they sent, and BatchSizes, how many committed
//     batches stored how many updates, by bucket ("1", "2", "3-4", ... "129-256");
//   - Pools, the room-appends and rooms pools' connection figures;
//   - ReadCache, the cold reads' cache's weight, entries and budget; Preloads, the cold sockets'
//     states waiting for their room's load; ResidentBytes, the encoded bytes the loads ygo holds
//     took (each load's history and every update it committed since, taken back when an unload
//     of the name ends that load's token): loaded state only, without the parked updates ygo
//     bounds per room by MaxPendingItems, a count of items and delete ranges, not bytes
//     (Service.residentBytes);
//   - SettlementWakeups, the wakes of the waits for a room's appends.
type RoomFigures struct {
	ResidentRooms      int64             `json:"resident_rooms"`
	RoomRecords        int               `json:"room_records"`
	Connections        int64             `json:"connections"`
	PendingUpdates     int               `json:"pending_updates"`
	PendingUpdateBytes int               `json:"pending_update_bytes"`
	DurableAppends     int64             `json:"durable_appends"`
	AppendBatches      uint64            `json:"append_batches"`
	AppendedUpdates    uint64            `json:"appended_updates"`
	AppendRoundTrips   uint64            `json:"append_round_trips"`
	BatchSizes         map[string]uint64 `json:"batch_sizes"`
	Pools              RoomPoolFigures   `json:"pools"`
	ReadCache          ReadCacheFigures  `json:"read_cache"`
	Preloads           int               `json:"preloads"`
	ResidentBytes      int64             `json:"resident_bytes"`
	SettlementWakeups  uint64            `json:"settlement_wakeups"`
	// HoldMs is each part of a browser update's store wait and of a held message's release
	// (holdTimingParts): how many fell in each bucket, by its upper bound in milliseconds.
	HoldMs map[string]map[string]uint64 `json:"hold_ms"`
}

// RoomPoolFigures is the room-appends and the rooms pools' PoolFigures.
type RoomPoolFigures struct {
	RoomAppends PoolFigures `json:"room_appends"`
	Rooms       PoolFigures `json:"rooms"`
}

// PoolFigures is one pool's Stat: connections held now and idle now, acquires that found no idle
// connection, and the time acquires waited in all. A pool not opened yet is all zeros.
type PoolFigures struct {
	Acquired          int32 `json:"acquired"`
	Idle              int32 `json:"idle"`
	EmptyAcquires     int64 `json:"empty_acquires"`
	AcquireDurationNS int64 `json:"acquire_duration_ns"`
}

// ReadCacheFigures is the cold reads' cache's weight, entry count and budget.
type ReadCacheFigures struct {
	Bytes   int64 `json:"bytes"`
	Entries int   `json:"entries"`
	Budget  int64 `json:"budget"`
}

// RoomFigures computes the figures now. It takes each room record's lock in turn, briefly, and the
// read cache's, and touches no database: a pool not opened yet is reported as zeros rather than
// opened.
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

// ShutdownDrainBudget bounds the part of Shutdown that waits on document work - each room's durable
// appends landing, and the settlements owed - inside whatever deadline its caller
// passes. It is sized 5 s short of the document service's own budget (cmd/dispatch's
// documentShutdownTimeout), so a burst of writes still landing when Shutdown begins - not only the
// ones already queued - has room to finish: the live durableAppends counter waits for every append
// a room's writer records, whenever Shutdown's scan found the room, not just the ones it already
// held. A settlement it cuts short, and the close of its room's editors that follows it, get what
// is left of the caller's deadline, so a caller's deadline has to exceed it. The budget runs on
// Deps.Clock, the real clock in production. Deps.ShutdownDrainDeadline, which only a test process
// sets, ends the drain at that wall-clock moment instead, measured and armed on the wall clock
// whatever Deps.Clock is, as socketWriteTimeout arms the socket deadlines.
const ShutdownDrainBudget = 9 * time.Second

// Shutdown stops queued settlements and runs one worker per loaded room inside the drain budget:
// it waits for the room's durable appends to land, reads whether the room's document owes a
// settlement, settles it if so, and closes the editors connected to the room once that settlement
// has returned. Shutdown then joins the settlements and evictions already running and flushes
// ygo's document persistence workers.
//
// Each room spends the budget on its own work alone: a room whose append is slow to store, or
// whose editor keeps sending updates, leaves only its own settlement to the next process, never
// another room's, and Shutdown returns that room's drain error. A room with an editor connected
// is settled while it is still loaded and only then closed: ygo's CloseRoom evicts the room as it
// closes its peers, and a settlement does not load a room during shutdown, so a room closed first
// would leave its settlement to the next process. An edit made while its room settles is left to
// that process too. The one load Shutdown makes is for a document whose settlement this process
// had armed when Shutdown found it: a cold write (publishLiveWrite) arms one with no room
// resident, and its timer would have loaded the room when it fired, so Shutdown's settlement of
// that document loads the room in the timer's place (settleRoomWithin's mayLoad).
//
// A settlement the budget cuts short is not lost. Its database work is cancelled and its
// transaction rolls back, and the pending-settlement row the document's updates wrote
// (markSettlementPending) arms it again on the room's next load (onLoadDocument) or at the next
// resumption (RunSettlementResumption). For each document that owed a settlement Shutdown logs
// whether it settled or was left to resume; once the caller's deadline has passed it cannot read
// that back, and its error names those documents.
//
// The compaction queue takes no note and starts no compaction once Shutdown begins, and drops the
// documents it held, which a later process compacts. A compaction already running finishes within
// ctx, and is cancelled once ctx ends; either way Shutdown returns only after the queue's worker
// has, so nothing of it outlives the store's pools, which its caller closes next.
func (s *Service) Shutdown(ctx context.Context) error {
	if shutdownStartedHook != nil {
		shutdownStartedHook(s)
	}
	defer func() {
		if shutdownServiceHook != nil {
			shutdownServiceHook(s)
		}
	}()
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
	// ygo's Shutdown has ended every read loop, so no read loop hands bytes off after this wait
	// begins. A releaser of held messages can still start an appender for bytes already queued
	// (awaitQueuedParked); one that begins before the wait ends is waited for, so the appenders
	// store what was handed off before the store goes.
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

// Quiesce closes every live document room, flushing each through the store, and waits for the
// settlements already in flight to finish. Unlike Shutdown it leaves the service able to load
// rooms again, so the next document read starts from what the database now holds.
//
// Nothing in production calls it. It exists so the browser-test harness can truncate its
// database between scenarios with every document the previous scenario had open already
// written: a settlement still running would write to tables the truncate has just emptied, or
// wait on the truncate's locks and fail once it commits. The compaction queue is held for the
// same reason: it takes no note while Quiesce runs, Quiesce waits for a compaction already
// running and drops the documents the queue held, and the queue takes notes again once Quiesce
// returns.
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

// ArtifactVersionEventPayload is the one shape an `artifact.version` event is built from,
// wherever it is appended, and it takes what the write moved in the reference graph, so no
// producer can stay silent about the batched backlink counts it changed.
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

func stampBlockIDs(doc *crdt.Doc, origin any) (*pmdoc.Node, int, []stampedAsk, error) {
	minted := 0
	var stamped []stampedAsk
	tree, err := rewriteLiveWith(doc, origin, func(live *pmdoc.Node) bool {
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

func settlementCredit(ctx context.Context, tx pgx.Tx, state *roomState, room string, read settlementRead) (settlementVersionCredit, error) {
	owed, err := transactionPendingAuthors(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	recorded, recordedKept, err := readSettlementEditSource(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	durableLatest, err := readLastPerson(ctx, tx, room)
	if err != nil {
		return settlementVersionCredit{}, err
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return settlementAuthors(state, owed, recorded, recordedKept, durableLatest, read.through), nil
}

func settlementAuthors(state *roomState, owed map[string]model.Actor, recorded *model.Actor, recordedKept bool, durableLatest *model.Actor, through uint64) settlementVersionCredit {
	capture := captureAuthors(state, owed, durableLatest, nil, nil, through)
	credit := settlementVersionCredit{capture: capture, state: state, authors: actorSlice(capture.authors)}
	latest := recorded
	var newest uint64
	for _, record := range capture.inflight {
		if record.seq > newest {
			newest, latest = record.seq, record.lastActor
		}
	}
	if latest != nil {
		if _, found := capture.authors[actorKey(*latest)]; found || len(credit.authors) == 0 {
			credit.actor = *latest
			credit.kept = !found && newest == 0 && recordedKept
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

// ScheduleSettlement queues the document closer after its caller's transaction commits.
func (s *Service) ScheduleSettlement(artifactID string) {
	s.scheduleSettle(artifactID)
}

// SettleNow arms the document's settlement to run at once rather than at the end of the settle
// window (settleAfter with no delay): it replaces the timer a write armed, and a settlement with
// nothing owed writes nothing. A settlement armed this way waits for the room's appends as any
// other does (settleRoomWithin). Nothing in production calls it. It exists for tests that hold a
// write unsettled across a window wide enough to land another write in it: once that write has
// landed, the test settles the document now instead of waiting the window out.
func (s *Service) SettleNow(artifactID string) {
	s.settleAfter(artifactID, 0)
}

type BlockIDBackfill struct {
	ArtifactID string
	Stamped    int
	Skipped    string
	Err        error
}

// BackfillBlockIDs runs the identity closure against every live document: a deleted one is left
// out of the list (its row of artifact_deletions), since no room of it loads (issueOpen) and the closure runs in a
// room. A document failure is reported with that document so later documents can still be
// stamped. A document whose delete lands after the list is made is reported as skipped, not as a
// failure: either its room does not load, or the room that stood is behind the delete's count and
// the gate refuses its stamp (gateAppend, ErrDocumentDeleted), and the document is as the delete
// left it, which is what the delete asked for.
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
		_, minted, stampRenamed, err := stampBlockIDs(doc, origin)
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

// CloseDeletedRoom closes this process's room of artifactID while the document is marked deleted,
// retired (RetireDocument), or its row has gone (api's removeArtifact). The deleted mark is one an
// earlier build's delete wrote and that build's restore clears; no route of this build writes or
// clears it. A document that build restored keeps its room unless it is still retired. A room of a
// document marked deleted has every socket closed first, each with its own code, before the room's
// eviction ends them (closeDeletedRoomSockets). Every close
// of a room for a delete or a removal is this one but two: the close of a room instance whose own
// append the gate refused for the delete, which takes that instance whatever the mark reads
// (refuseDeletedDocumentAppend), and the removing process's own close, which this build's removal
// makes by name once it has committed (Evict). This one is the removal lane's on every process
// (documentRemoved), which a refused update that carries no instance goes through too.
// Retirements use that same lane. A process holding no room of the document, resident or loading
// (roomHeld), has nothing to close, which is read first.
//
// Each of those closes comes after the delete's commit, and by then that build may have restored
// the document and a browser opened it again: a browser loaded a room of the live document, or
// joined the room another browser had held open across the delete. So the close reads the mark in
// a transaction of its own, under the document owner's lock (lockArtifactOwner, the lock and the
// read a settlement makes), and closes the room while that transaction still holds the lock. That
// build's restore takes the same lock before it clears the mark and holds it until it commits, so
// the read and the close are one step against it: a restore that committed first is what the read
// sees, and the room is left open unless it is still retired; one that has not cannot commit until
// the close has returned. Until then the deleted mark stands for every reader, and a socket's
// admission and a room's load each refuse a deleted document (issueOpen). A retired document's
// socket is refused too (ServeHTTP). The close by name (Evict) takes rooms either mark owes a
// close. A row that has gone has no owner to lock, and nothing brings it back: its room is closed
// with no lock held.
//
// The lock held across the close is the owner's, not the room's (lockDocumentRoom), which that
// build's restore takes too: the close flushes the room's persistence, whose appends take the
// room's lock, so a close holding it would wait for itself. Nothing the close waits for takes the
// owner's lock or a connection of the shared pool, which this transaction holds one of. The
// flush's appends take the room's lock alone, on a connection of the room-appends pool
// (appendRoomTx), and a compaction its own pool's. A caller inside the room, whom the close waits
// to leave (roomServer.closeWhenFree), waits for no owner's lock there: a live write takes it
// before it enters (joinLiveWrite), a settlement's warm-up leaves before the settlement takes it
// (settlement.take), and no settlement of the document holds it to repair the room while this
// close does. The settlement a browser's departure runs, which takes it, runs on that browser's
// goroutine once ygo has let the close go on (settleLastPeer). Nor does the close take a
// connection of the shared pool on this goroutine: under a ctx the pool tracks, as the removal
// lane's is, that would be refused (poolguard.ErrNestedAcquire).
//
// The delete took the room's lock (LockDocumentRoom) before it wrote its mark, as this build's
// removal takes it before it reads what the document holds, so every append the room made before
// then committed first or waited behind it. What a closed room can still hold is an update it has
// not appended; it is lost by this close.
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

// closeRefusedAppend fails delivery before starting the instance's one close. Shutdown joins
// the close unless it has already stopped accepting work. The goroutine lets the append worker
// return before the close waits for it.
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

// evictRefusedInstance closes the instance whose append the gate refused, not a replacement
// loaded under the same document ID.
// It is the closed issue's refusal's close (closeRefusedAppendRoom) without the parts that are the
// closed issue's - the record's read of the issue, its closed flag and the latest edit source
// written to the pending-settlement row: one try holds the room's close gate for its check that
// the room still holds instance and for the close (roomServer.closeOwned). ygo takes a room out of
// its map before it waits for the room's persistence worker, so a browser can load the room again
// while a close in front of this one waits, and the restore can commit and a browser open the
// document before this close runs; a room loaded either way is another instance, loaded from the
// store, and is left as it is. A check made before the gate would not do, since the room can be
// replaced between that check and the close.
//
// The room's record gets what an eviction gives it (Evict), and only from a check that passed,
// since the record outlives the room and a room loaded since is on it too: a check that passes
// ends what the record armed (invalidateForEviction) while the name still holds instance, so what
// it ends is that instance's, and the close it lets through settles the record (forgetEvicted).
// A close ygo refuses because a caller is inside the room is tried again once that caller has
// left, and the gate goes between the tries (closeWhenFree), so a later try can find the name
// holding another instance; it closes nothing and touches nothing, and that room arms its own.
//
// The close is as safe against the gates and the pools as closeRefusedAppendRoom's, with less in
// it: it holds no transaction, no lock of the document and no pooled connection, and it does no
// I/O under the gate but ygo's close. Nothing it waits for waits on it: the room's persistence,
// which the close flushes, runs on ygo's worker, not on this goroutine, and appends under the
// room's lock on the room-appends pool (appendRoomTx); a caller inside the room is waited for with
// the gate let go between tries (closeWhenFree), and the one taker of a gate that is no close
// refuses rather than waits (roomServer.holdOpen). Holding no lock of the document's owner, it
// keeps no restore waiting either, and needs none: what it checks is the instance, not the mark.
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
		// The room stays open with the refused edit in it until this process's next close of
		// it: its instance's mark is taken, so no later refusal of it starts one.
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

// Evict closes a live room so the next access reloads the durable document without treating the
// room as failed. Tests, including those in package api, call it to force a room to reload, and a
// delete's close calls it once it has read the document still deleted (CloseDeletedRoom). It
// checks nothing about the room: the service's own closes of a room whose stored history was
// replaced go through closeRoomBehindHead and reloadReplacedRoom, which reserve the room first
// (reserveRoomCloseLocked) and close the instance they checked (closeRoomInstance). ctx bounds
// retries while a caller is inside the room; it cannot interrupt ygo's close once one starts,
// including its wait for a room to finish loading. A caller whose ctx has already ended closes
// nothing. A caller inside its own Apply on the room must not call it, since it would wait for
// itself.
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

// delayObserver waits out observer_delay_ms (safedeletehooks.Switches.ObserverDelay) in a room's
// update observer, after the room has applied the update and before the observer's drain lists
// its class: production holds no switches and waits for nothing.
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
	// The instance is the room's, whatever its updates are queued as: one that holds only a
	// repair, or nothing at all, has sockets to close too.
	failed := s.liveInstance(room)
	failed.failDelivery(cause)
	// The failed room's updates are dropped, or stored as their observer recorded them once
	// handed over (handOverFailedRoomLocked): no class of it is measured on the shadow again.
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

// WithoutRecoveryWait marks ctx so that a document read under it fails with ErrServiceUnavailable
// on a failed room instead of waiting for the room's eviction, as an operation inside a
// transaction does (awaitRoomRecovery). It is for a read whose answer only decorates the response
// it is part of - a comment's or ask's anchor_block - since the eviction compacts under the
// document's advisory lock, which any transaction can hold, and a request's context carries no
// deadline to end the wait.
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
