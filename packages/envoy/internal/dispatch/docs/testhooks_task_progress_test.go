package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pause asked while either the boot round or a later round a wake started holds its publish
// transaction and the issue's owner lock is asked and not held. Once that round ends and comes
// to rest, the pause answers; by then the worker holds no transaction and no advisory lock.
func TestATaskProgressPauseIsHeldOnlyOnceTheCurrentRoundHasEnded(t *testing.T) {
	t.Parallel()
	for _, round := range []struct {
		name, asking, held string
	}{
		{"boot", "boot_done=false pause=pausing rounds=0 last=none", "boot_done=true pause=paused rounds=1 last=1:boot:no drift"},
		{"owed", "boot_done=true pause=pausing rounds=1 last=1:boot:no drift", "boot_done=true pause=paused rounds=2 last=2:owed:no drift"},
	} {
		t.Run(round.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			service, _ := hookedTaskProgressService(t, database, Deps{})
			publish := newParkOnce(t)
			bounds := taskProgressLimits
			// This row judges the pause barrier, not transaction timeouts. Its parked publish
			// must outlast any test-side scheduling delay and is released before loop cleanup.
			bounds.transaction, bounds.idle = testwait.UntilGiveUp(t), 0
			service.taskProgressTest = &taskProgressTest{
				bounds:    &bounds,
				inPublish: func(_ context.Context, pid uint32) { publish.park(pid) },
			}
			var key string
			if round.name == "boot" {
				key = seedUncountedIssue(t, database, 1, oneOfTwo)
			}
			loop := runTaskProgressLoop(t, service)
			testcleanup.Add(t, publish.free)
			if round.name == "owed" {
				loop.awaitRounds(t, 1, "the empty boot round to end")
				key = seedUncountedIssue(t, database, 1, oneOfTwo)
				loop.wake()
			}
			testwait.Receive(t, "the round's publish to park", publish.parked)

			answered := pauseInTheBackground(t, service)
			asked := testwait.Until(t, "the pause to be asked of the worker", func() (TaskProgressWorkerState, bool) {
				state := readWorker(t, service)
				return state, state.Pause != TaskProgressRunning
			})
			if got := workerShape(asked); got != round.asking {
				t.Fatalf("while the round holds its publish the worker reads %s, want %s", got, round.asking)
			}
			select {
			case answer := <-answered:
				t.Fatalf("the pause answered %s (%v) while the round holds its publish transaction",
					workerShape(answer.state), answer.err)
			default:
			}
			if transactions, locks := workerHolds(t, database); transactions != 1 || locks == 0 {
				t.Fatalf("parked in its publish the worker holds %d transactions and %d advisory locks, want its publish and the issue's owner lock",
					transactions, locks)
			}

			publish.free()
			answer := testwait.Receive(t, "the pause to be held once the round has ended", answered)
			if answer.err != nil {
				t.Fatalf("the pause answered %v", answer.err)
			}
			if got := workerShape(answer.state); got != round.held {
				t.Fatalf("the held pause answered %s, want %s", got, round.held)
			}
			if transactions, locks := workerHolds(t, database); transactions != 0 || locks != 0 {
				t.Fatalf("held by its pause the worker holds %d transactions and %d advisory locks, want none", transactions, locks)
			}
			requireCounted(t, database, key, 1, 2, 1)
		})
	}
}

// A resume ends the pause and returns the loop to its rest, and nothing more: it runs no round,
// at once or later. The pause holds the loop while an issue is left uncounted, whose commit owes
// it; the loop's wakes are the test's own, so no notification of that commit reaches it. After
// the resume no second pause is asked, which would hold back a round the resume started behind it:
// the service's clock (Deps.Clock) moves ten minutes on, past any wait a round could arm on it,
// and the test holds the real clock for a span. Over all of that the loop makes no statement and
// the issue stays uncounted. A second pause then holds at once, as it does at a loop back at its
// rest, and once resumed again, the round a wake runs counts the issue.
//
// Control: with a round started each time a resume ends a held pause, that round counts the issue
// inside the span, and this test fails on its statements and the count.
func TestATaskProgressResumeRunsNoRound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, counter, fake := tracedTaskProgressService(t, database)
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the loop to end its boot round")
	if got, want := workerShape(pauseWorker(t, service)), "boot_done=true pause=paused rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the pause answered %s, want %s", got, want)
	}
	key := seedUncountedIssue(t, database, 1, oneOfTwo)

	before := counter.Count()
	if got, want := workerShape(resumeWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the resume answered %s, want %s", got, want)
	}
	fake.Advance(10 * time.Minute)
	testwait.Span(t, 2*time.Second,
		"the test's state does not reach a round the resume started, which the worker does not "+
			"record, nor does synctest.Wait, the loop talking to Postgres, in its goroutine or one of "+
			"its own; the second pause, the test's later action, would hold back a round queued "+
			"behind it, so the span holds the real clock long past the first statement a round makes "+
			"at once")
	if made := counter.Count() - before; made != 0 {
		t.Errorf("the loop made %d statements after the resume, over ten minutes of its clock and a span of the real one, want none: the resume ran a round",
			made)
	}
	requireUncounted(t, database, key)
	if got, want := workerShape(pauseWorker(t, service)), "boot_done=true pause=paused rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the pause after the resume answered %s, want %s", got, want)
	}

	resumeWorker(t, service)
	loop.wake()
	loop.awaitRounds(t, 2, "the loop to end the round its wake ran")
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=2 last=2:owed:no drift"; got != want {
		t.Fatalf("after the wake the worker reads %s, want %s", got, want)
	}
	requireCounted(t, database, key, 1, 2, 1)
}

// A wake that comes with a pause, before the loop takes either, is not lost. The loop is held in
// its waiting hook after its boot round, before it waits; an issue is owed, the loop's wake
// signalled and a pause asked, and once both signals have left their channels the loop goes on to
// wait, so it takes them together. That pass holds under the pause and runs no round; once resumed,
// the loop runs the round the wake earned and counts the issue. A pause and its resume with no wake
// run no round (TestATaskProgressResumeRunsNoRound).
func TestAWakeThatCameWithAPauseIsRunOnceTheLoopIsResumed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _ := hookedTaskProgressService(t, database, Deps{})
	hold := newParkOnce(t)
	var holding atomic.Bool
	holding.Store(true)
	service.taskProgressTest = &taskProgressTest{waiting: func(time.Time, bool) {
		if holding.CompareAndSwap(true, false) {
			hold.park(0)
		}
	}}
	loop := runTaskProgressLoop(t, service)
	testwait.Receive(t, "the loop to be held before it waits after its boot round", hold.parked)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	loop.wake()
	answered := pauseInTheBackground(t, service)
	worker := service.hooks.taskProgressWorker()
	testwait.Until(t, "the loop's wake and the pause's to leave their channels", func() (string, bool) {
		return fmt.Sprintf("owed %d, asked %d, pause %s", len(loop.owed), len(worker.asked), readWorker(t, service).Pause),
			len(loop.owed) == 0 && len(worker.asked) == 0 && readWorker(t, service).Pause == TaskProgressPausing
	})
	hold.free()
	answer := testwait.Receive(t, "the pause to hold the loop", answered)
	if answer.err != nil {
		t.Fatalf("the pause answered %v", answer.err)
	}
	if got, want := workerShape(answer.state), "boot_done=true pause=paused rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the pause answered %s, want %s", got, want)
	}
	requireUncounted(t, database, key)

	resumeWorker(t, service)
	awaitCounted(t, database, key, 1, 2, 1)
	loop.awaitRounds(t, 2, "the loop to end the round the wake earned")
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=2 last=2:owed:no drift"; got != want {
		t.Fatalf("after the resume the worker reads %s, want %s", got, want)
	}
}

// tracedTaskProgressService is a document service with the test hooks on a pool of database's
// own, every statement of which the counter it answers counts, and on the fake clock it answers
// (Deps.Clock), shut down when the test ends. Only the service is given that pool, so every
// statement counted is the service's.
func tracedTaskProgressService(t *testing.T, database *store.Store) (*Service, *storetest.StatementCounter, *clocktest.Fake) {
	t.Helper()
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, counter, fake
}

// A service built without Deps.TestHooks refuses each of the worker's hooks, ErrTestHooksOff, and
// runs its rounds with no worker to record them.
func TestTheTaskProgressWorkerHooksAreOffWithoutTheTestHooks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	if _, err := service.ReadTaskProgressWorker(); !errors.Is(err, ErrTestHooksOff) {
		t.Errorf("the read answered %v, want ErrTestHooksOff", err)
	}
	if _, err := service.PauseTaskProgressWorker(context.Background()); !errors.Is(err, ErrTestHooksOff) {
		t.Errorf("the pause answered %v, want ErrTestHooksOff", err)
	}
	if _, err := service.ResumeTaskProgressWorker(); !errors.Is(err, ErrTestHooksOff) {
		t.Errorf("the resume answered %v, want ErrTestHooksOff", err)
	}

	boot := seedUncountedIssue(t, database, 1, oneOfTwo)
	loop := runTaskProgressLoop(t, service)
	awaitCounted(t, database, boot, 1, 2, 1)
	// The boot publish found nothing owed left before committing its count, so only the round
	// the test's wake starts can count this issue.
	woken := seedUncountedIssue(t, database, 2, oneOfTwo)
	loop.wake()
	awaitCounted(t, database, woken, 1, 2, 1)
}

// One pause at a time: a second is refused while the first is asked, and a resume is refused with
// no pause standing. A pause whose caller gives up before the worker comes to rest is withdrawn,
// and so is one a resume ends first; neither holds the worker.
func TestATaskProgressPauseIsAskedOnceAndEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// No loop runs, so no pause is held: each stays asked until its caller or a resume ends it.
	service, _ := hookedTaskProgressService(t, database, Deps{})
	if _, err := service.ResumeTaskProgressWorker(); !errors.Is(err, ErrTaskProgressPauseNotArmed) {
		t.Fatalf("a resume with no pause standing answered %v, want ErrTaskProgressPauseNotArmed", err)
	}
	awaitPausing := func() {
		t.Helper()
		testwait.Until(t, "the pause to be asked of the worker", func() (TaskProgressWorkerState, bool) {
			state := readWorker(t, service)
			return state, state.Pause == TaskProgressPausing
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	given := make(chan pauseAnswer, 1)
	go func() {
		state, err := service.PauseTaskProgressWorker(ctx)
		given <- pauseAnswer{state: state, err: err}
	}()
	awaitPausing()
	if _, err := service.PauseTaskProgressWorker(context.Background()); !errors.Is(err, ErrTaskProgressPauseArmed) {
		t.Fatalf("a second pause answered %v, want ErrTaskProgressPauseArmed", err)
	}
	cancel()
	if answer := testwait.Receive(t, "the pause to end with its caller", given); !errors.Is(answer.err, context.Canceled) || answer.state.Pause != TaskProgressRunning {
		t.Fatalf("the pause whose caller gave up answered %s (%v), want the worker running and context.Canceled", workerShape(answer.state), answer.err)
	}

	withdrawn := pauseInTheBackground(t, service)
	awaitPausing()
	if state, err := service.ResumeTaskProgressWorker(); err != nil || state.Pause != TaskProgressRunning {
		t.Fatalf("the resume of an asked pause answered %s (%v), want the worker running", workerShape(state), err)
	}
	if answer := testwait.Receive(t, "the withdrawn pause to answer", withdrawn); !errors.Is(answer.err, ErrTaskProgressPauseNotArmed) {
		t.Fatalf("the pause a resume withdrew answered %s (%v), want ErrTaskProgressPauseNotArmed", workerShape(answer.state), answer.err)
	}
}

// hookedTaskProgressService is a document service with the test hooks and the worker options deps
// names, on a pool of database of its own, each connection of which names itself
// workerApplication, shut down when the test ends.
func hookedTaskProgressService(t *testing.T, database *store.Store, deps Deps) (*Service, *storetest.LockedLog) {
	t.Helper()
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = workerApplication
	})
	logs, logger := testLogger(slog.LevelInfo)
	deps.Store, deps.Events, deps.Settle, deps.Logger, deps.TestHooks = worker, events.NewBroker(), time.Hour, logger, true
	service := New(deps)
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, logs
}

// workerHolds is how many transactions the worker's connections (workerApplication) hold open on
// database now, and how many advisory locks they hold there.
func workerHolds(t *testing.T, database *store.Store) (transactions, advisoryLocks int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pg_stat_activity
		        where datname = current_database() and application_name = $1 and xact_start is not null),
		       (select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
		        where l.database = (select oid from pg_database where datname = current_database())
		          and a.application_name = $1 and l.locktype = 'advisory')
	`, workerApplication).Scan(&transactions, &advisoryLocks); err != nil {
		t.Fatalf("read what the worker holds: %v", err)
	}
	return transactions, advisoryLocks
}

// workerShape is what a row compares of the worker's state: whether its boot round has ended,
// where a pause stands, how many rounds it has ended, and the last of them.
func workerShape(state TaskProgressWorkerState) string {
	last := "none"
	if round := state.LastRound; round != nil {
		drift := "no drift"
		if round.DriftLeft {
			drift = "drift left"
		}
		last = fmt.Sprintf("%d:%s:%s", round.Number, round.Cause, drift)
	}
	return fmt.Sprintf("boot_done=%t pause=%s rounds=%d last=%s", state.BootDone, state.Pause, state.Rounds, last)
}

// readWorker is the worker's state now.
func readWorker(t *testing.T, service *Service) TaskProgressWorkerState {
	t.Helper()
	state, err := service.ReadTaskProgressWorker()
	if err != nil {
		t.Fatalf("read the task progress worker: %v", err)
	}
	return state
}

// pauseAnswer is what a pause of the worker answered.
type pauseAnswer struct {
	state TaskProgressWorkerState
	err   error
}

// pauseInTheBackground asks a pause of the worker on a goroutine of its own, on a context the
// test's cleanup cancels, and answers the channel that carries what it answered.
func pauseInTheBackground(t *testing.T, service *Service) <-chan pauseAnswer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	answered := make(chan pauseAnswer, 1)
	go func() {
		state, err := service.PauseTaskProgressWorker(ctx)
		answered <- pauseAnswer{state: state, err: err}
	}()
	return answered
}

// pauseWorker pauses the worker and answers its state once the pause holds it.
func pauseWorker(t *testing.T, service *Service) TaskProgressWorkerState {
	t.Helper()
	answer := testwait.Receive(t, "the pause to hold the worker", pauseInTheBackground(t, service))
	if answer.err != nil {
		t.Fatalf("the pause answered %v", answer.err)
	}
	return answer.state
}

// resumeWorker resumes the worker and answers its state.
func resumeWorker(t *testing.T, service *Service) TaskProgressWorkerState {
	t.Helper()
	state, err := service.ResumeTaskProgressWorker()
	if err != nil {
		t.Fatalf("the resume answered %v", err)
	}
	return state
}
