package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// A signal a round already served earns no second round. Each turn holds the loop under a pause
// inside a pass, before the pass reads whether a signal came (holdIfPaused), and while it holds,
// owes an issue and signals the loop's wake. The wake's goroutine records the signal (worked) and
// forwards it to the merged wake, where it waits, since the held loop takes nothing. Once resumed,
// the held pass reads the signal and runs the round, which counts the issue and clears worked; the
// forwarded signal then earns one more pass, with worked clear and nothing due. That pass is the one
// a notification forwarded after the round that served it earns, here certain to come after that
// round: the test drains the loop's recorded waits before the resume, while the held loop records
// none, then waits for the first attempt after the resume, which is that pass's, since the held
// pass's round leaves nothing due, and for the rest after it, which the loop reports only once that
// pass has returned and no wake waits (duty.WokenLoop.Waiting). At that rest the worker must have
// ended one round for each turn. Where the wake's goroutine records the signal only after the held
// pass read worked, the held pass runs no round and the forwarded signal's pass runs it; the count
// at the rest is the same.
//
// Control: with every pass after the boot running a round (the skip rule removed), the forwarded
// signal's pass ends a round more, and the test fails at its first turn, in every run.
func TestASignalARoundAlreadyServedEarnsNoRound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _, _ := tracedTaskProgressService(t, database)
	waits := make(chan loopWait, 1024)
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the loop to end its boot round")
	const turns = 3
	for turn := 1; turn <= turns; turn++ {
		pauseWorker(t, service)
		key := seedUncountedIssue(t, database, turn, oneOfTwo)
		loop.wake()
		testwait.Until(t, "the loop's wake to leave its channel while the pause holds the loop", func() (int, bool) {
			return len(loop.owed), len(loop.owed) == 0
		})
		for len(waits) > 0 {
			<-waits
		}
		resumeWorker(t, service)
		attempt := fmt.Sprintf("the attempt the forwarded signal of turn %d earns", turn)
		for !testwait.Receive(t, attempt, waits).ok {
		}
		rested := awaitRest(t, waits, fmt.Sprintf("the loop to rest after the pass the forwarded signal of turn %d earns", turn))
		if rested.rounds != 1+turn {
			t.Fatalf("at rest after the pass the forwarded signal of turn %d earned, the worker had ended %d rounds, want %d: its boot round and one for each wake", turn, rested.rounds, 1+turn)
		}
		requireCounted(t, database, key, 1, 2, 1)
	}
}

func tracedTaskProgressService(t *testing.T, database *store.Store) (*Service, *storetest.StatementCounter, *clocktest.Fake) {
	t.Helper()
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: traced, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, counter, fake
}

// A service built without Deps.TestHooks refuses each of the worker's hooks, ErrTestHooksOff, and
// runs its rounds with no worker to record them.
func TestTheTaskProgressWorkerHooksAreOffWithoutTheTestHooks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(), Settle: time.Hour, Logger: logger})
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
	woken := seedUncountedIssue(t, database, 2, oneOfTwo)
	loop.wake()
	awaitCounted(t, database, woken, 1, 2, 1)
}

func hookedTaskProgressService(t *testing.T, database *store.Store, deps Deps) (*Service, *storetest.LockedLog) {
	t.Helper()
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = workerApplication
	})
	logs, logger := testLogger(slog.LevelInfo)
	deps.Store, deps.Dedicated, deps.Events, deps.Settle, deps.Logger, deps.TestHooks = worker, storetest.Dedicated(t, worker.Pool), events.NewBroker(), time.Hour, logger, true
	service := New(deps)
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, logs
}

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

func readWorker(t *testing.T, service *Service) TaskProgressWorkerState {
	t.Helper()
	state, err := service.ReadTaskProgressWorker()
	if err != nil {
		t.Fatalf("read the task progress worker: %v", err)
	}
	return state
}

type pauseAnswer struct {
	state TaskProgressWorkerState
	err   error
}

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

func pauseWorker(t *testing.T, service *Service) TaskProgressWorkerState {
	t.Helper()
	answer := testwait.Receive(t, "the pause to hold the worker", pauseInTheBackground(t, service))
	if answer.err != nil {
		t.Fatalf("the pause answered %v", answer.err)
	}
	return answer.state
}

func resumeWorker(t *testing.T, service *Service) TaskProgressWorkerState {
	t.Helper()
	state, err := service.ResumeTaskProgressWorker()
	if err != nil {
		t.Fatalf("the resume answered %v", err)
	}
	return state
}
