package textversions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const (
	endsVersions       = 500
	endsBytes    int64 = 512 << 10
)

const (
	writingEndsMessage = "dispatch: the keyword fill is writing the ends of the versions stored before them"
	wroteEndsMessage   = "dispatch: the keyword fill wrote the ends of the versions stored before them"
	halvedEndsMessage  = "dispatch: a batch of the keyword versions' ends ran out of its time; it tries again with half as many versions"
)

const (
	endsBoundsQuery = `select ` + giveWaySQL + `, set_config('enable_seqscan', 'off', true),
	  set_config('enable_bitmapscan', 'off', true), set_config('enable_hashjoin', 'off', true), set_config('enable_mergejoin', 'off', true)`
	endsPlaceQuery  = `select ends_written, pg_current_wal_insert_lsn()::text from public.search_text_versions_fill where id = 1`
	endsLoggedQuery = `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`
	writeEndsQuery  = `
	with taken as materialized (
	  select v.kind, v.id, v.event_seq, v.started_at, v.ended_at, pg_column_size(v.search) as bytes
	    from public.search_text_versions v
	   where (v.kind, v.id, v.event_seq) < ($1, $2, $3)
	   order by v.kind desc, v.id desc, v.event_seq desc
	   limit $4
	), ends as (
	  select t.kind, t.id, t.event_seq, t.started_at, t.bytes, t.ended_at as stored,
	         coalesce(least(min(t.started_at) over (partition by t.kind, t.id order by t.event_seq desc
	                                                rows between unbounded preceding and 1 preceding),
	                        case when t.kind = $1 and t.id = $2 then
	                          (select min(v.started_at) from public.search_text_versions v
	                            where v.kind = $1 and v.id = $2 and v.event_seq >= $3) end),
	                  'infinity') as ended_at
	    from taken t
	), measured as (
	  select e.*, coalesce(sum(e.bytes) filter (where e.ended_at <> e.stored) over (
	                         order by e.kind desc, e.id desc, e.event_seq desc
	                         rows between unbounded preceding and 1 preceding), 0) as bytes_before
	    from ends e
	), batch as materialized (
	  select m.* from measured m where m.bytes_before < $5
	), written as (
	  update public.search_text_versions v set ended_at = b.ended_at
	    from batch b
	   where v.kind = b.kind and v.id = b.id and v.event_seq = b.event_seq and v.started_at = b.started_at
	     and b.ended_at <> b.stored
	  returning 1
	)
	select b.kind, b.id, b.event_seq, (select count(*) from batch), (select count(*) from written)
	  from batch b
	 order by b.kind, b.id, b.event_seq
	 limit 1`
	recordEndsWritten = `update public.search_text_versions_fill set ends_written = true where id = 1`
)

type versionKey struct {
	Kind, ID string
	EventSeq int32
}

var pastEveryVersion = versionKey{Kind: "z"}

type endsPass struct {
	done            bool
	before          versionKey
	share           int
	batches         int
	versions        int
	rows            int64
	walBytes        int64
	gaveWay         int
	longest         time.Duration
	began, loggedAt time.Time
	restUntil       time.Time
}

func newEndsPass() *endsPass { return &endsPass{before: pastEveryVersion, share: 1} }

type endsResult struct {
	reset, done bool
	last        versionKey
	versions    int
	rows        int64
	walBytes    int64
	took        time.Duration
}

func (r *runner) ends(held context.Context, pass *endsPass, safe int64, until time.Time) (fillFirst bool, err error) {
	f := r.fill
	for !pass.done {
		if fillFirst, err := r.restBeforeEnds(held, pass.restUntil, safe, until); fillFirst || err != nil {
			return fillFirst, err
		}
		if f.pause != nil {
			if err := f.pause(held); err != nil {
				return false, err
			}
		}
		started := f.clock.Now()
		if pass.began.IsZero() {
			pass.began, pass.loggedAt = started, started
		}
		result, err := f.endsBatch(held, pass.before, pass.share)
		now := f.clock.Now()
		took := now.Sub(started)
		pass.restUntil = now.Add(r.cfg.EndsRest(took, result.walBytes))
		if state := store.ReadSQLState(err); held.Err() == nil {
			switch {
			case lockNotAvailable(err):
				pass.gaveWay++
				r.logEnds(pass)
				continue
			case state.Is(pgerrcode.QueryCanceled) && f.endsVersionsOf(pass.share) > 1:
				pass.share *= 2
				pass.longest = max(pass.longest, took)
				f.logger.Warn(halvedEndsMessage, "versions", f.endsVersionsOf(pass.share), "bytes", f.endsBytesOf(pass.share), "error", err)
				continue
			}
		}
		if err != nil {
			return false, err
		}
		if result.reset {
			return false, nil
		}
		pass.done, pass.before = result.done, result.last
		pass.batches++
		pass.versions += result.versions
		pass.rows += result.rows
		pass.walBytes += result.walBytes
		pass.longest = max(pass.longest, result.took)
		r.logEnds(pass)
	}
	return false, nil
}

func (r *runner) restBeforeEnds(held context.Context, rested time.Time, safe int64, until time.Time) (fillFirst bool, err error) {
	now := r.fill.clock.Now()
	wait := rested.Sub(now)
	if wait <= 0 {
		return false, nil
	}
	if !until.IsZero() {
		wait = min(wait, until.Sub(now))
	}
	if wait > 0 {
		live, event := r.await(held, safe, wait, until, true)
		if !live {
			return false, held.Err()
		}
		if event {
			return true, nil
		}
	}
	if r.signalled(held, safe, until) {
		return true, nil
	}
	now = r.fill.clock.Now()
	return now.Before(rested) || !until.IsZero() && !now.Before(until), nil
}

func (r *runner) logEnds(pass *endsPass) {
	now, message := r.fill.clock.Now(), writingEndsMessage
	if pass.done {
		message = wroteEndsMessage
	}
	if pass.versions+pass.gaveWay == 0 || !pass.done && now.Sub(pass.loggedAt) < progressEvery {
		return
	}
	pass.loggedAt = now
	r.fill.logger.Info(message, "batches", pass.batches, "versions", pass.versions, "rows", pass.rows,
		"wal_bytes", pass.walBytes, "gave_way", pass.gaveWay, "ends_ms", now.Sub(pass.began).Milliseconds(), "longest_batch_ms", pass.longest.Milliseconds())
}

func (f *filler) endsVersionsOf(share int) int { return max(1, f.maxEndsVersions/share) }

func (f *filler) endsBytesOf(share int) int64 { return max(1, f.maxEndsBytes/int64(share)) }

func (f *filler) endsBatch(ctx context.Context, before versionKey, share int) (endsResult, error) {
	started := f.clock.Now()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: begin a batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sweepBoundsQuery, statementTimeout(0)); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: bound the batch: %w", err)
	}
	cursor, err := f.lockCursor(ctx, tx)
	if err != nil {
		return endsResult{}, err
	}
	_, reset, err := f.checkHoldAndLog(ctx, tx, cursor, "keyword version ends")
	if err != nil || reset {
		return endsResult{reset: reset, last: before}, err
	}
	var written bool
	var logPlace string
	if err := tx.QueryRow(ctx, endsPlaceQuery).Scan(&written, &logPlace); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: read the log's place before the batch: %w", err)
	}
	if written {
		return endsResult{done: true, last: before}, nil
	}
	if _, err := tx.Exec(ctx, endsBoundsQuery); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: keep the batch on the primary key: %w", err)
	}
	limit := f.endsVersionsOf(share)
	result, last := endsResult{last: before}, &versionKey{}
	err = tx.QueryRow(ctx, writeEndsQuery, before.Kind, before.ID, before.EventSeq, limit, f.endsBytesOf(share)).
		Scan(&last.Kind, &last.ID, &last.EventSeq, &result.versions, &result.rows)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		result.done = true
	case err != nil:
		return endsResult{}, fmt.Errorf("keyword version ends: write at most %d of them before %s %s version %d: %w", limit, before.Kind, before.ID, before.EventSeq, err)
	default:
		result.last = *last
	}
	if result.done {
		if _, err := tx.Exec(ctx, recordEndsWritten); err != nil {
			return endsResult{}, fmt.Errorf("keyword version ends: record that they are written: %w", err)
		}
	}
	if err := tx.QueryRow(ctx, endsLoggedQuery, logPlace).Scan(&result.walBytes); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: read the log's place after the batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return endsResult{}, fmt.Errorf("keyword version ends: commit the batch: %w", err)
	}
	result.took = f.clock.Now().Sub(started)
	return result, nil
}
