package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDefaultRegistryWindowKeepsARegistrationLiveForFiveMinutes(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Truncate(time.Millisecond))
	registry := givenUpRegistry(t, setupNATS(t), WithSessionTTL(time.Hour), withSessionFakeClock(fake))
	const id = "ses_default_window"
	if err := registry.Put(id, SessionEntry{Port: 1, MachineID: "box"}); err != nil {
		t.Fatalf("register session: %v", err)
	}

	fake.Advance(5*time.Minute - time.Millisecond)
	if _, got := registry.Lookup(id); got != Live {
		t.Fatalf("just before the default window: got %s, want %s", got, Live)
	}
	fake.Advance(time.Millisecond)
	if _, got := registry.Lookup(id); got != Live {
		t.Fatalf("at the default window: got %s, want %s", got, Live)
	}
	fake.Advance(time.Millisecond)
	if _, got := registry.Lookup(id); got != Unresponsive {
		t.Fatalf("past the default window: got %s, want %s", got, Unresponsive)
	}
}

// The listener that ships passes a request wait of 0, which leaves the store its default. An open on
// a machine that holds an answer back for longer than that sends its request again.
func TestASessionRegistryGivenNoRequestWaitHasTenSeconds(t *testing.T) {
	t.Parallel()
	registry, err := OpenSessionRegistry(t.Context(), setupNATS(t).Conn, WithSessionReplicas(1), WithSessionRequestWait(0))
	if err != nil {
		t.Fatalf("open the session registry with no request wait of its own: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if got := registry.watch().RequestWait(); got != 10*time.Second {
		t.Fatalf("a registry given no request wait of its own waits %s, want 10s", got)
	}
}

// The listener gives neither store a clock.
func TestAStoreGivenNoClockReadsTheMachines(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	known, err := OpenKnownSessions(t.Context(), client.Conn, append(givenUpKnownOptions(t), WithKnownSessionReplicas(1))...)
	if err != nil {
		t.Fatalf("open known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)

	for store, now := range map[string]func() time.Time{"registry": registry.now, "known-session store": known.now} {
		before := time.Now()
		read := now()
		if after := time.Now(); read.Before(before) || read.After(after) {
			t.Errorf("the %s's clock read %v between %v and %v on the machine's", store, read, before, after)
		}
	}
}

// A listener gives its known store no clock. In a testing/synctest bubble the store's default clock is
// the bubble's, so the attempt's limit shows to the nanosecond on a machine of any speed.
func TestAKnownStoreGivenNoClockEndsAnUnansweredAttemptAtThirtySeconds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(testnats.NewPipeServer(func(string) (string, bool) { return "", false })), nats.NoReconnect())
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer conn.Close()
		opening := unansweredOpening{asked: make(chan time.Time, 1), answer: make(chan struct{})}
		defer close(opening.answer)
		type end struct {
			at  time.Time
			err error
		}
		ended := make(chan end, 1)
		opts := knownSessionsDefaults()
		opts.log = slog.New(slog.DiscardHandler)
		opts.openings = func(js nats.JetStreamContext) nats.JetStreamContext {
			opening.JetStreamContext = js
			return opening
		}
		opts.repairs = func(err error) { ended <- end{time.Now(), err} }
		known := newKnownSessions(conn, opts)
		defer known.StopWatch()

		known.armRepair(time.Second)
		asked := testwait.Receive(t, "the store's own attempt to look its bucket up", opening.asked)
		got := testwait.Receive(t, "the attempt whose lookup nothing answers to end", ended)
		if limit := got.at.Sub(asked); limit != 30*time.Second || !errors.Is(got.err, context.DeadlineExceeded) {
			t.Fatalf("the attempt ended after %s with %v, want 30s and context.DeadlineExceeded: until it ends, a move to a new connection waits for its lock", limit, got.err)
		}
	})
}

type unansweredOpening struct {
	nats.JetStreamContext
	asked  chan time.Time
	answer chan struct{}
}

func (o unansweredOpening) KeyValue(string) (nats.KeyValue, error) {
	o.asked <- time.Now()
	<-o.answer
	return nil, nats.ErrConnectionClosed
}

func TestAKnownStoreGivenNoClockSweepsItsCopyEachHour(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		known := newKnownSessions(nil, knownSessionsDefaults())
		defer known.StopWatch()
		for id, lapsesAfter := range map[string]time.Duration{"ses_first_hour": time.Minute, "ses_second_hour": time.Hour + time.Minute} {
			value, err := json.Marshal(KnownSession{SessionID: id, LastSeen: time.Now().Add(lapsesAfter - KnownSessionRetention).UnixMilli()})
			if err != nil {
				t.Fatal(err)
			}
			if err := known.records.Delivered(kvwatch.Entry{Key: id, Value: value, Revision: 1, Op: kvwatch.OpPut}); err != nil {
				t.Fatalf("give the copy the record of %s: %v", id, err)
			}
		}
		go known.sweepUntilStopped()
		began := time.Now()
		for _, row := range []struct {
			at   time.Duration
			held int
		}{{time.Hour - time.Nanosecond, 2}, {time.Hour, 1}, {2*time.Hour - time.Nanosecond, 1}, {2 * time.Hour, 0}} {
			testwait.Idle(t, time.Until(began.Add(row.at)), "the store's sweep, which its own hourly tick starts")
			known.mu.RLock()
			held := known.records.Len()
			known.mu.RUnlock()
			if held != row.held {
				t.Fatalf("%s after the start the copy holds %d records, want %d: a record past the retention goes at the next hour's sweep", row.at, held, row.held)
			}
		}
	})
}

func TestStartGuardKeepsAbsoluteGiveUp(t *testing.T) {
	t.Parallel()
	t.Run("delayed arm", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			giveUp := time.Now().Add(45 * time.Second)
			clock := givenUpStartClock(startGuardTestDeadline{
				TB: t, deadline: testwait.DeadlineGivingUpAt(giveUp), bounded: true,
			})
			sampled := time.Until(giveUp)
			<-time.After(16 * time.Second)

			cause := errors.New("the start guard reached give-up")
			ctx, cancel := clock.WithTimeoutCause(context.Background(), sampled, cause)
			defer cancel()
			if deadline, bounded := ctx.Deadline(); !bounded || !deadline.Equal(giveUp) {
				t.Errorf("delayed arm deadline = %v, bounded = %t, want %v", deadline, bounded, giveUp)
			}

			<-time.After(time.Until(giveUp) - time.Nanosecond)
			if err := ctx.Err(); err != nil {
				t.Fatalf("just before give-up: %v", err)
			}
			<-time.After(time.Nanosecond)
			synctest.Wait()
			if err := ctx.Err(); err != context.DeadlineExceeded {
				t.Errorf("at give-up: Err = %v, want %v", err, context.DeadlineExceeded)
			}
			if got := context.Cause(ctx); got != cause {
				t.Errorf("at give-up: cause = %v, want %v", got, cause)
			}
		})
	})

	t.Run("earlier parent", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			giveUp := time.Now().Add(45 * time.Second)
			clock := givenUpStartClock(startGuardTestDeadline{
				TB: t, deadline: testwait.DeadlineGivingUpAt(giveUp), bounded: true,
			})
			parentEnd := time.Now().Add(20 * time.Second)
			parentCause := errors.New("the parent's deadline passed")
			parent, cancelParent := context.WithDeadlineCause(context.Background(), parentEnd, parentCause)
			defer cancelParent()
			ctx, cancel := clock.WithTimeoutCause(parent, time.Hour, errors.New("the start guard reached give-up"))
			defer cancel()
			if deadline, bounded := ctx.Deadline(); !bounded || !deadline.Equal(parentEnd) {
				t.Errorf("earlier parent deadline = %v, bounded = %t, want %v", deadline, bounded, parentEnd)
			}

			<-time.After(time.Until(parentEnd))
			synctest.Wait()
			if err := ctx.Err(); err != context.DeadlineExceeded {
				t.Errorf("at the parent's deadline: Err = %v, want %v", err, context.DeadlineExceeded)
			}
			if got := context.Cause(ctx); got != parentCause {
				t.Errorf("at the parent's deadline: cause = %v, want %v", got, parentCause)
			}
		})
	})

	t.Run("caller cancellation", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			giveUp := time.Now().Add(45 * time.Second)
			clock := givenUpStartClock(startGuardTestDeadline{
				TB: t, deadline: testwait.DeadlineGivingUpAt(giveUp), bounded: true,
			})
			parent, cancelParent := context.WithCancelCause(context.Background())
			defer cancelParent(nil)
			ctx, cancel := clock.WithTimeoutCause(parent, time.Hour, errors.New("the start guard reached give-up"))
			defer cancel()

			callerCause := errors.New("the caller stopped the start")
			cancelParent(callerCause)
			if err := ctx.Err(); err != context.Canceled {
				t.Errorf("after caller cancellation: Err = %v, want %v", err, context.Canceled)
			}
			if got := context.Cause(ctx); got != callerCause {
				t.Errorf("after caller cancellation: cause = %v, want %v", got, callerCause)
			}
		})
	})

	t.Run("unbounded cancellation only", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			clock := givenUpStartClock(startGuardTestDeadline{TB: t})
			ctx, cancel := clock.WithTimeoutCause(context.Background(), time.Second, errors.New("the start guard reached give-up"))
			defer cancel()
			if deadline, bounded := ctx.Deadline(); bounded {
				t.Errorf("unbounded deadline = %v, want no deadline", deadline)
			}

			<-time.After(time.Second)
			synctest.Wait()
			if err := ctx.Err(); err != nil {
				t.Errorf("an unbounded guard expired before cancellation: %v", err)
			}
			cancel()
			if err := ctx.Err(); err != context.Canceled {
				t.Errorf("after cancellation: Err = %v, want %v", err, context.Canceled)
			}
			if got := context.Cause(ctx); got != context.Canceled {
				t.Errorf("after cancellation: cause = %v, want %v", got, context.Canceled)
			}
		})
	})
}

type startGuardTestDeadline struct {
	testing.TB
	deadline time.Time
	bounded  bool
}

func (t startGuardTestDeadline) Deadline() (time.Time, bool) { return t.deadline, t.bounded }
