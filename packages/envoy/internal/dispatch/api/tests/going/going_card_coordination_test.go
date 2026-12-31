//go:build testhooks

package going_test

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type shortCardLeaseStatementKey struct{}
type shortCardLeaseRequestKey struct{}

type shortCardLeaseTrace struct {
	beforeAcquire func(context.Context)
	beforeTake    func(context.Context, *pgx.Conn)
	afterTake     func(pgx.TraceQueryEndData)
	afterEnd      func(pgx.TraceQueryEndData)
}

func (trace *shortCardLeaseTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if trace.beforeAcquire != nil {
		trace.beforeAcquire(ctx)
	}
	return ctx
}

func (trace *shortCardLeaseTrace) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func (trace *shortCardLeaseTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, "insert into duty_holds "):
		if trace.beforeTake != nil {
			trace.beforeTake(ctx, conn)
		}
		return context.WithValue(ctx, shortCardLeaseStatementKey{}, "take")
	case strings.Contains(data.SQL, "delete from duty_holds where name = $1 and holder = $2"):
		return context.WithValue(ctx, shortCardLeaseStatementKey{}, "end")
	default:
		return ctx
	}
}

func (trace *shortCardLeaseTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	switch ctx.Value(shortCardLeaseStatementKey{}) {
	case "take":
		if trace.afterTake != nil {
			trace.afterTake(data)
		}
	case "end":
		if trace.afterEnd != nil {
			trace.afterEnd(data)
		}
	}
}

func traceShortCardLease(t *testing.T, rig testserver.GoingRig, trace *shortCardLeaseTrace) {
	t.Helper()
	rig.Server.Deps.Store = &store.Store{Pool: storetest.Traced(t, rig.Database.Pool, trace, nil)}
}

func requireShortCardLeaseFree(t *testing.T, rig testserver.GoingRig) {
	t.Helper()
	name := "short-card:alice"
	if _, held, err := duty.Expiry(t.Context(), rig.Database.Pool, name); err != nil || held {
		t.Fatalf("released short-card lease: held=%v, error=%v; want no row", held, err)
	}
	next, err := duty.TryHold(t.Context(), rig.Database.Pool, name, uuid.New(),
		duty.HoldOptions{TTL: 15 * time.Second, Renew: 2 * time.Second, Margin: 3 * time.Second})
	if err != nil || next == nil {
		t.Fatalf("another holder taking the released slot: hold=%v, error=%v", next, err)
	}
	apiMoveGoing.ReleaseShortCardForTest(next)
	testwait.Receive(t, "the released hold to stop its renewal", next.Lost())
}

func TestShortCardLeaseUsesNoRequestValues(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	request := rig.Record(t, "Can this card acquire its server-owned slot?")
	type lease struct{ acquiring, taking context.Context }
	seen := make(chan lease, 1)
	var latest atomic.Pointer[context.Context]
	traceShortCardLease(t, rig, &shortCardLeaseTrace{
		beforeAcquire: func(ctx context.Context) { latest.Store(&ctx) },
		beforeTake:    func(ctx context.Context, _ *pgx.Conn) { seen <- lease{acquiring: *latest.Load(), taking: ctx} },
	})
	requestValue := context.WithValue(t.Context(), shortCardLeaseRequestKey{}, "request-owned")
	requestValue = poolguard.WithTransactionTracking(requestValue)
	refused := errors.New("the request's business transaction must still be fenced")
	requestValue = store.WithFenceStep(requestValue, func(context.Context, pgx.Tx) error { return refused })
	deadline := time.Now().Add(time.Minute)
	bounded, endBound := context.WithDeadline(core.DetachedFrom(requestValue), deadline)
	defer endBound()
	card, cancel := context.WithCancelCause(bounded)
	defer cancel(nil)
	hold := api.ServerHoldShortCardForTest(rig.Server, card, cancel, request)
	if hold == nil {
		t.Fatalf("live card acquired no lease: %v", context.Cause(card))
	}
	defer func() {
		if hold != nil {
			apiMoveGoing.ReleaseShortCardForTest(hold)
		}
	}()
	taken := testwait.Receive(t, "the real lease acquisition", seen)
	for part, ctx := range map[string]context.Context{"acquisition": taken.acquiring, "take": taken.taking} {
		if got := ctx.Value(shortCardLeaseRequestKey{}); got != nil {
			t.Errorf("the lease's %s inherited the request value %v", part, got)
		}
		if poolguard.Tracked(ctx) || store.FenceStepOf(ctx) != nil {
			t.Errorf("the lease's %s inherited a request transaction or fence slot", part)
		}
	}
	if got, bounded := taken.acquiring.Deadline(); !bounded || !got.Equal(deadline) {
		t.Errorf("lease acquisition deadline = %s (bounded %v), want %s", got, bounded, deadline)
	}
	var holder string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select holder::text from duty_holds where name = 'short-card:alice'`).Scan(&holder); err != nil || holder != request.ID {
		t.Fatalf("stored lease holder = %q, error=%v; want %s", holder, err, request.ID)
	}
	if _, err := api.ServerRecordGoingRequestForTest(rig.Server, card, apitest.GoingAsker, "TEST", "This business write must not lose its fence"); !errors.Is(err, refused) {
		t.Fatalf("business write after lease acquisition = %v, want the request's fence refusal", err)
	}
	if card.Err() != nil {
		t.Fatalf("successful acquisition cancelled the card: %v", context.Cause(card))
	}
	lost := hold.Lost()
	apiMoveGoing.ReleaseShortCardForTest(hold)
	hold = nil
	testwait.Receive(t, "the card's released hold", lost)
	requireShortCardLeaseFree(t, rig)
}

func TestShortCardLeaseRejectsAnAlreadyCancelledCard(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		name := "cancelled"
		if expired {
			name = "past deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newGoingRig(t)
			request := rig.Record(t, "Must this cancelled card leave its slot free?")
			seen := make(chan context.Context, 1)
			traceShortCardLease(t, rig, &shortCardLeaseTrace{beforeTake: func(ctx context.Context, _ *pgx.Conn) { seen <- ctx }})
			cause := errors.New("the card already ended")
			parent := t.Context()
			if expired {
				var end context.CancelFunc
				parent, end = context.WithDeadlineCause(parent, time.Now().Add(-time.Second), cause)
				defer end()
			}
			card, cancel := context.WithCancelCause(parent)
			defer cancel(nil)
			if !expired {
				cancel(cause)
			}
			if hold := api.ServerHoldShortCardForTest(rig.Server, card, cancel, request); hold != nil {
				apiMoveGoing.ReleaseShortCardForTest(hold)
				t.Fatal("an already-cancelled card acquired a lease")
			}
			if !errors.Is(context.Cause(card), cause) {
				t.Fatalf("card cause = %v, want %v", context.Cause(card), cause)
			}
			select {
			case <-seen:
				t.Error("an already-cancelled card attempted lease acquisition")
			default:
			}
			requireShortCardLeaseFree(t, rig)
		})
	}
}

func TestShortCardLeaseCancellationInterruptsAcquisition(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		name := "cancelled"
		if expired {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newGoingRig(t)
			request := rig.Record(t, "Does cancellation interrupt a database wait?")
			type attempt struct {
				ctx context.Context
				pid uint32
			}
			seen := make(chan attempt, 1)
			traceShortCardLease(t, rig, &shortCardLeaseTrace{beforeTake: func(ctx context.Context, conn *pgx.Conn) {
				seen <- attempt{ctx: ctx, pid: conn.PgConn().PID()}
			}})
			cause := errors.New("the card stopped while its lease was queued")
			parent := t.Context()
			fake := clocktest.New(time.Now())
			if expired {
				var end context.CancelFunc
				parent, end = fake.WithTimeoutCause(parent, time.Minute, cause)
				defer end()
			}
			card, cancel := context.WithCancelCause(parent)
			defer cancel(nil)
			lock, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the lease blocker: %v", err)
			}
			defer func() {
				if err := lock.Rollback(t.Context()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
					t.Errorf("roll back the lease blocker: %v", err)
				}
			}()
			if _, err := lock.Exec(t.Context(), `lock table duty_holds in share mode`); err != nil {
				t.Fatalf("block lease acquisition: %v", err)
			}
			done := make(chan *duty.Hold, 1)
			go func() {
				hold := api.ServerHoldShortCardForTest(rig.Server, card, cancel, request)
				if hold != nil {
					apiMoveGoing.ReleaseShortCardForTest(hold)
				}
				done <- hold
			}()
			acquiring := testwait.Receive(t, "the lease acquisition backend", seen)
			if hold, early := storetest.WaitForQueuedBehind(t, lock, acquiring.pid, done); early {
				t.Fatalf("acquisition answered before waiting on the database: %v", hold)
			}
			if expired {
				fake.Advance(time.Minute)
			} else {
				cancel(cause)
			}
			if hold := testwait.Receive(t, "the cancelled acquisition to return before the blocker releases", done); hold != nil {
				t.Fatal("a cancelled acquisition returned a hold")
			}
			testwait.Receive(t, "cancellation to reach the lease context", acquiring.ctx.Done())
			if !errors.Is(context.Cause(acquiring.ctx), cause) || !errors.Is(context.Cause(card), cause) {
				t.Errorf("acquisition cause = %v, card cause = %v; want %v", context.Cause(acquiring.ctx), context.Cause(card), cause)
			}
			if expired && !errors.Is(card.Err(), context.DeadlineExceeded) {
				t.Errorf("card error = %v, want deadline exceeded", card.Err())
			}
			testwait.Eventually(t, "the cancelled lease backend to leave its database lock wait", func() bool {
				queued, err := storetest.QueuedBehind(t.Context(), lock, acquiring.pid)
				if err != nil {
					t.Fatalf("read the cancelled backend's lock wait: %v", err)
				}
				return !queued
			})
			if err := lock.Rollback(t.Context()); err != nil {
				t.Fatalf("release the acquisition blocker: %v", err)
			}
			requireShortCardLeaseFree(t, rig)
		})
	}
}

func TestShortCardLeaseReleasesAnAcquisitionThatRacesCancellation(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	request := rig.Record(t, "Will a cancelled successful acquisition release its slot?")
	card, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	cause := errors.New("the card ended after PostgreSQL acquired the lease")
	taken, ended := make(chan pgx.TraceQueryEndData, 1), make(chan pgx.TraceQueryEndData, 1)
	traceShortCardLease(t, rig, &shortCardLeaseTrace{
		afterTake: func(data pgx.TraceQueryEndData) {
			taken <- data
			cancel(cause)
		},
		afterEnd: func(data pgx.TraceQueryEndData) { ended <- data },
	})
	hold := api.ServerHoldShortCardForTest(rig.Server, card, cancel, request)
	if hold != nil {
		defer apiMoveGoing.ReleaseShortCardForTest(hold)
		t.Fatal("a successful acquisition returned its hold after the card was cancelled")
	}
	if result := testwait.Receive(t, "the successful database acquisition", taken); result.Err != nil || result.CommandTag.RowsAffected() != 1 {
		t.Fatalf("acquisition = %+v, want one committed lease row", result)
	}
	select {
	case result := <-ended:
		if result.Err != nil || result.CommandTag.RowsAffected() != 1 {
			t.Fatalf("release = %+v, want the acquired row deleted", result)
		}
	default:
		t.Fatal("cleanup to stop renewal and release the acquired row did not run before the cancelled acquisition returned")
	}
	if !errors.Is(context.Cause(card), cause) {
		t.Fatalf("card cause = %v, want %v", context.Cause(card), cause)
	}
	requireShortCardLeaseFree(t, rig)
}

func TestShortCardLeaseHonoursTheStoredStopReason(t *testing.T) {
	t.Parallel()
	for _, code := range []string{going.AnswerStopped, going.AnswerSuperseded} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			rig := newGoingRig(t)
			request := rig.Record(t, "Must a stopped card stay out of the model slot?")
			if code == going.AnswerStopped {
				if _, err := apiMoveGoing.EndGoingRunForTest(t.Context(), rig.Database.Pool, request.ID, going.Fault(code)); err != nil {
					t.Fatalf("stop the card before acquisition: %v", err)
				}
			} else {
				newer := rig.Record(t, "This newer card supersedes the queued card")
				rig.Stage(t, newer.ID, request.CreatedAt.Add(time.Second), newer.EndsAt)
			}
			card, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if hold := api.ServerHoldShortCardForTest(rig.Server, card, cancel, request); hold != nil {
				apiMoveGoing.ReleaseShortCardForTest(hold)
				t.Fatal("a stopped card acquired a lease")
			}
			var stop going.Stop
			if !errors.As(context.Cause(card), &stop) || stop.Code != code {
				t.Fatalf("card stop = %v, want %s", context.Cause(card), code)
			}
			requireShortCardLeaseFree(t, rig)
		})
	}
}
