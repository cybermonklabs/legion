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
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const holdRenew = 5 * time.Second

// MaxReleaseTimeout is the longest Config.ReleaseTimeout that bounds the holder's release of its
// hold: one renewal interval, holdRenew, the bound a deployment's release runs within. It is
// exported for cmd/dispatch, which refuses a DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT longer than
// it at boot; releaseBound cuts any longer Config.ReleaseTimeout to it.
const MaxReleaseTimeout = holdRenew

var holdOptions = duty.HoldOptions{TTL: 15 * time.Second, Renew: holdRenew, Margin: 2 * time.Second}

const (
	standbyRetry  = 10 * time.Second
	failRetryMax  = time.Minute
	caughtUpEvery = time.Minute
)

var failRetryBackoff = retry.Backoff{Base: rereadFirst, Cap: failRetryMax}

// StandbyRetryBound is standbyRetry, the interval a deployment's standby tries for the hold at,
// for a caller that bounds Config.StandbyRetry by it: a test shortens the retry, never lengthens it.
const StandbyRetryBound = standbyRetry

const (
	fillCaller        = "search text versions fill"
	fillRenewalCaller = "search text versions fill hold renewal"
)

// ReserveLeases reserves the fill's two connections of the lease pool, its own goroutine's and its
// hold's renewal's (store.LeaseCallers.ForAll), and answers the pool they are taken from, which is
// the Config.Leases Run takes. The server reserves them while it wires itself, as every caller of
// the lease pool does, so the count it checks against store.LeasePoolSize is the one the pool is
// sized for.
func ReserveLeases(callers *store.LeaseCallers) (*pgxpool.Pool, error) {
	return callers.ForAll(fillCaller, fillRenewalCaller)
}

// Config is what a serving process runs the fill with (Run).
type Config struct {
	Leases         *pgxpool.Pool
	Horizon        *events.Horizon
	Latency        *sessionanswers.Latency
	Serving        <-chan struct{}
	Events         <-chan struct{}
	Released       <-chan struct{}
	StandbyRetry   time.Duration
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

func (c Config) releaseBound() time.Duration {
	if c.ReleaseTimeout > 0 {
		return min(c.ReleaseTimeout, MaxReleaseTimeout)
	}
	return MaxReleaseTimeout
}

// Run fills search_text_versions under fillHoldName until ctx ends. It waits for cfg.Serving
// (the server is listening and cmd/dispatch's joinRegistry admitted it); it neither writes
// during migrations nor takes a hold in a refused process. A hold rather than a pass lease
// keeps the writing process the same one whose answer reads the fill watches.
//
// A standby tries immediately, on cfg.Released (dispatch_duty_holds) and at standbyRetry
// by default. The holder runs a pass immediately and on cfg.Events (dispatch_events). Each pass
// reads the safe horizon and processes IDs above the cursor up to it. If events remain above
// the horizon, it checks again after rereadFirst, doubling to rereadMax: a rolled-back write
// sends no wake. At rest it sends nothing but hold renewals. A failed pass logs the error
// and retries after rereadFirst, doubling up to failRetryMax.
// After a caught-up pass the spec vector pass (runner.specVectors) first sweeps the hold,
// then processes issue versions the fill replaced. With neither owed it arms no timer.
// It checks the hold in each batch (filler.batch, filler.sweep); losing the hold stops writes.
// A failed spec-vector batch is logged and retried after the next fill pass.
//
// Before each batch it consults sessionanswers.Latency for the answer routes this process
// serves, timed from the handler chain's start. A batch already in flight is not paused;
// sessionanswers.Pause defers the next one using sessionanswers.SlowRead,
// sessionanswers.SlowWithin and sessionanswers.PauseAskEvery.
// In one transaction filler.batch locks or creates search_text_versions_fill, checks the live
// duty_holds row, writes versions, stores reach and advances event_id. A new holder resumes from
// that cursor. A lost hold writes no further batches. A reset clears both tables and the
// spec-vector marks, then starts at event zero with a new token and no reach (events.EventLogWasReset).
// An unreadable event leaves the cursor before it. The bounds are batchEvents, batchBytes and batchBoundsQuery, with
// statementTimeout adjusted for the counted bytes. After a batch the fill rests as long as it ran.
//
// The fill logs hold changes, pauses, log resets and cut bodies; it reports catch-up progress
// at most every progressEvery and reports reach, lag and events behind at most every
// caughtUpEvery. ReserveLeases names its work connection (fillCaller) and distinct renewal
// connection (fillRenewalCaller).
//
// On cancellation the batch in flight commits or rolls back, then the holder releases its hold
// before Run returns. Run returns an error only for invalid configuration.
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
	case cfg.Latency == nil:
		return nil, errors.New("keyword fill: no answers read latency to pause on")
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
	fill.pause = sessionanswers.Pause(cfg.Latency, c.Now, c.Sleep, logger, keywordPauseLines)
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
	bounded, cancel := r.fill.clock.WithTimeout(ctx, holdOptions.Renew)
	defer cancel()
	opts := holdOptions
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
