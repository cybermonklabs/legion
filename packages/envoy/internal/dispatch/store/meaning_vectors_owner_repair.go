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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const MeaningVectorOwnerRepairBatch = 100

const (
	meaningVectorOwnerRepairTime    = 10 * time.Second
	meaningVectorOwnerLastBatchTime = 2500 * time.Millisecond
	meaningVectorOwnerPutLastTime   = 2 * time.Second
)

const meaningVectorOwnerRepairBounds = `set local lock_timeout = '100ms'; set local statement_timeout = '2s'`

// ErrSweepCutoff is the answer of a sweep of the maintenance or delivery pass that stopped for the
// end of its pass.
var ErrSweepCutoff = errors.New("the sweep pass reached its cutoff")

var ErrMeaningVectorOwnerRepairStatisticsUnavailable = errors.New("meaning vector owner repair transaction statistics unavailable")

// RepairMeaningVectorOwners repairs the copies of the queued owners in meaning_vectors.
// Do not ask for all stale copies of the owner in each batch: without statistics, and beside many
// other documents also with them, PostgreSQL answers whether each copy has a source by one lookup
// for each copy, and for an owner of many thousand windows that takes longer than the batch, so it
// would never end.
// Do not let a batch work without the key, or try the key in the statement that deletes: it could
// read that a source is gone, wait for a writer that restores the source with the same vector, and
// then delete that vector and its own queue entry.
//
// meaningVectorOpenWritersQuery reads the open transactions of the logins that work as the
// tables' owner. Servers of two releases can write under two logins side by side, so these are the
// claim's own login and each one that has the rights of the tables' owner or may take its role.
// Ask for USAGE, SET and not for MEMBER, which also counts a login that may only grant the role,
// and leave out a superuser of another name: PostgreSQL counts it as a member of every role, and
// the claim would wait for the sessions of the database's host.
// A session in the state idle does not count, although pg_stat_activity can show an xact_start for
// it: PostgreSQL then takes in a NOTIFY or changes of the catalog in a short transaction of its
// own, and gives it the start of the session's last statement, which can be hours old.
// The owner repair relies on the convention that only these logins write owners and vectors, so an
// operator's manual write of an owner or a vector under another login is not waited for.
func RepairMeaningVectorOwners(ctx context.Context, pool *Pool, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	deadline, _ := ctx.Deadline()
	return meaningVectorOwnerRepairs{pool: pool, clock: clock.Real(), hold: 150 * time.Millisecond, turn: time.Second, pass: 7500 * time.Millisecond}.
		runBefore(ctx, deadline, min(limit, MeaningVectorOwnerRepairBatch))
}

type meaningVectorOwnerRepairs struct {
	pool               *Pool
	clock              clock.Clock
	hold, turn, pass   time.Duration
	turnsEnd, deadline time.Time
}

func (repairs meaningVectorOwnerRepairs) runBefore(ctx context.Context, deadline time.Time, limit int) (int, error) {
	own := repairs.clock.Now().Add(meaningVectorOwnerRepairTime)
	end := own
	if !deadline.IsZero() {
		end = earlierLimit(end, deadline.Add(-meaningVectorOwnerPutLastTime))
	}
	repairs.turnsEnd, repairs.deadline = end.Add(-meaningVectorOwnerLastBatchTime), deadline
	if !repairs.clock.Now().Before(repairs.turnsEnd) {
		return 0, ErrSweepCutoff
	}
	ctx, cancel := repairs.clock.WithDeadline(ctx, end)
	defer cancel()
	if err := observeMeaningVectorOwnerRepairs(ctx, repairs.pool, limit); err != nil {
		return 0, err
	}
	repaired, err := repairs.run(ctx, limit)
	if end.Before(own) && !repairs.clock.Now().Before(repairs.turnsEnd) {
		err = errors.Join(err, ErrSweepCutoff)
	}
	return repaired, err
}

func earlierLimit(at, limit time.Time) time.Time {
	if !limit.IsZero() && limit.Before(at) {
		return limit
	}
	return at
}

type meaningVectorOwnerRepair struct {
	entries     []int64
	kind, owner string
	found       bool
	stale       []meaningVectorStaleCopies
	differ      []string
}

type meaningVectorStaleCopies struct {
	project string
	ids     []string
}

var (
	errMeaningVectorOwnerBusy       = errors.New("another transaction holds the owner of the vectors")
	errMeaningVectorReadCutOff      = errors.New("the pass ended before everything was read")
	errMeaningVectorOwnerKeepsPlace = errors.New("the owner of the vectors keeps its place in the queue")
)

func (repairs meaningVectorOwnerRepairs) run(ctx context.Context, limit int) (repaired int, err error) {
	until := earlierLimit(repairs.clock.Now().Add(repairs.pass), repairs.turnsEnd)
	var leftOut, unfinished []*meaningVectorOwnerRepair
	var refusals []error
	for turns := 0; repairs.clock.Now().Before(until); {
		var next *meaningVectorOwnerRepair
		if turns < limit {
			claimed, busy, err := repairs.claim(ctx, leftOut, until)
			if err != nil {
				return repaired, errors.Join(append(refusals, err)...)
			}
			next, leftOut = claimed, append(leftOut, busy...)
		}
		if next == nil {
			if len(unfinished) == 0 {
				break
			}
			next, unfinished = unfinished[0], unfinished[1:]
		}
		done, err := repairs.takeTurn(ctx, next, until)
		if errors.Is(err, errMeaningVectorOwnerKeepsPlace) {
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
		if last := repairs.putLast(ctx, next.entries); last != nil {
			return repaired, errors.Join(append(refusals, last)...)
		}
		if err != nil && (ctx.Err() != nil || ReadSQLState(err).PgError() == nil) {
			break
		}
	}
	return repaired, errors.Join(refusals...)
}

func (repairs meaningVectorOwnerRepairs) putLast(ctx context.Context, entries []int64) error {
	until := earlierLimit(repairs.clock.Now().Add(meaningVectorOwnerPutLastTime), repairs.deadline)
	ctx, cancel := repairs.clock.WithDeadline(context.WithoutCancel(ctx), until)
	defer cancel()
	err := pgx.BeginFunc(ctx, repairs.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update public.meaning_vectors_owner_repairs set queued_at = clock_timestamp(), seen_at = clock_timestamp() where id = any($1)`, entries)
		return err
	})
	if err != nil && !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return fmt.Errorf("put the meaning vector owner repairs %d last: %w", entries, err)
	}
	return nil
}

func (repairs meaningVectorOwnerRepairs) takeTurn(ctx context.Context, repair *meaningVectorOwnerRepair, until time.Time) (done bool, err error) {
	if !repair.found {
		beganLate := until.Sub(repairs.clock.Now()) < repairs.pass/2
		err := repairs.find(ctx, repair, until)
		switch {
		case meaningVectorOwnerIsBusy(err), beganLate && errors.Is(err, errMeaningVectorReadCutOff):
			return false, errMeaningVectorOwnerKeepsPlace
		case err != nil:
			return false, fmt.Errorf("find what to repair of meaning vector owner %s/%s: %w", repair.kind, repair.owner, err)
		}
	}
	if end := repairs.clock.Now().Add(repairs.turn); end.Before(until) {
		until = end
	}
	for {
		done, err := repairs.batch(ctx, repair)
		busy := meaningVectorOwnerIsBusy(err)
		switch {
		case err != nil && !busy:
			return false, fmt.Errorf("repair meaning vector owner %s/%s: %w", repair.kind, repair.owner, err)
		case done || !repairs.clock.Now().Before(until):
			return done, nil
		case busy:
			if err := repairs.clock.Sleep(ctx, meaningVectorOwnerRepairPause); err != nil {
				return false, err
			}
		}
	}
}

func meaningVectorOwnerIsBusy(err error) bool {
	state := ReadSQLState(err)
	attached := state.Is(pgerrcode.CheckViolation) && state.PgError().ConstraintName == ""
	return attached || state.Is(pgerrcode.LockNotAvailable) || errors.Is(err, errMeaningVectorOwnerBusy)
}

const (
	meaningVectorRepairsLookedAt  = 1000
	meaningVectorOwnerStaleBatch  = 500
	meaningVectorOwnerComparePage = 100
	meaningVectorOwnerRepairPause = 20 * time.Millisecond
)

const meaningVectorCopyOfOwner = `v.kind = $1 and v.owner_id = case when $1 in ('issue', 'document_block') then $2 else split_part($2, '/', 2) end
	and case when $1 = 'issue' then v.id else split_part(v.id, '#', 1) end = $2`

const meaningVectorSourceHasVector = `e.embedding is not null and e.model is not null`

func inMeaningVectorRepairTx(ctx context.Context, pool *Pool, do func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, meaningVectorOwnerRepairBounds); err != nil {
			return err
		}
		return do(tx)
	})
}

func (repair *meaningVectorOwnerRepair) tryKey(ctx context.Context, tx pgx.Tx) (stands bool, err error) {
	var free bool
	if err := advisorystore.TryMeaningVectorsOwners(`select exists (select from public.meaning_vectors_owner_repairs where id = any($1)),
		coalesce((select `+advisorystore.MeaningVectorsOwnerTry("kind", "owner_id")+`
			from (select kind, owner_id from public.meaning_vectors_owner_repairs where id = any($1) order by id limit 1 for update skip locked) entry), false)`, repair.entries).Scan(ctx, tx, &stands, &free); err != nil {
		return false, err
	}
	if stands && !free {
		return true, errMeaningVectorOwnerBusy
	}
	return stands, nil
}

func (repairs meaningVectorOwnerRepairs) find(ctx context.Context, repair *meaningVectorOwnerRepair, until time.Time) error {
	var project *string
	var projects, copies, sources, differ []string
	if err := inMeaningVectorRepairTx(ctx, repairs.pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select (select o.project_key from public.meaning_vectors_owner($1, $2) o),
			coalesce(array_agg(v.project_key order by v.project_key, v.id), '{}'), coalesce(array_agg(v.id order by v.project_key, v.id), '{}')
			from public.meaning_vectors v where `+meaningVectorCopyOfOwner, repair.kind, repair.owner).Scan(&project, &projects, &copies)
	}); err != nil {
		return err
	}
	of := `split_part(e.id, '#', 1) = $2 and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')`
	if repair.kind == "issue" {
		of = `e.id = $2`
	}
	if err := inMeaningVectorRepairTx(ctx, repairs.pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce(array_agg(e.id order by e.id), '{}') from public.embeddings e
			where e.kind = $1 and `+of+` and `+meaningVectorSourceHasVector, repair.kind, repair.owner).Scan(&sources)
	}); err != nil {
		return err
	}
	for rest := sources; len(rest) != 0; {
		if !repairs.clock.Now().Before(until) {
			return errMeaningVectorReadCutOff
		}
		if err := inMeaningVectorRepairTx(ctx, repairs.pool, func(tx pgx.Tx) error {
			for end := repairs.clock.Now().Add(repairs.hold); len(rest) != 0; {
				page := rest[:min(len(rest), meaningVectorOwnerComparePage)]
				ids, err := repair.compare(ctx, tx, page)
				if err != nil {
					return err
				}
				differ, rest = append(differ, ids...), rest[len(page):]
				if !repairs.clock.Now().Before(end) {
					break
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	repair.found, repair.stale, repair.differ = true, staleMeaningVectorCopies(project, projects, copies, sources), differ
	return nil
}

func (repair *meaningVectorOwnerRepair) compare(ctx context.Context, tx pgx.Tx, page []string) (differ []string, err error) {
	err = tx.QueryRow(ctx, `select coalesce(array_agg(page.id order by page.id), '{}')
		from public.meaning_vectors_owner($1, $3) o cross join unnest($2::text[]) page(id)
		cross join lateral (select e.model, e.embedding from public.embeddings e
			where e.kind = $1 and e.id = page.id and `+meaningVectorSourceHasVector+` limit 1) e
		left join lateral (select v.model, v.embedding, v.owner_id, v.author_kind from public.meaning_vectors v
			where v.project_key = o.project_key and v.kind = $1 and v.id = page.id limit 1) v on true
		where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from (e.model, e.embedding::public.halfvec(1536), o.owner_id, o.author_kind)`,
		repair.kind, page, repair.owner).Scan(&differ)
	return differ, err
}

func staleMeaningVectorCopies(project *string, projects, copies, sources []string) []meaningVectorStaleCopies {
	sourced := make(map[string]bool, len(sources))
	for _, id := range sources {
		sourced[id] = true
	}
	var stale []meaningVectorStaleCopies
	for i, id := range copies {
		if project != nil && projects[i] == *project && sourced[id] {
			continue
		}
		if last := len(stale) - 1; last < 0 || stale[last].project != projects[i] || len(stale[last].ids) == meaningVectorOwnerStaleBatch {
			stale = append(stale, meaningVectorStaleCopies{project: projects[i]})
		}
		stale[len(stale)-1].ids = append(stale[len(stale)-1].ids, id)
	}
	return stale
}

func (repairs meaningVectorOwnerRepairs) batch(ctx context.Context, repair *meaningVectorOwnerRepair) (done bool, err error) {
	stale, differ := repair.stale, repair.differ
	if err := inMeaningVectorRepairTx(ctx, repairs.pool, func(tx pgx.Tx) error {
		if len(stale)+len(differ) != 0 {
			if stands, err := repair.tryKey(ctx, tx); err != nil || !stands {
				done = err == nil
				return err
			}
		}
		for until := repairs.clock.Now().Add(repairs.hold); len(stale)+len(differ) != 0; {
			if len(stale) != 0 {
				sourced, err := repair.deleteStale(ctx, tx, stale[0])
				if err != nil {
					return err
				}
				stale, differ = stale[1:], append(slices.Clip(differ), sourced...)
				if len(stale) == 0 {
					differ = slices.Compact(slices.Sorted(slices.Values(differ)))
				}
			} else {
				if err := repair.write(ctx, tx, differ[0]); err != nil {
					return err
				}
				differ = differ[1:]
			}
			if !repairs.clock.Now().Before(until) {
				break
			}
		}
		if done = len(stale)+len(differ) == 0; !done {
			return nil
		}
		_, err := tx.Exec(ctx, `delete from public.meaning_vectors_owner_repairs where id = any($1)`, repair.entries)
		return err
	}); err != nil {
		return false, err
	}
	repair.stale, repair.differ = stale, differ
	return done, nil
}

func (repair *meaningVectorOwnerRepair) deleteStale(ctx context.Context, tx pgx.Tx, stale meaningVectorStaleCopies) (sourced []string, err error) {
	if _, err := tx.Exec(ctx, `delete from public.meaning_vectors v where v.project_key = $3 and v.id = any($4) and `+meaningVectorCopyOfOwner+`
		and (v.project_key is distinct from (select o.project_key from public.meaning_vectors_owner($1, $2) o)
			or (select e.id from public.embeddings e where e.kind = v.kind and e.id = v.id and `+meaningVectorSourceHasVector+`) is null)`,
		repair.kind, repair.owner, stale.project, stale.ids); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `select coalesce(array_agg(page.id), '{}') from public.meaning_vectors_owner($1, $3) o cross join unnest($2::text[]) page(id)
		cross join lateral (select from public.embeddings e where e.kind = $1 and e.id = page.id and `+meaningVectorSourceHasVector+` limit 1) e`,
		repair.kind, stale.ids, repair.owner).Scan(&sourced)
	return sourced, err
}

func (repair *meaningVectorOwnerRepair) write(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
		select o.project_key, e.kind, e.id, o.owner_id, o.author_kind, e.model, e.embedding::public.halfvec(1536)
		from public.embeddings e cross join public.meaning_vectors_owner($1, $3) o
		where e.kind = $1 and e.id = $2 and `+meaningVectorSourceHasVector+`
		on conflict (project_key, kind, id) do update
		set model = excluded.model, embedding = excluded.embedding, owner_id = excluded.owner_id, author_kind = excluded.author_kind
		where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind)`,
		repair.kind, id, repair.owner)
	return err
}

const meaningVectorOpenWritersQuery = `with in_transaction as materialized (
		select pid, virtualxid as name from pg_locks where locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted
	), maintenance as materialized (
		select pid from pg_stat_progress_vacuum
		union
		select pid from pg_stat_progress_create_index where command in ('CREATE INDEX CONCURRENTLY', 'REINDEX CONCURRENTLY')
	)
	select min(a.xact_start), least(min(a.xact_start), statement_timestamp(), $1::timestamptz),
	       array_agg(x.name) filter (where a.xact_start is null and x.name is not null and ($2::text[] is null or x.name = any($2))),
	       (array_agg(a.pid order by a.xact_start, a.pid) filter (where a.xact_start is not null))[1]
	from pg_stat_activity a left join in_transaction x on x.pid = a.pid
	where a.datid = (select oid from pg_database where datname = current_database()) and a.pid <> pg_backend_pid()
	  and a.state is distinct from 'idle'
	  and (a.usesysid = (select oid from pg_roles where rolname = session_user)
	       or pg_has_role(a.usesysid, (select relowner from pg_class where oid = 'public.meaning_vectors'::regclass), 'USAGE, SET')
	          and not (select rolsuper from pg_roles where oid = a.usesysid))
	  and not ((` + MaintenanceBackend + `) and a.backend_xid is null)
	  and not exists (select from maintenance m where m.pid = coalesce(a.leader_pid, a.pid))`

func (repairs meaningVectorOwnerRepairs) claim(ctx context.Context, leftOut []*meaningVectorOwnerRepair, until time.Time) (next *meaningVectorOwnerRepair, busy []*meaningVectorOwnerRepair, err error) {
	kinds, owners := make([]string, len(leftOut)), make([]string, len(leftOut))
	for i, repair := range leftOut {
		kinds[i], owners[i] = repair.kind, repair.owner
	}
	if err := inMeaningVectorRepairTx(ctx, repairs.pool, func(tx pgx.Tx) error {
		var tracking bool
		if err := tx.QueryRow(ctx, `select current_setting('track_activities') = 'on'`).Scan(&tracking); err != nil {
			return fmt.Errorf("read the statistics setting: %w", err)
		}
		if !tracking {
			return ErrMeaningVectorOwnerRepairStatisticsUnavailable
		}
		var oldest *time.Time
		var horizon *time.Time
		var oldestPID *int32
		var hidden []string
		for look := 1; ; look++ {
			if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
				return fmt.Errorf("clear transaction statistics snapshot: %w", err)
			}
			if err := tx.QueryRow(ctx, meaningVectorOpenWritersQuery, horizon, hidden).Scan(&oldest, &horizon, &hidden, &oldestPID); err != nil {
				return fmt.Errorf("read open transactions: %w", err)
			}
			if len(hidden) == 0 {
				break
			}
			if look == 2 {
				return ErrMeaningVectorOwnerRepairStatisticsUnavailable
			}
			if err := repairs.clock.Sleep(ctx, meaningVectorOwnerRepairPause); err != nil {
				return err
			}
		}
		var preparedGID *string
		if err := tx.QueryRow(ctx, `select (select gid from pg_prepared_xacts where database = current_database() order by prepared, gid limit 1)`).Scan(&preparedGID); err != nil {
			return fmt.Errorf("read prepared transactions: %w", err)
		}
		if preparedGID != nil {
			return warnStalledMeaningVectorRepair(ctx, tx, nil, nil, preparedGID)
		}
		for repairs.clock.Now().Before(until) {
			var free bool
			repair := &meaningVectorOwnerRepair{}
			err := advisorystore.TryMeaningVectorsOwners(`with next as (
				select id, kind, owner_id, seen_at from public.meaning_vectors_owner_repairs repairs
				where seen_at < $1::timestamptz
				  and not exists (select from unnest($2::text[], $3::text[]) left_out(kind, owner_id) where left_out.kind = repairs.kind and left_out.owner_id = repairs.owner_id)
				order by seen_at, id limit 1 for update of repairs skip locked
			), from_it_on as (
				select id, kind, owner_id from public.meaning_vectors_owner_repairs
				where (seen_at, id) >= (select seen_at, id from next) and seen_at < $1::timestamptz
				order by seen_at, id limit $4
			)
			select next.kind, next.owner_id, array(select next.id union
				select id from from_it_on where from_it_on.kind = next.kind and from_it_on.owner_id = next.owner_id),
				`+advisorystore.MeaningVectorsOwnerTry("next.kind", "next.owner_id")+` from next`,
				horizon, kinds, owners, meaningVectorRepairsLookedAt).Scan(ctx, tx, &repair.kind, &repair.owner, &repair.entries, &free)
			switch {
			case errors.Is(err, pgx.ErrNoRows) && oldest != nil:
				return warnStalledMeaningVectorRepair(ctx, tx, oldest, oldestPID, nil)
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return err
			case free:
				next = repair
				return nil
			}
			busy, kinds, owners = append(busy, repair), append(kinds, repair.kind), append(owners, repair.owner)
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("claim meaning vector owner repair: %w", err)
	}
	return next, busy, nil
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
	if err := inMeaningVectorRepairTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with batch as (
			select id from public.meaning_vectors_owner_repairs where seen_at is null
			order by id limit $1 for update skip locked
		) update public.meaning_vectors_owner_repairs q set seen_at = clock_timestamp()
		from batch where q.id = batch.id`, limit)
		return err
	}); err != nil {
		return fmt.Errorf("observe meaning vector owner repairs: %w", err)
	}
	return nil
}
