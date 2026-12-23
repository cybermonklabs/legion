package docs

import (
	"context"
	"errors"
	"slices"
	"sync"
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

type sessionsNamed struct {
	count int
	err   error
}

func requireDueAt(t *testing.T, fake *clocktest.Fake, what string, due time.Time) {
	t.Helper()
	fake.AwaitArmedAt(t, what, due)
	fake.Advance(due.Sub(fake.Now()) - time.Nanosecond)
	if armed := fake.Armed(); !slices.ContainsFunc(armed, due.Equal) {
		t.Fatalf("%s, due at %v, is no longer pending a nanosecond short of it (pending: %v)", what, due, armed)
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

// The compaction queue's waits run on the clock it is started on: a noted room is checked
// firstCheck after its note on that clock, and not before.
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

// A room query's wait is roomQueryWait unless a test sets one: wait, a bound of its own, or
// waitEach, asked again at each ask ahead of wait.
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

// WriteAskResolutionAt stores the resolution it makes at the moment its caller hands, in UTC, on
// the ask's row and on its node. An ask whose row names its node is withdrawn at a moment handed
// in another zone, in a transaction joined to the service (joined); then the test reads the time of
// the resolution the row holds (asks.resolution->>'at') and the time of the resolution the node
// holds (its resolution tuple, as askNodeAnswers reads it), and requires each to be that moment,
// in UTC.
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

// A settlement's transaction names itself in pg_stat_activity where the test hooks are on, for as
// long as it runs, with its invocation's name: SettlementApplicationName, the service's boot id
// and the invocation's seq (store.TestHookName); and the hook after it (afterSettleTransaction)
// runs once the transaction has ended, its row gone to every other reader, while the settlement
// still counts as under way.
func TestASettlementUnderTheHooksNamesItsTransactionAndRunsItsHookOnceItEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	// An unmoved fake, so no settle timer starts a settlement of its own: the row settles itself.
	deps.Clock, deps.TestHooks = clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)), true
	deps.TestBootID = "seam-7"
	pattern := `^` + SettlementApplicationName + `:seam-7:[1-9][0-9]*$`
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Before.\n")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, replaceRun("Before.", "After."))

	// Each hook reports the first settlement of the document alone: the shutdown that ends the
	// test settles again, and finds both hooks spent.
	queued, release, ended := make(chan sessionsNamed, 1), make(chan struct{}), make(chan string, 1)
	var held, reported atomic.Bool
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	// Registered after the service, so it runs before the service's shutdown: a row that fails
	// with the settlement held lets it go.
	testcleanup.Add(t, letGo)
	state := service.room(artifactID)
	service.afterSettleVersionWrite = func(room string) error {
		if room != artifactID || !held.CompareAndSwap(false, true) {
			return nil
		}
		var named sessionsNamed
		named.err = database.Pool.QueryRow(ctx,
			`select count(*) from pg_stat_activity where datname = current_database() and application_name ~ $1`,
			pattern).Scan(&named.count)
		queued <- named
		<-release
		return nil
	}
	service.afterSettleTransaction = func(room string) {
		if room != artifactID || !reported.CompareAndSwap(false, true) {
			return
		}
		owed, err := settlementPending(ctx, database.Pool, artifactID)
		state.mu.Lock()
		settling := state.settling
		state.mu.Unlock()
		switch {
		case err != nil:
			ended <- "reading the pending row failed: " + err.Error()
		case owed:
			ended <- "the pending row still stood"
		case settling == 0:
			ended <- "the settlement no longer counted as under way"
		default:
			ended <- ""
		}
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(service, artifactID)
	}()
	if named := testwait.Receive(t, "the settlement to queue its version", queued); named.err != nil || named.count != 1 {
		t.Fatalf("while the settlement ran, %d sessions of the test's database were named %s (read: %v), want its transaction's one", named.count, pattern, named.err)
	}
	letGo()
	if failure := testwait.Receive(t, "the hook after the settlement's transaction to run", ended); failure != "" {
		t.Fatalf("when the hook after the settlement's transaction ran, %s", failure)
	}
	testwait.Receive(t, "the settlement to return", settled)
}

// Shutdown's drain ends at Deps.ShutdownDrainDeadline, a wall-clock moment, on the wall clock
// whatever Deps.Clock is: with a deadline the wall clock has passed and a fake a year short of it
// and never moved, a drain that a room's held append keeps waiting ends at once, and Shutdown
// returns with the append the drain did not see through. Measured and armed on the fake, the
// drain would never end.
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
