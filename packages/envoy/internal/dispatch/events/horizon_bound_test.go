package events

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// horizonBoundApplication names the pool of the Horizon whose mark and observation a test holds
// the event log against.
const horizonBoundApplication = "event-horizon-bound"

// heldEventLog holds the event log as a migration that rewrites it holds it, which every read of
// the log waits behind.
var heldEventLog = storetest.InvocationRows(`lock table public.events in access exclusive mode`)

// boundAnswers is what a mark, an observation and an awaiting reader answered behind the held log,
// and how long the reader took.
type boundAnswers struct {
	mark, observation, awaited error
	awaitedSafe                int64
	awaitedIn                  time.Duration
}

// requireStatementTimeout fails t unless err is the server's statement timeout (57014).
func requireStatementTimeout(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Errorf("%s answered %v, want the server's statement timeout (57014)", what, err)
	}
}

// A mark and an observation sent while the event log is held in access exclusive mode for 6 s, as
// a migration holds it, end on the server at their statement bound: no transaction of the
// Horizon's connections stays open 5 s, the bounds being in force before the server parses the
// read that waits, and each caller reads the server's statement timeout. A reader that awaits the
// horizon meanwhile has its answer within its own timeout, and once the log is let go the next
// mark and observation reach past the newest event, so the failed ones leave the horizon behind
// no longer than the hold.
//
//nolint:paralleltest // the witness's samplers judge gaps of 100 ms between their reads, which the package's tests beside it could stretch.
func TestAMarkAndAnObservationBehindAHeldEventLogEndAtTheirBound(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	before := commitHorizonEvent(ctx, t, database)
	horizon := NewHorizon(storetest.InvocationStore(t, database, horizonBoundApplication).Pool)
	// The witness reads its record of the call's writes, which the horizon, writing no table, leaves empty.
	storetest.RecordInvocationWrites(t, database)
	const readerTimeout = 9 * time.Second
	got, invocation := storetest.WitnessInvocation(t, database, horizonBoundApplication, heldEventLog, func(ctx context.Context) boundAnswers {
		var answers boundAnswers
		var marking sync.WaitGroup
		marking.Go(func() { _, answers.mark = horizon.Mark(ctx) })
		_, answers.observation = horizon.Safe(ctx)
		// The reader starts once the observation has answered: Safe waits out an observation in
		// flight at its call and takes the next, which a reader's started first would leave it.
		reader, cancel := context.WithTimeout(ctx, readerTimeout)
		defer cancel()
		started := time.Now()
		answers.awaitedSafe, answers.awaited = horizon.Await(reader)
		answers.awaitedIn = time.Since(started)
		marking.Wait()
		return answers
	})
	t.Logf("%s", invocation)
	if invocation.Problem != "" || invocation.Samples == 0 || invocation.Longest+invocation.Pause >= 5*time.Second {
		t.Fatalf("a transaction of the horizon's connections was open %v, and %v of a shared pause (%d samples, problem %q); want under 5s",
			invocation.Longest, invocation.Pause, invocation.Samples, invocation.Problem)
	}
	if len(invocation.Waiting) == 0 {
		t.Errorf("no sample saw the horizon's connections wait for the held event log")
	}
	requireStatementTimeout(t, "the mark behind the held log", got.mark)
	requireStatementTimeout(t, "the observation behind the held log", got.observation)
	if got.awaited != nil || got.awaitedSafe < before || got.awaitedIn >= readerTimeout {
		t.Errorf("the reader that awaited the horizon behind the held log answered %d, %v after %v; want at least %d within its %v",
			got.awaitedSafe, got.awaited, got.awaitedIn, before, readerTimeout)
	}

	after := commitHorizonEvent(ctx, t, database)
	mark, err := horizon.Mark(ctx)
	if err != nil || mark.Newest < after {
		t.Fatalf("the mark after the hold = %+v, %v; want one that sees event %d", mark, err, after)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, mark); err != nil || !ok || floor < after {
		t.Errorf("the writer floor of the mark after the hold = %d, %t, %v; want at least %d", floor, ok, err, after)
	}
	reader, cancel := context.WithTimeout(ctx, readerTimeout)
	defer cancel()
	if safe, err := horizon.Await(reader); err != nil || safe < after {
		t.Errorf("the horizon after the hold = %d, %v; want at least %d", safe, err, after)
	}
}
