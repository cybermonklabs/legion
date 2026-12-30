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
// ReadLog answers at most limit events with IDs above after and at most through, in ID order.
// ReadAhead answers, in ID order and from one statement, at most limit committed events with IDs
// above after, and each committed event whose ID is in gaps.
// Both answer none if the event at anchor was not created at anchorAt: the log was reset under the
// relay. An anchor of 0, while the relay has seen no event of the log, guards nothing.
// PageLimit is the most the relay asks either for. Encode is the frame an event is sent as, Log the
// logger of the relay's lag lines, asked for at each line, and ShuttingDown the error Subscribe
// answers once the relay has closed.
type RelayDeps struct {
	Pool         *store.Pool
	Horizon      func() *Horizon
	Marks        *EventMarks
	BootMark     <-chan struct{}
	ReadLog      func(ctx context.Context, after, through int64, limit int, anchor int64, anchorAt time.Time) ([]model.Event, error)
	ReadAhead    func(ctx context.Context, after int64, gaps []int64, limit int, anchor int64, anchorAt time.Time) ([]model.Event, error)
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
}

type relayGeneration struct {
	stop   context.CancelFunc
	ended  <-chan struct{}
	stream *Stream[RelayedEvent]
	wake   chan struct{}

	committed    *Stream[model.Event]
	ahead        *readAheadState
	readingAhead bool

	cursor      int64
	cursorAt    time.Time
	anchor      int64
	anchorAt    time.Time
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
		starting := make(chan struct{})
		r.starting = starting
		r.mu.Unlock()

		cursor, cursorAt, err := r.firstRelayCursor(ctx, func() {
			r.mu.Lock()
			r.startsRead++
			r.mu.Unlock()
		})

		r.mu.Lock()
		r.starting = nil
		close(starting)
		if err != nil {
			r.mu.Unlock()
			return fmt.Errorf("read the event stream relay's cursor: %w", err)
		}
		if r.lifetime.Err() != nil || !r.running.Begin(2) {
			r.mu.Unlock()
			return r.deps.ShuttingDown
		}
		subscribeLocked(r.startLocked(cursor, cursorAt))
		r.mu.Unlock()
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

func (r *EventStreamRelay) startLocked(cursor int64, cursorAt time.Time) *relayGeneration {
	runCtx, stop := context.WithCancel(r.lifetime)
	g := &relayGeneration{
		stop:      stop,
		ended:     runCtx.Done(),
		stream:    NewStream[RelayedEvent](),
		wake:      make(chan struct{}, 1),
		committed: NewStream[model.Event](),
		cursor:    cursor,
		cursorAt:  cursorAt,
		anchor:    cursor,
		anchorAt:  cursorAt,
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
		r.readAhead(ctx, g, safe, checkReset)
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
	safe, err := horizon.Safe(tracked)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the event stream relay could not observe the event log's safe horizon; retrying", "error", err)
		}
		return 0, GapNone, false
	}
	for {
		cursor, anchor, anchorAt := r.at(g)
		if cursor >= safe {
			return safe, horizon.Gap(), true
		}
		committed, err := r.page(tracked, cursor, safe, anchor, anchorAt)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: the event stream relay could not read the committed events; retrying", "error", err)
			}
			return 0, GapNone, false
		}
		if len(committed) == 0 {
			if reset, ok := r.resetCursor(tracked, g); reset || !ok {
				return 0, GapNone, ok
			}
			return safe, horizon.Gap(), true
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
		if r.publish(g, relayed, anchor) && len(committed) < r.deps.PageLimit {
			return safe, horizon.Gap(), true
		}
	}
}

func (r *EventStreamRelay) page(ctx context.Context, after, through, anchor int64, anchorAt time.Time) ([]model.Event, error) {
	if r.aroundPage != nil {
		if ended := r.aroundPage(); ended != nil {
			defer ended()
		}
	}
	return r.deps.ReadLog(ctx, after, through, r.deps.PageLimit, anchor, anchorAt)
}

func (r *EventStreamRelay) publish(g *relayGeneration, page []RelayedEvent, anchor int64) (published bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g.anchor != anchor {
		return false
	}
	handing := g.committed.SubscriberCount() > 0
	for _, event := range page {
		g.stream.Publish(event)
		if handing && !g.ahead.has(event.Event.ID) {
			r.counts.ordered.Inc()
			g.committed.Publish(event.Event)
		}
	}
	last := page[len(page)-1].Event
	g.cursor, g.cursorAt = last.ID, last.CreatedAt
	g.anchor, g.anchorAt = last.ID, last.CreatedAt
	return true
}

func (r *EventStreamRelay) resetCursor(ctx context.Context, g *relayGeneration) (reset, ok bool) {
	cursor, anchor, anchorAt := r.at(g)
	maxID, foundAt, err := EventCursorCheck(ctx, r.deps.Pool, anchor)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the event stream relay could not check its cursor against the event log; retrying", "error", err)
		}
		return false, false
	}
	if !EventLogWasReset(anchor, anchorAt, maxID, foundAt) {
		return false, true
	}
	r.resetEventHorizon()
	r.mu.Lock()
	r.endLocked(g)
	r.mu.Unlock()
	slog.Warn("dispatch: the event log was reset; the event stream relay forgot its horizon and ended its open subscriptions",
		"cursor", cursor, "newest", maxID)
	return true, true
}

func (r *EventStreamRelay) at(g *relayGeneration) (cursor, anchor int64, anchorAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return g.cursor, g.anchor, g.anchorAt
}

func (r *EventStreamRelay) measureLag(g *relayGeneration, now time.Time, read time.Duration) {
	cursor, _, _ := r.at(g)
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

func (r *EventStreamRelay) resetEventHorizon() {
	r.deps.Horizon().Reset()
	r.deps.Marks.forget()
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
