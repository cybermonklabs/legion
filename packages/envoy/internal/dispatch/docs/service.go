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
	// maxLiveRooms is how many rooms may hold a place - ygo's rooms, loaded or loading through
	// their OnLoadDocument, whoever opened them, and the rooms document sockets reserved - before
	// a document socket is refused a room of its own (reserveRoom), unless Deps.MaxLiveRooms names
	// another number.
	maxLiveRooms = 1_000
	// maxRoomConnections is how many socket connections, registered or reserved by a socket being
	// admitted, the service holds before it refuses the next document socket (reserveConnection),
	// unless Deps.MaxDocConnections names another number.
	maxRoomConnections = 1_000
	// roomIdleTimeout is how long a room stays resident after its last peer leaves, or after the
	// last Server.Apply on a room no peer is in returns (New). A peer that returns within it
	// rejoins the warm room rather than reloading the document.
	roomIdleTimeout = time.Minute
)

// DefaultSettle is the settle delay of a service whose Deps.Settle names none (zero or less): how
// long a room's settlement waits after its last flushed edit (Deps.Settle).
const DefaultSettle = 2 * time.Second

// Deps configures the live document service. MaxLiveRooms and MaxDocConnections are its room and
// connection caps (cmd/dispatch's DISPATCH_MAX_LIVE_ROOMS and DISPATCH_MAX_DOC_CONNECTIONS); zero
// is the default, 1,000 each.
type Deps struct {
	Store       *store.Store
	Persistence VersionedStore
	Events      *events.Broker
	Identity    identity.Identity
	// Origins is the web origins whose dashboard URLs the service reads as references
	// (text.ServerOrigins): the canonical one (DISPATCH_SERVER_URL) first, then each other address
	// the server serves (DISPATCH_SERVED_ORIGINS) and each it served before
	// (DISPATCH_FORMER_ORIGINS). A dashboard URL of any of them that a text writes is read as the
	// reference its page names. The zero value reads only `dispatch://` references.
	Origins text.Origins
	// Settle is the settle delay: the delay scheduleSettle arms a room's settlement with, after a
	// flushed edit, for a failed settlement's retry (retrySettle) and for its other callers. Each
	// arming replaces the timer armed before it, so a burst of edits settles once, Settle after the
	// last. The unrecorded-mark sweep (sweepUnrecordedMarks) and settleAfter arm that timer with
	// delays of their own: the time left to a mark's TTL, and the delay settleAfter's caller hands
	// it (SettleNow's 0). Zero or less means DefaultSettle, 2 s. The timer runs on Clock, so with a
	// fake Clock a settlement runs only once the test moves the fake past its delay.
	Settle            time.Duration
	MarkWait          time.Duration
	UnrecordedMarkTTL time.Duration
	MaxLiveRooms      int
	MaxDocConnections int
	// DeferBlockIndexBlocks is the number of blocks above which a document write leaves its block
	// index to the block-index reconciliation (deferBlockIndexBlocks, IndexDocumentReferences).
	// Zero or less means deferBlockIndexBlocks, 2,000, and a deployment leaves it zero. Only a
	// test sets another, so that a write past the bound needs a document of a few blocks rather
	// than two thousand.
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
	srv         *roomServer
	store       *store.Store
	persistence VersionedStore
	events      *events.Broker
	identity    identity.Identity
	origins     text.Origins
	// formGate is the form gate of The Spec that each carry of an approval asks (SetFormGate),
	// nil until api.NewSpecForm sets it: a carry with no gate writes nothing (writeCarriedReview).
	formGate          atomic.Pointer[FormGate]
	settle            time.Duration
	markWait          time.Duration
	unrecordedMarkTTL time.Duration
	// editNoticeQuiet is Deps.EditNoticeQuiet, with its default applied.
	editNoticeQuiet time.Duration
	// shutdownDrain is Deps.ShutdownDrainDeadline.
	shutdownDrain clock.Deadline
	// clock is Deps.Clock, the real clock when that is nil: what every bound and timer Deps.Clock
	// names runs on, each room's settlement timer among them (scheduleSettleAfterLocked), so on a
	// fake every settlement waits until the test moves the fake past its delay.
	clock clock.Clock
	// excerptClock is Deps.Clock as the caller set it, nil in production: the clock the reference
	// excerpt reconciliation reads the moment it hands its statements off (excerptMoment), where
	// nil hands them none and the database's now() alone stamps and judges its retries.
	excerptClock clock.Clock
	// buildCommit is Deps.BuildCommit.
	buildCommit string
	// markingRule is the block index's marking rule this build applies, refs.BlockIndexMarkingRule
	// as New sets it: the rule its marks, its event cursor and its index passes carry
	// (markVersionedDocuments, readEventsAfterCursor, refs.PlanBlocks). A test sets another to run
	// a build of that rule beside this one.
	markingRule int
	// blockIndexBound is Deps.DeferBlockIndexBlocks, deferBlockIndexBlocks when that is zero or
	// less: the number of blocks above which IndexDocumentReferences leaves a version's blocks to
	// the block-index reconciliation.
	blockIndexBound int
	// eventHorizon is the event log's safe horizon the block-index tick reads, which
	// blockIndexHorizon builds under horizonOnce on the first tick that asks for it.
	horizonOnce  sync.Once
	eventHorizon *events.Horizon
	// objectPassFinished is when this process's last object pass that a cursor row records
	// finished with nothing left, in Unix nanoseconds by the service's clock (now), and zero before
	// one has: a block-index tick owes the pass on the process's first tick with a proven horizon
	// and once objectPassInterval has passed since (readEventsAfterCursor). A pass a tick runs
	// before any horizon is proven (objectPassDebt with no recorded time) does not set it.
	objectPassFinished atomic.Int64
	// maxPendingItems is the pending queue the service's rooms decode their stored state under
	// (Server.MaxPendingItems, which New sets from it and ygo reads as each room loads) and the
	// queue the check a room's load is compared with takes (validateUpdate). New sets it to
	// maxUpdateItems, whose comment states the rule; a test lowers it, and the server's, before
	// any room opens (shrinkPendingItems).
	maxPendingItems int
	// afterEditNoticeIDs runs once an edit-notice sweep has read its due ids, with no lock held,
	// and before it locks the first. Nil outside tests; tests use it to delete a document in that
	// window.
	afterEditNoticeIDs func(ids []string)
	// afterEditNoticeRead runs once a sweep has read a due notice under its document owner's lock,
	// before its write phase claims it. Nil outside tests; tests use it to move the notice on behind
	// the sweep, which no writer holding the owner's lock can do.
	afterEditNoticeRead func(artifactID string)
	rooms               sync.Map
	shutdownRooms       sync.Map
	nextConnection      atomic.Uint64
	stopping            atomic.Bool
	// quiescing holds off every settlement while Quiesce empties the rooms, so a timer that
	// fires mid-quiesce cannot re-arm the room Quiesce just closed.
	quiescing atomic.Bool
	// afterSettleWarm runs after settleRoom has warmed the live document and before it
	// reads it. Nil outside tests; tests use it to evict the room in that window.
	afterSettleWarm func(room string)
	// afterSettleLock runs after settleRoom has taken the document's advisory lock and before
	// it touches the room. Nil outside tests; tests use it to fail the room in that window.
	afterSettleLock func(room string)
	// beforeAwarenessWatch is given a room's awareness before the relay registers its own
	// observer on it (awarenessRelay.watchRoomAwareness). Nil outside tests; tests use it to put
	// an observer of their own ahead of the relay's, since ygo fires a room's update observers in
	// the order they were registered.
	beforeAwarenessWatch func(room string, aw *awareness.Awareness)
	// beforeAwarenessRecord runs with what the relay's observer is to send of a change
	// (awarenessRelay.touched) and before it records it (awarenessRelay.record). Nil outside
	// tests; tests use it to announce a departing client again in that window, so the return's
	// own record runs first.
	beforeAwarenessRecord func(room string, aw *awareness.Awareness, entries []awarenessEntry)
	// beforeAwarenessAnswerRecord runs with the states the relay read of a room's local clients
	// to answer another process's query (awarenessRelay.answer) and before it records them
	// (awarenessRelay.record). Nil outside tests; tests use it to hold that read open while the
	// room moves on under it.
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
	logger *slog.Logger
}

// log is the logger a line of the service is written to (logTo of Deps.Logger). A nil service is
// a ledger's that queueWrites made, which belongs to no service, and writes where the default
// points.
func (s *Service) log() *slog.Logger {
	if s == nil {
		return logTo(nil)
	}
	return logTo(s.logger)
}

// logTo is the logger a line of this package is written to: logger, or the default logger as it
// is now when logger is nil, so a caller that hands no logger writes exactly where slog.Info would.
// It answers the logger rather than writing the line itself, so each line still names its own
// call site as its source. A type or closure that writes later keeps the logger it was handed and
// calls logTo at each line, never keeping logTo's answer, which would hold the default as it was
// when kept.
func logTo(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return slog.Default()
	}
	return logger
}

// artifactOwner is what a write to a document reads of it: its issue (nil for a project's own
// document), its project, and, where lockArtifactOwner loaded it, its slug, name, whether it is
// its issue's spec (Primary), whether it is deleted or gone (Removed), and whether it is retired
// (Retired); another reader may set the owner fields alone. Deleted and retired are independent
// marks, read in the statement after the owner's lock, which both writers take: a writer holding
// the lock sees either mark committed before it, and neither mark changes until its transaction
// ends.
type artifactOwner struct {
	IssueKey *string
	Project  string
	Slug     string
	Name     string
	Retired  bool
	Primary  bool
	Removed  bool
}

// lockArtifactOwner loads an artifact's owner, then takes that owner's lock (store.LockOwner): the
// artifact itself for a project document, its issue otherwise. The lock is a transaction advisory
// lock, so it serialises this writer against every other writer of the owner without taking a row
// lock, and so without giving the transaction a transaction id or blocking the `for key share` a
// child insert takes - see lockDocumentRoom for why that is the rule. Whether the issue is open,
// whether the document is marked deleted (its row of artifact_deletions) or its row has gone
// (Removed), and whether it is retired (Retired) are read in the statement after the lock, sent with
// it (store.LockOwnerAndRead), so a close, delete or retirement committed while this waited is seen.
//
// On a ledger that queues tx's writes (queueFor), the owner is the row the read phase registered
// beside the document's ask where it did (Ledger.RegisterArtifactOwner), else the stored row's,
// and what the lock's read answered is kept (Ledger.holdOwner), so a later call in the same
// transaction answers it with no statement. That answer holds until the transaction ends: the
// owner's lock is held until then, and taking it again would return at once; beside an earlier
// build the owner's rows were taken with it; another transaction closes the issue, deletes or
// restores the document, or retires it only under that lock; and this one's own writes are queued
// for its write phase, after which the ledger answers nothing (queueFor), but for a close a route
// stamps once its document work is done (api's writeIssue) and a retirement, which forgets the
// answer (retireDocument).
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
	// committed is the update a repair's transaction committed (recordSuppressedCommit), set before
	// ygo hands that update to the room's persistence.
	committed []byte
	// instance is the room instance that listed the slot's repair among those its document
	// messages wait for (Service.listRepair), which forgets it once the repair's writer has
	// committed it (finishSuppressedPersistence); nil for a slot no instance listed.
	instance *roomInstance
}

// identityClosureOrigin identifies a server-owned repair transaction - settlement's, or the
// block-id backfill's - and carries the suppression slot its update is held from the room's
// persistence by. Being non-zero sized also keeps each origin distinct, since ygo compares origins
// by interface equality.
type identityClosureOrigin struct{ slot *suppressSlot }

// recordSuppressedCommit records on slot the update its repair transaction committed. The room's
// update observer runs it (onLoadDocument) on the committing goroutine before ygo's own
// persistence observer, which the room registers after OnLoadDocument, so the slot holds the
// update before the room's persistence is handed it.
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

// applyCaptured runs mutate on room's live document, whose transactions it tags with origin,
// and returns the updates the room recorded for that origin, in order: the bytes the room's
// persistence observer is handed, which a suppression slot must match. A mutation that changes
// nothing is no error. A mutation that fails returns the updates it recorded before it failed.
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

// errRoomReplaced is a repair refused because the room no longer holds the document its caller
// read - the room was evicted, by ygo's idle sweep once its last browser left or the API last
// touched it, or by a CloseRoom, and the write would load a replacement from the store - or
// because a close of the room is under way (roomServer). A settlement also stops short with it
// when the room it warmed is gone before it holds it (take) or before it catches it up
// (readLocked, catchUpGone), retired or replaced; its retry decides by the room's generation
// whether to arm the settlement again (retrySettleLocked).
var errRoomReplaced = errors.New("document room was replaced")

// applySuppressed writes one repair - settlement's, or the block-id backfill's - into room's live
// document under a suppression slot of its own: mutate writes at most one transaction, tagged with
// the origin it is handed. The room's persistence worker is handed each transaction's update on its
// own, so a slot matches exactly one. It returns the slot with the update when the transaction
// changed the document, and otherwise neither, having released the slot: a slot left queued holds
// the worker at the room's next update. A repair computed against the document as it stands finds
// nothing to write when another writer has made it unnecessary since the caller read the document
// (LEGION-479), and a transaction that changes nothing commits no update (ygo calls no update
// observer for it), so its slot is cancelled, as a mutation that ran no transaction's is. One that
// fails after its transaction ran returns the slot and the update with its error: what it wrote is
// in the room, so its caller discards the slot and fails the room.
//
// A repair is written only into want, the document its caller read, when want is not nil: one
// written into a replacement the room loaded since would be versioned from want, which never got
// it. It is written only into the document the room holds while no close of the room is under
// way, and it holds off those closes until its transaction's update is in the room's persistence
// (roomServer). A refused repair writes nothing and returns errRoomReplaced.
func (s *Service) applySuppressed(ctx context.Context, room string, want *crdt.Doc, mutate func(doc *crdt.Doc, origin any) error) (*suppressSlot, []byte, error) {
	slot := s.prepareSuppressedPersistence(room)
	origin := &identityClosureOrigin{slot: slot}
	updates, err := s.applyCaptured(ctx, room, origin, func(doc *crdt.Doc) error {
		if want != nil && doc != want {
			return errRoomReplaced
		}
		// Taken after Server.Apply's injection check, which waits for a failed room's eviction
		// outside a transaction. A repair therefore never holds the gate while waiting for that
		// eviction, and holdOpen rechecks that this room still holds doc before it does.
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

// discardSuppressedPersistence prevents completed live mutations from falling
// back to ygo's independent persistence after their enclosing transaction failed.
// The persistence callback consumes each slot and discards its matching update.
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

// consumeSuppressedPersistence takes the suppression slot of the writer whose update this is, and
// reports whether the room's persistence leaves update to that writer (taken). Slots are queued in
// the order their writers prepare them, and updates reach the room's worker in the order ygo hands
// them on, and the two need not agree: a published write and a settlement's repair each prepare a
// slot before their transaction, and the document's lock can take the second one's first. So an
// update takes its own slot wherever it stands in the queue: the one a repair's commit recorded it
// on (recordSuppressedCommit), or the one a published write or a catch-up finished with it
// (finishSuppressedPersistence), both set before ygo hands the update on. It waits for that
// slot's writer to finish, which holds off the worker's removal of the update's class
// (finishUpdateClass) until then.
//
// Paired with the first slot instead, an update that met another writer's slot there went by as
// no slot's and left its own slot queued. A repair's update lost its class while the repair's
// writer had still to store it (storeRepair, errUnclassifiedRepair), which fails the room. A
// published write's or a catch-up's lost nothing, its class being stored, but its slot stayed at
// the head, where a later repair's update met it and lost its class the same way.
//
// An update that is no writer's - a browser's - waits until the writer of the first slot queued
// has finished that slot, and then goes by as no slot's. That holds back a browser's update that
// ygo hands on ahead of the first writer's own update: it is stored only once that writer is done,
// a repair's writer once its transaction has committed (finishSlots), a published write's once its
// update is in the room (onLoadDocument), never while the writer is still in its write. A browser
// update whose bytes match a repair's - a deletion leaves an update that carries no struct, only
// its own deletes, so a browser's deletion of the items a repair deleted leaves the repair's bytes
// - takes that repair's slot, and is stored all the same, its own class not being stored
// (StoreUpdateStored).
//
// A slot its writer discarded (discardSuppressedPersistence) is taken too, by that writer's own
// committed update alone: the writer stored nothing of it - a block-id backfill whose store write
// failed, a settlement that ends without storing its stamp - and the room's persistence does not
// store it either. So taken answers for a discarded slot as for a finished one, and discarded is
// true only for an update that took a discarded slot: an update no committed transaction holds
// (StoreUpdateStored).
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
			// A discarded repair's slot is consumed by that repair's own update alone.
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

// consumeSlotLocked marks room's suppression slot at index at consumed and takes it out of the
// queue in place: the head by reslicing, as the worker takes most slots, any other by moving the
// slots after it down. The caller holds suppressMu.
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

// purgeSuppressedPersistence releases callbacks held for a failed room without
// allowing its discarded slot to apply to a successor room with the same name.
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

// newServiceHook is nil outside this package's own tests, where the leak check installs it
// (service_leak_test.go's init). New calls it on every service it builds, which is the only place
// that sees them all: a service is handed to its test, not to any registry, so nothing else can
// count the ones the tests build or tell which of them are still alive when the binary ends. The
// cost in production is one nil check per service.
var newServiceHook func(*Service)

// shutdownStartedHook is nil outside this package's own tests, where the leak check installs it
// beside newServiceHook. Shutdown calls it first, before anything else it does: the service's own
// report that a shutdown of it began, which tells the leak check a service a test shut down from
// one no test ever did. The cost in production is one nil check per shutdown.
var shutdownStartedHook func(*Service)

// shutdownServiceHook is nil outside this package's own tests, where the leak check installs it
// beside newServiceHook. Shutdown calls it last, once everything else it does has returned: the
// service's own report that its shutdown finished, which tells the leak check a service whose
// shutdown finished from one whose shutdown is still running. The cost in production is one nil
// check per shutdown.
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
	// The Go memory limit is the process's, set before New runs (GOMEMLIMIT, or the runtime's
	// default of none), so the budget is read once here.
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
	// A service that must schedule no compaction shuts its queue as Shutdown does: the worker
	// returns at its next take, and every note after finds the queue shut.
	// kept for one release: decisions-step
	if deps.NoCompactionQueue {
		service.compactions.shutDown()
	}
	// The store tells the queue of every append it commits and every load it reads; a store that
	// wraps a PgVersioned - a test's, to fail or hold one of its calls - tells it through the one
	// it wraps.
	note := service.noteStoredUpdates
	persist.pgVersioned().noteStored.Store(&note)
	adapter := &servicePersistenceAdapter{store: persist, service: service}
	srv := websocket.NewServerWithPersistence(adapter)
	srv.HocuspocusFraming = true
	// ygo's server writes its lines - a connection's lifecycle, a failed write, a slow peer - where
	// the service writes its own, and falls back to the default at each line as log does.
	srv.Logger = deps.Logger
	// Transactional server-side edits suppress one automatic ygo write and append it inside the API
	// transaction, so ygo hands the room's persistence each update on its own, one call per update,
	// and each update is stored as a row of its own. The calls are grouped at the store instead: an
	// update's call takes the room's queued updates with it into one transaction, a row each
	// (room_appends.go), so the suppression slots still match one update apiece.
	srv.PersistCoalesceWindow = -1
	// A browser's edit is answered applied only once a committed transaction holds what the room
	// integrated of it: ygo holds the SyncStatus of each frame a peer sends until the room's
	// persistence has settled every commit the room made by then, and answers 1 only when the
	// adapter reported each of them stored (StoreUpdateStored; room_appends.go, "The report").
	// Once one commit of a room instance is reported not stored, each later answer of that
	// instance is 0. The bytes a frame parks are outside the report, and so is a commit ygo had
	// not numbered when it decided: the store hold keeps each SyncStatus back until those are
	// stored too (send_hold.go, "The receipt").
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
	// The rooms decode under the service's own cap (Service.maxPendingItems; see maxUpdateItems),
	// which ygo reads as each room loads. It is also the most a room's peers can park in it, about
	// ten times ygo's default; bounding what one peer's update can do to a room is LEGION-487.
	// ygo's check of each update the service broadcasts (Server.BroadcastUpdate) takes no pending
	// queue: the room has already applied the update (reearth/ygo#268, in the pinned fork).
	srv.MaxPendingItems = service.maxPendingItems
	srv.MaxMessageBytes = maxMessageBytes
	srv.PeerWriteQueueSize = peerWriteQueueFrames
	// Held messages count against the bytes too (Server.OnPeerSend), so a socket that stops
	// reading while the store holds its messages is closed at the same bound.
	srv.PeerWriteQueueBytes = cmp.Or(deps.PeerWriteQueueBytes, peerWriteQueueBytes)
	// The deadline on each write to a socket: what the slowest reader the budget admits needs to
	// drain it (peerWriteTimeout), unless a test hands an end of its own (Deps.PeerWriteDeadline).
	srv.PeerWriteTimeout = socketWriteTimeout(deps.PeerWriteDeadline, peerWriteTimeout)
	// The deadline on the close frame a cancelled socket is sent: the fork's own one second, unless
	// a test hands an end of its own (Deps.CloseFrameDeadline).
	srv.CloseFrameTimeout = socketWriteTimeout(deps.CloseFrameDeadline, 0)
	// A room whose last peer leaves, or that only Server.Apply touches, stays resident until it has
	// been idle for roomIdleTimeout: ygo stamps a room idle when its last peer leaves, and when an
	// Apply on a room no peer is in returns (reearth/ygo#269). Idle eviction refuses a room any
	// Apply holds (evictIdleRoom's inflight check) and counts its idle time from the last Apply's
	// return, and the sweeper flushes the room before it evicts it, so every write a room the
	// sweeper evicts has taken is durable before a successor can load. No other close retires a
	// room under a caller either: ygo's CloseRoom answers ErrRoomInUse while an Apply, a relay
	// Inject or a browser's join is inside the room (reearth/ygo#342), so the service's closes of
	// an issue's rooms (setRoomIssueOpen, closeRefusedAppendRoom), of a room with an editor at
	// Shutdown and of a room it evicts (evictRoom) wait for those callers to leave
	// (roomServer.closeWhenFree), and its close of a room whose stored history was replaced under
	// it runs inside its own Apply on the room (roomServer.closeInstance, ygo's CloseRoomWithin).
	// A write's commit into a room therefore reaches that room's own persistence worker.
	srv.RoomIdleTimeout = deps.RoomIdleTimeout
	if srv.RoomIdleTimeout <= 0 {
		srv.RoomIdleTimeout = roomIdleTimeout
	}
	// A room forgets an awareness client it has not heard from in awarenessExpiry: a reader
	// relayed from another process that died without removing it goes once its heartbeats stop.
	srv.AwarenessExpiry = awarenessExpiry
	// What a room's awareness may hold: the bytes of the states its clients hold now
	// (maxAwarenessBytesPerRoom), and, as a last resort, maxAwarenessClientsPerRoom client
	// entries whoever sent them (Server.MaxAwarenessClientsPerRoom, which ygo forwards to
	// awareness.Awareness.SetMaxClients). Unbounded, ygo's default, one peer's frame can claim
	// client ids each with a state of up to 1 MiB, and a frame of thousands of ids with
	// cursor-sized states - or of nulls for ids the room has never held, which cost no bytes at
	// all - grows the room's map by every id it names, which the byte bound does not stop.
	// The per-socket filter (maxAwarenessClientsPerSocket, awareness_limit.go) bounds its own
	// tracked live-id set to four, while reclaimAwarenessSlots frees departed clients' entries
	// rather than retaining their tombstones for two expiries.
	// Local clients, relayed clients and tombstones share a fixed 4,000-entry budget; it does
	// not grow with configured socket capacity or the number of processes and can refuse new
	// client ids even for legitimate readers when full.
	srv.MaxAwarenessClientsPerRoom = maxAwarenessClientsPerRoom
	srv.MaxAwarenessBytesPerRoom = maxAwarenessBytesPerRoom

	service.srv = newRoomServer(srv)
	// Every close the service makes removes the room's local awareness first, so the other
	// processes hear the removal before the close tears the room's relay down.
	service.srv.beforeClose = service.removeLocalAwareness
	// The test hooks count every room the service closes; s.hooks is read at each close, nil when
	// they are off.
	service.srv.afterClose = func(room string) { service.hooks.countRoomClose(room) }
	// Awareness crosses processes through the relay; document updates do not (awareness_relay.go).
	// Attaching it after the server's hooks are set but before any room loads registers its
	// observers on every room; the relay's Start cannot fail, so neither can this.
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
	// It runs after persistence and relay observers exist, before any peer can use the room.
	srv.OnRoomReady = service.onRoomReady
	// ygo calls it as a room's first browser joins it, after the browser is in the room.
	srv.OnFirstPeer = service.takeUpSettlementRoom
	srv.OnLastPeer = service.settleLastPeer
	// ygo calls it once for every room it retires, whichever way: the idle sweep, CloseRoom.
	srv.OnUnloadDocument = service.releaseUnloadedRoom

	if newServiceHook != nil {
		newServiceHook(service)
	}

	return service
}

// socketWriteTimeout is the span ygo arms on a write to a document socket under end, a Deps
// deadline in place of production's (Deps.PeerWriteDeadline, Deps.CloseFrameDeadline): production
// for the zero value, where 0 leaves ygo its own default; for a moment, the span from now to it on
// the real clock, which ygo's socket deadlines run on, so every write after New ends no sooner
// than that moment; and for no end the longest span a duration holds, since ygo reads zero or
// less as its default and has no value for none.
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

// poolFigures is stat as PoolFigures; nil, a pool not opened yet, is all zeros.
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
	// Registered first, so it runs after every other deferred step of the shutdown.
	defer func() {
		if shutdownServiceHook != nil {
			shutdownServiceHook(s)
		}
	}()
	// Last, whichever way Shutdown returns: closing a room may yet have something to send. The
	// awareness relay sends what it still holds - the removals the rooms' closes made, and what
	// ygo's shutdown drained from the rooms' relay lanes - through the sender, so it closes first.
	defer func() {
		_ = s.awarenessRelay.Close()
		s.roomSyncSender.close()
	}()
	s.compactions.shutDown()
	defer s.compactions.awaitStopped(ctx)
	// loadedRoom is a room as Shutdown found it: the generation its settlement runs at, whether an
	// editor was connected, and whether its settlement was armed.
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
	// The budget runs on Deps.Clock; a deadline a test handed is a wall-clock moment, so it is
	// measured and armed on the wall clock (ShutdownDrainBudget).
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
		mu sync.Mutex
		// owed is whether each room's document owed a settlement; a room missing from it could
		// not read that.
		owed = make(map[string]bool, len(loaded))
		// drainErr is a durable append the budget did not see through, which Shutdown cannot
		// leave to a later load; a settlement it cuts short it can.
		drainErr error
		// workers counts the rooms' workers below. Nothing stops it: Shutdown starts every one
		// of them before its one wait for them.
		workers duty.Work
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
				// Nothing says the settlement can be skipped, so it runs.
				s.log().Warn("dispatch: read whether the document owes a settlement before shutdown", "room", room.name, "error", err)
				settles = true
			} else {
				// A document whose updates have all been settled would spend the budget
				// repeating that work - a 1 MiB document's for seconds, holding the issue's lock.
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
	// The budget ending does not end this wait: a cancelled settlement may still be rendering,
	// which no context interrupts, and the store has to outlast it, and its room's editors are
	// closed once it has returned, so their updates reach the store.
	_ = workers.WaitContext(ctx)
	if err := ctx.Err(); err != nil {
		s.stopAccepting()
		// A worker may still be running, so its outcome is read under its lock.
		mu.Lock()
		defer mu.Unlock()
		return settlementsUnconfirmed(err, owed, rooms)
	}
	// A settlement that a timer, or a room's last browser leaving, started before the timers
	// stopped runs under no budget of its own; it gets what is left of this one before the gate
	// closes and abandons it.
	s.waitSettles(drainCtx)
	s.stopAccepting()
	s.waitSettles(ctx)
	// A room that failed evicts itself on its own goroutine, and that eviction flushes the
	// room through the store, so it has to finish before the store can go.
	s.waitEvictions(ctx)
	// A guarded refusal rewrites stored blobs through the store too.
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

// roomsOwingSettlement is which of rooms owe a settlement no settlement has committed.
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

// reportShutdownSettlements logs, for each document that owed a settlement when its Shutdown worker
// read it, whether it settled or is left to resume, and whether the drain budget ended first. A room
// missing from owed could not read whether it owed one, and is named only when it is left.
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

// settlementsUnconfirmed is the error of a Shutdown whose caller's deadline passed before it could
// read back which settlements committed. It names the documents that owed one, and each room that
// could not read whether it did; each that did not settle resumes from its pending-settlement row.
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
		// A settlement whose timer already fired reads the generation it was armed with, so
		// bumping it here ends that settlement before it opens a transaction.
		state.roomGeneration = s.nextRoomGeneration()
		s.stopSettleTimer(state.settle)
		// The closed room's settlement failures are not the next room's (see
		// reserveRoomCloseLocked).
		state.settleFailures = 0
		// Quiesce cancels this document's settlement, and its caller empties the database behind
		// it, so the edit source that settlement would have named goes with it: left here it
		// would hold the record for a document nothing will settle (unusedLocked).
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
	// While the rooms closed, a browser's reconnect (onLoadDocument), its edit
	// (creditContentChange) or a committed write (Ledger.creditRooms) can record an edit source on
	// a record again, and quiescing refuses the settlement that would read it (scheduleSettle), so
	// that source would hold the record of a document the harness truncates next (unusedLocked).
	// Once every close and settlement has ended, a record whose room is gone and whose settlement
	// is neither armed nor running drops it, and goes when nothing else holds it.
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

// scheduleSettleAfterLocked arms room's settlement to run after delay, in place of the timer armed
// on state, if any. A closed issue's room is armed as an open one's is: its document settles
// whether or not its issue is closed (settleRoomWithin). Its caller holds state.mu.
func (s *Service) scheduleSettleAfterLocked(room string, state *roomState, delay time.Duration) {
	if s.stopping.Load() || s.quiescing.Load() || s.shuttingDown(room) || state.failed != nil {
		return
	}
	if state.liveWriter != nil {
		state.settleDeferred = true
		return
	}
	// The advisory read above skips the work; this admission is counted against Shutdown's stop
	// (gateMu), so a timer armed after that stop is refused and none escapes waitSettles.
	admitted := s.admit(&s.settles)
	if !admitted {
		return
	}
	state.roomGeneration = s.nextRoomGeneration()
	generation := state.roomGeneration
	s.stopSettleTimer(state.settle)
	timerID := s.nextSettleTimer.Add(1)
	s.registerSettleTimer(timerID)
	// The callback holds the service and the room's state weakly. Stopping a timer does not free
	// its callback: the runtime keeps a stopped timer in the heap of the P that armed it until that
	// P next clears its stopped timers or the timer's time comes, and when an idle P next runs
	// depends on the scheduler and the machine's load. Held strongly - the state reaches the
	// service through its settle field - the callback of a timer Shutdown stopped kept the service
	// and its rooms reachable that long, an hour under a test's settle delay, which the package's
	// leak check reports (service_leak_test.go). While the timer is armed both resolve: the
	// service's owner holds the service, and the service keeps an armed room's state
	// (unusedLocked). The timer runs on the service's clock (Deps.Clock), the real clock in
	// production, so a test whose service runs on a fake fires the settlement by moving the fake
	// past delay, and reads the deadline it was armed for (Armed).
	owner, record := weak.Make(s), weak.Make(state)
	due := s.clock.Now().Add(delay)
	timer := s.clock.AfterFunc(delay, func() {
		s := owner.Value()
		if s == nil {
			return
		}
		defer s.settles.Done()
		// An armed timer holds its state (unusedLocked), so the state can go only once the timer
		// has left the register, and so can a room a late departure's settlement loaded, which
		// this settlement may be a retry of (retireSettlementRoom).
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

// stopSettleTimer stops an armed settlement timer and releases the settles count it held.
func (s *Service) stopSettleTimer(timer clock.Timer) bool {
	if !s.takeSettleTimer(timer) {
		return false
	}
	s.settles.Done()
	return true
}

// takeOverSettlementLocked is for a caller that has just moved state's generation, which ends every
// settlement that read the old one: it stops the room's armed timer, and answers whether that ended
// a settlement the caller now owes - one the timer would have run, one whose timer has fired and
// whose callback has not returned (still registered, isSettleTimerArmed), or one running on the
// state (settling, which settleLastPeer counts from the moment it takes the timer). A settlement
// past its supersession check commits its own work, and the one its caller arms finds nothing new.
// Its caller holds state.mu.
func (s *Service) takeOverSettlementLocked(state *roomState) bool {
	stopped := s.stopSettleTimer(state.settle)
	return stopped || s.isSettleTimerArmed(state.settle) || state.settling > 0
}

// takeSettleTimer stops an armed settlement timer and hands its caller the settles count the timer
// held, for a settlement the caller runs in the timer's place, so Shutdown joins it as it would the
// timer's own. The caller releases the count once that settlement has returned.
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

// isSettleTimerArmed is whether timer, a state's settle timer, is still registered: armed, or fired
// with its callback not yet returned (the callback leaves the register as it returns), and not
// stopped. A state that never armed one has none: the register's nil entries are other rooms'
// timers between their registration and attachSettleTimer.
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

// rearmSettle re-arms room's settlement a settle delay from now when one is armed on this process -
// waiting on its timer, or running, whatever started it (settling counts a settlement the last
// peer's leaving or a direct call runs, as the timer's register counts a fired timer's), which the
// re-arm supersedes as any edit's does (scheduleSettleAfterLocked moves the generation) - and arms
// none where none is. It answers a content change another process made, which a catch-up applied
// (observeRoomUpdates): that process armed its own settlement for it, so a process whose peers
// are idle versions nothing, and one whose peers typed within the settle delay waits the delay out
// after the other's keystroke too rather than versioning half the burst. A settlement that caught
// its own room up under its lock (settleRoomWithin) is superseded the same way, and the one the
// re-arm makes versions both processes' text.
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

// settleAfter arms the document's settlement to run after delay, replacing the timer armed for it,
// unless the service or the room is shutting down. It arms the timer whatever the room's appends
// are doing: a settlement that finds them in flight waits for them itself (settleRoomWithin).
func (s *Service) settleAfter(artifactID string, delay time.Duration) {
	if s.stopping.Load() || s.shuttingDown(artifactID) {
		return
	}
	state := s.lockState(artifactID)
	defer s.unlockState(artifactID, state)
	s.scheduleSettleAfterLocked(artifactID, state, delay)
}

// settlementWokeUp counts one wake of a wait for room's appends in the room figures
// (settlementWakeups), and runs the settlementWoke hook.
func (s *Service) settlementWokeUp(room string) {
	s.settlementWakeups.Add(1)
	if s.settlementWoke != nil {
		s.settlementWoke(room)
	}
}

// nextRoomGeneration is the generation a state moves to when something invalidates what a
// settlement read of its room, drawn from one counter for the whole service rather than counted
// per state. A settlement finds its room's state by name when it runs and when it retries
// (settleRoomWithin, retrySettle), and an eviction replaces the state: a reload's state counted
// from zero again, so a settlement the eviction did not end - one already past its generation
// check, which a room close does not wait for - could find the reload standing at the
// very generation it was armed with, and count its refusal against that healthy room, failing it
// at the third (maxSettleFailures). Drawn from one counter, a generation names one state's one
// arming, and a stale one matches no other state's.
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
		// Expected, not a fault: the settlement wrote nothing (one that wrote fails the room
		// instead) because the room it read was replaced or retired first. A close that moved the
		// generation ended this arming and leaves the settlement the document still owes to what
		// that close arranged - a reload, the document's next load or the resumption - and is not
		// counted below; one that did not is followed by no load that arms it, so it is armed again
		// below.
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

// stampBlockIDs stamps the block ids doc's tree lacks or repeats on the tree as it stands
// (rewriteLiveWith), and returns the stamped tree, how many ids it minted, and each ask block whose
// id it changed. Its caller decides from a read of its own whether any id needs repair, so a
// document that needs none opens no transaction, and records the stamped asks
// (recordStampedAskBlocks) once it holds the room's state lock, which no Yjs transaction takes.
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

// settlementVersionCredit is whom a settlement's version credits, taken before the tree it records:
// capture, its authors in order, and actor, whom its derived events name on an open issue. kept
// says actor is only the editor a settlement on the document's closed issue kept
// (settlementAuthors): that editor's text is in an earlier version, so the version itself names
// SettlementActor (versionActor), while on an open issue the ask events that text causes, and the
// move of an approval request from a version before the closed issue's versions, still name them.
// state is the room the capture was taken from (consumeAskAuthorsLocked). askSources, copied once
// the settlement holds the tree it reconciles, names who introduced each new ask block in it.
type settlementVersionCredit struct {
	capture    authorCapture
	state      *roomState
	authors    []model.Actor
	actor      model.Actor
	kept       bool
	askSources askBlockSources
}

// versionActor is whom the version itself names, on its artifact.version event and as the actor
// of its write (writeVersionTx): actor, or SettlementActor where actor is only the kept editor
// (kept), whose text the version does not add.
func (credit settlementVersionCredit) versionActor() model.Actor {
	if credit.kept {
		return SettlementActor
	}
	return credit.actor
}

// settlementRead is one read of a settlement's room (readSettlementTree): the tree, the commit
// position it is the room at, and the credit sequence the in-flight credits its version lists are
// bounded by (settlementCredit).
type settlementRead struct {
	tree    *pmdoc.Node
	point   roomPoint
	through uint64
}

// readSettlementTree is a read of doc, the room instance a settlement holds, for that settlement:
// the room's tree at an exact commit position (treePoint), every update of the instance through
// which the settlement stores before it versions the read (Ledger.flushThrough), so the version
// holds no update the store lacks at the head it records. The tree is read inside one live-document
// read (crdt.Doc.View) and owned by this read alone. It bounds first the
// holds it, so each credit observed before the read is for a change the read holds. afterTake
// runs between that bound and the read. Holding state.mu across the read would block the update
// observer that credits and broadcasts every peer's keystroke.
//
// The updates the read classifies itself, whose observers have not run yet, arm no settlement of
// their own on the settlement's first read: their changes are in the tree it reconciles and
// versions, and arming one would end this settlement as superseded (treePoint). A read after
// the ask blocks were reconciled arms one (followUp), since that reconciliation did not see them.
// A read that found the updates but could not read the tree arms that settlement all the same:
// its caller arms what the drain classified wherever the tree read ends.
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

// settlementCredit is whom a settlement's version of read, a read of room, lists
// (settlementAuthors): the pending authors, the edit source the document's pending-settlement row
// names and whether it is the document's closed edit source (readSettlementEditSource), and the
// latest person sender the row names, all read in tx under the document's advisory lock, and the
// room's in-flight credits no committed version has listed that were observed before the read.
// Taken once the settlement has stored the room's updates through the read
// (Ledger.flushThrough), the pending authors hold the authors those appends wrote - the ones its
// queue has yet to write among them (transactionPendingAuthors) - so a credit observed after the
// bound whose update the settlement stored is listed too; one whose update the read lacks stays
// pending for the next version.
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

// settlementAuthors takes the authors a settlement's version lists (captureAuthors), with the
// in-flight credits observed through `through`, and names the actor its derived events carry: the
// latest editor when the version lists them or lists no one, otherwise SettlementActor. The caller
// holds state.mu.
//
// The latest editor is the store's, not this process's memory of it, so a version's credit does not
// depend on which process settles it: recorded, the edit source doc_settlements_pending.last_actor
// names, which every append of a credited browser edit (appendUpdateTxClass) and every committed
// write or seed (Ledger.recordSettlementCredit) writes under the document's advisory lock, on
// whichever process made it, and which the settlement read under that lock. Only an edit whose
// append has not landed is newer than every stored row - the settlement holds that lock, so the
// append is still to come - and among the in-flight credits the capture took, the one observed
// last names its edit source in recorded's place, nil for an edit no one peer can be credited
// with. durableLatest, the latest person sender the row names, is what the capture names as the
// person who edited last for the version's edit notice (captureAuthors, latestEditSource).
//
// recordedKept says recorded is the editor a settlement on the document's closed issue kept
// (doc_closed_edit_sources), which a write that named no edit source of its own put on the row it
// inserted (settlementPendingStatement). Where no in-flight credit names a newer source and the
// version lists no one, that editor is the actor only because of that write: their text is in the
// version the closed issue's settlement wrote, and this version adds none of it. The credit is then
// kept (settlementVersionCredit.kept): on an open issue its derived events still name that editor,
// since what they reconcile is the text that editor wrote, and so does the move of an approval
// request from a version before the closed issue's versions (versionWrite.keptEditor); on a
// closed issue every derived event names SettlementActor (planRepairs); the version itself names
// SettlementActor.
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

// consumeAskAuthorsLocked forgets the room's recorded author of each block a committed settlement
// indexed or found indexed: its ask row names the author from then on. The settlement's transaction
// deleted the durable record of the same authors (deleteSettledAskAuthors). The caller holds
// credit.state.mu across the transaction's commit (commitConsuming), so the room never owes the
// author of a block whose ask row a reader can already find.
func (credit settlementVersionCredit) consumeAskAuthorsLocked(blockIDs []string) {
	for _, blockID := range blockIDs {
		delete(credit.state.askAuthors, blockID)
	}
}

// settleNext names what follows a settlement once settleRoomWithin has returned. The timer's
// settlement and Shutdown's act on it (followUpSettlement); a caller that runs a settlement
// synchronously and answers for its outcome itself reads the reason instead (settleOwedNow).
type settleNext int

const (
	// settleEnded is a settlement nothing follows: it committed, found nothing to do, was
	// superseded by a write that arms the settlement again, found its document removed, or ended
	// on a path it logged itself (a shutdown's skip, a document outside the Proof schema) or that
	// its room's close or failure accounts for.
	settleEnded settleNext = iota
	// settleRetry is a settlement that stopped short having written nothing into its room. A
	// timer's is run again a settle delay later and counted toward maxSettleFailures (retrySettle).
	settleRetry
	// settleOutOfBudget is a settlement that stopped short once its parent context had ended.
	// Nothing retries it or counts it as a failure: the document's pending-settlement row leaves it
	// to resume.
	settleOutOfBudget
	// settleRefusedInShutdown is a settlement that had to write into a room Shutdown has begun
	// closing, which refused the write (allowInject, ErrServiceUnavailable). The pending-settlement
	// row leaves it to resume too.
	settleRefusedInShutdown
	// settleRoomFailed is a settlement that could not finish after it wrote into its room. The room
	// has failed (failRoom), and the reload that failure makes arms the settlement again.
	settleRoomFailed
	// settleReloaded is a settlement whose room holds a stored history that was replaced under it,
	// which no catch-up can bring to the durable head (ErrRoomBehindHead). The room has been closed
	// for a reload or the settlement armed again (reloadReplacedRoom), which logs the refusal, and
	// the pending-settlement row, which the refusal's rollback kept, still says the settlement is
	// owed.
	settleReloaded
)

// settleOutcome is how a settlement ended (settleRoomWithin).
type settleOutcome struct {
	next settleNext
	// err is why the settlement stopped short; it is nil for settleEnded and settleReloaded, after
	// which the pending-settlement row alone says whether the settlement is still owed.
	err error
	// generation is the room generation the settlement stood at when it stopped short, which a
	// retry counts its failure against (retrySettle). Once the room is warm, it is the generation
	// settleRoomWithin read again then, which can be past the one its caller handed it, so it is no
	// repeat of that argument.
	generation uint64
}

// settleRoom runs a timer's settlement, under no deadline, and what follows it.
func (s *Service) settleRoom(room string, generation uint64) {
	s.followUpSettlement(room, s.settleRoomWithin(context.Background(), room, generation, false))
}

// followUpSettlement does what follows a settlement the timer or Shutdown ran, by how it ended
// (settleNext): it runs one that stopped short again a settle delay later, and logs one that a
// shutdown's budget or closing room cut short, which the document's pending-settlement row leaves
// to resume. Every other ending needs nothing more.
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

// commitSettlement commits a settlement's transaction, tx (commitConsuming): the in-flight credits
// committed lists are marked consumed and the room updates the settlement stored marked stored,
// their credits landed (flushCapture), before the room's state is released. Before the commit,
// under the document's advisory lock tx holds until then, the instance the settlement stored them
// of takes in every version it appended - those updates and its repairs, in version order - as a
// live write's commit takes in its own (Ledger.takeRoomCursors): a writer queued on that lock
// takes it the instant the commit drops it, and must find the cursor at the head. advanced
// reports whether it took any in, for a caller whose commit fails to fail the room, which cannot
// tell then whether it holds what its cursor says (Ledger.fail). Once the commit has released the
// room's state, the last version it appended is noted to the compaction queue
// (noteStoredUpdates).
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

// reloadReplacedRoom answers a settlement whose room's stored history was replaced under it
// (refusal, ErrRoomBehindHead): live, the room instance the settlement holds, holds a history the
// store no longer has - a rebuild deleted every row and seeded a fresh one, a prune lowered the
// head, a compaction folded away the rows the room stands on (historyReplaced) - so no catch-up can
// bring it to the head and only a reload can. The settlement has written nothing, and its caller
// has rolled its transaction back, which releases the document's advisory lock that the close
// below needs. It closes the room as the catch-up does for the same case (roomCatchUps.closeReplaced)
// and arms the settlement again: its timer loads the document at the head and settles every
// update, and doc_settlements_pending, which the rollback kept, says the work is owed should this
// process stop first.
//
// A room this process is still writing is not closed, since the close would take that write's
// publish with it. An open live write gets its settlement when it finishes (settleDeferred,
// finishLiveWrite). An update the room's persistence has not stored yet arms one a settle delay
// later: that update's append from this room is refused too, which asks for the room's catch-up,
// and that closes the room, whose reload arms one too (onLoadDocument), so either timer meets the
// closing room or the reloaded one. A shutdown's settlement leaves the room for the next process,
// as it does for any other write into a room it is closing. Those checks and the close's
// reservation are made under one hold of the room's state lock (reserveRoomCloseLocked), so no
// write opens between them.
//
// A write that opened while this settlement ran took the settlement over as it opened
// (openLiveWrite), and arms it when it ends whether or not it is still open here. Otherwise the
// settlement compares its generation, under that lock, with the one it read: whatever moved the
// generation since owns the settlement (an armed timer, another close's reservation, a write), and
// the reservation moves it, so of two settlements that meet the same refusal only one closes the
// room. A room the close does not reach - live already retired or replaced - is left to whatever
// holds the document, and the settlement is armed again on it. A closed issue's room is closed
// and its settlement armed again as an open one's is, since its document settles whether or not
// its issue is closed (settleRoomWithin). Every outcome is logged but a service that is stopping
// and a room already failed, which its failure accounts for, so a refused settlement on a room
// still serving leaves a line naming what became of its room.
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
	// The refused settlement is itself owed, so the close arms it again: on the reloaded room when
	// it closed live, and on the room that holds the document then when it did not
	// (closeReservedRoom).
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

// errRoomCloseHeldOff is closeRoomBehindHead's answer when something of this process holds the
// room open for now: it closed nothing, and the room is exactly as stale as its caller found it.
var errRoomCloseHeldOff = errors.New("the close of the room is held off")

// closeRoomBehindHead closes live, room's resident instance, whose stored history the catch-up
// found replaced under it (roomCatchUps.closeReplaced), so the next access loads the document at
// the head. It closes nothing, and answers errRoomCloseHeldOff, while something holds the room
// open: an open live write of this process, a close reserved for an instance the room no longer
// holds, whose reservation refuses the writer slot of the instance that replaced it until that
// close returns, or another caller inside the room, which ygo closes no room under
// (websocket.ErrRoomInUse): a browser joining, or another Apply. The second close answers for
// its own instance, not for live, so live is closed only by trying again. The first two are read
// under the state lock that reserves the close (reserveRoomCloseLocked), so no writer is
// admitted between the check and the close. The other writers of this process are not asked
// about: they take the document's lock, under which the catch-up confirmed the verdict
// (historyReplacedUnderLock), and each of them is refused from a replaced history as well.
//
// It closes nothing, and answers false with no error, when the room is another close's or another
// instance's: live is no longer the instance room holds, the room failed (its own eviction
// reloads it, evictFailed) before the reservation or after it, before the close's Apply admitted
// the close, or another close has reserved live itself (that close closes it, or arms the
// settlement it ended again). A failed room answers so even when something else would hold the
// close off: nothing but its own eviction will close it.
// Otherwise the close reaches live alone (closeRoomInstance). The state is taken as lockState
// takes it: a room that loaded onto a state an earlier release then forgot has none registered,
// and one made for it here is the one the close settles. A settlement the reservation ended is
// armed again (closeReservedRoom).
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
		// The room failed while the close ran, and the failure refused the close's Apply
		// (allowInject): the failure's own eviction closes it.
		return false, nil
	}
	if errors.Is(err, websocket.ErrRoomInUse) {
		return false, errRoomCloseHeldOff
	}
	return closed, err
}

// roomCloseReservation is a close of a room whose stored history was replaced that its caller has reserved
// (reserveRoomCloseLocked) and has yet to make (closeReservedRoom): live is the room instance the
// caller checked, and state the room's state the reservation marks. owesSettlement is whether a
// settlement is owed that the reservation ended - one armed, fired or running on the state
// (takeOverSettlementLocked) - which the close arms again.
type roomCloseReservation struct {
	room           string
	state          *roomState
	live           *crdt.Doc
	owesSettlement bool
}

// reserveRoomCloseLocked reserves state, room's, for a close of live, the room instance its caller
// found on a replaced stored history and found no write of this process in flight on under this same
// hold of state.mu. It reserves nothing when live is no longer the instance room holds, when the
// state has been forgotten, when the room has failed (its failure's own eviction reloads it), or
// when another close has reserved it already. Otherwise it marks the state reloading, which
// refuses every transaction that would take the room's writer slot from here until the close has
// returned (openLiveWrite), moves the room's generation, which ends the settlements that read it,
// and stops its timer.
//
// Without the reservation a write could take the slot after its caller's check and before the
// close, and the close would retire the instance under a write in flight on it: the very case its
// caller's check leaves the room open for (reloadReplacedRoom defers to a live writer, and
// closeRoomBehindHead refuses while one runs). Refused instead (ErrServiceUnavailable), the write's
// retry lands on the room that replaces it. The state's lock is not held across the close itself,
// whose peers' disconnects and persistence flush take it. Its caller holds state.mu.
func (s *Service) reserveRoomCloseLocked(room string, state *roomState, live *crdt.Doc) (roomCloseReservation, bool) {
	if state.reloading || state.released || state.failed != nil || s.srv.GetDoc(room) != live {
		return roomCloseReservation{}, false
	}
	state.reloading = true
	state.reservedFor = live
	state.roomGeneration = s.nextRoomGeneration()
	// The closed room's settlement failures are not the next room's, and the record outlives the
	// close. retrySettleLocked counts a failure only for the generation its settlement read, and
	// that moves here; a settlement that reads the generation again after its warm-up
	// (settleRoomWithin) can still count one against the room that replaces this one.
	state.settleFailures = 0
	return roomCloseReservation{
		room:           room,
		state:          state,
		live:           live,
		owesSettlement: s.takeOverSettlementLocked(state),
	}, true
}

// closeReservedRoom makes reservation's close and lifts the reservation once the close has
// returned. When the room no longer holds the instance the reservation named by the time the close
// reaches it - the idle sweep or another close retired it, and a load may have replaced it - or
// the close is refused, nothing is closed, so a write on the room that holds the document now is
// not refused either. A settlement the reservation owes is armed again: on the reloaded room,
// which its timer loads at the head, or on the room that holds the document now.
//
// The room's record stays registered while anything holds it (unlockState): the browser that
// opened the document while the close ran, the room that replaced the closed one and what its load
// read, and the closed room's own unfinished work, which its late callbacks come back for. A
// record nothing holds, whose room has gone, is forgotten there as any other is.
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
	// Cleared on a released record too: it holds the instance, which nothing should keep alive.
	state.reservedFor = nil
	s.unlockState(reservation.room, state)
	if reservation.owesSettlement {
		s.scheduleSettle(reservation.room)
	}
	return closed, err
}

// closeRoomInstance closes live, room's instance, and never a room that replaced it, answering
// whether it closed it. ygo's CloseRoom closes whatever room the name holds when it looks the name
// up, and ygo's idle sweep retires a room without the close gate every other close the service
// makes takes (roomServer), so a check of the instance made before the close can be stale by the
// time ygo looks: the sweep retires live, a load replaces it, and the close drops the
// replacement's browsers and the state a write on it holds. So the close runs inside a
// Server.Apply on the room, which the idle sweep never retires while an Apply is in it (ygo's
// evictIdleRoom: an Apply holds the room's in-flight count from entry until it returns, whatever
// idle stamp a leaving browser puts on the room meanwhile), with the close gate held
// (roomServer.closeInstance): a room that still holds live once both are held is the room ygo then
// closes, through CloseRoomWithin, the close of a caller inside its own Apply. Another caller
// inside the room - a browser joining, another Apply - holds the close off, and it answers
// websocket.ErrRoomInUse, closing nothing. A room already gone from the name is not loaded for the
// check; one retired between that look and the Apply is loaded by the Apply at the head, and left
// open. The Apply waits for no failed room's recovery (WithoutRecoveryWait): a failed room's own
// eviction closes it. It is the service's own injection, not a caller's write, so it carries the
// service's mark (withOwnerVerified): allowInject refuses an unmarked injection on a closed issue,
// and this close has to run on one - a room loaded while the issue was open, whose stored history
// another process then replaced, is closed whenever its issue closed, rather than kept resident
// with text the store no longer holds until its idle minute runs out.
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

// currentUpdateCursor is the version q sees the document's stored history standing at: the head
// a settlement, a version capture and a live write's fork compare a room's cursor against, and the
// head an append no room's cursor gates goes after (appendUpdateTxClass). Each reads it inside its
// own transaction, under the document's advisory lock, so no append can land between it and what
// they write.
func currentUpdateCursor(ctx context.Context, q store.Queryer, artifactID string) (int64, error) {
	var cursor int64
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("read document update cursor: %w", err)
	}
	return cursor, nil
}

// currentHeadAndDeletes is currentUpdateCursor with the document's count of deletes
// (artifact_deletions.delete_count) read in the same statement, 0 for a document with no row there
// and for a row that has gone: what a writer that renders from a room reads under the document's
// advisory lock to tell a room instance that was loaded before a delete the document has had since
// from one that was not (roomCursor.outlivedDelete, Service.dropOutlivedInstance). The delete
// takes that lock before it writes its mark, so the count stands where it is read until the lock
// is given back.
func currentHeadAndDeletes(ctx context.Context, q store.Queryer, artifactID string) (head, deletes int64, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce(max(version), 0), (select coalesce(max(d.delete_count), 0) from artifact_deletions d where d.artifact_id = $1)
		from doc_updates where artifact_id = $1
	`, artifactID).Scan(&head, &deletes); err != nil {
		return 0, 0, fmt.Errorf("read document update cursor: %w", err)
	}
	return head, deletes, nil
}

// transactionHead is the version artifactID's stored history stands at for tx (currentUpdateCursor),
// counting the writes tx's ledger has queued to it and not yet run: a transaction that queued one
// holds the document's lock and knows the head they leave (pendingRoom), and reads nothing.
func transactionHead(ctx context.Context, tx pgx.Tx, artifactID string) (int64, error) {
	if pending := pendingRoomOf(ctx, tx, artifactID); pending != nil {
		return pending.head, nil
	}
	return currentUpdateCursor(ctx, tx, artifactID)
}

// lockSettlementCursor takes the document's advisory lock in a settlement's transaction, which
// already holds the document owner's lock (lockArtifactOwner). Outside Shutdown it waits for the
// lock as every writer of the document does (lockDocumentRoom).
//
// Shutdown will not wait long behind a writer, so a settlement during it waits for the lock at
// most 100 ms, in one statement: pg_advisory_xact_lock under lock_timeout, inside a savepoint. A
// lock still held when that runs out fails the statement (lock_not_available, 55P03); rolling back
// to the savepoint, and then releasing it, undoes the statement and the timeout alone, so the
// transaction stays usable, and the settlement leaves the document to resume. Taken, the lock
// moves to the transaction as the savepoint is released, and the previous lock_timeout, read
// before the wait, is set again first: a setting made with set_config's local flag outlives a
// released savepoint (as SET LOCAL does), and the rest of the settlement runs under the timeout
// it had.
//
// The bound is what makes joining the lock's queue safe here. What can be ahead of the settlement
// is whatever holds or waits for the document's lock - a live write's transaction, a room's batch
// of browser appends holding the lock across its transaction, a catch-up confirming a replaced
// history (historyReplacedUnderLock), another process's writer - and what can queue behind it is
// a later taker of that lock and a writer of the owner it holds. A cycle through it - one
// Postgres sees, which it would break only at deadlock_timeout, or one through a wait in a
// process that Postgres cannot see, such as a holder waiting for a pooled connection - lasts no
// longer than the bound, after which the settlement lets go of everything its transaction took.
// 100 ms is enough for a batch of appends, a few round trips under the lock, to finish and let
// the settlement through, and short against the drain budget the settlement runs under
// (ShutdownDrainBudget).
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
		// The failure aborted the transaction, and until the rollback has run Postgres takes no
		// other statement in it, so the rollback goes on its own and the release after it. A pgx
		// batch of the two would not do: pgx prepares each statement of a batch that its
		// connection has not prepared before it runs any of them (QueryExecModeCacheStatement, the
		// pool's default), and Postgres refuses to prepare the release in the aborted transaction
		// (SQLSTATE 25P02).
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

// referenceSource names the reference source whose mention edges an event introduces: the
// document for its version event, an ask for its opened or edited event. Other events (answers,
// resolutions, block repairs) change no text and stamp nothing.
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
	// The cursor of the room instance the stamp is written into, taken inside the Apply that
	// holds that instance: the backfill appends a durable version of its own below, and a room
	// that did not take it in would stand behind the head and be refused its next write.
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
			// A document deleted after the list was made does not load a room, which is the failure
			// here: it is skipped, not failed. The read holds no transaction, so it takes the pool.
			var removed bool
			if s.store.Pool.QueryRow(ctx, documentRemovedStatement, artifactID).Scan(&removed) == nil && removed {
				report.Skipped = "document deleted"
				return report
			}
			report.Err = fmt.Errorf("stamp document: %w", err)
		}
		return report
	}
	// The stamp is in the room, whatever happens to its store write below.
	state := s.lockState(artifactID)
	carried := state.recordStampedAskBlocks(renamed)
	s.unlockState(artifactID, state)
	// abandon gives up a stamp that is in the room but will not reach the store through the
	// backfill: its slot is discarded and the room fails, which reloads the document from the store.
	// A stamp the gate refused because the document was deleted after the room loaded
	// (ErrDocumentDeleted) is a skip, as a load the delete refused is.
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
	// The stamp is stored the way a settlement stores its own: under the document's advisory
	// lock, every update of the room instance this process has not stored yet first, in the
	// room's commit order, then the stamp, with the class the room measured for it (storeRepair),
	// and the commit takes that instance through the versions the transaction appended
	// (commitSettlement). The lock is taken before the room's queue is read, as every durable
	// writer of a document takes it: a room's own worker that has committed an update and not
	// marked it stored yet holds that lock until it has (AppendRoomFlush), so a reader that takes
	// the lock first never reads a stored update as one still to store and stores it a second
	// time. The ledger is settlement's shape, a transaction no caller joined, because this one is
	// the backfill's own.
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
	// Before the commit, in the transaction that stores the stamp: the authors it carried are
	// recorded with it. The backfill's ledger sets no writer, so nothing queues this write: it
	// runs at once on this transaction, a batch of its own (write, store.RunWrite), after the
	// append above.
	if err := recordStampedAskAuthors(storeCtx, tx, artifactID, renamed, carried); err != nil {
		return abandon(err)
	}
	if _, err := s.commitSettlement(storeCtx, tx, ledger, artifactID, authorCapture{}, nil); err != nil {
		return abandon(fmt.Errorf("commit identity update: %w", err))
	}
	s.finishSuppressedPersistence(slot, update)
	return report
}

// stopAccepting closes the gate: it stores stopping and stops settles, evictions and refusals in
// one hold of gateMu, so after it returns every new admission of each is refused, the groups
// having stopped at one moment, and a wait that follows waits only for what was admitted before.
// It holds gateMu around the stop alone - never across work that locks a room, which would invert
// the room-then-gate order.
func (s *Service) stopAccepting() {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	s.stopping.Store(true)
	s.settles.Stop()
	s.evictions.Stop()
	s.refusals.Stop()
}

// admit counts one unit of work in group under gateMu, the hold stopAccepting stops every group
// in, and answers false, counting nothing, once the gate has closed.
func (s *Service) admit(group *duty.Work) bool {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	return group.Begin(1)
}

// waitSettles waits until no settlement it counts runs, or until ctx ends, so a bounded shutdown
// never waits forever on work it cannot cancel; it leaves nothing behind when ctx ends first.
func (s *Service) waitSettles(ctx context.Context) {
	_ = s.settles.WaitContext(ctx)
}

// waitEvictions is waitSettles for the evictions Shutdown joins.
func (s *Service) waitEvictions(ctx context.Context) {
	_ = s.evictions.WaitContext(ctx)
}

// roomIssueState is one document and whether its issue is open, as issueOpenChanged and
// recheckResidentIssues read them.
type roomIssueState struct {
	room string
	open bool
}

// issueDocumentsStatement reads every document of issue $1 and whether the issue is open now.
const issueDocumentsStatement = `
	select a.id::text, i.closed_at is null
	from artifacts a join issues i on i.key = a.issue_key
	where a.issue_key = $1 and a.kind = 'doc'`

// residentIssuesStatement reads whether the issue of each document in $1 is open now, true for a
// document of no issue (as issueOpen has it).
const residentIssuesStatement = `
	select a.id::text, coalesce(i.closed_at is null, true)
	from artifacts a left join issues i on i.key = a.issue_key
	where a.id = any($1::uuid[]) and a.kind = 'doc'`

// readRoomIssueStates runs sql, one of the two statements above, through the pool.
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

// issueOpenChanged is issueOpenChangedChannel's handler, on its room-sync lane (roomSync.handlers):
// issueKey's closed_at changed, in a transaction of any process - this one's, another's, or an
// earlier build's - whose commit the trigger of migration 20261101181500 announced. It reads the
// issue's state now rather than trusting the notification for it: a close and a reopen in quick
// succession may both be read as the second, which is the truth by then. Every room this process
// holds of the issue's documents takes that state (setRoomIssueOpen). A document no room here
// holds has nothing to tell: its next load reads the issue.
func (s *Service) issueOpenChanged(ctx context.Context, issueKey string) {
	states, err := s.readRoomIssueStates(ctx, issueDocumentsStatement, issueKey)
	if err != nil {
		// Every room keeps the state it had until the next change of the issue, or the next
		// LISTEN (recheckResidentIssues); meanwhile the gate, which reads the issue itself,
		// refuses its browsers' appends taken later than closeMargin after the close
		// (refuseClosedIssueAppend).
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

// documentRemoved is documentRemovedChannel's handler, on its room-sync lane (roomSync.handlers):
// the document artifactID was removed with its row (api's removeArtifact), retired
// (RetireDocument), or marked deleted by an earlier build's delete, in a transaction of any process
// whose commit announced it (AnnounceDocumentRemoved). It is what the same lane's pass after a
// LISTEN calls too, for each room whose row it reads deleted, retired or gone
// (recheckRemovedRooms), and what an append the gate refused for the delete calls when the refused
// update carries no room instance (refuseDeletedDocumentAppend). A deleted document takes typing
// the append gate refuses (gateAppend), and a settlement of it ends without a word
// (settlement.documentRemoved). A retired document takes typing no version holds. A room whose row
// has gone is a room over nothing: its next append would meet a foreign key that no longer
// resolves. CloseDeletedRoom closes the room under the owner's lock while either mark still stands
// or the row is gone, so a delayed notification of that build's delete leaves a room open where
// that build has restored the document since and the document is not retired.
func (s *Service) documentRemoved(ctx context.Context, artifactID string) {
	if err := s.CloseDeletedRoom(ctx, artifactID); err != nil && ctx.Err() == nil {
		// The room stays open until this process's next close of it. The delete is announced
		// once, so nothing notifies it again; what reads a room of a row that has gone again is
		// the lane's pass after the next LISTEN (recheckRemovedRooms), which this process makes
		// on a reconnect. Until then, the error is what anyone looking at this process has to go
		// on.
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
		// The row has gone, removed by a release before this one.
	case err != nil:
		return err
	case !owner.Removed && !owner.Retired:
		return nil
	case owner.Removed:
		s.closeDeletedRoomSockets(artifactID)
	}
	return s.Evict(ctx, artifactID)
}

// residentLoadedRooms is every document this process holds a room of now, as the two passes that
// run after a LISTEN read it (recheckResidentIssues, recheckRemovedRooms). s.roomLoads holds a
// record of every room loaded since its document was last collected (keepInstance), and the live
// document says which of those rooms this process still holds; an entry whose room has gone
// costs a lookup and no more.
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

// recheckResidentIssues is the issue-open lane's work after each LISTEN stands: a close or a
// reopen notified while the listener had no connection reached nobody and is never sent again, so
// the issue of every room this process holds is read once more, in one statement, and each room
// whose record no longer matches takes the issue's state (setRoomIssueOpen).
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

// residentArtifactsStatement reads which of the documents in $1 still have an artifacts row that
// is neither deleted nor retired. A row that has gone, one marked deleted (artifact_deletions), and one
// marked retired (artifact_retirements, RetireDocument) each owe their room a close. It reads no
// kind: a row whose kind changed is no removal
// (recheckRemovedRooms). $1 holds the resident rooms' own names, which are canonical uuids
// because the admission refuses a socket whose room is spelled any other way (ServeHTTP): every
// element is cast to uuid here, and one Postgres could not read as a uuid would error the whole
// statement, taking the answer for every other room with it.
const residentArtifactsStatement = `select a.id::text from artifacts a where a.id = any($1::uuid[]) and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null) and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)`

// recheckRemovedRooms is the removal lane's work after each LISTEN stands: a delete or retirement
// notified while the hub had no connection reached nobody, and nothing says it again - the
// announcement is sent once (AnnounceDocumentRemoved). This reads the rows of the rooms this
// process holds, in one statement, and every room the answer leaves out is a document deleted,
// retired or gone: it is closed through the lane's own handler (documentRemoved), which reads
// residence again, and the marks again under the owner's lock, so a document restored since this
// read keeps its room unless it is still retired (CloseDeletedRoom). It logs only a close that
// failed. A close that succeeds writes no line at all (Evict, evictRoom, forgetEvicted write none),
// so a room this pass took is a room that left nothing in the log to find. A room left open over
// a deleted document takes typing the append gate refuses (gateAppend); one whose row has gone
// takes typing the doc_updates foreign key refuses; and one left open over a retired document
// takes typing that settlement stores and writes no version of, and nothing tells the person.
//
// The catch-up's sweep after the same LISTEN closes a room of a row that has gone too, where the
// room holds stored updates: that removal took them with the document, so the room stands above
// the head of an empty history, which reads as a history replaced under it (roomCatchUps.sweep,
// storedHistoryReplaced). Whichever pass reads the room first closes it. This one closes it for
// what it is, and it is the only one that closes a room holding nothing stored, and a room of a
// deleted or retired document, whose stored history stays.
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
		// Every room stays as it is until the next LISTEN reads again, as a failed read of
		// the resident rooms' issues leaves them (recheckResidentIssues).
		if ctx.Err() == nil {
			s.log().Error("dispatch: read which of the resident documents still exist", "rooms", len(rooms), "error", err)
		}
		return
	}
	// The usual answer holds every room asked for and builds nothing to read itself by: id is
	// the artifacts primary key and each room is asked about once, so a row count that matches
	// is every document still there, neither deleted nor retired.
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

// refuseClosedIssueAppend answers an append the gate refused because the document's issue is
// closed (ErrIssueClosed): a browser update the room took later than closeMargin after the close
// (an update the room took before then is stored, observedBeforeClose), or a commit's parked
// bytes, which carry no observed time (storeParkedEntry). It starts the close of the room for its
// issue, as the notification would close it (setRoomIssueOpen), once per instance
// (issueCloseStarted), on a goroutine of its own: the caller can be ygo's persistence worker,
// which the close waits for. The close runs whatever the room's record holds: that flag is no proof
// that a close was ever made, for the reason setRoomIssueOpen gives (notified).
//
// It closes the room that still holds instance, the room instance whose append was refused, and
// no other: one try at that close holds the room's close gate for its check that the room holds
// instance, for the write of that room's record and for the close itself
// (closeRefusedAppendRoom). The gate goes between the tries a room a caller is inside costs, and
// the record is written on the first check that passes and on no later one (closeWhenFree), so a
// try after that one can find the name holding another instance and close nothing while that
// write stands. What it left on the record - the closed flag, the bumped generation, the stopped
// settle timer - stands only until a read of the issue stamped no earlier than this close's
// writes that flag again: a socket's admission records its own read, a load it holds records
// that same read again, and a load no admission holds reads the issue itself (holdForAdmission,
// authorize, admittedIssueRead, onLoadDocument); and the write of the record's latest edit
// source to the document's pending-settlement row is refused
// outright unless the record still reads closed at the credit sequence that source was read at
// (persistLastActor). The room stores one update per keystroke, so a burst of refused keystrokes
// reaches this once each: the first refusal of instance takes the instance's mark
// (roomInstance.issueCloseStarted) and alone starts the close, and every later refusal of that
// instance starts nothing and logs nothing. An update the room's observer recorded no class for
// carries no instance (unrecordedClass): it takes no mark, and its close writes the record and
// closes whatever room holds the name, as every close of the notification path does
// (setRoomIssueOpen).
//
// A settlement whose room took such an update ends on it and calls here too, for the instance it
// holds (endOnRefusedUpdate): its own store write of the room's updates met the refusal, or the
// instance's mark was already taken. The settlement and the room's persistence worker take the one
// mark, whichever meets the refusal first, so the room's close starts once. The goroutine serves
// the settlement as it serves the worker: the settlement holds the document's advisory lock until
// it returns, and the close waits for the room's persistence, whose appends take that lock.
//
// A refusal whose record has gone, or whose room is still loading and holds no record yet, closes
// nothing and returns. A record is kept while its room is live (releaseIfUnusedLocked,
// unusedLocked), so the room whose append this was has gone, and the close it would make has
// nothing left to do: one that names an instance would find the room holding another, or holding
// none, and close nothing, and one that names none would close by name whatever room holds the
// name now - a room a browser loaded since among them. The record is read for the log line
// otherwise, a record that read the issue open being the only one that is news.
//
// The refused instance fails first, on the caller's goroutine (failDelivery): it sends no
// document message from then on, and the close below closes its sockets with the store hold's
// code before it closes the room (awaitCloseFrames); a socket that joins it meanwhile is closed
// as it joins.
func (s *Service) refuseClosedIssueAppend(room string, instance *roomInstance) {
	instance.failDelivery(fmt.Errorf("%w: the document's issue is closed", errStoreDropped))
	if instance != nil && !instance.issueCloseStarted.CompareAndSwap(false, true) {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	closed := state.closed
	s.unlockState(room, state)
	if !closed {
		s.log().Info("dispatch: closing a document room whose issue closed before this process heard of it", "room", room)
	}
	// Shutdown joins the close, as it does a failed room's eviction (failRoomLocked); one that
	// begins after Shutdown stopped accepting work runs unjoined, since the room still must close.
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		if s.beforeRefusedAppendClose != nil {
			s.beforeRefusedAppendClose(room)
		}
		ctx := poolguard.WithTransactionTracking(context.Background())
		if instance == nil {
			s.setRoomIssueOpen(ctx, room, false, true)
			return
		}
		s.awaitCloseFrames(room, instance)
		s.closeRefusedAppendRoom(ctx, room, instance)
	}()
}

// refuseDeletedDocumentAppend answers an append the gate refused because the document is deleted
// (ErrDocumentDeleted): a room of this process a person held open when the delete committed, which
// the delete's announcement has not closed yet. It starts the room's close once per instance
// (roomInstance.deleteCloseStarted), on a goroutine of its own: the caller can be ygo's
// persistence worker, which the close waits for.
//
// ygo applied the refused update to the room in memory before the append was tried
// (onPeerUpdate), and the append stored none of it, so the instance holds an edit its stored
// history does not. It cannot serve on, deleted or restored: a browser that syncs from it gets
// the edit, and a process that loads the document from the store does not. The restore can commit
// between the gate's read and this close, so the close takes the instance whose append was refused
// whatever the document's mark reads by then (evictRefusedInstance), and the refused update is
// dropped with it, as the delete drops what a room had not stored before it committed. So is
// every update the instance takes until it closes, which can build on the refused one: its
// persistence marked the instance as it dropped the refused update, and nothing of a marked
// instance is stored, whatever the gate reads (roomCursor.refusalDropped). A commit's parked bytes
// the gate refused are in no tree, so their refusal closes the instance and marks nothing
// (storeParkedEntry). A close that read the mark (CloseDeletedRoom) would find a restored
// document live and leave that room serving the edit.
//
// An update the room's observer recorded no class for carries no instance (unrecordedClass): it
// takes no mark, and nothing says which room took it, so its close reads the name's residence and
// the document's mark again (documentRemoved), as every close of the announcement does. That is
// the most such a refusal can do. A close by name that ignored the mark would take whatever room
// holds the name, a room a browser loaded from the store after the restore among them, and such a
// room holds nothing the store does not; the mark tells it only that a document still deleted
// owes its room a close, which it makes.
//
// The refused instance fails first, as refuseClosedIssueAppend's does, so it sends nothing more,
// and the delete's close of its sockets is recorded with the failure (failDeliveryForDelete). Its
// sockets are then closed as refuseClosedIssueAppend's are (awaitCloseFrames), which for an
// instance the delete marked is the delete's own close, each socket with its own code
// (closeSocketLocked, deletedRoomClose: 4410 for a page with the capability, 4412 for an earlier
// page, or 4410 under earlier_page_close_4410), and not the store hold's 4412: a socket's first
// close stands, and this refusal can come before the delete's close of the room, so a page with
// the capability that got 4412 here would reconnect to the deleted document and never open its
// fresh copy. A socket that joins the instance once it has failed is closed as it joins, with the
// delete's code too (bindSocketLocked).
func (s *Service) refuseDeletedDocumentAppend(room string, instance *roomInstance) {
	instance.failDeliveryForDelete(fmt.Errorf("%w: the document is deleted", errStoreDropped), s.safeDeleteHooks.EarlierPageClosedWith4410())
	if instance != nil && !instance.deleteCloseStarted.CompareAndSwap(false, true) {
		return
	}
	// Shutdown joins the close, as it does refuseClosedIssueAppend's.
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		if s.beforeRefusedAppendClose != nil {
			s.beforeRefusedAppendClose(room)
		}
		if instance == nil {
			s.documentRemoved(poolguard.WithTransactionTracking(context.Background()), room)
			return
		}
		s.awaitCloseFrames(room, instance)
		s.evictRefusedInstance(room, instance)
	}()
}

// retireAccessRefusal discards the exact instance that took a refused edit. This is not a
// deletion: every peer gets the store-hold close so it can reload and resend its saved rows.
func (s *Service) retireAccessRefusal(room string, instance *roomInstance, cause error) {
	if instance == nil || !instance.accessCloseStarted.CompareAndSwap(false, true) {
		return
	}
	instance.failDelivery(cause)
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		s.awaitCloseFrames(room, instance)
		s.evictRefusedInstance(room, instance)
	}()
}

// dropOutlivedInstance is what a writer that renders from a room does once it holds the
// document's lock and has read the document's count of deletes under it (headUnderDocumentLock,
// settlement.readLocked): where instance was loaded before a delete the document has had since
// (roomCursor.outlivedDelete), it marks the instance as one that dropped an update the gate
// refused (roomCursor.dropRefused) and starts the instance's close
// (refuseDeletedDocumentAppend), and answers true. The gate refuses every run of such an instance
// by its count whatever the mark reads (gateAppend), but it judges what is stored and not what a
// writer renders from, so the writer would otherwise fork the room's document, which can hold
// what a browser typed while the document was deleted and its append has not reached the store.
// With the mark set every reader of the mark - the writers that choose their source by it
// (readFork, captureLiveTextAndAuthors) and the settlement's reads (settlement.roomRefusedUpdate)
// - treats the instance as one that dropped an update, and the close the mark owes it is the one
// a refused append's is: it takes that instance whatever the document's mark reads by then, and
// no other room. A nil instance, which is a document no room of this process holds, is not
// outlived.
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

// closeRefusedAppendRoom closes instance, the room instance whose append the gate refused because
// the document's issue is closed (refuseClosedIssueAppend), and gives the room's record what a
// close for a closed issue leaves on it (closeRecordLocked). One try holds the room's close gate
// for its check that the room still holds instance, for that write and for the close
// (roomServer.closeOwned): ygo takes a room out of its map before it waits for the room's
// persistence worker (provider/websocket/inject.go), so a browser can load the room again while a
// close of it waits, and a close that wrote the record before taking the gate would mark the
// record of the room that browser loaded closed and then leave that room standing - a room that
// refuses every write from then on. A check made before the gate would not do either, since the
// room can be replaced between that check and the close.
//
// Until a check passes, a room that holds another instance, or no room at all, is left as it is:
// nothing is written, nothing is closed and nothing is logged. The room this close was for has
// gone, and leaving the room that stands in its place alone is what the check is here for.
//
// After a check has passed it is different. A close ygo refuses because a caller is inside the
// room is tried again once that caller has left, and the gate goes between the tries
// (closeWhenFree), while the record is written on the first check that passes and on no later
// one. So a try that finds the name holding another instance closes nothing although this close
// wrote the record, and what it wrote - the closed flag, the bumped generation, the stopped
// settle timer - is left on the record of the room now standing. That flag holds until a read of
// the issue stamped no earlier than this close's writes it again - a socket's admission, the
// load it holds recording that same read, or a load no admission holds reading the issue itself
// (holdForAdmission, authorize, admittedIssueRead, onLoadDocument) - and the room itself is
// closed by the notification of its issue's state or by its own refused append
// (setRoomIssueOpen, refuseClosedIssueAppend). The wait between tries has no ctx of its own,
// which costs this caller nothing: its ctx carries no deadline (refuseClosedIssueAppend).
//
// The latest edit source the record held reaches the document's pending-settlement row after the
// close and outside the gate, and only where a check passed: that write takes the document's
// advisory lock (persistLastActor), which the paths a close is made from hold, so taking it under
// the close gate would let the two lock orders meet. The row is what a late write can get wrong,
// since the issue can reopen, a newer room's edit can write its own source to that row and a
// settlement can take that row away while this close stands between its snapshot and its write.
// So the snapshot carries the row as well as the source (closeSnapshot), and the write commits
// nothing unless the snapshot read a row there, the record still reads closed at the credit
// sequence the source was read at, and the row still reads as it did (persistLastActor,
// persistClosedLastActor).
//
// The row is read here, inside the check and under the gate, and before the record: a settlement
// that commits after that reading leaves the row reading differently at the write, which refuses
// it, and one that committed before it leaves this close no row to write at all
// (persistLastActor). The record is read whatever the row said, since whether it holds a source
// to write is known only once it has been read. The row's is a read on a pooled connection under
// a lock, which is safe in this one direction only: nothing that holds a pooled connection waits
// on a close gate. A repair holding the settlement's transaction refuses rather than waits
// (roomServer.holdOpen try-locks), and every other taker of a gate is a close - CloseRoom and
// closeOwned through closeWhenFree, and closeInstance - each of which holds no transaction where
// it waits: the settlement that closes a room on a replaced history has rolled its own back
// first (reloadReplacedRoom), the catch-up's close reads in a transaction that ends before it
// (roomCatchUps.closeReplaced), and shutdown's, the issue lane's and the evictions' closes carry
// a context with no transaction in it. The read itself waits for no writer either: it takes no
// lock (readSettlementRowFacts), and it is bounded as well, since the gate it holds is what
// those other closes wait on (closeRowFactsTimeout).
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
					// The refusal is this close's own read of the issue: the gate judged the
					// keystroke against the issue it read and refused it as closed, so the
					// close records that read on the record, stamped, as the issue-open lane
					// records its own (setRoomIssueOpen, recordIssueLocked). The stamp is the
					// moment the close records it, here, later than the gate's own read: a
					// reopen the lane recorded in between is written over with closed, in the
					// read-only direction, until the next read of the issue. Left unstamped,
					// the flag alone would be rolled back by a socket admitted while this ran,
					// whose own earlier read is already the record's stamp and goes on again
					// when it registers its connection, letting that browser into a closed
					// issue's document writable (holdForAdmission, authorize).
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

// closeRoomOnReplacedHistory closes instance, room's instance whose browser append was just stored
// on a history replaced under it (storedHistoryHolds, roomCursor.markReplaced). No stored row at or
// below its cursor remains, so no catch-up brings it to the head, and every later append of its
// browsers would take the same path, a decode of the whole stored document under the document's
// lock each. It is closed as a catch-up closes a room on a replaced history (closeRoomBehindHead),
// and its browsers reconnect to a room loaded at the head. The append's own gate found the history
// replaced, under the document's lock, so this needs no room-sync lane and no confirming read
// (historyReplacedUnderLock). A close held off by this process's open write, or one that failed,
// fails the room instead, whose eviction reloads it as well. An instance the room no longer holds
// has been closed already, and a room whose record is closed for its issue is being closed by that
// close (setRoomIssueOpen), whose flush may be what stored the append. It runs on a goroutine of
// its own, which Shutdown joins: the caller is ygo's persistence worker, which a close waits for. A
// shutdown already under way closes every room itself.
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

// setRoomIssueOpen gives room's record open, its issue's state, and closes the room, so every
// browser reconnects with the scope the issue now allows: ygo fixes a connection's read-only flag
// when it connects (sjawhar/ygo provider/websocket/peer.go), so a connected browser's scope can
// change only by reconnecting. Every notified call closes the room, whatever the record held; a
// recheck closes it only when the record held the other state (notified, below). The close
// removes this process's browsers' awareness first, relayed to the other processes
// (roomServer.beforeClose). A room a caller is inside - a write's publish, a read, a browser's
// join - is closed once that caller has left (roomServer.closeRoom).
//
// Closing also ends what the record has armed - the generation bump ends a settlement whose timer
// already fired, the timer's stop the one still armed - and the document's pending-settlement row
// leaves that settlement to the next room load or the resumption (onLoadDocument,
// resumeOwedSettlements), which settle a closed issue's document as an open one's
// (settleRoomWithin). The close records the latest edit source on that row, which the document's
// next settlement reads, while the issue is closed or after it reopens. Reopening gives a record
// the close left with no latest edit source the one its document's pending-settlement row holds
// (restoreLastActor) and then closes the room: the room that loads next settles what the document
// still owes (onLoadDocument).
//
// notified is whether this process has just been told of the change - by the issue-open lane
// (issueOpenChanged), or by the append gate's refusal of an append whose room instance it could
// not name, which hears of the close from the store's ErrIssueClosed and not from that lane
// (refuseClosedIssueAppend) - rather than rechecking after a LISTEN (recheckResidentIssues). A
// notified change closes a room with no record all the same: a room still loading has no record
// yet, and may have read the issue's state from before the change; ygo closes it once its load
// is done, and the next load reads the issue again. A notified reopen also closes a room whose
// record already reads open: a record a connection's own registration (addConnection) or a load
// after the reopen committed made holds the default open flag while a browser on the room was
// admitted read-only before the reopen, and only a reconnect gives that browser the writable
// scope. A notified close likewise closes a room whose record already reads closed: that flag is
// no proof that a close is under way, since a socket's admission or a load that read the issue
// after it closed writes it itself, with no close behind it (holdForAdmission, authorize,
// onLoadDocument), so the room admits writers until a close runs. Such a call still moves the
// latest edit source the record holds to the document's pending-settlement row
// (persistLastActor, lastActorPersisted), the one part of a close's bookkeeping the record's flag
// is no proof of: the read that wrote that flag wrote the flag alone, and a record kept across a
// room's retirement can hold a source no settlement has taken (unusedLocked). This lane reads the
// row before it takes the record's lock, snapshots
// that source under that lock, and writes before its close, while the room is still live,
// through the same guard as the gate's close: it writes only where it read a row there, and
// only while the record still reads closed at the credit sequence the source was read at and
// the row still reads as it did, so a keystroke the room takes in between, whose own append
// writes the row where it is stored, is not overwritten (closeRecordLocked,
// persistClosedLastActor, persistLastActor). It runs the rest of that bookkeeping - the
// generation bump, the settle failures reset and the settle timer's stop - not at all
// (closeRecordLocked). A settlement armed on the record stays armed, and settles the document as
// a closed issue's: it goes by the issue row its transaction locks, not by this flag
// (settleRoomWithin, issueClosed). A recheck reads only rooms that hold a record and closes only
// those whose record holds the other state, so a LISTEN that stands again closes no room the
// issue's state already matches; the test hooks count each close a recheck makes
// (RoomCounters.RecheckedIssueCloses). Its ctx is the room-sync lane's or a close's own, holding
// no transaction, so the rooms are recorded and closed one at a time.
func (s *Service) setRoomIssueOpen(ctx context.Context, room string, open, notified bool) {
	// The row is read before the record's lock is taken, and not under it: no user of that lock
	// may wait on a database round trip, and a reading taken after the record's would leave a
	// settlement committing between the two caught by neither (persistLastActor). A reopen has
	// no source to write and reads nothing; a recheck that stands down below reads and throws
	// the reading away, which costs one select on a lane that handles one LISTEN at a time. A
	// reading that failed answers no row, so the write is refused and the record keeps its
	// source, as a refused write leaves it (readCloseRowFacts).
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
	// The change is recorded as of now, after the commit that made it, so it stands over any
	// read of the issue that began before it: a document socket's admission records the read it
	// made before this change once it registers its connection (authorize), and a room's load
	// takes that read rather than reading again (admittedIssueRead), so a change recorded with
	// the older read's own instant would be wiped by it and the socket admitted as the issue no
	// longer stands.
	state.recordIssueLocked(issueRead{open: open, at: time.Now()})
	// A recheck whose record already holds the issue's state writes nothing and closes nothing:
	// the record matching is what tells it this LISTEN brought no change. Every notified call
	// goes on, the reopen of a record already open and the close of one already closed included.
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

// closeSnapshot is what a close for a closed issue reads before it writes the record's latest
// edit source to the document's pending-settlement row, and what that write commits against:
// lastActor, the source the record held, with creditSeq, the credit sequence it was read at
// (closeRecordLocked), and row, that document's pending-settlement row as it read then
// (readSettlementRowFacts). The two are read one after the other rather than together, since the
// record is read under its lock and the row on a pooled connection, which no holder of that lock
// may wait on. The row is read first: a writer of the row landing after that reading is in
// neither of the two, and the write's own reading of the row, under the document's advisory
// lock, is where it refuses this close, while one that landed before it is in the row this
// snapshot holds (persistLastActor).
type closeSnapshot struct {
	lastActor *model.Actor
	creditSeq uint64
	row       settlementRowFacts
}

// closeRecordLocked gives a document's record, state, what a close for a closed issue leaves on
// it, and answers the latest edit source it held with the credit sequence that source was read
// at, for its caller to put beside the row it read before taking this lock and to write to the
// document's pending-settlement row once the lock has gone (readCloseRowFacts,
// persistClosedLastActor). It writes the closed flag itself no longer: each of its two callers
// records its own read of the issue, stamped, before it calls here, so no later reading of that
// same moment rolls the flag back (setRoomIssueOpen, closeRefusedAppendRoom,
// recordIssueLocked).
//
// A record that already read its issue closed takes the snapshot alone: the generation bump, the
// settle-failures reset and the settle timer's stop belong to the close that first finds the
// record open, and a second close repeating them would end a settlement armed since the first
// one, which settles the closed issue's document (settleRoomWithin). That reading is
// alreadyClosed, and it is the caller's to take before its own stamped write, since that write
// marks the flag: read after it, every notified close would call itself a second one and leave
// the room it closes with its settle timer armed, its failures counted and its generation where
// the live settlement reads it. Its callers are the two closes a closed issue makes, the
// issue-open lane's and the append gate's refusal's. Its caller holds state.mu.
func (s *Service) closeRecordLocked(state *roomState, alreadyClosed bool) closeSnapshot {
	if !alreadyClosed {
		state.roomGeneration = s.nextRoomGeneration()
		// The closed room's settlement failures are not the next room's (see
		// reserveRoomCloseLocked): a record kept across the close and a reopen starts over.
		state.settleFailures = 0
		s.stopSettleTimer(state.settle)
	}
	// Snapshot while the state is locked, then write after unlocking: settlement holds the
	// document's advisory lock before it takes state.mu, so taking that lock here while holding
	// the state would invert the lock order. The authors are already in the document's pending
	// authors or in flight to them; only the latest edit source lives in the state alone.
	return closeSnapshot{lastActor: state.lastActor, creditSeq: state.creditSeq.Load()}
}

// closeRowFactsTimeout bounds the one read a close for a closed issue makes of the document's
// pending-settlement row (readCloseRowFacts). The gate's close makes that read holding the
// room's close gate, whose ownership check held across no I/O at all before it, so a database
// answering slowly would hold every other close of that room - an eviction, a shutdown's, the
// issue-open lane's - for as long as the answer took. Two seconds is what this package already
// allows one round trip to Postgres that something else waits behind (roomSyncSendTimeout). A
// read that runs out of it leaves the close where a failed read leaves it: no row is written,
// the record keeps its latest edit source, and the room is closed all the same.
const closeRowFactsTimeout = 2 * time.Second

// readCloseRowFacts reads the pending-settlement row a close's write commits against, before
// that close reads the record it writes from (closeRefusedAppendRoom, setRoomIssueOpen). A
// reading that failed, one that ran out of time included, answers no row, and the write is
// refused: a close writes only where its snapshot read a row, and a reading that did not happen
// is no reading of one (persistLastActor). Its caller leaves the record's source where it is
// then, which is what a refused write leaves too (persistClosedLastActor).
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

// persistClosedLastActor writes the latest edit source the record of a closing document held to
// the document's pending-settlement row and then forgets it on the record (persistLastActor,
// lastActorPersisted), so the document's next settlement, while the issue is closed or after it
// reopens, still names the person whose edit it is. A record that held no source writes no row
// and still clears what it marked unsettled. Neither caller holds the room's close gate here
// (setRoomIssueOpen, closeRefusedAppendRoom): the write takes the document's advisory lock, and
// a close is made from paths that hold that lock.
//
// The write is refused where the snapshot read no row, since a document owing no settlement has
// none for a source to name; where the record no longer reads closed at the credit sequence this
// source was read at - the issue reopened inside the window the snapshot and the write stand
// apart in, and a newer room's edit has written a newer source to that row - or where the row
// itself has moved since the snapshot read it, a settlement's deletion of it included
// (persistLastActor). A refused write leaves the record alone as well: the record a later edit
// or a reopen moved on is not this close's to clear, and clearing is what a written row buys.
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

// closeRoomForIssue closes room because its issue closed or reopened, waiting for a caller inside
// it to leave (roomServer.closeRoom) and reporting a close that did not go through: its browsers
// keep the admission they connected with until one does.
func (s *Service) closeRoomForIssue(ctx context.Context, room string) {
	if err := s.srv.closeRoom(ctx, room, true); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room of an issue that closed or reopened; its browsers keep the admission they had",
			"room", room, "error", err)
	}
}

// restoreLastActor gives the record of a reopened issue's document the latest edit source its
// pending-settlement row holds, before the reopen closes its room: the close moved it from the
// record to the row (lastActorPersisted), and a room that loaded while the issue was closed
// restored none. The load of the next room takes the row's source too (onLoadDocument), but only
// while the record holds nothing newer than the row (rowIsCurrent). A record that still holds an
// update whose append has not landed - the reopen's own ask writes, published into the room just
// before this closes it - keeps its own source through a load that starts before the close's flush
// takes that update (ygo takes the room out of its map before CloseRoom returns), and without this
// that source would be the none the close left, so the settlement the document owes would name no
// latest editor. An edit observed since the reopen's snapshot (a later creditSeq) keeps its own.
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

// lastActorPersisted forgets a closed document's latest edit source once its pending-settlement
// row holds it, unless an edit observed since (a later creditSeq) replaced it.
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

// evictFailed is a failed room's eviction (failRoomLocked): it closes the room that runs on
// state, the failed one, and hands state over, unless state has been handed over already. The
// failure evicts on a goroutine of its own, and another close can take the failed instance first
// - Evict or Quiesce, which tests and the browser-test harness's own route call - after which the
// browser reconnects and a replacement loads with a state of its own. A close by name here closed
// that replacement under the browser. The close of a replaced history does not take a room that
// has already failed (reserveRoomCloseLocked). A room that fails while that close runs keeps its
// record, which nothing else can load onto while it is failed: when the failure refused the
// close's Apply (allowInject), this close closes the room; when that close closed it first, this
// close finds the name holding no room and closes nothing.
//
// Whose room is under the name is read from state, not from the document, because the load that
// replaces the failed room can attach to the failed state: ygo's own load takes the state after
// it has published the room (onLoadDocument), so a load that was already under way when the room
// failed is refused by the failure (websocket.go's roomFailure check) only if it reaches that
// check after it, and one that passed it is closed here with the state it took, as before. A
// state the service holds is the one every load under the name takes, so the room under the name
// is state's until the state is handed over (handOverFailedRoomLocked, which marks it released):
// Evict or Quiesce, having taken the failed room first, hands it over in forgetEvicted, so this
// check finds it released.
//
// Evict and Quiesce hand their states over after letting go of the gate (evictRoom), leaving a
// moment in which this close can still meet a load that took the state after it, as every close
// by name could. ygo's own retirement of an idle room forgets no failed state: a state with a
// failure is in use until its eviction (unusedLocked).
func (s *Service) evictFailed(room string, state *roomState) error {
	return s.srv.closeOwned(room,
		func() bool {
			state.mu.Lock()
			defer state.mu.Unlock()
			return !state.released
		},
		func(err error) error { return s.forgetEvicted(room, state, err) })
}

// invalidateForEviction ends what room's state has armed, ahead of the room's close: the
// generation bump ends a settlement whose timer already fired before it opens its transaction,
// and the timer's stop the one still armed. It returns the state, for the eviction to settle once
// the room is closed (forgetEvicted: kept while held, forgotten when nothing holds it, or handed
// over when it failed), or nil when the service holds none for room.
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

// evictRoom closes room and then settles what becomes of its record. Once the close succeeds, a
// failed room's record has to go, since it carries the failure (handOverFailedRoomLocked); any other
// is kept while anything holds it and forgotten when nothing does (unlockState). A close error
// leaves the record in place, including a failure whose own eviction still has to close the room.
//
// ygo takes the closed room out of its map before CloseRoom returns, so a browser that opens the
// document while the close runs registers on this record (authorize registers it before its room
// is loaded or joined), the room that replaces the closed one loads onto it, and an edit made in
// that room is credited and recorded on it. Dropping the record outright lost all of that: the
// person's keystrokes were credited to nobody, the document forgot its issue was closed, and the
// settlement the new load armed was left to a timer that found its record gone (INFRA-352).
//
// ctx bounds retries while a caller is inside the room, but cannot interrupt a ygo close once
// started (roomServer.closeRoom).
func (s *Service) evictRoom(ctx context.Context, room string, state *roomState) error {
	return s.forgetEvicted(room, state, s.srv.closeRoom(ctx, room, true))
}

// forgetEvicted settles state only after a successful close or confirmation that the room has
// already gone. A failed close keeps the room's record and reports the error.
func (s *Service) forgetEvicted(room string, state *roomState, err error) error {
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		return fmt.Errorf("evict live document: %w", err)
	}
	// Close first, then settle the state: the close's flush-before-evict consults the state's
	// persistence-suppression slot, so a state removed before the close would let a failed
	// settlement's discarded identity update reach the store. A settlement armed on this
	// state during the close is re-armed by its own timer (see scheduleSettleAfterLocked).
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

// failRoomLocked fails room: it drops the room's settlement, fails the instance the room holds
// (failDelivery), so it sends no document message again, and starts the room's eviction, which
// closes that instance's sockets with the store hold's code and waits for their close frames
// (awaitCloseFrames) before it ends every socket of the room (evictFailed). It logs the failure
// once, whichever of its callers made it, naming its cause by class alone (roomFailureClass), with
// a database answer's SQLSTATE code (roomFailureSQLState): a cause's message can quote the
// document, an update or a credential. The room keeps the cause itself (state.failed), which every
// refusal of the failed room wraps (failureLocked). Some callers log an error of their own, with
// its message, before they fail the room with it, as the publish of a committed live write
// (publishLiveWrite) and the settlement retry above do.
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
	// The failure drops this room's settlement: a queued one is stopped just above, one
	// already running refuses on the failed room (settleRoom), and its retry stops because
	// the generation moved (retrySettleLocked). The document's pending-settlement row, which
	// only a committed settlement deletes, makes the replacement's load settle it once
	// (onLoadDocument).
	// Shutdown joins the evictions it did not cause. The consequence differs from a settle's
	// admission, which skips the work as well as the waiting: this eviction runs either way,
	// because awaitRoomRecovery blocks every reader of a failed room on the close(done) below,
	// and a gated eviction that never ran would strand them. Only the joining is skipped.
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

// awaitRoomRecovery waits for a failed room's forced eviction. Its next caller
// then reloads the persisted document into a new room state. A room without
// state has nothing to recover, so this lookup must not allocate one.
//
// An operation inside a database transaction does not wait: it fails with
// ErrServiceUnavailable, and the transaction rolls back. The eviction flushes and
// compacts the document under its advisory lock, which the transaction may hold,
// or which a transaction waiting on one of its locks may hold; Postgres cannot see
// a wait here, so it would never break the cycle. Neither does a read whose context
// WithoutRecoveryWait marked.
//
// A room's own load never calls this: the eviction it would wait for waits for that load
// (onLoadDocument).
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
		// A room that stays failed is otherwise visible only in its callers' 503s, which
		// reach no server log at all: the refusal is what the server knows about the
		// failure, so it names the room and the class of the cause it refused for
		// (roomFailureClass), as the room's failure did.
		s.log().Warn("dispatch: refuse a transaction's operation on a failed document room",
			"room", room, "error", roomFailureClass(failure), roomFailureSQLState(failure))
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, failure)
	}
	if ctx.Value(withoutRecoveryWait{}) != nil {
		// The caller logs what it went without, which says more than the room alone.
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

// queryFrom returns the caller's transaction when it is inside one. A document read made while
// an API write transaction is open must go through that transaction: a second connection from
// the shared pool is what deadlocks it (poolguard.ErrNestedAcquire).
func (s *Service) queryFrom(ctx context.Context) store.Queryer {
	if tx, ok := txFromContext(ctx); ok {
		return tx
	}
	return s.store.Pool
}

// issueOpen reads the document's issue state from q. Which q is the whole question: an API
// handler that anchors a comment or an ask is inside a transaction here, and its own
// connection is the only one it may use, while a room load must read from the pool that owns
// the load - a writer holding a connection waits for that load, so a load that waits for the
// shared pool closes the same cycle the transaction rule closes.
//
// The row it reads is a live one: a document an earlier build's delete marked reads as one whose
// row has gone, an error, so no socket's admission takes it (ServeHTTP answers it not found) and no
// load of its room does (onLoadDocument), and a write that checks its issue here (allowInject, a
// comment's anchor) is refused it. No route of this build marks a document.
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

// readLiveDeletes reads from q how many times the document artifactID has been deleted
// (artifact_deletions.delete_count, 0 for a document with no row there), in the statement that
// finds it live, which reads the mark and the count together (readDeletes): a room's load records
// it on the instance it leaves (roomLoad.start), and the gate holds every run of that instance to
// it (roomCursor.outlivedDelete). The row is read live, as issueOpen reads it, an error wrapping
// pgx.ErrNoRows where the document is marked deleted or has gone, so the count it answers is one a
// live document had at the read: a delete that commits after the read raises the row's count
// above it, and the instance that recorded it is behind that count from then on. Read apart from
// the check that the document is live, the count could include a delete that committed between
// the two: the instance would record it, be published after the delete, and take keystrokes while
// the document was deleted that nothing would refuse once a restore had cleared the mark. q is the
// pool that owns loads (Pool.Rooms), as the load's other reads are.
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

// waitForPendingUpdates waits until the room has handed persistence every update its update
// observer recorded, from every peer and the service alike. It counts the room, not a writer: a
// peer still writing keeps it waiting for as long as the room stores more slowly than it writes.
// It wakes on the room's idle signal (waitForRoomIdle), which a fall of the pending count to zero
// while an append still runs does not close, so a room it finds pending it leaves once that
// append has landed too - what each caller waits for next (waitForDurableAppends).
func (s *Service) waitForPendingUpdates(ctx context.Context, room string) error {
	return s.waitForRoomIdle(ctx, room, (*roomState).pendingLocked)
}

// waitForDurableAppends waits until every durable append the room's record counts has landed,
// woken by the room's idle signal (waitForRoomIdle), as waitForPendingUpdates is.
func (s *Service) waitForDurableAppends(ctx context.Context, room string) error {
	return s.waitForRoomIdle(ctx, room, (*roomState).appendingLocked)
}

// waitForRoomIdle waits until busy, read under the state lock of room's record, no longer holds,
// or ctx ends; ctx is the wait's bound, a caller's deadline and not a poll. It asks the room's
// appends to go first, under the record's lock its first look takes: it records appendsFlushed,
// so an update recorded before that ask lingers no more, and ends every linger waiting. None
// lingers while it waits (appendWaiters), so it waits out no batch's linger. It sleeps on the
// room's idle signal, which wakes once the record counts no update its persistence has not taken
// and no append that has not landed (countsFellLocked), and looks the room's record up again at
// each wake: a failed room's eviction moves the counts to a successor record and wakes the old
// one's signal (handOverFailedRoomLocked). Each wake runs the settlementWoke hook.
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
