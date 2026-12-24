package docs

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newSeamService(t *testing.T, deps Deps) *Service {
	t.Helper()
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service
}

func requireDueAt(t *testing.T, fake *clocktest.Fake, what string, due time.Time) {
	t.Helper()
	fake.AwaitArmedAt(t, what, due)
	fake.Advance(due.Sub(fake.Now()) - time.Nanosecond)
	if armed := fake.Armed(); !slices.ContainsFunc(armed, due.Equal) {
		t.Fatalf("%s, due at %v, is no longer pending a nanosecond short of it (pending: %v)", what, due, armed)
	}
}

<<<<<<< ours
// Deps.Clock left nil is the real clock, and the reference excerpt reconciliation hands its
// statements no moment, so the database's now() stamps and judges every retry; a settle delay left
// zero is DefaultSettle. A clock a test hands is the one the service's timers run on, and the
// reconciliation's moment is its reading. The drain deadline and the excerpt retry's due time
// stay on the wall clock. The excerpt runner leaves duty.WokenLoop.Clock unset, so its timers
// use the wall clock too.
func TestDepsClockIsTheRealClockUnlessATestHandsOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deps := testServiceDeps(database)
	deps.Settle = 0
	production := newSeamService(t, deps)
	if production.clock != clock.Real() {
		t.Fatalf("a service given no clock runs on %T, want the real clock", production.clock)
	}
	if moment := production.excerptMoment(); moment != nil {
		t.Fatalf("a service given no clock judges excerpt retries at %v, want no moment: the database's now()", *moment)
	}
	if production.settle != DefaultSettle {
		t.Fatalf("a service given no settle delay waits %v, want DefaultSettle, %v", production.settle, DefaultSettle)
	}

	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 123456789, time.UTC))
	deps = testServiceDeps(database)
	deps.Clock = fake
	faked := newSeamService(t, deps)
	if faked.clock != clock.Clock(fake) {
		t.Fatalf("a service given a fake runs on %T, want the fake", faked.clock)
	}
	if moment, want := faked.excerptMoment(), store.MomentOn(fake); moment == nil || !moment.Equal(*want) {
		t.Fatalf("a service on a fake judges excerpt retries at %v, want the fake's reading %v", moment, *want)
	}
}

// A socket write deadline left zero hands ygo production's write bound, peerWriteTimeout, and a
// close-frame deadline left zero hands it zero, its own bound; no end hands each the longest span a
// duration holds. Shutdown's drain keeps the deadline it was given, zero for ShutdownDrainBudget.
func TestADeadlineSeamLeftZeroIsMainsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	production := newSeamService(t, testServiceDeps(database))
	if production.srv.PeerWriteTimeout != peerWriteTimeout || production.srv.CloseFrameTimeout != 0 || !production.shutdownDrain.IsZero() {
		t.Fatalf("a service given no deadline hands ygo a write bound of %v and a close-frame bound of %v and drains under %q, want production's: peerWriteTimeout, %v, for the write and zero for the others",
			production.srv.PeerWriteTimeout, production.srv.CloseFrameTimeout, production.shutdownDrain, peerWriteTimeout)
	}
	none := clock.DeadlineAt(time.Time{}, false)
	deps := testServiceDeps(database)
	deps.PeerWriteDeadline, deps.CloseFrameDeadline, deps.ShutdownDrainDeadline = none, none, none
	unbounded := newSeamService(t, deps)
	if unbounded.srv.PeerWriteTimeout != math.MaxInt64 || unbounded.srv.CloseFrameTimeout != math.MaxInt64 || unbounded.shutdownDrain != none {
		t.Fatalf("a service given no end hands ygo a write bound of %v and a close-frame bound of %v and drains under %q, want the longest span for each and no end",
			unbounded.srv.PeerWriteTimeout, unbounded.srv.CloseFrameTimeout, unbounded.shutdownDrain)
	}
}

// The compaction queue's waits run on the clock it is started on: a noted room is checked
// firstCheck after its note on that clock, and not before.
||||||| base
// Deps.Clock left nil is the real clock, and the reference excerpt reconciliation hands its
// statements no moment, so the database's now() stamps and judges every retry; a settle delay left
// zero is DefaultSettle. A clock a test hands is the one the service's timers run on, and the
// reconciliation's moment is its reading. The drain deadline and the excerpt retry's due time
// stay on the wall clock. The excerpt runner leaves duty.WokenLoop.Clock unset, so its timers
// use the wall clock too.
func TestDepsClockIsTheRealClockUnlessATestHandsOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deps := testServiceDeps(database)
	deps.Settle = 0
	production := newSeamService(t, deps)
	if production.clock != clock.Real() {
		t.Fatalf("a service given no clock runs on %T, want the real clock", production.clock)
	}
	if moment := production.excerptMoment(); moment != nil {
		t.Fatalf("a service given no clock judges excerpt retries at %v, want no moment: the database's now()", *moment)
	}
	if production.settle != DefaultSettle {
		t.Fatalf("a service given no settle delay waits %v, want DefaultSettle, %v", production.settle, DefaultSettle)
	}

	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 123456789, time.UTC))
	deps = testServiceDeps(database)
	deps.Clock = fake
	faked := newSeamService(t, deps)
	if faked.clock != clock.Clock(fake) {
		t.Fatalf("a service given a fake runs on %T, want the fake", faked.clock)
	}
	if moment, want := faked.excerptMoment(), store.MomentOn(fake); moment == nil || !moment.Equal(*want) {
		t.Fatalf("a service on a fake judges excerpt retries at %v, want the fake's reading %v", moment, *want)
	}
}

// A room's settlement timer runs on Deps.Clock: armed the settle delay ahead of the fake's
// present, still pending when the fake is moved to a nanosecond short of it, and fired, starting
// the room's settlement, once the fake reaches it.
func TestTheSettleTimerFiresOnDepsClockOnlyOnceTheClockReachesIt(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	started := make(chan struct{}, 1)
	service.beforeSettleStart = func(room string) {
		if room != artifactID {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	}

	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))
	requireDueAt(t, fake, "the room's settlement after the write", fake.Now().Add(settle))
	select {
	case <-started:
		t.Fatal("the room's settlement started before the fake reached its timer")
	default:
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the room's settlement to start once the fake reached its timer", started)
}

// A socket write deadline left zero hands ygo production's write bound, peerWriteTimeout, and a
// close-frame deadline left zero hands it zero, its own bound; no end hands each the longest span a
// duration holds. Shutdown's drain keeps the deadline it was given, zero for ShutdownDrainBudget.
func TestADeadlineSeamLeftZeroIsMainsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	production := newSeamService(t, testServiceDeps(database))
	if production.srv.PeerWriteTimeout != peerWriteTimeout || production.srv.CloseFrameTimeout != 0 || !production.shutdownDrain.IsZero() {
		t.Fatalf("a service given no deadline hands ygo a write bound of %v and a close-frame bound of %v and drains under %q, want production's: peerWriteTimeout, %v, for the write and zero for the others",
			production.srv.PeerWriteTimeout, production.srv.CloseFrameTimeout, production.shutdownDrain, peerWriteTimeout)
	}
	none := clock.DeadlineAt(time.Time{}, false)
	deps := testServiceDeps(database)
	deps.PeerWriteDeadline, deps.CloseFrameDeadline, deps.ShutdownDrainDeadline = none, none, none
	unbounded := newSeamService(t, deps)
	if unbounded.srv.PeerWriteTimeout != math.MaxInt64 || unbounded.srv.CloseFrameTimeout != math.MaxInt64 || unbounded.shutdownDrain != none {
		t.Fatalf("a service given no end hands ygo a write bound of %v and a close-frame bound of %v and drains under %q, want the longest span for each and no end",
			unbounded.srv.PeerWriteTimeout, unbounded.srv.CloseFrameTimeout, unbounded.shutdownDrain)
	}
}

// The compaction queue's waits run on the clock it is started on: a noted room is checked
// firstCheck after its note on that clock, and not before.
=======
func TestTheSettleTimerFiresOnDepsClockOnlyOnceTheClockReachesIt(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	started := make(chan struct{}, 1)
	service.beforeSettleStart = func(room string) {
		if room != artifactID {
			return
		}
		select {
		case started <- struct{}{}:
		default:
		}
	}

	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))
	requireDueAt(t, fake, "the room's settlement after the write", fake.Now().Add(settle))
	select {
	case <-started:
		t.Fatal("the room's settlement started before the fake reached its timer")
	default:
	}
	fake.Advance(time.Nanosecond)
	testwait.Receive(t, "the room's settlement to start once the fake reached its timer", started)
}

>>>>>>> theirs
func TestTheCompactionQueueWaitsOnItsClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	stepped := make(chan string, 1)
	queue := startCompactionQueue(fake, func(_ context.Context, room string, _ bool) compactionNext {
		stepped <- room
		return compactionNext{kind: compactionDone}
	})
	defer func() {
		queue.shutDown()
		queue.awaitStopped(testwait.Context(t))
	}()
	due := fake.Now().Add(defaultCompactionTiming.firstCheck)
	queue.note("room")
	requireDueAt(t, fake, "the noted room's first check", due)
	fake.Advance(time.Nanosecond)
	if room := testwait.Receive(t, "the queue to check the noted room once the fake reached its time", stepped); room != "room" {
		t.Fatalf("the queue checked %q, want the noted room", room)
	}
}

// If this test fails because it is brittle, delete it.
func TestARoomQueryWaitAskedAtEachAskOverridesTheFixedOne(t *testing.T) {
	t.Parallel()
	queries := &roomQueries{}
	if got := queries.answerWait(); got != roomQueryWait {
		t.Fatalf("a query with no wait set waits %v, want roomQueryWait, %v", got, roomQueryWait)
	}
	queries.wait = 3 * time.Second
	if got := queries.answerWait(); got != 3*time.Second {
		t.Fatalf("a query with its wait set to 3s waits %v", got)
	}
	var asked atomic.Int32
	queries.waitEach = func() time.Duration {
		return time.Duration(asked.Add(1)) * time.Minute
	}
	if first, second := queries.answerWait(), queries.answerWait(); first != time.Minute || second != 2*time.Minute {
		t.Fatalf("a query asking its wait at each ask waited %v then %v, want 1m then 2m: waitEach asked each time, ahead of wait", first, second)
	}
}

func TestAnAskResolutionsRowAndNodeHoldTheMomentItsCallerTakesInUTC(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	at := time.Date(2026, 11, 28, 10, 30, 0, 0, time.FixedZone("UTC+1", 3600))
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		_, err := WriteAskResolutionAt(ctx, tx, ask, model.AskResolutionWithdrawn, "Withdrawn.", actor, at, nil)
		return err
	})

	var row string
	if err := service.store.Pool.QueryRow(ctx, `select coalesce(resolution->>'at', '') from asks where id = $1`, ask.ID).Scan(&row); err != nil {
		t.Fatalf("read the time of the resolution the ask's row holds: %v", err)
	}
	if stored, err := time.Parse(time.RFC3339Nano, row); err != nil || !stored.Equal(at) || stored.Location() != time.UTC {
		t.Errorf("the ask's row holds its resolution made at %q, want %v in UTC", row, at)
	}

	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the node's read: %v", err)
	}
	defer tx.Rollback(ctx)
	nodes, err := askNodeAnswers(ctx, tx, []string{ask.ID})
	if err != nil {
		t.Fatalf("read the ask's node: %v", err)
	}
	switch node, named := nodes[ask.ID]; {
	case !named:
		t.Errorf("the ask's row names no node, want it to name the node its resolution stands on")
	case node.Resolution == nil:
		t.Errorf("the ask's node holds no resolution, want the one made at %v", at)
	case !node.Resolution.At.Equal(at) || node.Resolution.At.Location() != time.UTC:
		t.Errorf("the ask's node holds its resolution made at %v, want %v in UTC", node.Resolution.At, at)
	}
}

func TestShutdownsDrainEndsAtItsDeadlineOnTheWallClockWhateverDepsClockIs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	appends := &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
	deps := testServiceDeps(database)
	deps.Persistence = appends
	deps.Clock = clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	deps.ShutdownDrainDeadline = clock.DeadlineAt(time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC), true)
	service := newSeamService(t, deps)
	testcleanup.Add(t, appends.let)
	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	testcleanup.Add(t, cancelShutdown)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	appends.armed.Store(true)
	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))
	testwait.Receive(t, "the room's append to reach the store", appends.entered)

	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(shutdownCtx) }()
	err := testwait.Receive(t, "Shutdown to return at its drain deadline, long past on the wall clock", shutdown)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown returned %v, want the held append its drain deadline did not see through", err)
	}
	appends.let()
	if err := service.waitForDurableAppends(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("wait for the held append to land once let go: %v", err)
	}
}
