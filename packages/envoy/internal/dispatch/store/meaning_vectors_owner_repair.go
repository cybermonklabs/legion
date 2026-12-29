package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const MeaningVectorOwnerRepairBatch = 100

const meaningVectorOwnerRepairBounds = `set local lock_timeout = '100ms'; set local statement_timeout = '2s'`

var ErrMeaningVectorOwnerRepairStatisticsUnavailable = errors.New("meaning vector owner repair transaction statistics unavailable")

func RepairMeaningVectorOwners(ctx context.Context, pool *Pool, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	limit = min(limit, MeaningVectorOwnerRepairBatch)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := observeMeaningVectorOwnerRepairs(ctx, pool, limit); err != nil {
		return 0, err
	}
	return meaningVectorOwnerRepairs{pool: pool, hold: 150 * time.Millisecond, turn: time.Second, pass: 7500 * time.Millisecond}.run(ctx, limit)
}

type meaningVectorOwnerRepairs struct {
	pool             *Pool
	hold, turn, pass time.Duration
}

type meaningVectorOwnerRepair struct {
	id          int64
	kind, owner string
	after       string
	begun       bool
}

var errMeaningVectorOwnerBusy = errors.New("another transaction holds the owner of the vectors")

func (repairs meaningVectorOwnerRepairs) run(ctx context.Context, limit int) (repaired int, err error) {
	until := time.Now().Add(repairs.pass)
	var leftOut, unfinished []*meaningVectorOwnerRepair
	var refusals []error
	for turns := 0; time.Now().Before(until); {
		var next *meaningVectorOwnerRepair
		if turns < limit {
			if next, err = claimMeaningVectorOwnerRepair(ctx, repairs.pool, leftOut); err != nil {
				return repaired, errors.Join(append(refusals, err)...)
			}
		}
		if next == nil {
			if len(unfinished) == 0 {
				break
			}
			next, unfinished = unfinished[0], unfinished[1:]
		}
		done, err := repairs.takeTurn(ctx, next, until)
		if errors.Is(err, errMeaningVectorOwnerBusy) {
			leftOut = append(leftOut, next)
			continue
		}
		turns++
		if done {
			repaired++
			continue
		}
		leftOut = append(leftOut, next)
		if err != nil {
			refusals = append(refusals, err)
		} else {
			unfinished = append(unfinished, next)
		}
		if last := repairs.putLast(ctx, next.id); last != nil {
			return repaired, errors.Join(append(refusals, last)...)
		}
		if err != nil && (ctx.Err() != nil || ReadSQLState(err).PgError() == nil) {
			break
		}
	}
	return repaired, errors.Join(refusals...)
}

func (repairs meaningVectorOwnerRepairs) putLast(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, repairs.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update public.meaning_vectors_owner_repairs set queued_at = clock_timestamp(), seen_at = clock_timestamp() where id = $1`, id)
		return err
	})
	if err != nil && !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return fmt.Errorf("put the meaning vector owner repair %d last: %w", id, err)
	}
	return nil
}

func (repairs meaningVectorOwnerRepairs) takeTurn(ctx context.Context, repair *meaningVectorOwnerRepair, until time.Time) (done bool, err error) {
	if end := time.Now().Add(repairs.turn); end.Before(until) {
		until = end
	}
	for {
		done, err := repair.batch(ctx, repairs.pool, repairs.hold)
		busy := errors.Is(err, errMeaningVectorOwnerBusy) || ReadSQLState(err).Is(pgerrcode.LockNotAvailable)
		switch {
		case busy && !repair.begun:
			return false, errMeaningVectorOwnerBusy
		case err != nil && !busy:
			return false, fmt.Errorf("repair meaning vector owner %s/%s: %w", repair.kind, repair.owner, err)
		case done || !time.Now().Before(until):
			return done, nil
		case busy:
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}

const (
	meaningVectorOwnerStaleBatch  = 500
	meaningVectorOwnerComparePage = 100
)

func (repair *meaningVectorOwnerRepair) batch(ctx context.Context, pool *Pool, hold time.Duration) (done bool, err error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return false, err
	}
	var stands, free bool
	if err := tx.QueryRow(ctx, `select exists (select from public.meaning_vectors_owner_repairs where id = $1),
		coalesce((select pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || kind || '/' || owner_id, 0))
			from (select kind, owner_id from public.meaning_vectors_owner_repairs where id = $1 for update skip locked) entry), false)`, repair.id).Scan(&stands, &free); err != nil {
		return false, err
	}
	if !stands {
		return true, nil
	}
	if !free {
		return false, errMeaningVectorOwnerBusy
	}
	after, done, err := repair.copyUntil(ctx, tx, time.Now().Add(hold))
	if err != nil {
		return false, err
	}
	if done {
		if _, err := tx.Exec(ctx, `delete from public.meaning_vectors_owner_repairs where id = $1`, repair.id); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	repair.after, repair.begun = after, true
	return done, nil
}

const meaningVectorQueuedOwnerID = `case when $1 in ('issue', 'document_block') then $2 else split_part($2, '/', 2) end`

func (repair *meaningVectorOwnerRepair) copyUntil(ctx context.Context, tx pgx.Tx, until time.Time) (after string, done bool, err error) {
	after = repair.after
	var stale int
	if err := tx.QueryRow(ctx, `with stale as materialized (
			select v.project_key, v.kind, v.id from public.meaning_vectors v
			where v.kind = $1 and v.owner_id = `+meaningVectorQueuedOwnerID+`
				and case when $1 = 'issue' then v.id else split_part(v.id, '#', 1) end = $2
				and (v.project_key is distinct from (select o.project_key from public.meaning_vectors_owner($1, $2) o)
				or not exists (select from public.embeddings e where e.kind = v.kind and e.id = v.id and e.embedding is not null and e.model is not null))
			limit $3
		), deleted as (
			delete from public.meaning_vectors v using stale s
			where v.project_key = s.project_key and v.kind = s.kind and v.id = s.id and v.owner_id = `+meaningVectorQueuedOwnerID+`
		)
		select count(*) from stale`, repair.kind, repair.owner, meaningVectorOwnerStaleBatch).Scan(&stale); err != nil || stale == meaningVectorOwnerStaleBatch {
		return after, false, err
	}
	sources := `split_part(e.id, '#', 1) = $2 and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')`
	if repair.kind == "issue" {
		sources = `e.id = $2`
	}
	var ids []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(e.id order by e.id collate "C"), '{}') from public.embeddings e
		where e.kind = $1 and `+sources+` and e.id collate "C" > $3`, repair.kind, repair.owner, after).Scan(&ids); err != nil {
		return after, false, err
	}
	for page := range slices.Chunk(ids, meaningVectorOwnerComparePage) {
		var differ []string
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(e.id order by e.id collate "C"), '{}')
			from public.embeddings e cross join public.meaning_vectors_owner($1, $3) o
			left join public.meaning_vectors v on v.project_key = o.project_key and v.kind = e.kind and v.id = e.id
			where e.kind = $1 and e.id = any($2) and e.embedding is not null and e.model is not null
				and (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from (e.model, e.embedding::public.halfvec(1536), o.owner_id, o.author_kind)`,
			repair.kind, page, repair.owner).Scan(&differ); err != nil {
			return after, false, err
		}
		for _, id := range differ {
			if _, err := tx.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
				select o.project_key, e.kind, e.id, o.owner_id, o.author_kind, e.model, e.embedding::public.halfvec(1536)
				from public.embeddings e cross join public.meaning_vectors_owner($1, $3) o
				where e.kind = $1 and e.id = $2 and e.embedding is not null and e.model is not null
				on conflict (project_key, kind, id) do update
				set model = excluded.model, embedding = excluded.embedding, owner_id = excluded.owner_id, author_kind = excluded.author_kind`,
				repair.kind, id, repair.owner); err != nil {
				return after, false, err
			}
			after = id
			if !time.Now().Before(until) {
				return after, false, nil
			}
		}
		after = page[len(page)-1]
		if !time.Now().Before(until) {
			return after, false, nil
		}
	}
	return after, true, nil
}

func claimMeaningVectorOwnerRepair(ctx context.Context, pool *Pool, leftOut []*meaningVectorOwnerRepair) (*meaningVectorOwnerRepair, error) {
	kinds, owners := make([]string, len(leftOut)), make([]string, len(leftOut))
	for i, repair := range leftOut {
		kinds[i], owners[i] = repair.kind, repair.owner
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin meaning vector owner repair: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return nil, fmt.Errorf("bound meaning vector owner repair: %w", err)
	}
	var tracking bool
	if err := tx.QueryRow(ctx, `select current_setting('track_activities') = 'on'`).Scan(&tracking); err != nil {
		return nil, fmt.Errorf("read meaning vector repair statistics setting: %w", err)
	}
	if !tracking {
		return nil, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return nil, fmt.Errorf("clear transaction statistics snapshot: %w", err)
	}
	var oldest *time.Time
	var oldestPID *int32
	var unknown bool
	if err := tx.QueryRow(ctx, `with in_transaction as materialized (
		select distinct pid from pg_locks where locktype = 'virtualxid'
	), maintenance as materialized (
		select pid from pg_stat_progress_vacuum
		union
		select pid from pg_stat_progress_create_index where command in ('CREATE INDEX CONCURRENTLY', 'REINDEX CONCURRENTLY')
	)
	select min(a.xact_start),
	       coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false),
	       (array_agg(a.pid order by a.xact_start, a.pid) filter (where a.xact_start is not null))[1]
	from pg_stat_activity a left join in_transaction x on x.pid = a.pid
	where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
	  and a.usesysid = (select oid from pg_roles where rolname = session_user)
	  and not (`+MaintenanceBackend+`)
	  and not exists (select from maintenance m where m.pid = coalesce(a.leader_pid, a.pid))`).Scan(&oldest, &unknown, &oldestPID); err != nil {
		return nil, fmt.Errorf("read open transactions for meaning vector owner repair: %w", err)
	}
	if unknown {
		return nil, ErrMeaningVectorOwnerRepairStatisticsUnavailable
	}
	var preparedGID *string
	if err := tx.QueryRow(ctx, `select (select gid from pg_prepared_xacts where database = current_database() order by prepared, gid limit 1)`).Scan(&preparedGID); err != nil {
		return nil, fmt.Errorf("read prepared transactions for meaning vector owner repair: %w", err)
	}
	if preparedGID != nil {
		if err := warnStalledMeaningVectorRepair(ctx, tx, nil, nil, preparedGID); err != nil {
			return nil, err
		}
		return nil, nil
	}
	repair := &meaningVectorOwnerRepair{}
	err = tx.QueryRow(ctx, `select id, kind, owner_id from public.meaning_vectors_owner_repairs repairs
		where seen_at is not null and ($1::timestamptz is null or seen_at < $1::timestamptz)
		  and not exists (select from unnest($2::text[], $3::text[]) left_out(kind, owner_id) where left_out.kind = repairs.kind and left_out.owner_id = repairs.owner_id)
		order by seen_at, id limit 1 for update of repairs skip locked`, oldest, kinds, owners).Scan(&repair.id, &repair.kind, &repair.owner)
	if errors.Is(err, pgx.ErrNoRows) {
		if oldest != nil {
			if err := warnStalledMeaningVectorRepair(ctx, tx, oldest, oldestPID, nil); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim meaning vector owner repair: %w", err)
	}
	return repair, nil
}

func warnStalledMeaningVectorRepair(ctx context.Context, tx pgx.Tx, oldest *time.Time, pid *int32, preparedGID *string) error {
	var queued *time.Time
	err := tx.QueryRow(ctx, `select min(queued_at) from meaning_vectors_owner_repairs
		where seen_at is not null and queued_at < clock_timestamp() - interval '10 minutes'
		  and ($1::boolean or ($2::timestamptz is not null and seen_at > $2::timestamptz))`,
		preparedGID != nil, oldest).Scan(&queued)
	if err != nil {
		return fmt.Errorf("read stalled meaning vector repair: %w", err)
	}
	if queued == nil {
		return nil
	}
	if preparedGID != nil {
		slog.Warn("dispatch: meaning vector owner repair stalled", "queued_at", *queued, "prepared_gid", *preparedGID)
	} else if oldest != nil && pid != nil {
		slog.Warn("dispatch: meaning vector owner repair stalled", "queued_at", *queued, "blocking_pid", *pid, "xact_start", *oldest)
	}
	return nil
}

func observeMeaningVectorOwnerRepairs(ctx context.Context, pool *Pool, limit int) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin meaning vector owner observation: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
		return fmt.Errorf("bound meaning vector owner observation: %w", err)
	}
	if _, err := tx.Exec(ctx, `with batch as (
		select id from public.meaning_vectors_owner_repairs where seen_at is null
		order by id limit $1 for update skip locked
	) update public.meaning_vectors_owner_repairs q set seen_at = clock_timestamp()
	from batch where q.id = batch.id`, limit); err != nil {
		return fmt.Errorf("observe meaning vector owner repairs: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit meaning vector owner observation: %w", err)
	}
	return nil
}
