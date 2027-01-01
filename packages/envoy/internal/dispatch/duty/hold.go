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

	"github.com/sjawhar/envoy/clock"
)

// HoldReleasedChannel is the channel Release notifies, with the hold's name up to its first colon as
// the payload, in the statement that deletes the hold: a standby that listens here takes a released
// name at once rather than waiting for a lapse that will never come. What follows a colon can be
// whom the hold is for, and every login that can connect to the database can listen here.
const HoldReleasedChannel = "dispatch_duty_holds"

// Holds is the slice of a connection pool a hold needs, named here so this package depends on no
// store: *pgxpool.Pool and *store.Pool both satisfy it. Every statement a hold sends is one
// statement in a transaction of its own, so a hold needs neither a connection of its own nor an
// explicit transaction.
type Holds interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// HoldPool is what TryHold takes a hold from: the pool the hold then renews and ends itself through, and
// the one connection of it that the take and its give-back run on. Every process tries for a hold again
// and again, so AcquireForHold answers a connection that the pool keeps in use afterwards.
type HoldPool interface {
	Holds
	AcquireForHold(ctx context.Context) (HoldConn, error)
}

// HoldConn is a connection of a HoldPool, until Release gives it back.
type HoldConn interface {
	Holds
	Release()
}

// ErrHoldLost is a hold finding that its row is no longer its own. SetToken answers it where the row
// names another holder or records a write this hold did not make: the hold was taken over after it
// lapsed, or released, or a take of the same holder that TryHold gave up on reached the database
// after a later take. A caller that checks the row itself wraps it too (textversions'
// checkHoldAndLog).
var ErrHoldLost = errors.New("this hold no longer owns its row")

func CheckHolder(ctx context.Context, db Holds, name string, holder uuid.UUID, lock bool) error {
	query := `select holder = $2 and expires_at > clock_timestamp() from duty_holds where name = $1`
	if lock {
		query += ` for share`
	}
	var mine bool
	err := db.QueryRow(ctx, query, name, holder).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !mine {
		return ErrHoldLost
	}
	return err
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
// read lapses its hold instead (Lapse), which keeps the row. So a take whose context has ended gives
// its row back by Lapse where CompareToken is set, and by Release otherwise (TryHold). Logger is where
// the renewal writes its lines - a renewal that failed, a hold lost to another holder - and TryHold its
// warning that a row can stay; nil is the default logger as it is when the line is written (logTo).
// Clock is the clock the renewals, the loss deadline and the two bounds of a take whose context has
// ended run on: clock.Real when nil, and a test's clocktest.Fake, whose timers fire only where the test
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

// The statements a hold sends. Every duration crosses as float seconds into make_interval, which
// keeps a Go duration to the microsecond the database stores, and every expiry is now() plus it,
// so each is on the database's clock.
const (
	// takeHold inserts the row, or takes it over when it has lapsed or is already this holder's,
	// in one statement, records the take's write id ($6, Hold.write), and answers one row: the
	// holder and the expiry that the row recorded before, null where there was no row
	// (Hold.Replaced). A live row of another holder leaves the statement answering no row, and so
	// does a row whose token is not the take's when $5 (HoldOptions.CompareToken) is true. Two
	// processes taking one name at once queue on the row: the second re-reads the first's row once
	// it commits and finds it live. The insert reads its source from the count, so previous locks
	// and reads the row before the insert writes it. A take of the
	// same holder that TryHold gave up on can reach the database after a later take and record its
	// own write id over the later one's; with CompareToken, as a delivery intake takes, it takes
	// only a row that still records the token it read, so the token stays, and the live hold then
	// loses its next SetToken, and so its hold, and no start it recorded.
	takeHold = `with previous as (select held.holder, held.expires_at from duty_holds held where held.name = $1 for update)
		insert into duty_holds (name, holder, token, expires_at, token_write)
		select $1, $2::uuid, $3::text, now() + make_interval(secs => $4), $6::uuid from (select count(*) from previous) counted
		on conflict (name) do update
			set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at, token_write = excluded.token_write
			where (duty_holds.expires_at <= now() or duty_holds.holder = excluded.holder)
				and (not $5::boolean or duty_holds.token = excluded.token)
		returning (select previous.holder from previous), (select previous.expires_at from previous)`
	// renewHold extends the row only while it is this holder's and still live at the moment the
	// statement reads it (clock_timestamp(), not now(), its transaction's start, which can come
	// before a lapse the statement then finds committed): a renewal the hold gave up on that the
	// database runs after the row lapsed, by Lapse or at its TTL, affects no row and leaves the
	// name free.
	renewHold = `update duty_holds set expires_at = now() + make_interval(secs => $3)
		where name = $1 and holder = $2 and expires_at > clock_timestamp()`
	// setHoldToken writes the token and its write id ($5) only while the row is this holder's and
	// records the id of a write $4 names (SetToken): a statement the hold gave up on that the
	// database runs after a later write of the same hold, or after a later take, finds an id it did
	// not expect, and changes nothing. A row of this holder's that has lapsed and that nobody has
	// taken since is written all the same: its token is what the next holder reads.
	setHoldToken = `update duty_holds set token = $3, token_write = $5
		where name = $1 and holder = $2 and token_write = any($4::uuid[])`
	// releaseHold deletes the row only while it is this holder's and records no write made after
	// this hold's newest ($3, Hold.newest), and notifies only when it deleted one, in one statement
	// and so in one transaction: a standby is woken exactly when the name is free, and never by a
	// holder that had already lost it. A release the hold gave up on that the database runs after a
	// later take of the same holder finds that take's newer id, and changes nothing. It compares
	// age rather than naming this hold's own ids, so it still frees a row that an earlier take of
	// the holder, given up on and run late, wrote over. A null token_write is <= no id, so its row
	// is left alone: no row of this holder's has one, since each take records its id and a build
	// from before the column takes under a holder of its own.
	releaseHold = `with released as (
			delete from duty_holds where name = $1 and holder = $2 and token_write <= $3 returning name)
		select pg_notify('` + HoldReleasedChannel + `', split_part(name, ':', 1)) from released`
	// lapseHold ends the row's hold now, keeping the row and its token, only while releaseHold would
	// delete it, and notifies as releaseHold does. now() is this statement's transaction's start,
	// so every later statement finds the row lapsed (expires_at <= now()).
	lapseHold = `with lapsed as (
			update duty_holds set expires_at = now() where name = $1 and holder = $2 and token_write <= $3 returning name)
		select pg_notify('` + HoldReleasedChannel + `', split_part(name, ':', 1)) from lapsed`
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

// ReplacedHold is another holder's lapsed hold that a take replaced. ExpiresAt is when it lapsed, on
// the database's clock, which also dates each transaction (pg_stat_activity.xact_start): a process
// that froze while it held the name began all of its open transactions before then.
type ReplacedHold struct {
	Holder    uuid.UUID
	ExpiresAt time.Time
}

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
// never lets two processes hold the name. A renewal still waiting at the loss deadline, for a
// connection or for its answer, ends there (renew), so none sends its statement after the loss
// deadline.
//
// The end of a take's context does not cut it off at once: TryHold waits for its answer and gives back
// the row it took. TryHold gives up on a take that has no answer at takeAnswerBound, and on one that
// ends with an error, which can hide a commit, as a lost connection does. Such a take can have written
// the row, or can reach the database late. While a later hold of the same holder has the row, it writes
// over it (takeHold), and that hold's Release still frees it. While the holder has no hold, or once its
// hold is released, no hold ends the row it writes, and the name is free at the TTL. One order of two
// late statements still frees a live hold's row: such a take from before hold A lands while the same
// holder's later hold B has the row, and puts its older id there, and then a Release that A gave up on
// lands. B learns it at its next renewal.
type Hold struct {
	db       Holds
	name     string
	holder   uuid.UUID
	replaced ReplacedHold
	take     uuid.UUID
	opts     HoldOptions

	// stop ends the renewal goroutine, which closes done when it returns.
	stop context.CancelFunc
	done chan struct{}

	// mu guards deadline, expired, the timer that closes lost at the deadline, and newest: the last
	// write id this hold made, the take's or a SetToken's, but for one the database refused. A
	// SetToken's counts before its statement is sent, so a Release or a Lapse frees the row of one
	// that has no answer yet, without waiting for tokenMu, which that SetToken holds.
	mu       sync.Mutex
	deadline time.Time
	timer    clock.Timer
	expired  bool
	newest   uuid.UUID
	lost     chan struct{}

	// tokenMu serializes SetToken and guards write and unanswered: write is the id of the write of
	// this hold's token it last saw land, the take's and then each SetToken's that answered, and
	// unanswered the ids of the SetTokens since then that ended with an error, whose statements may
	// still land: an error can be an answer that was lost.
	tokenMu    sync.Mutex
	write      uuid.UUID
	unanswered []uuid.UUID
}

// newWriteID is the id of a take or a token write. Ids this process makes only increase, even when the
// wall clock steps back (uuid.NewV7), and a holder is one process's, so of two ids under one holder
// the greater is the later write's.
func newWriteID() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// TryHold takes name for holder, and returns nil, nil when another holder holds it live, or when
// opts.CompareToken is set and the row records another token than opts.Token. It takes the name
// when its row is absent, lapsed or already holder's, in one statement that sets the expiry to the
// database's now() plus opts.TTL and records opts.Token. On success it starts the renewal, which
// runs until Release or until the hold is lost, whatever becomes of ctx.
//
// The take waits for its connection until ctx ends, and one that this end finds waiting sends nothing. A
// take that it finds under way has about 1 s more to answer (takeAnswerBound): cut off, it can leave a
// live row that no hold gives back. The second starts once TryHold learns of that end, a stop or a
// deadline that the caller set. Where the take took the row, TryHold gives the hold back on the same
// connection, so it waits for no other, and has about 1 s more for that. It lapses the hold where
// opts.CompareToken is set, since the next holder then reads the token, and releases it otherwise. Either
// way it answers ctx's error, so no caller gets a hold after its context has ended. A take that finds the
// name held answers nil, nil after that end too. A take that fails after it answers ctx's error, and logs
// that its row can last until the TTL.
//
// The name up to its first colon is fixed text, the same whomever the hold is for: every login that
// can connect to the database can hear it when the hold ends (HoldReleasedChannel). A person, a
// project or a repository that the hold is for comes after the colon.
func TryHold(ctx context.Context, pool HoldPool, name string, holder uuid.UUID, opts HoldOptions) (*Hold, error) {
	if opts.Margin < 0 || opts.TTL <= opts.Margin || opts.Renew <= 0 || opts.Renew >= opts.TTL-opts.Margin {
		return nil, fmt.Errorf("hold %q: options TTL %s, Renew %s, Margin %s: need 0 <= Margin < TTL and 0 < Renew < TTL - Margin",
			name, opts.TTL, opts.Renew, opts.Margin)
	}
	conn, err := pool.AcquireForHold(ctx)
	if err != nil {
		return nil, fmt.Errorf("take hold %q: %w", name, err)
	}
	defer conn.Release()
	return takeOn(ctx, conn, pool, name, holder, opts)
}

func takeOn(ctx context.Context, conn, db Holds, name string, holder uuid.UUID, opts HoldOptions) (*Hold, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("take hold %q: %w", name, err)
	}
	opts.Clock = orReal(opts.Clock)
	taking, cancel := outlast(ctx, opts.Clock, takeAnswerBound)
	defer cancel()
	rowCanLast := func(err error) {
		logTo(opts.Logger).Warn("the row of a hold's take whose context ended can last until the TTL", "hold", name, "ttl", opts.TTL.String(), "error", err)
	}
	sent := opts.Clock.Now()
	write := newWriteID()
	var previous *uuid.UUID
	var expiresAt *time.Time
	err := conn.QueryRow(taking, takeHold, name, holder, opts.Token, opts.TTL.Seconds(), opts.CompareToken, write).Scan(&previous, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	ended := ctx.Err()
	if err != nil {
		if ended != nil {
			rowCanLast(err)
			err = ended
		}
		return nil, fmt.Errorf("take hold %q: %w", name, err)
	}
	if ended != nil {
		giveBack := releaseHold
		if opts.CompareToken {
			giveBack = lapseHold
		}
		giving, end := opts.Clock.WithTimeout(context.WithoutCancel(ctx), takeAnswerBound)
		defer end()
		if _, err := conn.Exec(giving, giveBack, name, holder, write); err != nil {
			rowCanLast(err)
		}
		return nil, fmt.Errorf("take hold %q: %w", name, ended)
	}
	var replaced ReplacedHold
	if previous != nil && *previous != holder {
		replaced = ReplacedHold{Holder: *previous, ExpiresAt: *expiresAt}
	}
	renewing, stop := context.WithCancel(context.Background())
	h := &Hold{
		db:       db,
		name:     name,
		holder:   holder,
		replaced: replaced,
		take:     write,
		opts:     opts,
		stop:     stop,
		done:     make(chan struct{}),
		deadline: sent.Add(opts.TTL - opts.Margin),
		newest:   write,
		lost:     make(chan struct{}),
		write:    write,
	}
	h.mu.Lock()
	h.timer = opts.Clock.AfterFunc(h.deadline.Sub(opts.Clock.Now()), h.expire)
	h.mu.Unlock()
	go h.renew(renewing)
	return h, nil
}

const takeAnswerBound = time.Second

func outlast(ctx context.Context, c clock.Clock, bound time.Duration) (context.Context, context.CancelFunc) {
	longer, end := context.WithCancelCause(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(ctx, func() {
		timer := c.AfterFunc(bound, func() { end(context.Cause(ctx)) })
		<-longer.Done()
		timer.Stop()
	})
	return longer, func() {
		unhook()
		end(nil)
	}
}

// Lost is closed when the hold is no longer this process's to act on: its loss deadline passed, a
// renewal found the row another's, lapsed or gone, a SetToken found it another's or recording a
// write this hold did not make, or Release was called. It is never reopened.
func (h *Hold) Lost() <-chan struct{} { return h.lost }

// TakeID is the id this hold's take recorded in the row (duty_holds.token_write). Every later take of
// the name through TryHold records another, one by the same holder included, and so does a SetToken.
// A build from before token_write takes the name and leaves the id there, so a statement compares
// the holder beside the id: a row that shows both is this take's and no other's.
func (h *Hold) TakeID() uuid.UUID { return h.take }

// Replaced is the other holder's lapsed row that this hold's take replaced, one that Lapse ended among
// them, or zero where the take found no row, as after a Release, or this holder's own.
func (h *Hold) Replaced() ReplacedHold { return h.replaced }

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
//
// A Release or a Lapse after ErrHoldLost leaves a later take of the same holder alone. One that runs
// beside a SetToken that has no answer yet, or after one that ended in another error, still compares
// with the id of that write, since the write can still land: it ends a take that the same holder made
// before that SetToken too. No code of the server calls SetToken on a hold whose holder has taken the
// name again.
func (h *Hold) SetToken(ctx context.Context, token string) error {
	h.tokenMu.Lock()
	defer h.tokenMu.Unlock()
	write := newWriteID()
	h.mu.Lock()
	earlier := h.newest
	h.newest = write
	h.mu.Unlock()
	expected := append([]uuid.UUID{h.write}, h.unanswered...)
	tag, err := h.db.Exec(ctx, setHoldToken, h.name, h.holder, token, expected, write)
	if err != nil {
		h.unanswered = append(h.unanswered, write)
		return fmt.Errorf("set hold %q token: %w", h.name, err)
	}
	if tag.RowsAffected() == 0 {
		h.mu.Lock()
		h.newest = earlier
		h.mu.Unlock()
		h.lose()
		return fmt.Errorf("set hold %q token: %w", h.name, ErrHoldLost)
	}
	h.write, h.unanswered = write, nil
	return nil
}

// end is the shared part of Release and Lapse: it stops the renewal, waits for it to return,
// closes Lost, and sends statement for this hold's name, holder and newest write id, so a row that
// another holder or a later hold of this holder has taken is left alone and wakes nobody. doing names
// the call in the error it wraps.
func (h *Hold) end(ctx context.Context, doing, statement string) error {
	h.stop()
	<-h.done
	h.lose()
	h.mu.Lock()
	newest := h.newest
	h.mu.Unlock()
	if _, err := h.db.Exec(ctx, statement, h.name, h.holder, newest); err != nil {
		return fmt.Errorf("%s hold %q: %w", doing, h.name, err)
	}
	return nil
}

// Release stops the renewal, closes Lost, and deletes the row while it still names this holder,
// notifying HoldReleasedChannel with the name up to its first colon in the same transaction. A row
// that another holder or a later hold of this holder has taken is left alone and wakes nobody, also
// when a Release that ended with an error reaches the database after that take. Calling it again
// repeats only the delete.
func (h *Hold) Release(ctx context.Context) error {
	return h.end(ctx, "release", releaseHold)
}

// Lapse is Release for a holder whose token the next holder must read: it stops the renewal and
// closes Lost as Release does, but keeps the row while it still names this holder, with its expiry
// set to the database's now(), and notifies HoldReleasedChannel in the same transaction. The name
// is free at once, and HoldToken still answers the token, with no time left. A row that another
// holder or a later hold of this holder has taken is left alone, as Release leaves it.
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

// renew renews the hold every Renew until ctx ends or the hold is lost. Each renewal waits at most
// Renew for its answer, and never past the loss deadline, and the renewals tick on a clock.Ticker
// on the hold's clock, whose next tick is armed once this renewal is done. The send time is read
// before the statement leaves, because the database stamps the new expiry no earlier than the
// statement arrives, and only that order keeps the loss deadline Margin ahead of the row's lapse.
//
// The loss deadline bounds a renewal because the one after a renewal that drew no answer starts at
// once, with less than Renew left before the deadline. Past the deadline the hold is lost and
// confirm takes no answer, so a renewal still waiting there, for a connection the pool has not
// freed, could only extend a row whose holder has stopped acting on it: every process, the
// holder too, would stand by that live row until its new expiry.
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
		end := sent.Add(h.opts.Renew)
		if lost := h.Deadline(); lost.Before(end) {
			end = lost
		}
		bounded, cancel := h.opts.Clock.WithDeadline(ctx, end)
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
