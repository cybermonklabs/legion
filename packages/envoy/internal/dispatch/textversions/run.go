package textversions

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const holdRenew = 5 * time.Second

const MaxReleaseTimeout = holdRenew

var holdOptions = duty.HoldOptions{TTL: 15 * time.Second, Renew: holdRenew, Margin: 2 * time.Second}

const ShortTestHoldRenewal = 2 * time.Second

const (
	standbyRetry  = 10 * time.Second
	failRetryMax  = time.Minute
	caughtUpEvery = time.Minute
)

var failRetryBackoff = retry.Backoff{Base: rereadFirst, Cap: failRetryMax}

const StandbyRetryBound = standbyRetry

const (
	fillCaller        = "search text versions fill"
	fillRenewalCaller = "search text versions fill hold renewal"
)

func ReserveLeases(callers *store.LeaseCallers) (*pgxpool.Pool, error) {
	return callers.ForAll(fillCaller, fillRenewalCaller)
}

type Config struct {
	Leases         *pgxpool.Pool
	Horizon        *events.Horizon
	LoadSignal     LoadSignal
	PauseBackends  int
	Serving        <-chan struct{}
	Events         <-chan struct{}
	Released       <-chan struct{}
	StandbyRetry   time.Duration
	ShortTestHold  bool
	Logger         *slog.Logger
	ReleaseTimeout time.Duration

	Clock           clock.Clock
	waiting         func(due time.Duration)
	awaitingServing func()
	sweepRows       int
	sweepBytes      int64
	staleMarks      int
	sweepWritten    func(ctx context.Context, tx pgx.Tx, result sweepResult)
}

func (c Config) holdOptions() duty.HoldOptions {
	opts := holdOptions
	if c.ShortTestHold {
		opts.Renew = ShortTestHoldRenewal
		opts.TTL = 3 * ShortTestHoldRenewal
	}
	return opts
}

func (c Config) releaseBound() time.Duration {
	renew := c.holdOptions().Renew
	if c.ReleaseTimeout > 0 {
		return min(c.ReleaseTimeout, renew)
	}
	return renew
}

func Run(ctx context.Context, cfg Config) error {
	r, err := newRunner(cfg)
	if err != nil {
		return err
	}
	r.run(ctx)
	return nil
}

type runner struct {
	cfg        Config
	fill       *filler
	caughtUpAt time.Time
}

func newRunner(cfg Config) (*runner, error) {
	switch {
	case cfg.Leases == nil:
		return nil, errors.New("keyword fill: no lease pool to take the hold on")
	case cfg.Horizon == nil:
		return nil, errors.New("keyword fill: no event horizon to read the log up to")
	case cfg.LoadSignal == nil:
		return nil, errors.New("keyword fill: no database load signal to pause on")
	case cfg.PauseBackends < 1:
		return nil, errors.New("keyword fill: pause bound must be a positive backend count")
	case cfg.Serving == nil:
		return nil, errors.New("keyword fill: no channel that says the process serves")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	c := cfg.Clock
	if c == nil {
		c = clock.Real()
	}
	fill := newFiller(cfg.Leases, cfg.Horizon, c, 0, versions.HeadForm)
	fill.logger = logger
	fill.holder = uuid.New()
	pause := &pauser{signal: cfg.LoadSignal, bound: cfg.PauseBackends, clock: c, logger: logger}
	fill.pause = pause.waitUntilBelowBound
	fill.kept = map[string]struct{}{}
	fill.maxSweepRows = cmp.Or(cfg.sweepRows, sweepRows)
	fill.maxSweepBytes = cmp.Or(cfg.sweepBytes, sweepBytes)
	fill.maxStaleMarks = cmp.Or(cfg.staleMarks, sweepStaleMarks)
	fill.sweepWritten = cfg.sweepWritten
	return &runner{cfg: cfg, fill: fill}, nil
}

const (
	tookHoldMessage     = "dispatch: the keyword fill took its hold; this process fills the keyword table"
	standingByMessage   = "dispatch: another process holds the keyword fill's hold; standing by"
	lostHoldMessage     = "dispatch: the keyword fill's hold is lost; it writes nothing more and stands by"
	releasedHoldMessage = "dispatch: the keyword fill released its hold"
	caughtUpMessage     = "dispatch: the keyword fill is caught up"
)

func (r *runner) run(ctx context.Context) {
	if r.cfg.awaitingServing != nil {
		r.cfg.awaitingServing()
	}
	select {
	case <-ctx.Done():
		return
	case <-r.cfg.Serving:
	}
	for {
		hold := r.standBy(ctx)
		if hold == nil {
			return
		}
		r.fill.logger.Info(tookHoldMessage, "holder", r.fill.holder)
		r.fillUnder(ctx, hold)
		if ctx.Err() != nil {
			r.release(hold)
			return
		}
		r.fill.logger.Warn(lostHoldMessage, "holder", r.fill.holder)
		r.end(hold)
	}
}

func (r *runner) standBy(ctx context.Context) *duty.Hold {
	interval := standbyRetry
	if r.cfg.StandbyRetry > 0 {
		interval = r.cfg.StandbyRetry
	}
	ticker := clock.NewTicker(r.fill.clock, interval, false)
	defer ticker.Stop()
	said, ticked := false, false
	for {
		hold, err := r.tryHold(ctx)
		switch {
		case hold != nil:
			return hold
		case err != nil:
			if ctx.Err() == nil {
				r.fill.logger.Error("dispatch: the keyword fill could not try for its hold", "holder", r.fill.holder, "error", err)
			}
		case !said:
			r.fill.logger.Info(standingByMessage, "holder", r.fill.holder)
			said = true
		}
		if ticked {
			ticker.Next()
			ticked = false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.cfg.Released:
		case <-ticker.C():
			ticker.Took()
			ticked = true
		}
	}
}

func (r *runner) tryHold(ctx context.Context) (*duty.Hold, error) {
	opts := r.cfg.holdOptions()
	bounded, cancel := r.fill.clock.WithTimeout(ctx, opts.Renew)
	defer cancel()
	opts.Clock = r.fill.clock
	return duty.TryHold(bounded, r.cfg.Leases, fillHoldName, r.fill.holder, opts)
}

func (r *runner) fillUnder(ctx context.Context, hold *duty.Hold) {
	held, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-hold.Lost():
			stop()
		case <-held.Done():
		}
	}()
	select {
	case <-r.cfg.Events:
	default:
	}
	pass := &specVectorPass{}
	var reread, failWait time.Duration
	for {
		safe, err := r.fill.pass(held)
		if ctx.Err() != nil || r.lost(held, hold, err) {
			return
		}
		var due time.Duration
		woken := true
		if err != nil {
			failWait = failRetryBackoff.Next(failWait)
			r.fill.logger.Error("dispatch: the keyword fill's pass failed; it tries again", "retry_in", failWait, "error", err)
			due, woken = failWait, false
		} else {
			failWait = 0
			r.caughtUp(held)
			if r.fill.heldBelow(safe) {
				reread = rereadBackoff.Next(reread)
				due = reread
			} else {
				reread = 0
			}
			var until time.Time
			if due > 0 {
				until = r.fill.clock.Now().Add(due)
			}
			fillFirst, err := r.specVectors(held, pass, until)
			if ctx.Err() != nil || r.lost(held, hold, err) {
				return
			}
			if err != nil {
				r.fill.logger.Error("dispatch: a batch of the keyword spec vector pass failed; it tries again after the fill's next pass", "error", err)
			}
			if fillFirst {
				continue
			}
			if due > 0 {
				if due = until.Sub(r.fill.clock.Now()); due <= 0 {
					continue
				}
			}
		}
		if !r.await(held, due, woken) {
			return
		}
	}
}

func (r *runner) lost(held context.Context, hold *duty.Hold, err error) bool {
	return held.Err() != nil || errors.Is(err, duty.ErrHoldLost) ||
		(err != nil && !r.fill.clock.Now().Before(hold.Deadline()))
}

func (r *runner) await(held context.Context, due time.Duration, woken bool) bool {
	var timer <-chan time.Time
	if due > 0 {
		t := r.fill.clock.NewTimer(due)
		defer t.Stop()
		timer = t.C()
	}
	var events <-chan struct{}
	if woken {
		events = r.cfg.Events
	}
	if r.cfg.waiting != nil {
		r.cfg.waiting(due)
	}
	select {
	case <-held.Done():
		return false
	case <-timer:
	case <-events:
	}
	return true
}

const caughtUpQuery = `select f.event_id, f.reach, (extract(epoch from now() - f.reach) * 1000)::bigint,
       coalesce((select max(e.id) from public.events e), 0)
  from public.search_text_versions_fill f
 where f.id = 1`

func (r *runner) caughtUp(ctx context.Context) {
	now := r.fill.clock.Now()
	if !r.caughtUpAt.IsZero() && now.Sub(r.caughtUpAt) < caughtUpEvery {
		return
	}
	var cursor, newest int64
	var reach *time.Time
	var lagMillis *int64
	if err := r.cfg.Leases.QueryRow(ctx, caughtUpQuery).Scan(&cursor, &reach, &lagMillis, &newest); err != nil {
		if ctx.Err() == nil {
			r.fill.logger.Warn("dispatch: the keyword fill could not read where it stands", "error", err)
		}
		return
	}
	r.caughtUpAt = now
	attributes := []any{"cursor", cursor, "newest_event", newest, "events_behind", newest - cursor}
	if reach != nil && lagMillis != nil {
		attributes = append(attributes, "reach", *reach, "lag", time.Duration(*lagMillis)*time.Millisecond)
	}
	r.fill.logger.Info(caughtUpMessage, attributes...)
}

func (r *runner) release(hold *duty.Hold) {
	select {
	case <-hold.Lost():
		r.end(hold)
		return
	default:
	}
	if r.end(hold) {
		r.fill.logger.Info(releasedHoldMessage, "holder", r.fill.holder)
	}
}

func (r *runner) end(hold *duty.Hold) bool {
	releasing, cancel := r.fill.clock.WithTimeout(context.Background(), r.cfg.releaseBound())
	defer cancel()
	if err := hold.Release(releasing); err != nil {
		r.fill.logger.Error("dispatch: the keyword fill could not release its hold", "holder", r.fill.holder, "error", err)
		return false
	}
	return true
}
