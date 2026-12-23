package docs

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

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
		drainToGiveUp(t, service)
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

type contextBoundLoads struct {
	VersionedStore
	room    string
	entered chan struct{}
	ended   <-chan struct{}
}

func (s *contextBoundLoads) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if room != s.room {
		return s.VersionedStore.Load(ctx, room)
	}
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return persistence.LoadResult{}, ctx.Err()
	case <-s.ended:
		return persistence.LoadResult{}, errors.New("test: the test ended with the load held")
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

// An answer to another process's room query is sent within roomSyncSendTimeout or, where it is
// longer, the room queries' wait (roomQueries.send), on Deps.Clock: with production's wait,
// roomQueryWait, the bound is roomSyncSendTimeout's 2 s, and with a wait of a minute
// (roomQueries.wait, as a test's Deps.RoomQueryDeadline gives answerWait) it is that minute. Each
// row's sender dials a connection that never opens, so the send waits for its bound: still pending
// a nanosecond short of it, and ended once the fake reaches it.
func TestAnAnswersSendEndsAtTheLongerOfItsTimeoutAndTheQueryWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range []struct {
		name        string
		wait, bound time.Duration
	}{
		{"production's wait", 0, roomSyncSendTimeout},
		{"a wait of a minute", time.Minute, time.Minute},
	} {
		fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
		deps := testServiceDeps(database)
		deps.Clock = fake
		service := newSeamService(t, deps)
		service.roomQueries.wait = row.wait
		service.roomSyncSender.dial = func(ctx context.Context) (*pgx.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		due := fake.Now().Add(row.bound)
		sent := make(chan struct{})
		// Sent on the test's context, which ends before the service's shutdown: a row that fails
		// with the send held lets the sender go to that shutdown's close.
		go func() {
			defer close(sent)
			query := roomQuery{ID: "query", Sender: "asker", Room: "room", Kind: roomQueryHolds}
			service.roomQueries.send(t.Context(), query, roomAnswerPart{Holds: true}, nil, nil)
		}()
		requireDueAt(t, fake, row.name+": the answer's send", due)
		fake.Advance(time.Nanosecond)
		testwait.Receive(t, row.name+": the answer's send to end once the fake reached its bound", sent)
	}
}

// A published write's loss check is bounded by publishedLossTimeout or, where it is longer, the
// room queries' wait (recordPublishedLoss), on Deps.Clock: with production's wait, roomQueryWait,
// the bound is publishedLossTimeout's 10 s, and with a wait of a minute (roomQueries.wait, as a
// test's Deps.RoomQueryDeadline gives answerWait) it is that minute. No other process holds the
// document and no room of it is resident here, so the check loads the stored document, and each
// row's store holds that load until its context ends (contextBoundLoads): once the check waits
// there, it is still pending a nanosecond short of its bound, and ends once the fake reaches it.
func TestAPublishedLossCheckEndsAtTheLongerOfItsTimeoutAndTheQueryWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	for _, row := range []struct {
		name        string
		wait, bound time.Duration
	}{
		{"production's wait", 0, publishedLossTimeout},
		{"a wait of a minute", time.Minute, time.Minute},
	} {
		fake := clocktest.New(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
		loads := &contextBoundLoads{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}, 1), ended: t.Context().Done()}
		deps := testServiceDeps(database)
		deps.Clock, deps.Persistence = fake, loads
		service := newSeamService(t, deps)
		service.roomQueries.wait = row.wait
		due := fake.Now().Add(row.bound)
		checked := make(chan struct{})
		go func() {
			defer close(checked)
			service.recordPublishedLoss(&liveWrite{artifactID: artifactID, loss: &lossCheck{}})
		}()
		testwait.Receive(t, row.name+": the loss check to load the stored document", loads.entered)
		requireDueAt(t, fake, row.name+": the published write's loss check", due)
		fake.Advance(time.Nanosecond)
		testwait.Receive(t, row.name+": the loss check to end once the fake reached its bound", checked)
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
