package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pause asked while either the boot round or a later maintenance round holds its publish
// transaction and the issue's owner lock is asked and not held. Once that round ends and comes
// to rest, the pause answers; by then the worker holds no transaction and no advisory lock.
func TestATaskProgressPauseIsHeldOnlyOnceTheCurrentRoundHasEnded(t *testing.T) {
	t.Parallel()
	for _, round := range []struct {
		name, asking, held string
		completed          int64
	}{
		{"boot", "boot_done=false pause=pausing rounds=0 last=none", "boot_done=true pause=paused rounds=1 last=1:boot:no drift", 1},
		{"maintenance", "boot_done=true pause=pausing rounds=1 last=1:boot:no drift", "boot_done=true pause=paused rounds=2 last=2:maintenance:no drift", 2},
	} {
		t.Run(round.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			service := hookedTaskProgressService(t, database, Deps{})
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
			loop := runTaskProgressLoop(t, service, taskProgressRoundRetryFirst)
			testcleanup.Add(t, publish.free)
			if round.name == "maintenance" {
				loop.awaitRests(t, 1, "the empty boot round to end")
				key = seedUncountedIssue(t, database, 1, oneOfTwo)
				loop.tickOnce(t)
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
			if rests := loop.rests.Load(); rests != round.completed {
				t.Fatalf("the loop came to rest %d times, want %d", rests, round.completed)
			}
		})
	}
}

// A resume ends the pause and returns the worker to its wait, and nothing more: it runs no round
// and signals no wake. An issue left uncounted while the worker was held stays uncounted through
// the resume, as a second pause shows, held at once because the worker is back at its wait; the
// round the next maintenance tick starts is the one that counts it.
func TestATaskProgressResumeRunsNoRoundAndSendsNoWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := hookedTaskProgressService(t, database, Deps{})
	loop := runTaskProgressLoop(t, service, taskProgressRoundRetryFirst)
	loop.awaitRests(t, 1, "the loop to rest after its boot round")
	if got, want := workerShape(pauseWorker(t, service)), "boot_done=true pause=paused rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the pause answered %s, want %s", got, want)
	}
	key := seedUncountedIssue(t, database, 1, oneOfTwo)

	if got, want := workerShape(resumeWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the resume answered %s, want %s", got, want)
	}
	if got, want := workerShape(pauseWorker(t, service)), "boot_done=true pause=paused rounds=1 last=1:boot:no drift"; got != want {
		t.Fatalf("the pause after the resume answered %s, want %s: the resume ran a round", got, want)
	}
	requireUncounted(t, database, key)
	if rests := loop.rests.Load(); rests != 1 {
		t.Fatalf("the loop came to rest %d times through the resume, want once, after its boot round", rests)
	}

	resumeWorker(t, service)
	loop.tickOnce(t)
	loop.awaitRests(t, 2, "the loop to rest after the round its tick ran")
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=2 last=2:maintenance:no drift"; got != want {
		t.Fatalf("after the tick the worker reads %s, want %s", got, want)
	}
	requireCounted(t, database, key, 1, 2, 1)
}

// Under Deps.TaskProgressWakesOff the loop takes no wake: a signal that waits on its wake as it
// comes to rest stays there, and the next round is the one its maintenance tick starts. The worker
// says so, and names the maintenance period Deps.TaskProgressMaintenance gave it, the period
// RunTaskProgressReconciliation ticks at.
func TestTheTaskProgressLoopTakesNoWakeWithItsWakesOff(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := hookedTaskProgressService(t, database, Deps{TaskProgressMaintenance: 3 * time.Second, TaskProgressWakesOff: true})
	ctx, cancel := context.WithCancel(context.Background())
	loop := &taskProgressLoop{wake: make(chan struct{}, 1), tick: make(chan time.Time), cancel: cancel, done: make(chan struct{})}
	loop.wake <- struct{}{}
	go func() {
		defer close(loop.done)
		service.runTaskProgressReconciliation(ctx, loop.wake, loop.tick, taskProgressPace{
			firstRetry: taskProgressRoundRetryFirst,
			resting:    func() { loop.rests.Add(1) },
		})
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-loop.done
	})
	loop.awaitRests(t, 1, "the loop to rest after its boot round")
	key := seedUncountedIssue(t, database, 1, oneOfTwo)

	loop.tickOnce(t)
	loop.awaitRests(t, 2, "the loop to rest after the round its tick ran")
	state := readWorker(t, service)
	if got, want := workerShape(state), "boot_done=true pause=running rounds=2 last=2:maintenance:no drift"; got != want {
		t.Fatalf("after the tick the worker reads %s, want %s", got, want)
	}
	if state.Wakes || state.Maintenance != "3s" {
		t.Fatalf("the worker reads wakes %t and maintenance %s, want no wakes and 3s", state.Wakes, state.Maintenance)
	}
	if waiting := len(loop.wake); waiting != 1 {
		t.Fatalf("the wake holds %d signals after two rounds, want the 1 it held at the start: the loop took a wake", waiting)
	}
	requireCounted(t, database, key, 1, 2, 1)
}

// A service built without Deps.TestHooks refuses each of the worker's hooks, ErrTestHooksOff, and
// holds none of their options: whatever Deps.TaskProgressMaintenance and Deps.TaskProgressWakesOff
// name, its loop ticks every taskProgressMaintenance and takes its wake.
func TestTheTaskProgressWorkerHooksAreOffWithoutTheTestHooks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{
		Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger,
		TaskProgressMaintenance: time.Millisecond, TaskProgressWakesOff: true,
	})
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
	if got := service.hooks.taskProgressWorker().interval(); got != taskProgressMaintenance {
		t.Errorf("the loop ticks every %v, want taskProgressMaintenance's %v", got, taskProgressMaintenance)
	}

	loop := runTaskProgressLoop(t, service, taskProgressRoundRetryFirst)
	loop.awaitRests(t, 1, "the loop to rest after its boot round")
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	loop.wakeUp(t)
	loop.awaitRests(t, 2, "the loop to rest after the round its wake ran")
	requireCounted(t, database, key, 1, 2, 1)
}

// One pause at a time: a second is refused while the first is asked, and a resume is refused with
// no pause standing. A pause whose caller gives up before the worker comes to rest is withdrawn,
// and so is one a resume ends first; neither holds the worker.
func TestATaskProgressPauseIsAskedOnceAndEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// No loop runs, so no pause is held: each stays asked until its caller or a resume ends it.
	service := hookedTaskProgressService(t, database, Deps{})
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
func hookedTaskProgressService(t *testing.T, database *store.Store, deps Deps) *Service {
	t.Helper()
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = workerApplication
	})
	_, logger := testLogger(slog.LevelInfo)
	deps.Store, deps.Events, deps.Settle, deps.Logger, deps.TestHooks = worker, events.NewBroker(), time.Hour, logger, true
	service := New(deps)
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service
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
