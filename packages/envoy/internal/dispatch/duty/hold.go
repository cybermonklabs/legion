package duty

import (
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

// Holds is the slice of a connection pool a hold needs, named here so this package depends on no
// store: *pgxpool.Pool and *store.Pool both satisfy it. Every statement a hold sends is one
// statement in a transaction of its own, so a hold needs neither a connection of its own nor an
// explicit transaction.
type Holds interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ErrHoldLost is a hold finding that its row is no longer its own. SetToken answers it where the row
// names another holder or records a write this hold did not make: the hold was taken over after it
// lapsed, or released, or a take of the same holder that TryHold gave up on reached the database
// after a later take. A caller that checks the row itself wraps it too (textversions'
// checkHoldAndLog).
var ErrHoldLost = errors.New("this hold no longer owns its row")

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
}

const (
	takeHold = `insert into duty_holds (name, holder, token, expires_at, token_write)
		values ($1, $2, $3, now() + make_interval(secs => $4), $6)
		on conflict (name) do update
			set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at, token_write = excluded.token_write
			where (duty_holds.expires_at <= now() or duty_holds.holder = excluded.holder)
				and (not $5::boolean or duty_holds.token = excluded.token)`
	renewHold = `update duty_holds set expires_at = now() + make_interval(secs => $3)
		where name = $1 and holder = $2 and expires_at > clock_timestamp()`
	setHoldToken = `update duty_holds set token = $3, token_write = $5
		where name = $1 and holder = $2 and token_write = any($4::uuid[])`
	releaseHold = `with released as (
			delete from duty_holds where name = $1 and holder = $2 returning name)
		select pg_notify('` + HoldReleasedChannel + `', name) from released`
	lapseHold = `with lapsed as (
			update duty_holds set expires_at = now() where name = $1 and holder = $2 returning name)
		select pg_notify('` + HoldReleasedChannel + `', name) from lapsed`
	holdLeft = `(extract(epoch from expires_at - now()) * 1000000)::bigint
		from duty_holds where name = $1`
	holdExpiry = `select ` + holdLeft
	holdToken  = `select token, ` + holdLeft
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
//     renewal that affects no row means the row has lapsed, names another holder or is gone, and
//     the hold is lost at once.
//   - Release frees the name at once and wakes the standbys: it deletes the row and notifies
//     HoldReleasedChannel in one transaction.
//
// A renewal the context abandoned can still reach the database later, once whatever held its row
// lets go. It renews only a live row (renewHold), so it never revives a row that Lapse or the TTL
// ended; a live row it extends only to its own send time plus the TTL, which delays a take-over and
// never lets two processes hold the name.
type Hold struct {
	db     Holds
	name   string
	holder uuid.UUID
	opts   HoldOptions

	stop context.CancelFunc
	done chan struct{}

	mu       sync.Mutex
	deadline time.Time
	timer    clock.Timer
	expired  bool
	lost     chan struct{}

	tokenMu    sync.Mutex
	write      uuid.UUID
	unanswered []uuid.UUID
}

// TryHold takes name for holder, and returns nil, nil when another holder holds it live, or when
// opts.CompareToken is set and the row records another token than opts.Token. It takes the name
// when its row is absent, lapsed or already holder's, in one statement that sets the expiry to the
// database's now() plus opts.TTL and records opts.Token. On success it starts the renewal, which
// runs until Release or until the hold is lost. ctx bounds the take alone.
func TryHold(ctx context.Context, db Holds, name string, holder uuid.UUID, opts HoldOptions) (*Hold, error) {
	if opts.Margin < 0 || opts.TTL <= opts.Margin || opts.Renew <= 0 || opts.Renew >= opts.TTL-opts.Margin {
		return nil, fmt.Errorf("hold %q: options TTL %s, Renew %s, Margin %s: need 0 <= Margin < TTL and 0 < Renew < TTL - Margin",
			name, opts.TTL, opts.Renew, opts.Margin)
	}
	opts.Clock = orReal(opts.Clock)
	sent := opts.Clock.Now()
	write := uuid.New()
	tag, err := db.Exec(ctx, takeHold, name, holder, opts.Token, opts.TTL.Seconds(), opts.CompareToken, write)
	if err != nil {
		return nil, fmt.Errorf("take hold %q: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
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
		write:    write,
	}
	h.mu.Lock()
	h.timer = opts.Clock.AfterFunc(h.deadline.Sub(opts.Clock.Now()), h.expire)
	h.mu.Unlock()
	go h.renew(renewing)
	return h, nil
}

// Lost is closed when the hold is no longer this process's to act on: its loss deadline passed, a
// renewal found the row another's, lapsed or gone, a SetToken found it another's or recording a
// write this hold did not make, or Release was called. It is never reopened.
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

// SetToken records token as the hold's token, guarded on the row naming this holder and recording
// the id of a write of this hold: the one it last saw land, the take's or a SetToken's, or one whose
// SetToken ended with no answer since then and may have landed, so a write tried again after no
// answer still lands. Each write records an id of its own, so a statement this hold sent and gave up
// on that reaches the database after a later write of the same hold, or after a later take of the
// same holder, finds an id it did not expect and changes nothing, whatever token that later write
// recorded: a later write that puts back the very token the late one expected leaves it no way in.
// A row of this holder's that has lapsed is written while nobody has taken it since: its token is
// what the next holder reads. A row that names another holder, or records a write this hold did not
// make, answers ErrHoldLost and closes Lost.
func (h *Hold) SetToken(ctx context.Context, token string) error {
	h.tokenMu.Lock()
	defer h.tokenMu.Unlock()
	write := uuid.New()
	expected := append([]uuid.UUID{h.write}, h.unanswered...)
	tag, err := h.db.Exec(ctx, setHoldToken, h.name, h.holder, token, expected, write)
	if err != nil {
		h.unanswered = append(h.unanswered, write)
		return fmt.Errorf("set hold %q token: %w", h.name, err)
	}
	if tag.RowsAffected() == 0 {
		h.lose()
		return fmt.Errorf("set hold %q token: %w", h.name, ErrHoldLost)
	}
	h.write, h.unanswered = write, nil
	return nil
}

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
			logTo(h.opts.Logger).Warn("hold lost: its row has lapsed, names another holder or is gone", "hold", h.name)
			h.lose()
			return
		default:
			h.confirm(sent)
		}
		renewals.Next()
	}
}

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

func (h *Hold) expire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.expired || h.opts.Clock.Now().Before(h.deadline) {
		return
	}
	h.loseLocked()
}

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
