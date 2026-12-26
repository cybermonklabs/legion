package podview

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	spendMetric       = "spend"
	turnsMetric       = "turns"
	maxMetricSessions = 10_000
	metricsDBTimeout  = 2 * time.Second
)

// MetricsDB is the part of the Dispatch database used by the shared snapshot.
type MetricsDB interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type sharedMetrics struct {
	db           MetricsDB
	spend, turns metricRefresh
}

type metricReading struct {
	spend           *float64
	turn            *time.Time
	spendAt, turnAt time.Time
}

type metricRefresh struct {
	mu   sync.Mutex
	done chan struct{}
}

const readMetricSnapshot = `
with wanted as (
    select metric, source, make_interval(secs => period) as cadence, session_id
    from (values ('spend', $2::text, $4::double precision), ('turns', $3::text, $5::double precision))
        as sources(metric, source, period)
    cross join (select distinct unnest($1::text[]) as session_id) as requested
    where source <> ''
), demand as (
    insert into podview_metric_cache as cache (metric, session_id, asked_at)
    select wanted.metric, wanted.session_id, statement_timestamp()
    from wanted
    left join podview_metric_cache as previous using (metric, session_id)
    where previous.asked_at is null or previous.asked_at <= statement_timestamp() - interval '1 minute'
    order by wanted.metric, wanted.session_id
    on conflict (metric, session_id) do update set asked_at = excluded.asked_at
    where cache.asked_at <= excluded.asked_at - interval '1 minute'
)
select wanted.metric, wanted.session_id, kept.spend_usd, kept.last_turn_at, kept.read_at,
    (kept.read_at is null or kept.read_at <= statement_timestamp() - wanted.cadence)
        and refresh.attempted_at <= statement_timestamp() - wanted.cadence
        and refresh.held_until <= statement_timestamp()
from wanted
join podview_metric_refreshes as refresh using (metric)
left join podview_metric_cache as kept
    on kept.metric = wanted.metric and kept.session_id = wanted.session_id and kept.source = wanted.source`

func (r *Reader) readMetrics(ctx context.Context, sessions []Session) map[string]metricReading {
	ids := make([]string, len(sessions))
	for i, session := range sessions {
		ids[i] = session.ID
	}
	ctx, cancel := context.WithTimeout(ctx, metricsDBTimeout)
	defer cancel()
	var result map[string]metricReading
	var needSpend, needTurns bool
	err := store.AsOwnerIn(ctx, r.metrics.db, store.OwnerReadsPodMetrics, func(q store.Queryer) error {
		rows, err := q.Query(ctx, readMetricSnapshot, ids, r.cfg.SpendTable, r.cfg.CallsTable, SpendTTL.Seconds(), TurnsTTL.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		result = make(map[string]metricReading, len(sessions))
		for rows.Next() {
			var metric, id string
			var spend *float64
			var turn, readAt *time.Time
			var due bool
			if err := rows.Scan(&metric, &id, &spend, &turn, &readAt, &due); err != nil {
				return err
			}
			if metric == spendMetric {
				needSpend = needSpend || due
			} else {
				needTurns = needTurns || due
			}
			if readAt == nil {
				continue
			}
			kept := result[id]
			if metric == spendMetric {
				kept.spend, kept.spendAt = spend, *readAt
			} else {
				kept.turn, kept.turnAt = turn, *readAt
			}
			result[id] = kept
		}
		return rows.Err()
	})
	if err != nil {
		slog.WarnContext(ctx, "dispatch: read the saved pod metrics", "error", err)
		return nil
	}
	if needSpend {
		r.startMetricRefresh(&r.metrics.spend, spendMetric, r.cfg.SpendTable, SpendTTL)
	}
	if needTurns {
		r.startMetricRefresh(&r.metrics.turns, turnsMetric, r.cfg.CallsTable, TurnsTTL)
	}
	return result
}

func (r *Reader) startMetricRefresh(refresh *metricRefresh, metric, source string, cadence time.Duration) {
	refresh.mu.Lock()
	defer refresh.mu.Unlock()
	if refresh.done != nil || r.lifetime.Err() != nil {
		return
	}
	done := make(chan struct{})
	refresh.done = done
	go func() {
		defer func() {
			refresh.mu.Lock()
			defer refresh.mu.Unlock()
			refresh.done = nil
			close(done)
		}()
		r.refreshMetric(metric, source, cadence)
	}()
}

// The cadence and the lease are written before contacting BigQuery. duty.Exclusive records
// after the pass and makes an interrupted pass eligible again, which would repeat the scan.
// A lease row also lets a replica release its connection while waiting for BigQuery.
const claimMetricRefresh = `
with claimed as (
    update podview_metric_refreshes
    set attempted_at = clock_timestamp(), held_until = clock_timestamp() + make_interval(secs => $4::double precision)
    where metric = $1 and held_until <= clock_timestamp()
        and attempted_at <= clock_timestamp() - make_interval(secs => $3::double precision)
    returning attempted_at
), expired as (
    select cache.session_id
    from podview_metric_cache as cache, claimed
    where cache.metric = $1 and cache.asked_at <= statement_timestamp() - make_interval(secs => $6::double precision)
    order by cache.session_id limit $5 for update of cache skip locked
), pruned as (
    delete from podview_metric_cache as cache using expired
    where cache.metric = $1 and cache.session_id = expired.session_id
)
select claimed.attempted_at, array(
    select cache.session_id from podview_metric_cache as cache
    where cache.metric = $1 and cache.asked_at > statement_timestamp() - make_interval(secs => $6::double precision)
    order by case when cache.source = $2 then cache.read_at end nulls first, cache.asked_at desc, cache.session_id
    limit $5
) from claimed`

// Demand writes lock rows by session ID. Take the same order when publishing a batch.
const publishMetricSnapshot = `
with published as (
    update podview_metric_refreshes set held_until = '-infinity'
    where metric = $1 and attempted_at = $2 and held_until > clock_timestamp()
    returning attempted_at
), locked as (
    select cache.session_id, fresh.spend_usd, fresh.last_turn_at, published.attempted_at
    from published
    cross join unnest($4::text[], $5::double precision[], $6::timestamptz[]) as fresh(session_id, spend_usd, last_turn_at)
    join podview_metric_cache as cache on cache.metric = $1 and cache.session_id = fresh.session_id
    order by cache.session_id for update of cache
)
update podview_metric_cache as cache
set source = $3, read_at = locked.attempted_at, spend_usd = locked.spend_usd, last_turn_at = locked.last_turn_at
from locked where cache.metric = $1 and cache.session_id = locked.session_id`

const releaseMetricRefresh = `update podview_metric_refreshes set held_until = '-infinity' where metric = $1 and attempted_at = $2`

func (r *Reader) refreshMetric(metric, source string, cadence time.Duration) {
	// Start the local call bound before claiming, so it ends before the database can grant
	// another lease, even if this process sees the claim's answer late.
	ctx, cancel := context.WithTimeout(store.WithSystemWork(r.lifetime), bigQueryTimeout)
	defer cancel()
	claimCtx, cancelClaim := context.WithTimeout(ctx, metricsDBTimeout)
	var started time.Time
	var ids []string
	err := r.metrics.db.QueryRow(claimCtx, claimMetricRefresh, metric, source, cadence.Seconds(),
		(bigQueryTimeout+metricsDBTimeout).Seconds(), maxMetricSessions, askedFor.Seconds()).Scan(&started, &ids)
	cancelClaim()
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		slog.WarnContext(ctx, "dispatch: claim a pod metric refresh", "metric", metric, "error", err)
		return
	}

	var spend []float64
	var turns []*time.Time
	if len(ids) > 0 {
		if metric == spendMetric {
			var values map[string]float64
			values, err = r.readSpend(ctx, ids)
			if err == nil {
				spend = make([]float64, len(ids))
				for i, id := range ids {
					spend[i] = values[id]
				}
			}
		} else {
			var values map[string]*time.Time
			values, err = r.readTurns(ctx, ids)
			if err == nil {
				turns = make([]*time.Time, len(ids))
				for i, id := range ids {
					turns[i] = values[id]
				}
			}
		}
	}

	finishCtx, cancelFinish := context.WithTimeout(store.WithSystemWork(context.WithoutCancel(r.lifetime)), metricsDBTimeout)
	defer cancelFinish()
	if err != nil || len(ids) == 0 {
		if err != nil {
			slog.ErrorContext(ctx, "dispatch: refresh pod metrics; keep the last snapshot", "metric", metric, "error", err, "sessions", len(ids))
		}
		if _, err := r.metrics.db.Exec(finishCtx, releaseMetricRefresh, metric, started); err != nil {
			slog.WarnContext(finishCtx, "dispatch: release a pod metric refresh", "metric", metric, "error", err)
		}
		return
	}
	if _, err := r.metrics.db.Exec(finishCtx, publishMetricSnapshot, metric, started, source, ids, spend, turns); err != nil {
		slog.ErrorContext(finishCtx, "dispatch: save a pod metric refresh", "metric", metric, "error", err)
	}
}
