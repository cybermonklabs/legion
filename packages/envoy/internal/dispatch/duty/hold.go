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

const HoldReleasedChannel = "dispatch_duty_holds"

type Holds interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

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

type Hold struct {
	db     Holds
	name   string
	holder uuid.UUID
	take   uuid.UUID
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
		take:     write,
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

func (h *Hold) Lost() <-chan struct{} { return h.lost }

// TakeID is the id this hold's take recorded in the row (duty_holds.token_write). Every later take of
// the name through TryHold records another, one by the same holder included, and so does a SetToken.
// A build from before token_write takes the name and leaves the id there, so a statement compares
// the holder beside the id: a row that shows both is this take's and no other's.
func (h *Hold) TakeID() uuid.UUID { return h.take }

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

func (h *Hold) Release(ctx context.Context) error {
	return h.end(ctx, "release", releaseHold)
}

func (h *Hold) Lapse(ctx context.Context) error {
	return h.end(ctx, "lapse", lapseHold)
}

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
