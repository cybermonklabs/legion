package duty_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdName is the name every hold test takes; each test runs on a database of its own.
const holdName = "dispatch-outbox"

// mustTakeHold takes holdName for holder on db and fails the test when it is refused. The hold is
// released when the test ends.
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

// holdRow reads holdName's row: its holder, token and expiry, on the database's clock.
func holdRow(t *testing.T, db duty.Holds) (holder uuid.UUID, token string, expiresAt time.Time) {
	t.Helper()
	if err := db.QueryRow(context.Background(),
		`select holder, token, expires_at from duty_holds where name = $1`, holdName).Scan(&holder, &token, &expiresAt); err != nil {
		t.Fatalf("read the hold's row: %v", err)
	}
	return holder, token, expiresAt
}

// waitLost waits for the hold to report its loss.
func waitLost(t *testing.T, hold *duty.Hold) {
	t.Helper()
	testwait.Receive(t, "the hold's Lost to close", hold.Lost())
}

// Two processes, each with a pool of its own: the second cannot take a hold the first holds live,
// and the first takes its own hold again. The TTL is testwait.PastTheRun: the first hold must be
// live while the second tries, and under a TTL of seconds a loaded machine that starved its
// renewals would let it lapse, and the second would take it.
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

// stampedHolds satisfies duty.Holds over pool by running each Exec in a transaction of its own
// that reads and records the database's now() before running the statement, so a test can compare
// each statement's exact database transaction start time against a row's lapse.
type stampedHolds struct {
	pool *store.Pool

	mu     sync.Mutex
	stamps []time.Time
}

func (s *stampedHolds) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var now time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	s.mu.Lock()
	s.stamps = append(s.stamps, now)
	s.mu.Unlock()
	return tag, nil
}

func (s *stampedHolds) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.pool.QueryRow(ctx, sql, args...)
}

func (s *stampedHolds) firstStamp(t *testing.T) time.Time {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.stamps) == 0 {
		t.Fatal("stampedHolds recorded no Exec statement")
	}
	return s.stamps[0]
}

// A holder that stops renewing, as a killed process does, lets its hold lapse on the database's
// clock. Four facts are proven on that clock, with no bound on the test's own schedule:
//
//  1. A standby try whose statement runs before the row's lapse is refused: the standby's first
//     transaction opens before the first holder takes the hold, so its transaction start time
//     (now()) is fixed before the row's lapse however long the test pauses before trying.
//  2. The first standby try whose statement runs at or after the lapse takes the hold, and the
//     row then names the standby: each try runs in a transaction whose own now() is recorded
//     beside the statement, so a refusal at or after the lapse or a take before it fails at once.
//  3. Expiry before the lapse agrees with the row's lapse on the database's clock: called inside
//     that same early transaction, Expiry compares the row's expires_at against that same now()
//     and must return lapse - now() to the microsecond.
//  4. The first holder reports its loss before the row lapses: its fake clock starts at a
//     clock_timestamp() read before the take, so its loss deadline (Deadline) is at least Margin
//     before the row's lapse, and moving the fake clock to that deadline closes Lost.
func TestAStandbyTakesALapsedHoldAtItsFirstTryOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	dying := storetest.SecondProcess(t, database)
	ctx := testwait.Context(t)

	// Open the standby's first transaction before the first holder takes the hold so its now() is
	// fixed before the row's lapse regardless of how long later steps take.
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
	// Closing the first process's pool fails every later renewal of first.
	dying.Pool.Close()
	_, _, lapse := holdRow(t, database.Pool)
	if !s0.Before(lapse) {
		t.Fatalf("the standby's early transaction now() %s is not before the row's lapse %s", s0, lapse)
	}

	standby := uuid.New()
	standbyOpts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second}

	// Fact 1: a standby try whose statement runs before the lapse (at s0) is refused.
	if refused, err := duty.TryHold(ctx, early, holdName, standby, standbyOpts); err != nil {
		t.Fatalf("the standby's try before the lapse: %v", err)
	} else if refused != nil {
		t.Cleanup(func() { _ = refused.Release(context.Background()) })
		t.Fatalf("the standby took the hold at database now() %s, before the row's lapse %s", s0, lapse)
	}

	// Fact 3: Expiry before the lapse agrees with the row's lapse on the database's clock.
	remaining, held, err := duty.Expiry(ctx, early, holdName)
	if err != nil {
		t.Fatalf("Expiry before the lapse: %v", err)
	}
	if want := lapse.Sub(s0); !held || remaining != want {
		t.Fatalf("Expiry before the lapse at database now() %s = %s (held %v), want %s (lapse %s - now() %s)",
			s0, remaining, held, want, lapse, s0)
	}
	// Roll back early before any later try: the refused take holds a row lock until its
	// transaction ends.
	if err := early.Rollback(ctx); err != nil {
		t.Fatalf("roll back the standby's early transaction: %v", err)
	}

	// Fact 4: the first holder reports its loss at least Margin before the row lapses.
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

	// Fact 2: the first try at or after the lapse takes the hold, and no try before it does.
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

// The loss deadline is at least Margin before the row expires on the database's clock.
// With a renewal blocked on the row, the test moves the hold's clock to that deadline.
// Lost stays open until the deadline and closes while the row is still live.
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

// Release frees the name at once, so a standby takes it on its next try, and wakes every session
// listening on HoldReleasedChannel with the name. The TTL is testwait.PastTheRun, so the hold is
// live until Release however long a loaded machine starves its renewals, and the second process's
// take at the end takes only a row Release deleted.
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

// Lapse ends the hold as Release does - Lost closes, a standby takes the name at once and is
// notified - but keeps the row's token, so the next holder reads what this one recorded. The TTL
// is testwait.PastTheRun, so the row is live until Lapse ends it, as in
// TestHoldReleaseFreesAtOnceAndNotifiesTheName.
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

// A take that compares the token (HoldOptions.CompareToken) is a compare-and-set: it takes a lapsed
// row only while the row still records the take's token, which the taker read from it. It inserts a
// row that is gone. A lapsed row whose token changed after that read is left as it is, token and
// all, and the take answers nil, nil, whether it is another holder's take or the row's own holder's;
// a take of the same row that carries the token the row records takes it.
func TestAHoldTakeThatComparesTheTokenTakesOnlyARowThatStillRecordsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	ctx := context.Background()
	// The holds renew on a fake clock the test never moves, so no renewal is in flight at the lapse
	// and only the test's own statements change the row.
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

// The test advances the hold's clock to the first renewal after another holder takes the row.
// The renewal affects no row, logs on the holder's logger, and closes Lost before the old deadline.
// Deadline moves back to the loss time, and Release leaves the new holder's row alone.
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
	// The renewal writes its line before it closes Lost, and writes nothing after, so the buffer
	// is read once Lost has closed.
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

// dayLongRows is a hold's pool whose take and renewals give the row a day on the database's clock
// in place of the hold's TTL. A hold that renews only where the test moves its fake clock then keeps
// a live row through any span of the wall clock a loaded machine puts between its statements, and a
// renewal the test brings finds the row live (renewHold renews only a live row), while the hold's
// own deadlines stay on its TTL and its fake clock. All other statements reach the database as sent.
type dayLongRows struct{ duty.Holds }

func (d dayLongRows) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	const day = 24 * time.Hour
	switch sql {
	case duty.TakeHold:
		args = slices.Clone(args)
		args[3] = day.Seconds()
	case duty.RenewHold:
		args = slices.Clone(args)
		args[2] = day.Seconds()
	}
	return d.Holds.Exec(ctx, sql, args...)
}

// unansweredRenewal records when each renewal reaches the wrapper on the hold's clock.
// The second renewal stays unanswered until its context ends. All other statements reach the database.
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

// requireRenewals checks the send time and count of the renewals so far.
func (u *unansweredRenewal) requireRenewals(t *testing.T, want ...time.Time) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if !slices.EqualFunc(u.sent, want, time.Time.Equal) {
		t.Fatalf("renewals sent at %v on the hold's clock, want %v", u.sent, want)
	}
}

// The fake clock brings the first renewal at 5 s, which moves the loss deadline to 18 s.
// The second renewal at 10 s gets no answer and times out at 15 s.
// The third renewal goes out at 15 s and moves the deadline to 28 s without closing Lost.
// Waiting another interval would send it at 20 s, after the hold was lost. The row lasts a day on
// the database's clock (dayLongRows), so the renewals land however much wall time passes between
// them.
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

// lateRenewal is a hold's pool whose first renewal reaches the database only once the test lets it
// go, after the hold has given it up: the renewal loop is answered with its context's end as soon as
// that context ends, and the statement is sent afterwards on a context of its own, as one the hold
// had sent before its cancel and the database ran later. landed carries that send's error. All
// other statements reach the database at once.
type lateRenewal struct {
	duty.Holds
	reached, release chan struct{}
	landed           chan error
	once             sync.Once
}

func (l *lateRenewal) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	held := false
	if sql == duty.RenewHold {
		l.once.Do(func() { held = true })
	}
	if !held {
		return l.Holds.Exec(ctx, sql, args...)
	}
	close(l.reached)
	go func() {
		<-l.release
		_, err := l.Holds.Exec(context.Background(), sql, args...)
		l.landed <- err
	}()
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}

// A renewal the hold gave up on as it lapsed can still reach the database after the lapse: its
// statement left before Lapse stopped the renewals, and the database runs it after Lapse's own. It
// must not renew the lapsed row: the name is free at once, as Lapse says, and a standby takes it
// now, rather than finding it held for another TTL by a holder that has stopped. The fake clock
// brings the first renewal at 5 s, the wrapper holds it, Lapse ends the hold, and the renewal then
// reaches the database.
func TestARenewalThatLandsAfterALapseLeavesTheNameFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	fake := clocktest.New(tickDue)
	db := &lateRenewal{Holds: database.Pool, reached: make(chan struct{}), release: make(chan struct{}), landed: make(chan error, 1)}
	opts := duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Token: "deliver.pending start=7", Clock: fake}
	ctx := context.Background()
	hold := mustTakeHold(t, db, uuid.New(), opts)
	// A row that fails before the release lets the held renewal go at cleanup, so its goroutine ends.
	release := sync.OnceFunc(func() { close(db.release) })
	t.Cleanup(release)

	fake.AwaitArmedAt(t, "the first renewal", tickDue.Add(opts.Renew))
	fake.Set(tickDue.Add(opts.Renew))
	testwait.Receive(t, "the first renewal to reach the wrapper", db.reached)
	if err := hold.Lapse(ctx); err != nil {
		t.Fatalf("lapse: %v", err)
	}
	release()
	if err := testwait.Receive(t, "the renewal the hold gave up to reach the database", db.landed); err != nil {
		t.Fatalf("the late renewal: %v", err)
	}

	if token, remaining, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || remaining > 0 || token != opts.Token {
		t.Fatalf("HoldToken after a renewal landed past the lapse = %q with %s left, error %v; want %q with none left", token, remaining, err, opts.Token)
	}
	standby := opts
	standby.Clock = nil
	mustTakeHold(t, second.Pool, uuid.New(), standby)
}

// lateTokenWrite is a hold's pool whose first token write (SetToken's statement) reaches the
// database only once the test lets it go, after the holder has given it up: SetToken is answered
// with its context's end as soon as that context ends, and the statement is sent afterwards on a
// context of its own, as one the holder had sent before its cancel and the database ran later.
// landed carries that send's error. All other statements reach the database at once.
type lateTokenWrite struct {
	duty.Holds
	reached, release chan struct{}
	landed           chan error
	once             sync.Once
}

func (l *lateTokenWrite) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	held := false
	if sql == duty.SetHoldToken {
		l.once.Do(func() { held = true })
	}
	if !held {
		return l.Holds.Exec(ctx, sql, args...)
	}
	close(l.reached)
	go func() {
		<-l.release
		_, err := l.Holds.Exec(context.Background(), sql, args...)
		l.landed <- err
	}()
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}

// A token write the holder gave up on can still reach the database after later writes of the same
// hold: a try of a delivery intake's record of its deliver subject that ran out of its bound while
// its statement was on its way, and then the record of a take-over's start. The late write must not
// replace the start: the next holder would read no start and create its durable after the stream's
// last message. The test gives up the hold's first write and lets it reach the database last, after
// the rows' later writes. In the second row the later write puts back the very token the hold took
// with, as a take-over does when a binding's every record got no answer and the take-over after it
// computes the same start (d.recorded is not advanced): a late write that compared tokens by value
// would still find a token it expected.
func TestATokenWriteAHoldGaveUpLeavesTheTokenItWroteLater(t *testing.T) {
	t.Parallel()
	const took = "deliver.old start=3"
	for _, row := range []struct {
		name  string
		later []string
	}{
		{"a later start", []string{"deliver.new", "deliver.new start=7"}},
		{"the token the hold took with, written back", []string{took}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			db := &lateTokenWrite{Holds: database.Pool, reached: make(chan struct{}), release: make(chan struct{}), landed: make(chan error, 1)}
			// The hold renews on a fake clock the test never moves, so only the test's statements write.
			opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: took, Clock: clocktest.New(tickDue)}
			ctx := context.Background()
			hold := mustTakeHold(t, db, uuid.New(), opts)

			abandoned, giveUp := context.WithCancel(ctx)
			gaveUp := make(chan error, 1)
			go func() { gaveUp <- hold.SetToken(abandoned, "deliver.new") }()
			testwait.Receive(t, "the hold's first token write to reach the wrapper", db.reached)
			giveUp()
			if err := testwait.Receive(t, "the given-up token write to answer", gaveUp); err == nil {
				t.Fatal("control: the given-up token write answered no error, so it was not given up")
			}
			for _, token := range row.later {
				if err := hold.SetToken(ctx, token); err != nil {
					t.Fatalf("write %q: %v", token, err)
				}
			}
			last := row.later[len(row.later)-1]

			close(db.release)
			if err := testwait.Receive(t, "the given-up token write to reach the database", db.landed); err != nil {
				t.Fatalf("the late token write: %v", err)
			}
			if _, token, _ := holdRow(t, database.Pool); token != last {
				t.Fatalf("token = %q after the given-up write landed last, want %q, which the hold wrote after it", token, last)
			}
		})
	}
}

// A token write tried again after a try that got no answer lands, whether or not that try reached
// the database first: a delivery intake's record of its deliver subject is tried again after a try
// that ran out of its bound, and the try may have landed while its answer was on its way. The test
// gives up the hold's first write, lets it reach the database, and then writes the next token,
// which must land and expect the first write's id beside the last answered one's.
func TestATokenWriteTriedAgainAfterATryThatGotNoAnswerButLandedLands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	db := &lateTokenWrite{Holds: database.Pool, reached: make(chan struct{}), release: make(chan struct{}), landed: make(chan error, 1)}
	// The hold renews on a fake clock the test never moves, so only the test's statements write.
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: "deliver.old start=3", Clock: clocktest.New(tickDue)}
	ctx := context.Background()
	hold := mustTakeHold(t, db, uuid.New(), opts)

	abandoned, giveUp := context.WithCancel(ctx)
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- hold.SetToken(abandoned, "deliver.new") }()
	testwait.Receive(t, "the hold's first token write to reach the wrapper", db.reached)
	giveUp()
	if err := testwait.Receive(t, "the given-up token write to answer", gaveUp); err == nil {
		t.Fatal("control: the given-up token write answered no error, so it was not given up")
	}
	close(db.release)
	if err := testwait.Receive(t, "the given-up token write to reach the database", db.landed); err != nil {
		t.Fatalf("the given-up token write: %v", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != "deliver.new" {
		t.Fatalf("control: token = %q after the given-up write landed, want %q", token, "deliver.new")
	}

	const start = "deliver.new start=7"
	if err := hold.SetToken(ctx, start); err != nil {
		t.Fatalf("the write after a try that got no answer but landed: %v; want it to land", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != start {
		t.Fatalf("token = %q, want %q", token, start)
	}
}

// A token write of a hold whose row has lapsed, and which nobody has taken since, lands: the token
// is what the next holder reads, so a delivery intake's record of a lost durable's start sent as
// its hold runs out must reach the row rather than leave it recording no start. The hold renews on
// a fake clock the test never moves, and the test lapses the row on the database's clock.
func TestATokenWriteToItsOwnLapsedRowLands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 500 * time.Millisecond, Margin: time.Second, Token: "deliver.old", Clock: clocktest.New(tickDue)}
	ctx := context.Background()
	hold := mustTakeHold(t, database.Pool, uuid.New(), opts)
	if _, err := database.Pool.Exec(ctx, `update duty_holds set expires_at = now() - interval '1 second' where name = $1`, holdName); err != nil {
		t.Fatalf("lapse the row: %v", err)
	}
	const start = "deliver.old start=7"
	if err := hold.SetToken(ctx, start); err != nil {
		t.Fatalf("a token write to the hold's own lapsed row: %v; want it to land", err)
	}
	if _, token, _ := holdRow(t, database.Pool); token != start {
		t.Fatalf("token = %q, want %q", token, start)
	}
}

// A hold's mark (Hold.SetMark) reaches its row with the hold's next renewal, and stays there for the
// next holder to read (duty.HoldMark): a lapse keeps it, a take of the lapsed row keeps it, and a
// renewal of a holder that has set no mark leaves it. The first hold renews on a fake clock the test
// moves to its first renewal; the second hold's fake clock is moved to its renewal too.
func TestAHoldsMarkReachesItsRowWithItsRenewalAndOutlivesTheHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	ctx := context.Background()
	mark := func(db duty.Holds) int64 {
		t.Helper()
		value, err := duty.HoldMark(ctx, db, holdName)
		if err != nil {
			t.Fatalf("read the hold's mark: %v", err)
		}
		return value
	}
	if got := mark(database.Pool); got != 0 {
		t.Fatalf("the mark of a name no row holds = %d, want 0", got)
	}
	firstClock := clocktest.New(tickDue)
	opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 5 * time.Second, Margin: 2 * time.Second, Clock: firstClock}
	first := mustTakeHold(t, database.Pool, uuid.New(), opts)
	first.SetMark(42)
	if got := mark(database.Pool); got != 0 {
		t.Fatalf("the mark before the hold renewed = %d, want 0: SetMark writes nothing itself", got)
	}
	firstClock.AwaitArmedAt(t, "the first hold's first renewal", tickDue.Add(opts.Renew))
	firstClock.Set(tickDue.Add(opts.Renew))
	testwait.Until(t, "the first hold's renewal to carry its mark into the row", func() (int64, bool) {
		got := mark(database.Pool)
		return got, got == 42
	})
	if err := first.Lapse(ctx); err != nil {
		t.Fatalf("lapse the first hold: %v", err)
	}
	if got := mark(database.Pool); got != 42 {
		t.Fatalf("the mark after the lapse = %d, want 42", got)
	}

	secondClock := clocktest.New(tickDue)
	next := opts
	next.Clock = secondClock
	mustTakeHold(t, second.Pool, uuid.New(), next)
	if got := mark(database.Pool); got != 42 {
		t.Fatalf("the mark after another holder took the lapsed row = %d, want 42", got)
	}
	var renewedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select expires_at from duty_holds where name = $1`, holdName).Scan(&renewedAt); err != nil {
		t.Fatalf("read the row's expiry: %v", err)
	}
	secondClock.AwaitArmedAt(t, "the second hold's first renewal", tickDue.Add(next.Renew))
	secondClock.Set(tickDue.Add(next.Renew))
	testwait.Until(t, "the second hold's first renewal to land", func() (time.Time, bool) {
		_, _, expiresAt := holdRow(t, database.Pool)
		return expiresAt, expiresAt.After(renewedAt)
	})
	if got := mark(database.Pool); got != 42 {
		t.Fatalf("the mark after a renewal of a holder that set none = %d, want 42", got)
	}
}

// A renewal whose transaction began before the lapse, and whose statement reads the row only after
// the lapse has committed, renews nothing either: the renewal reads the row's expiry against the
// moment it reads the row (clock_timestamp()), not against its transaction's start (now()), which
// comes before the moment the lapse stamped. The test begins the renewal's transaction on a second
// pool, reads the database's clock in it so its start is fixed, lapses the hold, and then sends the
// renewal statement in that transaction. The hold renews on a fake clock the test never moves, so no
// renewal of its own is in flight.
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
	tag, err := renewal.Exec(ctx, duty.RenewHold, holdName, holder, opts.TTL.Seconds(), int64(0))
	if err != nil {
		t.Fatalf("the renewal begun before the lapse: %v", err)
	}
	if err := renewal.Commit(ctx); err != nil {
		t.Fatalf("commit the renewal: %v", err)
	}
	if tag.RowsAffected() != 0 {
		t.Fatalf("the renewal begun before the lapse renewed %d rows, want none", tag.RowsAffected())
	}
	if token, remaining, err := duty.HoldToken(ctx, database.Pool, holdName); err != nil || remaining > 0 || token != opts.Token {
		t.Fatalf("HoldToken after the renewal = %q with %s left, error %v; want %q with none left", token, remaining, err, opts.Token)
	}
	standby := opts
	standby.Clock = nil
	mustTakeHold(t, second.Pool, uuid.New(), standby)
}

// The token the take records reads back, SetToken replaces it, and SetToken on a row another holder
// has taken changes nothing and reports the loss. The TTL is testwait.PastTheRun, so the hold is
// live for the first SetToken however long a loaded machine starves its renewals.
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

// Expiry reads expires_at - now() on the database's clock: held for a live row, held with a
// negative remainder for a lapsed one, and not held with no row.
//
// Both halves used to allow a fixed 100 ms between the statement Expiry runs and the statement
// the test compares it with, and a loaded runner spends more than that between two round trips:
// the run that red INFRA-1039 read -2.176685 s, which is 176 ms of inter-statement time and not a
// clock that disagrees. So each comparison is bracketed by the database's own clock instead, and
// what it allows is the time those statements took, read from that same clock. Load can only
// lengthen it, so a slow runner cannot fail the test, while a reading wrong by more than the time
// those two statements took still falls outside the bracket: the now() plus or minus one second
// mutants of this issue's plan (INFRA-985, task T7) are caught.
//
// The hold runs on a clocktest.Fake that nothing moves, so no renewal runs and expires_at stays
// where the take wrote it between Expiry and the direct read, however far apart load puts them.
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
	// Expiry's own now() was taken somewhere between these two, so its answer is the direct one
	// plus whatever of the window passed first: never less, and never more than the whole window.
	direct := expiresAt.Sub(after)
	elapsed := after.Sub(before)
	if gap := remaining - direct; gap < 0 || gap > elapsed {
		t.Fatalf("Expiry = %s and expires_at - now() = %s, %s apart, while the database's clock moved %s between the two statements: want a gap in [0, %s]",
			remaining, direct, gap, elapsed, elapsed)
	}

	lapsedExpiry(t, database)
}

// databaseNow is the database's own clock now, the one every bound in this test is read on.
func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// lapsedExpiry rewrites holdName's row to a holder that lapsed two seconds ago, as a killed
// holder's row reads, and checks Expiry reports it held with the negative remainder.
func lapsedExpiry(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	// The write's own now() is what its expires_at is two seconds behind, so it is the only clock
	// the remainder below can be measured from.
	var wrote time.Time
	if err := database.Pool.QueryRow(ctx, `update duty_holds set holder = $2, expires_at = now() - interval '2 seconds' where name = $1 returning now()`,
		holdName, uuid.New()).Scan(&wrote); err != nil {
		t.Fatalf("rewrite the row as lapsed: %v", err)
	}
	remaining, held, err := duty.Expiry(ctx, database.Pool, holdName)
	if err != nil || !held {
		t.Fatalf("Expiry of a lapsed row: held %v, error %v; want held", held, err)
	}
	// Expiry ran after the write and before this read, so its answer is -2 s less whatever of the
	// window had passed: exactly -2 s if it ran at the write's instant, and never below -2 s less
	// the whole window.
	elapsed := databaseNow(t, database).Sub(wrote)
	if remaining > -2*time.Second || remaining < -2*time.Second-elapsed {
		t.Fatalf("Expiry of a row lapsed 2 s ago = %s, while the database's clock moved %s between the write and the read after it: want a remainder in [%s, -2s]",
			remaining, elapsed, -2*time.Second-elapsed)
	}
}

// HoldToken reads the token a hold's row records and how long a holder holds it live: no row is ""
// with nothing left, a live hold is its token with the rest of its TTL left, and a lapsed row keeps
// its token with nothing left, so a standby reads what the lapsed holder recorded before TryHold
// records its own, and how long a live one has to run. The live hold's TTL is testwait.PastTheRun,
// so it still reads as live however long a loaded machine starves its renewals.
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

// Options under which no renewal could be confirmed before the loss deadline are refused before
// any statement is sent.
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
