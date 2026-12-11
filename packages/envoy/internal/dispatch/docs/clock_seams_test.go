package docs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newSeamService is a document service on database built from deps, shut down when the test ends.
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

// requireDueAt waits until what is armed on fake for due, moves fake to a nanosecond short of due,
// and requires it still armed there: the caller then moves the last nanosecond and waits for what
// the timer does.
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
	// Set once the seed's settlement has returned, and read by the settlement the timer starts.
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

// A reconciliation pass on a fake clock, however far the fake stands from the wall clock, answers
// its next run on the wall clock, the one its loop arms a timer on (duty.RunWoken): the wait to
// the one retry owed, judged at the fake's reading, from the wall clock's present. A due time on
// the fake's own timeline, years behind the wall, would read to the loop as long past.
func TestAnExcerptPassOnAFakeClockAnswersItsRetryOnTheWallClock(t *testing.T) {
	t.Parallel()
	// A moment of the wall clock before this row was written: any due time on the wall clock is
	// after it, and any on the fake's 2020 timeline is years before.
	wallFloor := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	database := storetest.Open(t)
	ctx := context.Background()
	document := owedDocuments(t, database, 1)[0]
	deps := testServiceDeps(database)
	deps.Clock = clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	service := newSeamService(t, deps)
	deferred := service.excerptMoment()
	drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, 1, deferred)
	if err != nil || len(drifted) != 1 || drifted[0].FromID != document {
		t.Fatalf("the drift lists %+v (%v), want the one owed document %s", drifted, err, document)
	}
	if err := refs.DeferExcerptsAt(ctx, database.Pool, document, drifted[0].Version, time.Minute, referenceExcerptRetryCeiling, deferred); err != nil {
		t.Fatalf("defer the owed document: %v", err)
	}
	var retry time.Time
	if err := database.Pool.QueryRow(ctx,
		`select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, document).Scan(&retry); err != nil {
		t.Fatalf("read the owed document's retry: %v", err)
	}
	wait := retry.Sub(*deferred)
	if due := service.reconcileExcerptPass(ctx, referenceExcerptSchedule); due.Before(wallFloor.Add(wait)) {
		t.Fatalf("the pass answers its next run at %v, before %v, a moment of the wall clock's before this row was written, plus the retry's wait of %v: the due time is on the fake's timeline",
			due, wallFloor, wait)
	}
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
	// Past for the wall clock and a year ahead for the fake: armed on the wall clock the drain ends
	// at once, armed on the fake it never ends, and the shared wait below names it.
	deps := testServiceDeps(database)
	deps.Persistence = appends
	deps.Clock = clocktest.New(time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC))
	deps.ShutdownDrainDeadline = clock.DeadlineAt(time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC), true)
	service := newSeamService(t, deps)
	// Registered after the service, so they run before its shutdown, in reverse: a row that fails
	// with Shutdown still draining ends that drain, then lets the held append go.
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
	// The append lands once let go, so the shutdown the test's end runs finds nothing in flight.
	appends.let()
	if err := service.waitForDurableAppends(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("wait for the held append to land once let go: %v", err)
	}
}
