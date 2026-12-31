package events

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	eventRelayCoalesce = 2 * time.Millisecond
	EventRelayRetry    = time.Second
	eventRelayGapMin   = 10 * time.Millisecond
	eventRelayGapMax   = 250 * time.Millisecond
	relayLagEvery      = time.Second
)

const RelayLagMeasurement = "dispatch: event stream relay lag behind the head"

const EventsChannel = "dispatch_events"

type eventGapReread struct {
	first time.Duration
	clock clock.Clock
	timer clock.Timer
	now   bool
	wait  time.Duration
	safe  int64
	held  bool
	eager bool
}

var gapRereadNow = func() <-chan time.Time {
	now := make(chan time.Time)
	close(now)
	return now
}()

func (g *eventGapReread) schedule(safe int64, gap Gap) {
	g.stop()
	if gap == GapNone {
		g.wait, g.held, g.eager = 0, false, false
		return
	}
	backoff := eventGapBackoff(g.first)
	moved := g.wait == 0 || safe != g.safe
	g.safe = safe
	if gap == GapUnproven && moved {
		g.now, g.wait, g.held, g.eager = true, backoff.Next(0), false, true
		return
	}
	if moved || !g.held {
		g.wait, g.eager = backoff.Next(0), true
	} else {
		g.wait, g.eager = backoff.Next(g.wait), false
	}
	g.held = true
	g.timer = cmp.Or[clock.Clock](g.clock, clock.Real()).NewTimer(g.wait)
}

func eventGapBackoff(first time.Duration) retry.Backoff {
	return retry.Backoff{Base: cmp.Or(first, eventRelayGapMin), Cap: eventRelayGapMax}
}

func (g *eventGapReread) stop() {
	g.now = false
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
}

func (g *eventGapReread) due() <-chan time.Time {
	switch {
	case g.now:
		return gapRereadNow
	case g.timer != nil:
		return g.timer.C()
	}
	return nil
}

type RelayedEvent struct {
	Event   model.Event
	Encoded []byte
}

// RelayDeps is what the relay takes from the process that runs it.
// Horizon answers the process's one Horizon, asked for only once the relay has work, and Marks are
// the marks its other readers add to. BootMark closes once the process's boot mark is in Marks or
// could not be taken; nil is a process that takes none.
// ReadLog answers at most limit events with IDs above after and at most through, in ID order: page
// as the ordered feed hands them on, and stored as their writers stored them.
// ReadAhead answers, as stored, in ID order and from one statement, at most limit committed events
// with IDs above after, and each committed event whose ID is in ids. Past its context's end it
// returns only once PostgreSQL has ended its statement, or the relay's lifetime has ended.
// Each also answers the identity of the log it read, from the statement that read the events (OnLog),
// and does so where it finds none.
// PageLimit is the most the relay asks either for. Encode is the frame an event is sent as, Log the
// logger of the relay's lag lines, asked for at each line, and ShuttingDown the error Subscribe
// answers once the relay has closed.
type RelayDeps struct {
	Pool         *store.Pool
	Horizon      func() *Horizon
	Marks        *EventMarks
	BootMark     <-chan struct{}
	ReadLog      func(ctx context.Context, after, through int64, limit int) (page, stored []model.Event, log string, err error)
	ReadAhead    func(ctx context.Context, after int64, ids []int64, limit int) (found []model.Event, log string, err error)
	Encode       func(event model.Event) ([]byte, error)
	PageLimit    int
	Log          func() *slog.Logger
	ShuttingDown error
}

type EventStreamRelay struct {
	deps     RelayDeps
	lifetime context.Context

	dial                  func(ctx context.Context) (*pgx.Conn, error)
	coalesce, gapFallback time.Duration
	clock                 clock.Clock
	aroundPage            func() (ended func())
	aroundRead            func() (ended func())
	afterRead             func(safe int64, gap Gap)
	lagEvery              time.Duration
	gapLimit, keptLimit   int
	counts                readAheadCounts

	running duty.Work

	mu         sync.Mutex
	starting   chan struct{}
	startsRead int
	generation *relayGeneration
	// A read ahead can outlast the generation that began it, and only one may run.
	readingAhead bool
}

type relayGeneration struct {
	stop   context.CancelFunc
	ended  <-chan struct{}
	stream *Stream[RelayedEvent]
	wake   chan struct{}

	committed *Stream[model.Event]
	ahead     *readAheadState

	log         string
	cursor      int64
	cursorAt    time.Time
	subscribers int
	lagLoggedAt time.Time
	behindSince time.Time
}

func NewEventStreamRelay(deps RelayDeps, lifetime context.Context) *EventStreamRelay {
	return &EventStreamRelay{deps: deps, lifetime: lifetime}
}

type RelaySubscription struct {
	Events <-chan RelayedEvent
	Ended  <-chan struct{}
	Head   int64
	HeadAt time.Time
	Wake   func()
	Cancel func()
}

func (r *EventStreamRelay) Subscribe(ctx context.Context, buffer int) (RelaySubscription, error) {
	var subscription RelaySubscription
	err := r.join(ctx, func(g *relayGeneration) {
		feed, unsubscribe := g.stream.Subscribe(buffer)
		subscription = RelaySubscription{
			Events: feed, Ended: g.ended, Head: g.cursor, HeadAt: g.cursorAt,
			Wake: func() { signal(g.wake) }, Cancel: r.countLocked(g, unsubscribe),
		}
	})
	return subscription, err
}

func (r *EventStreamRelay) join(ctx context.Context, subscribeLocked func(g *relayGeneration)) error {
	for {
		r.mu.Lock()
		if r.running.Stopped() || r.lifetime.Err() != nil {
			r.mu.Unlock()
			return r.deps.ShuttingDown
		}
		if g := r.generation; g != nil {
			defer r.mu.Unlock()
			subscribeLocked(g)
			return nil
		}
		if starting := r.starting; starting != nil {
			r.mu.Unlock()
			select {
			case <-starting:
				continue
			case <-ctx.Done():
				return fmt.Errorf("wait for the event stream relay to start: %w", ctx.Err())
			}
		}
		if !r.running.Begin(1) {
			r.mu.Unlock()
			return r.deps.ShuttingDown
		}
		defer r.running.Done()
		starting := make(chan struct{})
		r.starting = starting
		r.mu.Unlock()

		startCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(r.lifetime, cancel)()
		log, cursor, cursorAt, err := r.firstRelayPosition(startCtx, func() {
			r.mu.Lock()
			r.startsRead++
			r.mu.Unlock()
		})

		r.mu.Lock()
		defer r.mu.Unlock()
		r.starting = nil
		close(starting)
		if r.lifetime.Err() != nil {
			return r.deps.ShuttingDown
		}
		if err != nil {
			return fmt.Errorf("read the event stream relay's cursor: %w", err)
		}
		if !r.running.Begin(2) {
			return r.deps.ShuttingDown
		}
		subscribeLocked(r.startLocked(log, cursor, cursorAt))
		return nil
	}
}

func (r *EventStreamRelay) countLocked(g *relayGeneration, unsubscribe func()) (cancel func()) {
	g.subscribers++
	return sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		unsubscribe()
		g.subscribers--
		if g.subscribers == 0 && r.generation == g {
			r.generation = nil
			g.stop()
		}
	})
}

func (r *EventStreamRelay) startLocked(log string, cursor int64, cursorAt time.Time) *relayGeneration {
	runCtx, stop := context.WithCancel(r.lifetime)
	g := &relayGeneration{
		stop:      stop,
		ended:     runCtx.Done(),
		stream:    NewStream[RelayedEvent](),
		wake:      make(chan struct{}, 1),
		committed: NewStream[model.Event](),
		log:       log,
		cursor:    cursor,
		cursorAt:  cursorAt,
	}
	dial := r.dial
	if dial == nil {
		dial = func(ctx context.Context) (*pgx.Conn, error) {
			return r.deps.Pool.Dedicated(ctx, store.RelayListenerApplicationName)
		}
	}
	listener := &pglisten.Listener{
		Owner:       "dispatch",
		Dial:        dial,
		Channels:    []string{EventsChannel},
		Clock:       r.clock,
		OnConnected: g.onConnected,
		OnNotify:    g.onNotify,
	}
	go func() { defer r.running.Done(); listener.Run(runCtx) }()
	go func() { defer r.running.Done(); r.run(runCtx, g) }()
	r.generation = g
	return g
}

func (r *EventStreamRelay) Wait() {
	r.mu.Lock()
	r.running.Stop()
	r.mu.Unlock()
	r.running.Wait()
}

func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (r *EventStreamRelay) endLocked(g *relayGeneration) {
	if r.generation == g {
		r.generation = nil
	}
	g.stop()
	g.stream.CloseAll()
	g.committed.CloseAll()
}

func (g *relayGeneration) onNotify(_, _ string) { signal(g.wake) }

func (g *relayGeneration) onConnected() { signal(g.wake) }

func (r *EventStreamRelay) run(ctx context.Context, g *relayGeneration) {
	timers := cmp.Or[clock.Clock](r.clock, clock.Real())
	gaps := eventGapReread{first: r.gapFallback, clock: timers}
	defer gaps.stop()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		g.committed.CloseAll()
	}()
	for {
		checkReset := true
		select {
		case <-ctx.Done():
			return
		case <-g.wake:
			if !gaps.eager && timers.Sleep(ctx, r.window()) != nil {
				return
			}
		case <-gaps.due():
			checkReset = false
			if gaps.eager {
				select {
				case <-g.wake:
					checkReset = true
				default:
				}
			}
		}
		gaps.stop()
		var ended func()
		if r.aroundRead != nil {
			ended = r.aroundRead()
		}
		started := timers.Now()
		safe, gap, ok := r.read(ctx, g, checkReset)
		for !ok {
			r.measureLag(g, timers.Now(), timers.Now().Sub(started))
			if timers.Sleep(ctx, EventRelayRetry) != nil {
				if ended != nil {
					ended()
				}
				return
			}
			safe, gap, ok = r.read(ctx, g, checkReset)
		}
		if ended != nil {
			ended()
		}
		gaps.schedule(safe, gap)
		r.measureLag(g, timers.Now(), timers.Now().Sub(started))
		r.readAhead(ctx, g, checkReset)
		if r.afterRead != nil {
			r.afterRead(safe, gap)
		}
	}
}

func (r *EventStreamRelay) read(ctx context.Context, g *relayGeneration, checkReset bool) (safe int64, gap Gap, ok bool) {
	tracked := poolguard.WithTransactionTracking(ctx)
	horizon := r.deps.Horizon()
	if checkReset {
		if reset, ok := r.resetCursor(tracked, g); reset || !ok {
			return 0, GapNone, ok
		}
	}
	if _, err := horizon.Safe(tracked); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the event stream relay could not observe the event log's safe horizon; retrying", "error", err)
		}
		return 0, GapNone, false
	}
	safe, log := horizon.ProvenLog()
	for {
		if log != g.log {
			r.endReset(g)
			return 0, GapNone, true
		}
		cursor, _ := r.at(g)
		if cursor >= safe {
			return safe, gapAbove(horizon, safe), true
		}
		var committed, stored []model.Event
		var err error
		committed, stored, log, err = r.page(tracked, cursor, safe)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: the event stream relay could not read the committed events; retrying", "error", err)
			}
			return 0, GapNone, false
		}
		if log != g.log {
			continue
		}
		if len(committed) == 0 {
			return safe, gapAbove(horizon, safe), true
		}
		relayed := make([]RelayedEvent, len(committed))
		for index, event := range committed {
			encoded, err := r.deps.Encode(event)
			if err != nil {
				slog.Warn("dispatch: the event stream relay could not encode a committed event; retrying", "id", event.ID, "error", err)
				return 0, GapNone, false
			}
			relayed[index] = RelayedEvent{Event: event, Encoded: encoded}
		}
		r.publish(g, relayed, stored)
	}
}

func gapAbove(horizon *Horizon, safe int64) Gap {
	if gap := horizon.Gap(); gap != GapNone || !horizon.HeldBack(safe) {
		return gap
	}
	return GapHeld
}

func (r *EventStreamRelay) page(ctx context.Context, after, through int64) (page, stored []model.Event, log string, err error) {
	if r.aroundPage != nil {
		if ended := r.aroundPage(); ended != nil {
			defer ended()
		}
	}
	page, stored, log, err = r.deps.ReadLog(ctx, after, through, r.deps.PageLimit)
	if err == nil {
		err = knownEventLog(log)
	}
	return page, stored, log, err
}

func (r *EventStreamRelay) publish(g *relayGeneration, page []RelayedEvent, stored []model.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, event := range page {
		g.stream.Publish(event)
		if g.committed.SubscriberCount() > 0 && !g.ahead.has(event.Event.ID) {
			r.counts.ordered.Inc()
			g.committed.Publish(stored[index])
		}
	}
	last := page[len(page)-1].Event
	g.cursor, g.cursorAt = last.ID, last.CreatedAt
}

func (r *EventStreamRelay) resetCursor(ctx context.Context, g *relayGeneration) (reset, ok bool) {
	cursor, at := r.at(g)
	maxID, cursorAt, err := EventCursorCheck(ctx, r.deps.Pool, cursor)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the event stream relay could not check its cursor against the event log; retrying", "error", err)
		}
		return false, false
	}
	if !EventLogWasReset(cursor, at, maxID, cursorAt) {
		return false, true
	}
	r.deps.Horizon().Reset()
	r.endReset(g)
	return true, true
}

func (r *EventStreamRelay) endReset(g *relayGeneration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endResetLocked(g)
}

func (r *EventStreamRelay) endResetLocked(g *relayGeneration) {
	r.endLocked(g)
	slog.Warn("dispatch: the event log was reset; the event stream relay ended its open subscriptions", "cursor", g.cursor)
}

func (r *EventStreamRelay) at(g *relayGeneration) (int64, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return g.cursor, g.cursorAt
}

func (r *EventStreamRelay) measureLag(g *relayGeneration, now time.Time, read time.Duration) {
	cursor, _ := r.at(g)
	horizon := r.deps.Horizon()
	newest := horizon.Newest()
	if newest < cursor {
		g.behindSince = time.Time{}
		return
	}
	switch {
	case newest == cursor:
		g.behindSince = time.Time{}
	case g.behindSince.IsZero():
		g.behindSince = now
	}
	if !g.lagLoggedAt.IsZero() && now.Sub(g.lagLoggedAt) < cmp.Or(r.lagEvery, relayLagEvery) {
		return
	}
	g.lagLoggedAt = now
	lagMs := int64(0)
	if !g.behindSince.IsZero() {
		lagMs = now.Sub(g.behindSince).Milliseconds()
	}
	r.deps.Log().Info(RelayLagMeasurement,
		"lag_ms", lagMs, "lag_ids", newest-cursor, "read_ms", read.Milliseconds(),
		"cursor", cursor, "safe_horizon", horizon.Proven(), "newest", newest)
}

func (r *EventStreamRelay) window() time.Duration {
	if r.coalesce == 0 {
		return eventRelayCoalesce
	}
	return r.coalesce
}

func (r *EventStreamRelay) firstRelayPosition(ctx context.Context, read func()) (log string, cursor int64, cursorAt time.Time, err error) {
	log, err = eventLogIdentity(ctx, r.deps.Pool)
	for err == nil {
		if cursor, cursorAt, err = r.firstRelayCursor(ctx, read); err != nil {
			break
		}
		began := log
		if log, err = eventLogIdentity(ctx, r.deps.Pool); err == nil && log == began {
			return log, cursor, cursorAt, nil
		}
	}
	return "", 0, time.Time{}, err
}

func (r *EventStreamRelay) firstRelayCursor(ctx context.Context, read func()) (int64, time.Time, error) {
	pool := r.deps.Pool
	floor, err := r.firstRelayFloor(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	newest, gaps, err := eventLogGapsAbove(ctx, pool, floor)
	if err != nil {
		return 0, time.Time{}, err
	}
	read()
	if _, err := r.deps.Horizon().Await(ctx); err != nil {
		return 0, time.Time{}, err
	}
	through := newest
	if len(gaps.from) > 0 {
		late, err := firstEventInGaps(ctx, pool, gaps)
		if err != nil {
			return 0, time.Time{}, err
		}
		if late > 0 {
			through = late - 1
		}
	}
	return lastEventThrough(ctx, pool, through)
}

func (r *EventStreamRelay) firstRelayFloor(ctx context.Context) (int64, error) {
	if r.deps.BootMark != nil {
		select {
		case <-r.deps.BootMark:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	floor, ok, _, err := r.deps.Marks.WriterFloor(ctx, r.deps.Horizon())
	if err != nil {
		return 0, err
	}
	if !ok && floor == 0 {
		slog.Warn("dispatch: the event stream relay's start reads the whole event log: an event insert of this database has been open since before every mark it keeps, and no horizon is proven or persisted")
	}
	return floor, nil
}

type eventLogGaps struct {
	from, to []int64
}

func eventLogGapsAbove(ctx context.Context, q store.Queryer, floor int64) (int64, eventLogGaps, error) {
	var newest int64
	var gaps eventLogGaps
	err := q.QueryRow(ctx, `
		with ids as (
			select id, coalesce(lag(id) over (order by id), $1) as prev from events where id > $1
		)
		select (select coalesce(max(id), 0) from events),
			coalesce(array_agg(prev + 1 order by id) filter (where id > prev + 1), '{}'),
			coalesce(array_agg(id - 1 order by id) filter (where id > prev + 1), '{}')
		from ids
	`, floor).Scan(&newest, &gaps.from, &gaps.to)
	if err == nil && floor > newest {
		return eventLogGapsAbove(ctx, q, 0)
	}
	return newest, gaps, err
}

func firstEventInGaps(ctx context.Context, q store.Queryer, gaps eventLogGaps) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `
		select coalesce(min(e.id), 0)
		from unnest($1::bigint[], $2::bigint[]) as gap(first, last)
		join events e on e.id between gap.first and gap.last
	`, gaps.from, gaps.to).Scan(&id)
	return id, err
}

func lastEventThrough(ctx context.Context, q store.Queryer, through int64) (int64, time.Time, error) {
	var id int64
	var at time.Time
	err := q.QueryRow(ctx, `select id, created_at from events where id <= $1 order by id desc limit 1`, through).Scan(&id, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	return id, at, err
}
