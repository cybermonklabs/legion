package duty

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
)

// HoldReleasedChannel is the channel Release notifies, with the hold's name as the payload, in the
// statement that deletes the hold: a standby that listens here takes a released name at once
// rather than waiting for a lapse that will never come.
const HoldReleasedChannel = "dispatch_duty_holds"

// Holds is the slice of a connection pool a hold's non-take statements need, named here so this
// package depends on no store: *pgxpool.Pool and *store.Pool both satisfy it. A hold's statements
// each run in one transaction of their own.
type Holds interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Takes is the pool a take needs: Holds, plus the bounded transaction a take is sent in, opened in
// one round trip with its bounds. *pgxpool.Pool and *store.Pool both satisfy it.
type Takes interface {
	Holds
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// ErrHoldLost is SetToken finding that the hold's row no longer names this holder: the hold was
// taken over after it lapsed, or released.
var ErrHoldLost = errors.New("the hold no longer names this holder")

// ErrTakeUnsettled means a take may have landed and its cleanup could not settle the row.
// A caller may retry LapseHeldBy before its next take or when it stops.
var ErrTakeUnsettled = errors.New("the take may still hold the name")

// ErrTakeIdleTimeout is PostgreSQL ending an idle take transaction before it commits. The take
// did not land, so the caller may try again; the error still carries PostgreSQL's answer.
var ErrTakeIdleTimeout = errors.New("the take transaction was ended while idle")

// TakeErrorLevel reports a retryable idle-transaction timeout as a warning, and other errors as
// errors. An idle timeout can follow a process pause and PostgreSQL already rolled its take back.
func TakeErrorLevel(err error) slog.Level {
	if errors.Is(err, ErrTakeIdleTimeout) {
		return slog.LevelWarn
	}
	return slog.LevelError
}

// HoldOptions are one hold's parameters.
//
// TTL is how long the hold lasts on the database's clock after each statement that takes or renews
// it. Renew is the interval between renewals, and also the bound on each renewal's wait for an
// answer. Margin is how long before the TTL runs out, on the hold's own clock, the hold reports
// itself lost. Token is the free text the holder records with the hold (SetToken changes it).
// CompareToken makes the take a compare-and-set on the token: a row that exists is taken only
// while it records Token, the token the caller read from it (HoldToken), so the take never
// replaces a token another holder recorded after that read, and a take that finds another token
// takes nothing, as one that finds the row held live does. A row that is gone is inserted with
// Token all the same: only Release deletes a row, and a holder whose token the next holder must
// read lapses its hold instead (Lapse), which keeps the row. Logger is where the renewal writes
// its lines - a renewal that failed, a hold lost to another holder - and nil is the default logger
// as it is when the line is written (logTo). Clock is the clock the renewals and the loss deadline
// run on: clock.Real when nil, and a test's clocktest.Fake, whose timers fire only where the test
// moves it.
//
// TTL must exceed Margin, Margin must not be negative, and Renew must be positive and shorter than
// TTL - Margin, or no renewal could ever be confirmed before the hold reports itself lost.
type HoldOptions struct {
	TTL, Renew, Margin time.Duration
	Token              string
	CompareToken       bool
	Logger             *slog.Logger
	Clock              clock.Clock
	// TakeIdle overrides how long the take's transaction may sit idle before PostgreSQL ends it.
	// Zero uses takeIdleDefault, which production relies on. A test that holds the take open across
	// its own steps, and so does not target this bound, sets a long duration (such as time.Hour),
	// which effectively turns it off, so the test cannot fail on a loaded machine for a reason it
	// does not test.
	TakeIdle time.Duration
}

// The statements a hold sends. Every duration crosses as float seconds into make_interval, which
// keeps a Go duration to the microsecond the database stores, and every expiry is now() plus it,
// so each is on the database's clock.
const (
	// takeHold inserts the row, or takes it over when it has lapsed or is already this holder's.
	// A live row of another holder leaves the statement affecting no row, and so does a row whose
	// token is not the take's when $5 (HoldOptions.CompareToken) is true. sendTake runs it in a
	// bounded transaction; two processes taking one name at once queue on the row lock, and the
	// server's idle-transaction timeout bounds a stalled taker's lock.
	takeHold = `insert into duty_holds (name, holder, token, expires_at)
		values ($1, $2, $3, now() + make_interval(secs => $4))
		on conflict (name) do update
			set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at
			where (duty_holds.expires_at <= now() or duty_holds.holder = excluded.holder)
				and (not $5::boolean or duty_holds.token = excluded.token)`
	renewHold = `update duty_holds set expires_at = now() + make_interval(secs => $3)
		where name = $1 and holder = $2`
	setHoldToken = `update duty_holds set token = $3 where name = $1 and holder = $2`
	// releaseHold deletes the row only while it is this holder's, and notifies only when it
	// deleted one, in one statement and so in one transaction: a standby is woken exactly when
	// the name is free, and never by a holder that had already lost it.
	releaseHold = `with released as (
			delete from duty_holds where name = $1 and holder = $2 returning name)
		select pg_notify('` + HoldReleasedChannel + `', name) from released`
	// lapseHold ends the row's hold now, keeping the row and its token, only while it is this
	// holder's, and notifies as releaseHold does. now() is this statement's transaction's start,
	// so every later statement finds the row lapsed (expires_at <= now()).
	lapseHold = `with lapsed as (
			update duty_holds set expires_at = now() where name = $1 and holder = $2 returning name)
		select pg_notify('` + HoldReleasedChannel + `', name) from lapsed`
	// lapseUnanswered inserts a lapsed placeholder when no committed row exists, and lapses
	// an existing row of this holder. Its insert waits for an in-flight take's row lock before
	// checking the holder on the resulting row.
	lapseUnanswered = `with lapsed as (
			insert into duty_holds (name, holder, token, expires_at) values ($1, $2, '', now())
			on conflict (name) do update set expires_at = now()
				where duty_holds.holder = excluded.holder returning name)
		select pg_notify('` + HoldReleasedChannel + `', name) from lapsed`
	// holdLeft is how long name's hold has left, in microseconds on the database's clock, read
	// from its row: what holdExpiry and holdToken select.
	holdLeft = `(extract(epoch from expires_at - now()) * 1000000)::bigint
		from duty_holds where name = $1`
	// holdExpiry is how long name's hold has left, in microseconds on the database's clock.
	holdExpiry = `select ` + holdLeft
	// holdToken is the token name's row records, and how long it has left, in microseconds on the
	// database's clock.
	holdToken = `select token, ` + holdLeft
)

// Hold is one process's hold on a name: a row of duty_holds naming this holder, which the hold
// renews every Renew until it is released or lost.
//
// The guarantees, and the clock each rests on:
//
//   - One holder per name on the database's clock. A holder takes a name only when its row is
//     absent, lapsed or already its own, in one statement (takeHold), and every expiry is the
//     database's now() plus the TTL. No two processes ever both hold a live row.
//   - Loss is reported Margin before the TTL runs out, on the hold's own clock (HoldOptions.Clock,
//     the real one by default). The loss deadline is the moment the last confirmed renewal (or the
//     take) was sent, read before the statement left, plus TTL - Margin. The database stamped
//     that statement's expiry no earlier than it arrived, so the row stays live at least Margin
//     past the deadline: a holder that stops when Lost closes, or that checks Deadline before
//     each act, stops before any other process can take the name. A renewal that fails or gets no
//     answer within Renew leaves the deadline where it was, and the next tick tries again; a
//     renewal that affects no row means the row names another holder or none, and the hold is
//     lost at once.
//   - Release frees the name at once and wakes the standbys: it deletes the row and notifies
//     HoldReleasedChannel in one transaction.
//
// A renewal the context abandoned can still reach the database later, once whatever held its row
// lets go; it extends the row only to its own send time plus the TTL, which delays a take-over and
// never lets two processes hold the name.
type Hold struct {
	db     Holds
	name   string
	holder uuid.UUID
	opts   HoldOptions

	// stop ends the renewal goroutine, which closes done when it returns.
	stop context.CancelFunc
	done chan struct{}

	// mu guards deadline, expired and the timer that closes lost at the deadline.
	mu       sync.Mutex
	deadline time.Time
	timer    clock.Timer
	expired  bool
	lost     chan struct{}
}

// TryHold takes name for holder, and returns nil, nil when another holder holds it live, or when
// opts.CompareToken is set and the row records another token than opts.Token. It takes the name
// when its row is absent, lapsed or already holder's, in one statement that sets the expiry to the
// database's now() plus opts.TTL and records opts.Token. On success it starts the renewal, which
// runs until Release or until the hold is lost. ctx bounds the take; rollback and cleanup each
// have a separate bound of opts.Renew on opts.Clock.
// PostgreSQL ending an idle take transaction returns ErrTakeIdleTimeout; its transaction rolled
// back, and the caller may try again.
//
// A commit whose answer never reached this process may still have landed. TryHold attempts to lapse
// that row before returning. If the lapse fails, the error also wraps ErrTakeUnsettled and the lapse
// error, so the caller can retry LapseHeldBy.
func TryHold(ctx context.Context, db Takes, name string, holder uuid.UUID, opts HoldOptions) (*Hold, error) {
	if opts.Margin < 0 || opts.TTL <= opts.Margin || opts.Renew <= 0 || opts.Renew >= opts.TTL-opts.Margin {
		return nil, fmt.Errorf("hold %q: options TTL %s, Renew %s, Margin %s: need 0 <= Margin < TTL and 0 < Renew < TTL - Margin",
			name, opts.TTL, opts.Renew, opts.Margin)
	}
	opts.Clock = orReal(opts.Clock)
	sent := opts.Clock.Now()
	took, err := sendTake(ctx, db, name, holder, opts)
	if err != nil {
		return nil, err
	}
	if !took {
		return nil, nil
	}
	renewing, stop := context.WithCancel(context.Background())
	h := &Hold{
		db:       db,
		name:     name,
		holder:   holder,
		opts:     opts,
		stop:     stop,
		done:     make(chan struct{}),
		deadline: sent.Add(opts.TTL - opts.Margin),
		lost:     make(chan struct{}),
	}
	h.mu.Lock()
	h.timer = opts.Clock.AfterFunc(h.deadline.Sub(opts.Clock.Now()), h.expire)
	h.mu.Unlock()
	go h.renew(renewing)
	return h, nil
}

// takeIdleDefault limits how long a stalled transaction can hold a row lock after its last
// statement. The outbox renews every second, the shortest production renewal, so 500 ms leaves
// half that interval for the holder's renewal after PostgreSQL ends the stalled transaction. A
// test that does not target it sets a long HoldOptions.TakeIdle.
const takeIdleDefault = 500 * time.Millisecond

// takeBoundsQuery is the begin query that sets the take transaction's idle bound.
func takeBoundsQuery(idle time.Duration) string {
	return fmt.Sprintf("begin; set local idle_in_transaction_session_timeout = '%dms'", idle.Milliseconds())
}

// takeIdleExpired is PostgreSQL ending this transaction before its commit because the client
// remained idle past the bound takeBoundsQuery sets. PostgreSQL rolls that transaction back, so no
// take can land.
func takeIdleExpired(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "25P03"
}

func takeError(name string, err error) error {
	if takeIdleExpired(err) {
		return fmt.Errorf("take hold %q: %w: %w", name, ErrTakeIdleTimeout, err)
	}
	return fmt.Errorf("take hold %q: %w", name, err)
}

// sendTake sends the take and reports whether this process holds the name.
//
// It sends the take in a bounded transaction, committing only while ctx lasts. When the commit
// answer is lost, LapseHeldBy waits for any in-flight commit and frees the row before this returns,
// unless that cleanup fails or reaches its own bound. An unsettled take wraps ErrTakeUnsettled.
func sendTake(ctx context.Context, db Takes, name string, holder uuid.UUID, opts HoldOptions) (took bool, err error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{BeginQuery: takeBoundsQuery(cmp.Or(opts.TakeIdle, takeIdleDefault))})
	if err != nil {
		return false, takeError(name, err)
	}
	// A transaction already committed ignores Rollback. Otherwise, end it within one renewal
	// interval even if the connection stops answering after the take.
	defer func() {
		rollback, cancel := opts.Clock.WithTimeout(context.WithoutCancel(ctx), opts.Renew)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	tag, err := tx.Exec(ctx, takeHold, name, holder, opts.Token, opts.TTL.Seconds(), opts.CompareToken)
	if err != nil {
		return false, takeError(name, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("take hold %q: %w", name, context.Cause(ctx))
	}
	if err := tx.Commit(ctx); takeIdleExpired(err) {
		// PostgreSQL ended the idle transaction before the commit. No row landed; a later try
		// may take the hold, so this is a retryable refusal, not a database error.
		return false, takeError(name, err)
	} else if err != nil {
		// Every caller can stop while this answer is lost. Free a row the commit may have left
		// before returning, on a context that survives the caller's cancellation.
		cleanup, cancel := opts.Clock.WithTimeout(context.WithoutCancel(ctx), opts.Renew)
		_, lapseErr := LapseHeldBy(cleanup, db, name, holder)
		cancel()
		if lapseErr != nil {
			return false, fmt.Errorf("take hold %q: %w", name, errors.Join(err, ErrTakeUnsettled, lapseErr))
		}
		return false, fmt.Errorf("take hold %q: %w", name, err)
	}
	return true, nil
}

// Lost is closed when the hold is no longer this process's to act on: its loss deadline passed, a
// renewal or SetToken found the row another's, or Release was called. It is never reopened.
func (h *Hold) Lost() <-chan struct{} { return h.lost }

// Deadline is the current loss deadline: the send time of the last confirmed renewal (or the
// take), plus TTL - Margin, or the moment Lost closed if that came first, read on the hold's clock
// (HoldOptions.Clock). On the real clock it carries the monotonic reading, so a check of the hold's
// clock's Now() before Deadline() is the check a holder makes before each act it
// may make only while it holds the name. Once Lost has closed it never moves again.
func (h *Hold) Deadline() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deadline
}

// SetToken records token as the hold's token, guarded on the row naming this holder. A row that no
// longer does answers ErrHoldLost and closes Lost.
func (h *Hold) SetToken(ctx context.Context, token string) error {
	tag, err := h.db.Exec(ctx, setHoldToken, h.name, h.holder, token)
	if err != nil {
		return fmt.Errorf("set hold %q token: %w", h.name, err)
	}
	if tag.RowsAffected() == 0 {
		h.lose()
		return fmt.Errorf("set hold %q token: %w", h.name, ErrHoldLost)
	}
	return nil
}

// end is the shared part of Release and Lapse: it stops the renewal, waits for it to return,
// closes Lost, and sends statement for this hold's name and holder, so a row another holder has
// taken is left alone and wakes nobody. doing names the call in the error it wraps.
func (h *Hold) end(ctx context.Context, doing, statement string) error {
	h.stop()
	<-h.done
	h.lose()
	if _, err := h.db.Exec(ctx, statement, h.name, h.holder); err != nil {
		return fmt.Errorf("%s hold %q: %w", doing, h.name, err)
	}
	return nil
}

// Release stops the renewal, closes Lost, and deletes the row while it still names this holder,
// notifying HoldReleasedChannel with the name in the same transaction. A row another holder has
// taken is left alone and wakes nobody. Calling it again repeats only the delete.
func (h *Hold) Release(ctx context.Context) error {
	return h.end(ctx, "release", releaseHold)
}

// Lapse is Release for a holder whose token the next holder must read: it stops the renewal and
// closes Lost as Release does, but keeps the row while it still names this holder, with its expiry
// set to the database's now(), and notifies HoldReleasedChannel in the same transaction. The name
// is free at once, and HoldToken still answers the token, with no time left. A row another holder
// has taken is left alone and wakes nobody.
func (h *Hold) Lapse(ctx context.Context) error {
	return h.end(ctx, "lapse", lapseHold)
}

// LapseHeldBy lapses name's row while it names holder, as Hold.Lapse does, for a holder that has
// no Hold after an unanswered take (ErrTakeUnsettled). It keeps an existing row's token and sets
// its expiry to the database's now().
// If no row exists, it inserts a lapsed row with an empty token. The insert waits for a concurrent
// take of the same name, including an uncommitted insert or take-over, before checking the holder.
// A row another holder owns is left alone. It notifies HoldReleasedChannel when it lapses a row and
// reports whether a row lapsed.
func LapseHeldBy(ctx context.Context, db Holds, name string, holder uuid.UUID) (lapsed bool, err error) {
	tag, err := db.Exec(ctx, lapseUnanswered, name, holder)
	if err != nil {
		return false, fmt.Errorf("lapse hold %q: %w", name, err)
	}
	return tag.RowsAffected() > 0, nil
}

// UnsettledTake tracks a take whose commit answer may have been lost and whose cleanup lapse has
// not yet settled the row (ErrTakeUnsettled). TryHold attempts that lapse itself; when it fails,
// the caller keeps the take pending here and retries the lapse before its next take and when it
// stops, so a committed row that names a stopped holder does not stay live for its whole TTL.
// Only the caller's own hold goroutine reads and writes it.
type UnsettledTake struct {
	pending bool
}

// Record notes a take's outcome: a take whose cleanup could not settle its row stays pending, and a
// clean take clears it. A take that failed for another reason leaves the flag as it was, so a lapse
// an earlier take left pending is still retried before the next take and at stop: the database
// trouble that loses a commit answer often lasts into the next take, which then fails too.
func (u *UnsettledTake) Record(err error) {
	switch {
	case errors.Is(err, ErrTakeUnsettled):
		u.pending = true
	case err == nil:
		u.pending = false
	}
}

// Settle retries the pending lapse, on a context of its own bounded by renew on clk, so it reaches
// the database even when the caller's own context has ended. It reports whether the retry freed a
// row (lapsed) and the lapse error if the retry failed; on an error the take stays pending for the
// caller's next try or stop. When nothing is pending it returns false, nil.
func (u *UnsettledTake) Settle(ctx context.Context, db Holds, clk clock.Clock, renew time.Duration, name string, holder uuid.UUID) (lapsed bool, err error) {
	if !u.pending {
		return false, nil
	}
	bounded, cancel := clk.WithTimeout(context.WithoutCancel(ctx), renew)
	defer cancel()
	lapsed, err = LapseHeldBy(bounded, db, name, holder)
	if err != nil {
		return false, err
	}
	u.pending = false
	return lapsed, nil
}

// Pending reports whether a take is still unsettled, for a test that drives the retry.
func (u *UnsettledTake) Pending() bool { return u.pending }

// Expiry reads how long name's hold has left, as expires_at - now() on the database's clock, so a
// standby can arm one timer to the lapse instead of polling. held is false when no row exists. A
// lapsed row that nobody has taken over or released is still reported held, with remaining zero
// or negative: the name is free to take now.
func Expiry(ctx context.Context, db Holds, name string) (remaining time.Duration, held bool, err error) {
	var micros int64
	err = db.QueryRow(ctx, holdExpiry, name).Scan(&micros)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read hold %q expiry: %w", name, err)
	}
	return time.Duration(micros) * time.Microsecond, true, nil
}

// HoldToken reads the token name's hold records, and how long it has left as expires_at - now() on
// the database's clock: positive while a holder holds it live, so a standby that finds it held can
// arm one timer to its lapse, as with Expiry, from the same read. A lapsed row that nobody has
// taken over or released answers its token with remaining zero or negative; no row answers "" and
// zero. TryHold records its own token as it takes a lapsed hold, so a holder that needs the token
// the lapsed hold recorded reads it here first, and passes it to TryHold as HoldOptions.Token with
// CompareToken set, so a token recorded after this read is not replaced.
func HoldToken(ctx context.Context, db Holds, name string) (token string, remaining time.Duration, err error) {
	var micros int64
	err = db.QueryRow(ctx, holdToken, name).Scan(&token, &micros)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("read hold %q token: %w", name, err)
	}
	return token, time.Duration(micros) * time.Microsecond, nil
}

// renew renews the hold every Renew until ctx ends or the hold is lost. Each renewal waits at most
// Renew for its answer, and the renewals tick on a clock.Ticker on the hold's clock, whose next
// tick is armed once this renewal is done. The send time is read before the statement leaves,
// because the database stamps the new expiry no earlier than the statement arrives, and only that
// order keeps the loss deadline Margin ahead of the row's lapse.
func (h *Hold) renew(ctx context.Context) {
	defer close(h.done)
	renewals := clock.NewTicker(h.opts.Clock, h.opts.Renew, false)
	defer renewals.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.lost:
			return
		case <-renewals.C():
		}
		sent := renewals.Took()
		bounded, cancel := h.opts.Clock.WithTimeout(ctx, h.opts.Renew)
		tag, err := h.db.Exec(bounded, renewHold, h.name, h.holder, h.opts.TTL.Seconds())
		cancel()
		switch {
		case err != nil:
			if ctx.Err() == nil {
				logTo(h.opts.Logger).Warn("renew hold failed; the loss deadline stays where it was", "hold", h.name, "deadline", h.Deadline(), "error", err)
			}
		case tag.RowsAffected() == 0:
			logTo(h.opts.Logger).Warn("hold lost: its row names another holder or none", "hold", h.name)
			h.lose()
			return
		default:
			h.confirm(sent)
		}
		renewals.Next()
	}
}

// confirm moves the loss deadline to sent + TTL - Margin for a renewal that was sent at sent and
// affected the row. A deadline that has already passed is final, so a renewal confirmed after it
// loses the hold rather than reviving it.
func (h *Hold) confirm(sent time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.expired {
		return
	}
	if !h.opts.Clock.Now().Before(h.deadline) {
		h.loseLocked()
		return
	}
	h.deadline = sent.Add(h.opts.TTL - h.opts.Margin)
	h.timer.Reset(h.deadline.Sub(h.opts.Clock.Now()))
}

// expire is the deadline timer's callback. A renewal confirmed while the timer was firing has
// already moved the deadline and reset the timer, so only a deadline that has truly passed loses
// the hold.
func (h *Hold) expire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.expired || h.opts.Clock.Now().Before(h.deadline) {
		return
	}
	h.loseLocked()
}

// lose closes Lost, once, and pulls a deadline still ahead back to now, so Deadline agrees with
// Lost.
func (h *Hold) lose() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loseLocked()
}

func (h *Hold) loseLocked() {
	if h.expired {
		return
	}
	h.expired = true
	h.timer.Stop()
	if now := h.opts.Clock.Now(); now.Before(h.deadline) {
		h.deadline = now
	}
	close(h.lost)
}
