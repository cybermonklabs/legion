package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	horizonPendingLimit     = 1024
	horizonBackoffMin       = 10 * time.Millisecond
	horizonBackoffMax       = 250 * time.Millisecond
	horizonAwaitFailFor     = 10 * time.Second
	horizonStallAfter       = 5 * time.Second
	horizonWarnEvery        = 30 * time.Second
	StallWarning            = "dispatch: event horizon held back by an open transaction; live event readers wait for it"
	horizonDiagnosisTimeout = 2 * time.Second
	horizonPersistEvery     = time.Second
	horizonPersistTimeout   = 2 * time.Second
	horizonObservationBound = 10 * time.Second
	horizonLagEvery         = time.Second
	LagMeasurement          = "dispatch: event horizon lag behind the head"
)

var horizonBackoff = retry.Backoff{Base: horizonBackoffMin, Cap: horizonBackoffMax}

const persistHorizonSQL = `
	insert into event_horizon (id, safe, safe_at)
	select 1, e.id, e.created_at from public.events e where e.id = $1 and e.created_at = $2
	on conflict (id) do update set safe = excluded.safe, safe_at = excluded.safe_at, updated_at = now()
	where event_horizon.safe < excluded.safe
		or not exists (select 1 from public.events e where e.id = event_horizon.safe and e.created_at = event_horizon.safe_at)
`

const persistedHorizonSQL = `
	select coalesce((select h.safe from event_horizon h
		join public.events e on e.id = h.safe and e.created_at = h.safe_at
		where h.id = 1), 0)
`

var StallHolderSQL = "with" + eventWritersFrom("pg_locks", "pg_snapshot_xmax(pg_current_snapshot())") + `
	select kind, pid, started, state, application_name, database, query from (
		select 'backend' as kind, a.pid, a.xact_start as started, coalesce(a.state, '') as state,
			coalesce(a.application_name, '') as application_name, coalesce(a.datname::text, '') as database,
			left(coalesce(a.query, ''), 90) as query, w.xid
		from writers w join pg_stat_activity a on a.pid = w.pid
		union all
		select 'prepared', 0, p.prepared, 'prepared', '', p.database::text,
			left('prepared transaction ' || p.gid || ' owned by ' || p.owner::text, 90), w.xid
		from writers w join pg_prepared_xacts p on p.transaction::text::numeric = mod(w.xid, 4294967296)
		where w.pid is null and p.database = current_database()
	) holder
	order by xid nulls first
	limit 1
`

type HorizonConn interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	Release()
}

type HorizonDB[C HorizonConn] interface {
	Acquire(ctx context.Context) (C, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type Horizon struct {
	db interface {
		SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
		QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	}
	acquire func(ctx context.Context) (HorizonConn, error)

	clock                    clock.Clock
	stallAfter               time.Duration
	warnEvery                time.Duration
	logger                   *slog.Logger
	afterObservationParked   func()
	afterObservationBoundary func()
	afterObservationStarted  func()
	beforeOwnRunAwaited      func()

	mu              sync.Mutex
	generation      uint64
	started         uint64
	inFlight        *horizonFlight
	ended           *horizonFlight
	safe            int64
	safeThrough     uint64
	safeAt          time.Time
	newest          int64
	recorded        uint64
	pending         []horizonObservation
	warnedAt        time.Time
	failWarnedAt    time.Time
	passWarnedAt    time.Time
	lagLoggedAt     time.Time
	diagnosing      bool
	name            string
	persist         bool
	persistedSafe   int64
	persistedAt     time.Time
	persisting      bool
	persistWarnedAt time.Time
}

type horizonObservation struct {
	number     uint64
	newest     int64
	newestAt   time.Time
	xid        uint64
	selfProven bool
	at         time.Time
}

func NewHorizon[C HorizonConn](db HorizonDB[C]) *Horizon {
	return &Horizon{
		db: db,
		acquire: func(ctx context.Context) (HorizonConn, error) {
			conn, err := db.Acquire(ctx)
			if err != nil {
				return nil, err
			}
			return conn, nil
		},
		clock:      clock.Real(),
		stallAfter: horizonStallAfter,
		warnEvery:  horizonWarnEvery,
		name:       "events",
	}
}

func (h *Horizon) Named(name string) *Horizon {
	h.name = name
	return h
}

type Gap int

const (
	GapNone Gap = iota
	GapUnproven
	GapHeld
)

func (h *Horizon) PersistProven() { h.persist = true }

func (h *Horizon) SetStallWarning(stallAfter, warnEvery time.Duration) {
	if stallAfter > 0 {
		h.stallAfter = stallAfter
	}
	if warnEvery > 0 {
		h.warnEvery = warnEvery
	}
}

func (h *Horizon) Persisted(ctx context.Context) (int64, error) {
	var safe int64
	if err := h.db.QueryRow(ctx, persistedHorizonSQL).Scan(&safe); err != nil {
		return 0, fmt.Errorf("read the persisted event horizon: %w", err)
	}
	return safe, nil
}

func (h *Horizon) Safe(ctx context.Context) (int64, error) {
	return h.safeOf(ctx, &ownRuns{})
}

func (h *Horizon) safeOf(ctx context.Context, own *ownRuns) (int64, error) {
	after := h.observationBoundary()
	for {
		number, generation, err := h.observe(ctx, after, own)
		if err != nil {
			return 0, err
		}
		h.mu.Lock()
		current, safe := generation == h.generation, h.safe
		h.mu.Unlock()
		if current {
			return safe, nil
		}
		after = number
	}
}

func (h *Horizon) Await(ctx context.Context) (int64, error) {
	return h.awaitOf(ctx, &ownRuns{})
}

func (h *Horizon) AwaitWithin(ctx, wait context.Context) (int64, error) {
	own := &ownRuns{}
	safe, err := h.awaitOf(wait, own)
	if err != nil && ctx.Err() == nil {
		safe, err = h.safeOf(ctx, own)
	}
	if ctx.Err() != nil {
		return 0, fmt.Errorf("await event horizon: %w", ctx.Err())
	}
	return safe, err
}

func (h *Horizon) awaitOf(ctx context.Context, own *ownRuns) (int64, error) {
	after := h.observationBoundary()
	taken := after
	var wait time.Duration
	var failed error
	var failingSince time.Time
	for {
		number, _, err := h.observe(ctx, taken, own)
		taken = max(taken, number)
		again := false
		if err == nil {
			failed = nil
			h.mu.Lock()
			proven, safe, gap := h.safeThrough > after, h.safe, h.gapLocked()
			if h.ended != nil {
				taken = max(taken, h.ended.number)
			}
			h.mu.Unlock()
			if proven {
				return safe, nil
			}
			again = gap == GapUnproven
		} else if ctx.Err() == nil {
			now := h.clock.Now()
			if failed == nil {
				failingSince = now
			}
			failed = err
			if failingFor := now.Sub(failingSince); failingFor >= horizonAwaitFailFor {
				return 0, fmt.Errorf("await event horizon: every observation failed for %s: %w", failingFor, err)
			}
		}
		if !again && ctx.Err() == nil {
			wait = horizonBackoff.Next(wait)
			_ = h.clock.Sleep(ctx, wait)
		}
		if ctx.Err() != nil {
			if failed != nil {
				return 0, fmt.Errorf("await event horizon: %w (last observation: %v)", ctx.Err(), failed)
			}
			return 0, fmt.Errorf("await event horizon: %w", ctx.Err())
		}
	}
}

func (h *Horizon) SafeOrAwait(ctx context.Context) (int64, error) {
	safe, err := h.Safe(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the event log's safe horizon: %w", err)
	}
	if safe > 0 {
		return safe, nil
	}
	if safe, err = h.Await(ctx); err != nil {
		return 0, fmt.Errorf("await the event log's safe horizon: %w", err)
	}
	return safe, nil
}

func (h *Horizon) Gap() Gap {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gapLocked()
}

func (h *Horizon) gapLocked() Gap {
	switch {
	case h.newest <= h.safe:
		return GapNone
	case len(h.pending) == 1 && h.pending[0].number == h.recorded:
		return GapUnproven
	}
	return GapHeld
}

func (h *Horizon) Proven() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe
}

func (h *Horizon) ProvenEvent() (int64, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe, h.safeAt
}

func (h *Horizon) Newest() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newest
}

func (h *Horizon) HeldBack(safe int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gapLocked() != GapNone || h.safe > safe
}

type Mark struct {
	Newest   int64
	NewestAt time.Time
	Xid      uint64
}

const markSQL = `
	select coalesce(newest.id, 0), newest.created_at, pg_current_xact_id()::text
	from (select 1) one
	left join lateral (select id, created_at from public.events order by id desc limit 1) newest on true
`

func (h *Horizon) Mark(ctx context.Context) (Mark, error) {
	conn, err := h.acquire(ctx)
	if err != nil {
		return Mark{}, fmt.Errorf("mark the event log: %w", err)
	}
	type answer struct {
		mark Mark
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		mark, err := h.mark(context.WithoutCancel(ctx), conn)
		answered <- answer{mark, err}
	}()
	select {
	case got := <-answered:
		return got.mark, got.err
	case <-ctx.Done():
		return Mark{}, fmt.Errorf("mark the event log: %w", ctx.Err())
	}
}

func (h *Horizon) mark(ctx context.Context, conn HorizonConn) (Mark, error) {
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`set local synchronous_commit = off`)
	batch.Queue(markSQL)
	batch.Queue(`commit`)
	results := conn.SendBatch(ctx, batch)
	var mark Mark
	var newestAt *time.Time
	var xidText string
	_, err := results.Exec()
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		err = results.QueryRow().Scan(&mark.Newest, &newestAt, &xidText)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return Mark{}, fmt.Errorf("mark the event log: %w", err)
	}
	if newestAt != nil {
		mark.NewestAt = *newestAt
	}
	if mark.Xid, err = strconv.ParseUint(xidText, 10, 64); err != nil {
		return Mark{}, fmt.Errorf("mark the event log: parse transaction id %q: %w", xidText, err)
	}
	return mark, nil
}

var oldestEventWriterSQL = `
	with snapshot_bounds as materialized (
		select pg_snapshot_xmax(pg_current_snapshot())::text::numeric as nx
	), prepared as (
		select transaction::text::numeric as x from pg_prepared_xacts where database = current_database()
	), holder as (
		select min(` + xidWidenedSQL + `) as oldest
		from (
			select backend_xid::text::numeric as x from pg_stat_activity
			where datid = (select oid from pg_database where datname = current_database())
				and pid <> pg_backend_pid() and backend_xid is not null
			union all
			select x from prepared
		) held, snapshot_bounds
	), writer as (
		with` + eventWritersFrom("pg_locks", "(select nx::text::xid8 from snapshot_bounds)") + `
		select ` + oldestWriter + ` as oldest from writers
	)
	select (case
		when holder.oldest is null
			or holder.oldest > coalesce($1::text::numeric, pg_current_xact_id_if_assigned()::text::numeric)
			then holder.oldest
		else (select oldest from writer)
	end)::text
	from holder
`

const xidWidenedSQL = `x + 4294967296 * (floor(nx / 4294967296)
		+ case
			when x - mod(nx, 4294967296) > 2147483648 then -1
			when mod(nx, 4294967296) - x > 2147483648 then 1
			else 0
		end)`

const noEventWriter = math.MaxUint64

func parseOldestEventWriter(text *string) (uint64, error) {
	if text == nil {
		return noEventWriter, nil
	}
	oldest, err := strconv.ParseUint(*text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse the oldest event writer's transaction id %q: %w", *text, err)
	}
	return oldest, nil
}

func (h *Horizon) WriterFloor(ctx context.Context, marks ...Mark) (floor int64, ok bool, err error) {
	var newestMark uint64
	for _, mark := range marks {
		newestMark = max(newestMark, mark.Xid)
	}
	var compared any
	if newestMark > 0 {
		compared = strconv.FormatUint(newestMark, 10)
	}
	var oldestText *string
	if err := h.db.QueryRow(ctx, oldestEventWriterSQL, compared).Scan(&oldestText); err != nil {
		return 0, false, fmt.Errorf("read the oldest transaction that can write the event log: %w", err)
	}
	oldest, err := parseOldestEventWriter(oldestText)
	if err != nil {
		return 0, false, fmt.Errorf("read the oldest transaction that can write the event log: %w", err)
	}
	floor = h.Proven()
	if len(marks) > 0 && floor > marks[0].Newest {
		floor = 0
	}
	for _, mark := range marks {
		if mark.Xid == 0 || oldest <= mark.Xid {
			continue
		}
		if mark.Newest > 0 {
			var stands bool
			if err := h.db.QueryRow(ctx, `select exists (select 1 from public.events where id = $1 and created_at = $2)`, mark.Newest, mark.NewestAt).Scan(&stands); err != nil {
				return 0, false, fmt.Errorf("check a mark's log against the event log: %w", err)
			}
			if !stands {
				continue
			}
		}
		return max(floor, mark.Newest), true, nil
	}
	return floor, false, nil
}

func (h *Horizon) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.generation++
	h.safe, h.safeThrough, h.newest, h.recorded = 0, 0, 0, 0
	h.safeAt = time.Time{}
	h.pending = nil
	h.ended = nil
	h.persistedSafe = 0
}

func (h *Horizon) run(ctx context.Context, flight *horizonFlight) {
	var observation horizonObservation
	var oldest uint64
	conn, err := h.acquire(ctx)
	abandoned := err != nil && ctx.Err() != nil
	if err != nil {
		err = fmt.Errorf("observe event horizon: %w", err)
	} else {
		h.mu.Lock()
		flight.sentAt = h.clock.Now()
		h.mu.Unlock()
		bound := h.clock.AfterFunc(horizonObservationBound, func() { h.expire(flight) })
		observation, oldest, err = h.take(context.WithoutCancel(ctx), conn)
		bound.Stop()
	}
	h.mu.Lock()
	passedOver := h.inFlight != flight
	if !passedOver {
		h.inFlight = nil
	}
	flight.err, flight.abandoned, flight.passedOver = err, abandoned, passedOver
	current := !passedOver && flight.generation == h.generation
	if current && !abandoned {
		h.ended, flight.stoodEnded = flight, true
	}
	var stalled *horizonObservation
	var safe, toPersist int64
	var toPersistAt time.Time
	var generation uint64
	logLag := false
	var lagMs, lagIDs, lagNewest, lagSafe int64
	if err == nil && current {
		observation.number, observation.at = flight.number, h.clock.Now()
		h.record(observation, oldest)
		stalled, safe = h.stalled(observation.at), h.safe
		if h.persist && !h.persisting && h.safe > h.persistedSafe && observation.at.Sub(h.persistedAt) >= horizonPersistEvery {
			h.persisting, toPersist, toPersistAt, generation = true, h.safe, h.safeAt, h.generation
		}
		if !h.safeAt.IsZero() && (h.lagLoggedAt.IsZero() || observation.at.Sub(h.lagLoggedAt) >= horizonLagEvery) {
			h.lagLoggedAt = observation.at
			logLag, lagIDs, lagNewest, lagSafe = true, h.newest-h.safe, h.newest, h.safe
			if lagIDs > 0 && len(h.pending) > 0 {
				lagMs = observation.at.Sub(h.pending[0].at).Milliseconds()
			}
		}
	}
	warnFailure := false
	if err != nil && !abandoned {
		now := h.clock.Now()
		if h.failWarnedAt.IsZero() || now.Sub(h.failWarnedAt) >= h.warnEvery {
			h.failWarnedAt, warnFailure = now, true
		}
	}
	h.mu.Unlock()
	if warnFailure {
		h.log().Warn("dispatch: event horizon observation failed; live event readers cannot advance until one succeeds",
			"error", err)
	}
	close(flight.done)
	if stalled != nil {
		go h.warnStall(*stalled, observation.at.Sub(stalled.at), safe)
	}
	if logLag {
		h.log().Info(LagMeasurement, "lag_ms", lagMs, "lag_ids", lagIDs, "newest", lagNewest, "safe_horizon", lagSafe, "horizon", h.name)
	}
	if toPersist > 0 {
		h.writePersisted(toPersist, toPersistAt, generation)
	}
	close(flight.finished)
}

func (h *Horizon) writePersisted(safe int64, safeAt time.Time, generation uint64) {
	h.mu.Lock()
	if generation != h.generation {
		h.persisting = false
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), horizonPersistTimeout)
	defer cancel()
	batch := &pgx.Batch{}
	batch.Queue(persistHorizonSQL, safe, safeAt)
	results := h.db.SendBatch(ctx, batch)
	_, err := results.Exec()
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	h.mu.Lock()
	now := h.clock.Now()
	h.persisting, h.persistedAt = false, now
	warn := false
	if err == nil && generation == h.generation {
		h.persistedSafe = safe
	} else if err != nil && (h.persistWarnedAt.IsZero() || now.Sub(h.persistWarnedAt) >= h.warnEvery) {
		h.persistWarnedAt, warn = now, true
	}
	h.mu.Unlock()
	if warn {
		h.log().Warn("dispatch: could not persist the event horizon; a process that starts later may read more of the event log", "error", err)
	}
}

func (h *Horizon) take(ctx context.Context, conn HorizonConn) (horizonObservation, uint64, error) {
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`set local synchronous_commit = off`)
	batch.Queue(markSQL)
	batch.Queue(oldestEventWriterSQL, nil)
	batch.Queue(`commit`)
	results := conn.SendBatch(ctx, batch)
	var newest int64
	var newestAt *time.Time
	var xidText string
	var oldestText *string
	_, err := results.Exec()
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		err = results.QueryRow().Scan(&newest, &newestAt, &xidText)
	}
	if err == nil {
		err = results.QueryRow().Scan(&oldestText)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return horizonObservation{}, 0, fmt.Errorf("observe event horizon: %w", err)
	}
	xid, err := strconv.ParseUint(xidText, 10, 64)
	if err != nil {
		return horizonObservation{}, 0, fmt.Errorf("observe event horizon: parse transaction id %q: %w", xidText, err)
	}
	oldest, err := parseOldestEventWriter(oldestText)
	if err != nil {
		return horizonObservation{}, 0, fmt.Errorf("observe event horizon: %w", err)
	}
	observation := horizonObservation{newest: newest, xid: xid, selfProven: oldest > xid}
	if newestAt != nil {
		observation.newestAt = *newestAt
	}
	return observation, oldest, nil
}

func (h *Horizon) record(observation horizonObservation, oldest uint64) {
	for _, pending := range h.pending {
		if oldest > pending.xid && pending.newest > h.safe {
			h.safe, h.safeAt = pending.newest, pending.newestAt
		}
	}
	kept := h.pending[:0]
	for _, pending := range h.pending {
		if oldest > pending.xid || pending.newest <= h.safe {
			h.safeThrough = max(h.safeThrough, pending.number)
			continue
		}
		kept = append(kept, pending)
	}
	h.pending = kept
	h.newest, h.recorded = max(h.newest, observation.newest), observation.number
	if observation.selfProven && observation.newest > h.safe {
		h.safe, h.safeAt = observation.newest, observation.newestAt
	}
	if observation.newest <= h.safe {
		h.safeThrough = max(h.safeThrough, observation.number)
		return
	}
	if len(h.pending) >= horizonPendingLimit {
		h.thinPending()
	}
	h.pending = append(h.pending, observation)
}

func (h *Horizon) thinPending() {
	last := len(h.pending) - 1
	span := h.pending[last].at.Sub(h.pending[0].at)
	step := max((4*span+horizonPendingLimit-1)/horizonPendingLimit, 1)
	kept := h.pending[:1]
	for i := 1; i < last; i++ {
		if h.pending[i+1].at.Sub(kept[len(kept)-1].at) > step {
			kept = append(kept, h.pending[i])
		}
	}
	h.pending = append(kept, h.pending[last])
}

func (h *Horizon) stalled(now time.Time) *horizonObservation {
	if len(h.pending) == 0 || now.Sub(h.pending[0].at) < h.stallAfter {
		return nil
	}
	if h.diagnosing {
		return nil
	}
	if !h.warnedAt.IsZero() && now.Sub(h.warnedAt) < h.warnEvery {
		return nil
	}
	h.warnedAt, h.diagnosing = now, true
	oldest := h.pending[0]
	return &oldest
}

func (h *Horizon) warnStall(oldest horizonObservation, pendingFor time.Duration, safe int64) {
	defer func() {
		h.mu.Lock()
		h.diagnosing = false
		h.mu.Unlock()
	}()
	attrs := []any{
		"pending_for", pendingFor, "observed_id", oldest.newest, "safe_horizon", safe,
		"observer_xid", oldest.xid,
	}
	diagnosis, cancel := context.WithTimeout(context.Background(), horizonDiagnosisTimeout)
	defer cancel()
	var kind, state, application, database, query string
	var pid int32
	var started *time.Time
	err := h.db.QueryRow(diagnosis, StallHolderSQL).
		Scan(&kind, &pid, &started, &state, &application, &database, &query)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		attrs = append(attrs, "holder", "none open now")
	case err != nil:
		attrs = append(attrs, "diagnosis_error", err)
	default:
		attrs = append(attrs, "holder", kind, "pid", pid)
		if started != nil {
			attrs = append(attrs, "xact_start", *started)
		}
		attrs = append(attrs, "state", state, "application_name", application, "database", database, "query", query)
	}
	h.log().Warn(StallWarning, attrs...)
}

func (h *Horizon) log() *slog.Logger {
	if h.logger == nil {
		return slog.Default()
	}
	return h.logger
}
