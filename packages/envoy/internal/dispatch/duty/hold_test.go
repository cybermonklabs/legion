package duty_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const holdName = "dispatch-outbox"

func mustTakeHold(t *testing.T, db duty.Holds, holder uuid.UUID, opts duty.HoldOptions) *duty.Hold {
	t.Helper()
	hold, err := duty.TryHold(context.Background(), db, holdName, holder, opts)
	if err != nil {
		t.Fatalf("take the hold: %v", err)
	}
	if hold == nil {
		t.Fatal("the hold was refused")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	return hold
}

func holdRow(t *testing.T, db duty.Holds) (holder uuid.UUID, token string, expiresAt time.Time) {
	t.Helper()
	if err := db.QueryRow(context.Background(),
		`select holder, token, expires_at from duty_holds where name = $1`, holdName).Scan(&holder, &token, &expiresAt); err != nil {
		t.Fatalf("read the hold's row: %v", err)
	}
	return holder, token, expiresAt
}

func waitLost(t *testing.T, hold *duty.Hold) {
	t.Helper()
	testwait.Receive(t, "the hold's Lost to close", hold.Lost())
}

func TestHoldRefusesASecondHolderWhileTheFirstHoldsItLive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second}
	first := uuid.New()
	mustTakeHold(t, database.Pool, first, opts)

	refused, err := duty.TryHold(context.Background(), second.Pool, holdName, uuid.New(), opts)
	if err != nil {
		t.Fatalf("try the live hold from the second process: %v", err)
	}
	if refused != nil {
		t.Fatal("the second process took a hold the first holds live")
	}
	if holder, _, _ := holdRow(t, database.Pool); holder != first {
		t.Fatalf("the row names %s, want the first holder %s", holder, first)
	}

	mustTakeHold(t, second.Pool, first, opts)
}

func TestATakeNamesTheHolderWhoseLapsedRowItReplaced(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		end      func(*duty.Hold, context.Context) error
		own      bool
		replaces bool
	}{
		{name: "another holder's lapsed row", end: (*duty.Hold).Lapse, replaces: true},
		{name: "no row, after a release", end: (*duty.Hold).Release},
		{name: "its own lapsed row", end: (*duty.Hold).Lapse, own: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second}
			earlier := uuid.New()
			if err := row.end(mustTakeHold(t, database.Pool, earlier, opts), context.Background()); err != nil {
				t.Fatalf("end the earlier hold: %v", err)
			}
			holder, want := uuid.New(), duty.ReplacedHold{}
			if row.own {
				holder = earlier
			}
			if row.replaces {
				want.Holder = earlier
				_, _, want.ExpiresAt = holdRow(t, database.Pool)
			}
			if got := mustTakeHold(t, database.Pool, holder, opts).Replaced(); got.Holder != want.Holder || !got.ExpiresAt.Equal(want.ExpiresAt) {
				t.Fatalf("Replaced() = %+v, want %+v", got, want)
			}
		})
	}
}

type stampedHolds struct {
	pool *store.Pool

	mu     sync.Mutex
	stamps []time.Time
}

func (s *stampedHolds) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return s.pool.Exec(ctx, sql, args...)
}

func (s *stampedHolds) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return stampedRow{ctx: ctx, holds: s, sql: sql, args: args}
}

type stampedRow struct {
	ctx   context.Context
	holds *stampedHolds
	sql   string
	args  []any
}

func (r stampedRow) Scan(dest ...any) error {
	tx, err := r.holds.pool.Begin(r.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var now time.Time
	if err := tx.QueryRow(r.ctx, `select now()`).Scan(&now); err != nil {
		return err
	}
	scanned := tx.QueryRow(r.ctx, r.sql, r.args...).Scan(dest...)
	if scanned != nil && !errors.Is(scanned, pgx.ErrNoRows) {
		return scanned
	}
	if err := tx.Commit(r.ctx); err != nil {
		return err
	}
	r.holds.mu.Lock()
	r.holds.stamps = append(r.holds.stamps, now)
	r.holds.mu.Unlock()
	return scanned
}

func (s *stampedHolds) firstStamp(t *testing.T) time.Time {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.stamps) == 0 {
		t.Fatal("stampedHolds recorded no QueryRow statement")
	}
	return s.stamps[0]
}

func TestAStandbyTakesALapsedHoldAtItsFirstTryOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	dying := storetest.SecondProcess(t, database)
	ctx := testwait.Context(t)

	early, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the standby's early transaction: %v", err)
	}
	t.Cleanup(func() { _ = early.Rollback(context.Background()) })
	var s0 time.Time
	if err := early.QueryRow(ctx, `select now()`).Scan(&s0); err != nil {
		t.Fatalf("read the standby transaction's now(): %v", err)
	}

	var c0 time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&c0); err != nil {
		t.Fatalf("read the database's clock_timestamp() before the take: %v", err)
	}
	fake := clocktest.New(c0)
	firstOpts := duty.HoldOptions{
		TTL:    500 * time.Millisecond,
		Renew:  100 * time.Millisecond,
		Margin: 200 * time.Millisecond,
		Clock:  fake,
	}
	first := mustTakeHold(t, dying.Pool, uuid.New(), firstOpts)
	dying.Pool.Close()
	_, _, lapse := holdRow(t, database.Pool)
	if !s0.Before(lapse) {
		t.Fatalf("the standby's early transaction now() %s is not before the row's lapse %s", s0, lapse)
	}

	standby := uuid.New()
	standbyOpts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second}

	if refused, err := duty.TryHold(ctx, early, holdName, standby, standbyOpts); err != nil {
		t.Fatalf("the standby's try before the lapse: %v", err)
	} else if refused != nil {
		t.Cleanup(func() { _ = refused.Release(context.Background()) })
		t.Fatalf("the standby took the hold at database now() %s, before the row's lapse %s", s0, lapse)
	}

	remaining, held, err := duty.Expiry(ctx, early, holdName)
	if err != nil {
		t.Fatalf("Expiry before the lapse: %v", err)
	}
	if want := lapse.Sub(s0); !held || remaining != want {
		t.Fatalf("Expiry before the lapse at database now() %s = %s (held %v), want %s (lapse %s - now() %s)",
			s0, remaining, held, want, lapse, s0)
	}
	if err := early.Rollback(ctx); err != nil {
		t.Fatalf("roll back the standby's early transaction: %v", err)
	}

	latestLoss := lapse.Add(-firstOpts.Margin)
	deadline := first.Deadline()
	if deadline.After(latestLoss) {
		t.Fatalf("first holder's loss deadline %s is after lapse %s - Margin %s (%s)",
			deadline, lapse, firstOpts.Margin, latestLoss)
	}
	fake.Set(deadline)
	waitLost(t, first)
	if after := first.Deadline(); after.After(latestLoss) {
		t.Fatalf("first holder's loss deadline after Lost closed = %s, want at or before lapse %s - Margin %s (%s)",
			after, lapse, firstOpts.Margin, latestLoss)
	}

	taken := testwait.Until(t, "the standby to take the hold", func() (*duty.Hold, bool) {
		try := &stampedHolds{pool: database.Pool}
		hold, err := duty.TryHold(ctx, try, holdName, standby, standbyOpts)
		if err != nil {
			t.Fatalf("the standby's try: %v", err)
		}
		at := try.firstStamp(t)
		if hold == nil {
			if !at.Before(lapse) {
				t.Fatalf("the standby's try at database now() %s was refused at or after the row's lapse %s", at, lapse)
			}
			return nil, false
		}
		if at.Before(lapse) {
			t.Cleanup(func() { _ = hold.Release(context.Background()) })
			t.Fatalf("the standby took the hold at database now() %s, before the row's lapse %s", at, lapse)
		}
		return hold, true
	})
	t.Cleanup(func() { _ = taken.Release(context.Background()) })

	if holder, _, _ := holdRow(t, database.Pool); holder != standby {
		t.Fatalf("the row names %s, want the standby %s", holder, standby)
	}
}

func TestHoldReportsLossBeforeTheDatabaseExpiryWhenRenewalsFail(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	ctx := testwait.Context(t)
	holder := uuid.New()
	var sent time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&sent); err != nil {
		t.Fatalf("read the database's clock before taking the hold: %v", err)
	}
	fake := clocktest.New(sent)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Clock: fake}
	hold := mustTakeHold(t, database.Pool, holder, opts)
	deadline := hold.Deadline()
	if want := sent.Add(opts.TTL - opts.Margin); !deadline.Equal(want) {
		t.Errorf("Deadline() after the take = %s, want send time + TTL - Margin = %s", deadline, want)
	}
	_, _, expiresAt := holdRow(t, database.Pool)
	if latest := expiresAt.Add(-opts.Margin); deadline.After(latest) {
		t.Errorf("Deadline() after the take = %s, want at or before database expiry - Margin = %s", deadline, latest)
	}
	armed := fake.AwaitArmed(t, "the first renewal and the loss deadline", 2)
	if !armed[0].Equal(sent.Add(opts.Renew)) || !armed[len(armed)-1].Equal(deadline) {
		t.Fatalf("timers armed at %v, want first renewal at %s and latest timer at loss deadline %s",
			armed, sent.Add(opts.Renew), deadline)
	}

	locker, err := second.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the locking transaction: %v", err)
	}
	defer func() { _ = locker.Rollback(context.Background()) }()
	if _, err := locker.Exec(ctx, `select 1 from duty_holds where name = $1 for update`, holdName); err != nil {
		t.Fatalf("lock the hold's row: %v", err)
	}
	fake.Advance(opts.Renew)
	storetest.WaitForStatementBehind(t, database, locker, duty.RenewHold)
	select {
	case <-hold.Lost():
		t.Fatal("Lost closed before the loss deadline while the renewal was blocked")
	default:
	}
	if got := hold.Deadline(); !got.Equal(deadline) {
		t.Fatalf("Deadline() while the renewal waits = %s, want unchanged at %s", got, deadline)
	}

	fake.Set(deadline)
	waitLost(t, hold)
	var (
		lapsed bool
		named  uuid.UUID
	)
	if err := locker.QueryRow(ctx, `
		select clock_timestamp() >= expires_at, holder
		from duty_holds where name = $1`, holdName).Scan(&lapsed, &named); err != nil {
		t.Fatalf("read the row once Lost closed: %v", err)
	}
	if lapsed {
		t.Fatal("the row had lapsed on the database's clock when Lost closed")
	}
	if named != holder {
		t.Fatalf("the row names %s, want the holder %s: the loss must come from the deadline, not a take-over", named, holder)
	}
	if got := hold.Deadline(); got.After(fake.Now()) {
		t.Errorf("Lost is closed but the deadline %s is after the hold's clock at %s", got, fake.Now())
	}
}

func TestHoldReleaseFreesAtOnceAndNotifiesTheName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second}
	ctx := context.Background()

	listener, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the listening connection: %v", err)
	}
	defer func() { _ = listener.Close(context.Background()) }()
	if _, err := listener.Exec(ctx, `listen `+duty.HoldReleasedChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}

	hold := mustTakeHold(t, database.Pool, uuid.New(), opts)
	if err := hold.Release(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	select {
	case <-hold.Lost():
	default:
		t.Error("Lost is open after Release")
	}
	if _, held, err := duty.Expiry(ctx, database.Pool, holdName); err != nil || held {
		t.Fatalf("Expiry after Release: held %v, error %v; want no row", held, err)
	}

	notice, err := listener.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for the release notification: %v", err)
	}
	if notice.Channel != duty.HoldReleasedChannel || notice.Payload != holdName {
		t.Fatalf("notification on %q with %q, want %q with %q", notice.Channel, notice.Payload, duty.HoldReleasedChannel, holdName)
	}

	mustTakeHold(t, second.Pool, uuid.New(), opts)
}

func TestHoldLapseFreesAtOnceAndKeepsTheToken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: "deliver.pending"}
	ctx := context.Background()

	listener, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the listening connection: %v", err)
	}
	defer func() { _ = listener.Close(context.Background()) }()
	if _, err := listener.Exec(ctx, `listen `+duty.HoldReleasedChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}

	hold := mustTakeHold(t, database.Pool, uuid.New(), opts)
	if err := hold.Lapse(ctx); err != nil {
		t.Fatalf("lapse: %v", err)
	}
	select {
	case <-hold.Lost():
	default:
		t.Error("Lost is open after Lapse")
	}
	if token, remaining, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || remaining > 0 || token != "deliver.pending" {
		t.Fatalf("HoldToken after Lapse = %q with %s left, error %v; want %q with none left", token, remaining, err, "deliver.pending")
	}

	notice, err := listener.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for the lapse notification: %v", err)
	}
	if notice.Channel != duty.HoldReleasedChannel || notice.Payload != holdName {
		t.Fatalf("notification on %q with %q, want %q with %q", notice.Channel, notice.Payload, duty.HoldReleasedChannel, holdName)
	}

	mustTakeHold(t, second.Pool, uuid.New(), opts)
}

func TestTheEndOfAPersonsHoldNamesNoPerson(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	listener := storetest.LoginWithNoRights(t, database)
	if _, err := listener.Exec(ctx, `listen `+duty.HoldReleasedChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	take := func(ctx context.Context, db duty.Holds) (*duty.Hold, error) {
		return duty.TryHold(ctx, db, "short-card:thistledown", uuid.New(),
			duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second})
	}
	ended := func(end func(*duty.Hold, context.Context) error) func() error {
		return func() error {
			hold, err := take(ctx, database.Pool)
			if err != nil || hold == nil {
				return fmt.Errorf("take the hold: %v, %w", hold, err)
			}
			return end(hold, ctx)
		}
	}
	unanswered := func() error {
		stopped, stop := context.WithCancel(ctx)
		defer stop()
		if hold, err := take(stopped, stoppedTake{Holds: database.Pool, stop: stop}); err == nil {
			return fmt.Errorf("control: the take without an answer returned %v and no error", hold)
		}
		return nil
	}
	for _, end := range []struct {
		how string
		end func() error
	}{{"release", ended((*duty.Hold).Release)}, {"lapse", ended((*duty.Hold).Lapse)}, {"unanswered take", unanswered}} {
		if err := end.end(); err != nil {
			t.Fatalf("%s: %v", end.how, err)
		}
		notice, err := listener.WaitForNotification(ctx)
		if err != nil || notice.Payload != "short-card" {
			t.Errorf("the %s of a person's hold sends %+v (%v), want its fixed part, short-card", end.how, notice, err)
		}
	}
}

func TestAHoldTakeThatComparesTheTokenTakesOnlyARowThatStillRecordsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	ctx := context.Background()
	read := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, CompareToken: true, Clock: clocktest.New(tickDue)}

	holder := uuid.New()
	first := mustTakeHold(t, database.Pool, holder, read)
	if err := first.SetToken(ctx, "deliver.pending start=7"); err != nil {
		t.Fatalf("record the start: %v", err)
	}
	if err := first.Lapse(ctx); err != nil {
		t.Fatalf("lapse: %v", err)
	}
	for _, taker := range []struct {
		name   string
		holder uuid.UUID
	}{{"another holder", uuid.New()}, {"the row's own holder", holder}} {
		if hold, err := duty.TryHold(ctx, second.Pool, holdName, taker.holder, read); err != nil || hold != nil {
			if hold != nil {
				_ = hold.Release(ctx)
			}
			t.Fatalf("%s's take carrying the token %q, which the row no longer records: took the hold %t, error %v; want no hold and no error",
				taker.name, read.Token, hold != nil, err)
		}
		if _, token, _ := holdRow(t, database.Pool); token != "deliver.pending start=7" {
			t.Fatalf("token = %q after %s's take that carried another, want the row's %q", token, taker.name, "deliver.pending start=7")
		}
	}

	current := read
	current.Token = "deliver.pending start=7"
	mustTakeHold(t, second.Pool, uuid.New(), current)
}

func TestHoldZeroRowRenewalClosesLost(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	var logs logtest.Buffer
	fake := clocktest.New(tickDue)
	opts := duty.HoldOptions{TTL: 10 * time.Second, Renew: 200 * time.Millisecond, Margin: time.Second,
		Clock: fake, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	ctx := context.Background()
	hold := mustTakeHold(t, database.Pool, uuid.New(), opts)
	deadline := hold.Deadline()
	fake.AwaitArmed(t, "the first renewal and the loss deadline", 2)

	other := uuid.New()
	if _, err := second.Pool.Exec(ctx, `update duty_holds set holder = $2, expires_at = now() + interval '10 seconds' where name = $1`,
		holdName, other); err != nil {
		t.Fatalf("take the row over for another holder: %v", err)
	}
	fake.Advance(opts.Renew)
	waitLost(t, hold)
	if !fake.Now().Before(deadline) {
		t.Fatal("Lost closed at the deadline rather than on the zero-row renewal")
	}
	if got := hold.Deadline(); !got.Equal(fake.Now()) {
		t.Errorf("Deadline() after the zero-row renewal = %s, want the loss time %s", got, fake.Now())
	}
	if line := `msg="hold lost: its row has lapsed, names another holder or is gone" hold=` + holdName; !strings.Contains(logs.String(), line) {
		t.Fatalf("the holder's logger holds %q, want the renewal's line %q", logs.String(), line)
	}

	if err := hold.Release(ctx); err != nil {
		t.Fatalf("release after the loss: %v", err)
	}
	if holder, _, _ := holdRow(t, database.Pool); holder != other {
		t.Fatalf("the row names %s after the lost holder's Release, want the new holder %s", holder, other)
	}
}

type dayLongRows struct{ duty.Holds }

const dayLongRow = 24 * time.Hour

func (d dayLongRows) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == duty.RenewHold {
		args = slices.Clone(args)
		args[2] = dayLongRow.Seconds()
	}
	return d.Holds.Exec(ctx, sql, args...)
}

func (d dayLongRows) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == duty.TakeHold {
		args = slices.Clone(args)
		args[3] = dayLongRow.Seconds()
	}
	return d.Holds.QueryRow(ctx, sql, args...)
}

type unansweredRenewal struct {
	duty.Holds
	clock      *clocktest.Fake
	unanswered chan struct{}

	mu   sync.Mutex
	sent []time.Time
}

func (u *unansweredRenewal) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == duty.RenewHold {
		u.mu.Lock()
		u.sent = append(u.sent, u.clock.Now())
		second := len(u.sent) == 2
		u.mu.Unlock()
		if second {
			close(u.unanswered)
			<-ctx.Done()
			return pgconn.CommandTag{}, ctx.Err()
		}
	}
	return u.Holds.Exec(ctx, sql, args...)
}

func (u *unansweredRenewal) requireRenewals(t *testing.T, want ...time.Time) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if !slices.EqualFunc(u.sent, want, time.Time.Equal) {
		t.Fatalf("renewals sent at %v on the hold's clock, want %v", u.sent, want)
	}
}

func TestAHoldRenewsAgainAtOnceAfterARenewalDrawsNoAnswer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fake := clocktest.New(tickDue)
	db := &unansweredRenewal{Holds: dayLongRows{database.Pool}, clock: fake, unanswered: make(chan struct{})}
	opts := duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Clock: fake}
	hold := mustTakeHold(t, db, uuid.New(), opts)

	first := tickDue.Add(opts.Renew)
	second := first.Add(opts.Renew)
	third := second.Add(opts.Renew)
	awaitDeadline := func(what string, want time.Time) {
		t.Helper()
		fake.AwaitArmedAt(t, what, want)
		if got := hold.Deadline(); !got.Equal(want) {
			t.Fatalf("Deadline() = %s, want %s", got, want)
		}
	}

	fake.AwaitArmedAt(t, "the first renewal", first)
	fake.Set(first)
	awaitDeadline("the first renewal's loss deadline at 18 s", first.Add(opts.TTL-opts.Margin))

	fake.AwaitArmedAt(t, "the second renewal", second)
	fake.Set(second)
	testwait.Receive(t, "the second renewal to reach the wrapper and draw no answer", db.unanswered)
	fake.AwaitArmedAt(t, "the unanswered renewal's bound at 15 s", third)
	fake.Set(third)

	awaitDeadline("the third renewal's loss deadline at 28 s", third.Add(opts.TTL-opts.Margin))
	db.requireRenewals(t, first, second, third)
	select {
	case <-hold.Lost():
		t.Fatal("the hold reported itself lost despite the renewal at 15 s")
	default:
	}
}

// pooledRenewal stands in for a lease pool with no free connection. The first renewal draws no
// answer. The second waits for a connection until the test frees one, and then goes to the
// database only while its context is still live, as pgxpool hands a waiting caller a connection.
type pooledRenewal struct {
	duty.Holds
	clock   *clocktest.Fake
	waiting chan struct{}
	free    chan struct{}
	done    chan error

	mu      sync.Mutex
	started []time.Time
}

func (p *pooledRenewal) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql != duty.RenewHold {
		return p.Holds.Exec(ctx, sql, args...)
	}
	p.mu.Lock()
	p.started = append(p.started, p.clock.Now())
	n := len(p.started)
	p.mu.Unlock()
	switch n {
	case 1:
		<-ctx.Done()
		return pgconn.CommandTag{}, ctx.Err()
	case 2:
		tag, err := p.afterAConnectionFrees(ctx, sql, args)
		p.done <- err
		return tag, err
	}
	return p.Holds.Exec(ctx, sql, args...)
}

func (p *pooledRenewal) afterAConnectionFrees(ctx context.Context, sql string, args []any) (pgconn.CommandTag, error) {
	close(p.waiting)
	select {
	case <-ctx.Done():
	case <-p.free:
	}
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return p.Holds.Exec(ctx, sql, args...)
}

// A process whose lease pool has fewer connections than callers makes this late renewal: the
// renewal after one that drew no answer starts at once, before the loss deadline, and waits for a
// connection past it. Sent then, it would extend the row of a hold that has already reported itself
// lost, and every process, the holder too, would stand by that row until its new expiry.
func TestARenewalStillWaitingForAConnectionAtTheLossDeadlineNeverExtendsTheRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fake := clocktest.New(tickDue)
	db := &pooledRenewal{Holds: dayLongRows{database.Pool}, clock: fake,
		waiting: make(chan struct{}), free: make(chan struct{}), done: make(chan error, 1)}
	opts := duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Clock: fake}
	hold := mustTakeHold(t, db, uuid.New(), opts)
	_, _, taken := holdRow(t, database.Pool)

	first := tickDue.Add(opts.Renew)
	second := first.Add(opts.Renew)
	deadline := tickDue.Add(opts.TTL - opts.Margin)
	fake.AwaitArmedAt(t, "the first renewal at 5 s", first)
	fake.Set(first)
	fake.AwaitArmedAt(t, "the unanswered first renewal's bound at 10 s", second)
	fake.Set(second)
	testwait.Receive(t, "the second renewal to start and wait for a connection", db.waiting)

	fake.Set(deadline.Add(time.Second))
	waitLost(t, hold)
	close(db.free)
	err := testwait.Receive(t, "the second renewal to end", db.done)

	db.mu.Lock()
	started := slices.Clone(db.started)
	db.mu.Unlock()
	if want := []time.Time{first, second}; !slices.EqualFunc(started, want, time.Time.Equal) {
		t.Fatalf("control: renewals started at %v on the hold's clock, want %v, the second before the loss deadline %s",
			started, want, deadline)
	}
	if _, _, expires := holdRow(t, database.Pool); !expires.Equal(taken) {
		t.Fatalf("the renewal that started at 10 s and got a connection at 14 s, after the loss deadline at 13 s, "+
			"moved the row's expiry from %s to %s (it returned %v); want it ended at the deadline, unsent",
			taken.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the second renewal returned %v, want context.DeadlineExceeded at the loss deadline", err)
	}
}

type lateStatement struct {
	duty.Holds
	sql     string
	reached chan struct{}
	release chan struct{}
	landed  chan error
	once    sync.Once
	letGo   func()
}

func newLateStatement(t *testing.T, holds duty.Holds, sql string) *lateStatement {
	t.Helper()
	l := &lateStatement{Holds: holds, sql: sql, reached: make(chan struct{}), release: make(chan struct{}), landed: make(chan error, 1)}
	l.letGo = sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(l.letGo)
	return l
}

func (l *lateStatement) giveUp(ctx context.Context, sql string, args []any) error {
	held := false
	if sql == l.sql {
		l.once.Do(func() { held = true })
	}
	if !held {
		return nil
	}
	close(l.reached)
	go func() {
		<-l.release
		_, err := l.Holds.Exec(context.Background(), sql, args...)
		l.landed <- err
	}()
	<-ctx.Done()
	return ctx.Err()
}

func (l *lateStatement) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := l.giveUp(ctx, sql, args); err != nil {
		return pgconn.CommandTag{}, err
	}
	return l.Holds.Exec(ctx, sql, args...)
}

func (l *lateStatement) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := l.giveUp(ctx, sql, args); err != nil {
		return failedRow{err}
	}
	return l.Holds.QueryRow(ctx, sql, args...)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

func TestARenewalThatLandsAfterALapseLeavesTheNameFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	fake := clocktest.New(tickDue)
	db := newLateStatement(t, database.Pool, duty.RenewHold)
	opts := duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Token: "deliver.pending start=7", Clock: fake}
	ctx := context.Background()
	hold := mustTakeHold(t, db, uuid.New(), opts)

	fake.AwaitArmedAt(t, "the first renewal", tickDue.Add(opts.Renew))
	fake.Set(tickDue.Add(opts.Renew))
	testwait.Receive(t, "the first renewal to reach the wrapper", db.reached)
	if err := hold.Lapse(ctx); err != nil {
		t.Fatalf("lapse: %v", err)
	}
	db.letGo()
	if err := testwait.Receive(t, "the renewal the hold gave up to reach the database", db.landed); err != nil {
		t.Fatalf("the late renewal: %v", err)
	}

	requireNameFree(t, database.Pool, second.Pool, opts, "a renewal landed past the lapse")
}

func TestARenewalWhoseTransactionBeganBeforeALapseLeavesTheNameFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: "deliver.pending start=7", Clock: clocktest.New(tickDue)}
	ctx := context.Background()
	holder := uuid.New()
	hold := mustTakeHold(t, database.Pool, holder, opts)

	renewal, err := second.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the renewal's transaction: %v", err)
	}
	t.Cleanup(func() { _ = renewal.Rollback(context.Background()) })
	var began time.Time
	if err := renewal.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("fix the renewal's transaction start: %v", err)
	}
	if err := hold.Lapse(ctx); err != nil {
		t.Fatalf("lapse: %v", err)
	}
	_, _, lapsedAt := holdRow(t, database.Pool)
	if !lapsedAt.After(began) {
		t.Fatalf("control: the lapse stamped %s, not after the renewal's transaction began at %s", lapsedAt, began)
	}
	tag, err := renewal.Exec(ctx, duty.RenewHold, holdName, holder, opts.TTL.Seconds())
	if err != nil {
		t.Fatalf("the renewal begun before the lapse: %v", err)
	}
	if err := renewal.Commit(ctx); err != nil {
		t.Fatalf("commit the renewal: %v", err)
	}
	if tag.RowsAffected() != 0 {
		t.Fatalf("the renewal begun before the lapse renewed %d rows, want none", tag.RowsAffected())
	}
	requireNameFree(t, database.Pool, second.Pool, opts, "the renewal begun before the lapse")
}

func TestHoldTokenReadsBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: "deliver.first"}
	ctx := context.Background()
	hold := mustTakeHold(t, database.Pool, uuid.New(), opts)

	if _, token, _ := holdRow(t, database.Pool); token != "deliver.first" {
		t.Fatalf("token = %q, want the take's %q", token, "deliver.first")
	}
	if err := hold.SetToken(ctx, "deliver.second"); err != nil {
		t.Fatalf("set the token: %v", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.second" {
		t.Fatalf("token = %q, want %q", token, "deliver.second")
	}

	if _, err := database.Pool.Exec(ctx, `update duty_holds set holder = $2 where name = $1`, holdName, uuid.New()); err != nil {
		t.Fatalf("take the row over for another holder: %v", err)
	}
	if err := hold.SetToken(ctx, "deliver.third"); !errors.Is(err, duty.ErrHoldLost) {
		t.Fatalf("SetToken on another holder's row = %v, want ErrHoldLost", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.second" {
		t.Fatalf("token = %q after a refused SetToken, want %q", token, "deliver.second")
	}
	select {
	case <-hold.Lost():
	default:
		t.Error("Lost is open after SetToken found another holder's row")
	}
}

func TestHoldExpiryMatchesTheDatabaseClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	opts := duty.HoldOptions{TTL: 3 * time.Second, Renew: 500 * time.Millisecond, Margin: time.Second, Clock: clocktest.New(tickDue)}

	if _, held, err := duty.Expiry(ctx, database.Pool, holdName); err != nil || held {
		t.Fatalf("Expiry with no row: held %v, error %v; want not held", held, err)
	}

	mustTakeHold(t, database.Pool, uuid.New(), opts)
	before := databaseNow(t, database)
	remaining, held, err := duty.Expiry(ctx, database.Pool, holdName)
	if err != nil || !held {
		t.Fatalf("Expiry of a live hold: held %v, error %v", held, err)
	}
	var expiresAt, after time.Time
	if err := database.Pool.QueryRow(ctx, `select expires_at, now() from duty_holds where name = $1`, holdName).Scan(&expiresAt, &after); err != nil {
		t.Fatalf("read the expiry directly: %v", err)
	}
	direct := expiresAt.Sub(after)
	elapsed := after.Sub(before)
	if gap := remaining - direct; gap < 0 || gap > elapsed {
		t.Fatalf("Expiry = %s and expires_at - now() = %s, %s apart, while the database's clock moved %s between the two statements: want a gap in [0, %s]",
			remaining, direct, gap, elapsed, elapsed)
	}

	lapsedExpiry(t, database)
}

func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

func lapsedExpiry(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var wrote time.Time
	if err := database.Pool.QueryRow(ctx, `update duty_holds set holder = $2, expires_at = now() - interval '2 seconds' where name = $1 returning now()`,
		holdName, uuid.New()).Scan(&wrote); err != nil {
		t.Fatalf("rewrite the row as lapsed: %v", err)
	}
	remaining, held, err := duty.Expiry(ctx, database.Pool, holdName)
	if err != nil || !held {
		t.Fatalf("Expiry of a lapsed row: held %v, error %v; want held", held, err)
	}
	elapsed := databaseNow(t, database).Sub(wrote)
	if remaining > -2*time.Second || remaining < -2*time.Second-elapsed {
		t.Fatalf("Expiry of a row lapsed 2 s ago = %s, while the database's clock moved %s between the write and the read after it: want a remainder in [%s, -2s]",
			remaining, elapsed, -2*time.Second-elapsed)
	}
}

func TestHoldTokenReadsTheRowsTokenAndHowLongItHasLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if token, remaining, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || remaining != 0 || token != "" {
		t.Fatalf("HoldToken with no row = %q with %s left, error %v; want \"\" with none left", token, remaining, err)
	}

	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: "deliver.live"}
	mustTakeHold(t, database.Pool, uuid.New(), opts)
	if token, remaining, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || remaining <= 0 || remaining > opts.TTL || token != "deliver.live" {
		t.Fatalf("HoldToken of a live hold = %q with %s left, error %v; want %q with up to %s left", token, remaining, err, "deliver.live", opts.TTL)
	}

	if _, err := database.Pool.Exec(ctx, `update duty_holds set holder = $2, expires_at = now() - interval '1 second' where name = $1`,
		holdName, uuid.New()); err != nil {
		t.Fatalf("rewrite the row as lapsed: %v", err)
	}
	if token, remaining, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || remaining > -time.Second || token != "deliver.live" {
		t.Fatalf("HoldToken of a row lapsed a second ago = %q with %s left, error %v; want %q with -1s or less", token, remaining, err, "deliver.live")
	}
}

func TestHoldRefusesOptionsNoRenewalCouldBeConfirmedUnder(t *testing.T) {
	t.Parallel()
	for _, opts := range []duty.HoldOptions{
		{TTL: 6 * time.Second, Renew: 4 * time.Second, Margin: 2 * time.Second},
		{TTL: 2 * time.Second, Renew: time.Second, Margin: 2 * time.Second},
		{TTL: 6 * time.Second, Renew: 0, Margin: 2 * time.Second},
		{TTL: 6 * time.Second, Renew: time.Second, Margin: -time.Second},
	} {
		if hold, err := duty.TryHold(context.Background(), nil, holdName, uuid.New(), opts); err == nil || hold != nil {
			t.Errorf("TryHold with %+v = hold %v, error %v; want a refusal", opts, hold, err)
		}
	}
}

func requireNameFree(t *testing.T, pool, other duty.Holds, opts duty.HoldOptions, what string) {
	t.Helper()
	if token, remaining, err := duty.HoldToken(context.Background(), pool, holdName); err != nil || remaining > 0 || token != opts.Token {
		t.Fatalf("HoldToken after %s = %q with %s left, error %v; want %q with none left", what, token, remaining, err, opts.Token)
	}
	standby := opts
	standby.Clock = nil
	mustTakeHold(t, other, uuid.New(), standby)
}
