package embedqueue

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	upkeepRecountInterval = 24 * time.Hour
	upkeepRecountRetry    = time.Hour
)

func countsTransaction(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, fn func(pgx.Tx) error) error {
	left := deadline.Sub(c.Now())
	setup := store.StatementTimeoutSetting(left) + "; " + idleTimeoutSetting(store.StatementTimeout(left)+coverageRollbackTimeout)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin isolation level read committed; " + setup})
	if err != nil {
		return fmt.Errorf("begin and bound the statements and the idle time: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func idleTimeoutSetting(d time.Duration) string {
	return "set local idle_in_transaction_session_timeout = " + strconv.FormatInt(store.StatementTimeout(d).Milliseconds(), 10)
}

const upkeepMeasureIdleTimeout = 10 * time.Second

const coverageRefreshBatch = 10

type CountsDeps struct {
	Store                     *store.Store
	Serving                   <-chan struct{}
	Clock                     clock.Clock
	Logger                    *slog.Logger
	recountBound              time.Duration
	foldRandom, recountRandom func() float64
	waiting                   func(until time.Time)
	measuring                 func()
}

func (d CountsDeps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

func (d CountsDeps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

func orFloat64(random func() float64) func() float64 {
	if random == nil {
		return rand.Float64
	}
	return random
}

func (d CountsDeps) wait(ctx context.Context, until time.Time) bool {
	if d.waiting != nil {
		d.waiting(until)
	}
	c := d.clock()
	err := c.Sleep(ctx, max(until.Sub(c.Now()), 0))
	return err == nil && ctx.Err() == nil
}

func RunUpkeepRecount(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = poolguard.ForConcurrentWorker(ctx)
	c := deps.clock()
	next := c.Now().Add(time.Duration(orFloat64(deps.recountRandom)() * float64(upkeepRecountInterval)))
	gate, err := upkeep.ReadGate(ctx, deps.Store.Pool)
	folding := err != nil || gate.KeptTriggers
	nextFold := c.Now().Add(foldGap(orFloat64(deps.foldRandom)))
	for {
		due := next
		if folding && nextFold.Before(due) {
			due = nextFold
		}
		if !deps.wait(ctx, due) {
			return
		}
		started := c.Now()
		if folding && !nextFold.After(next) {
			if gate, err := upkeep.ReadGate(ctx, deps.Store.Pool); err == nil && !gate.KeptTriggers {
				folding = false
				continue
			}
			if err := deps.fold(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				deps.log().Error("dispatch embedqueue: coverage counts fold failed; it runs again at the next period", "error", err)
			}
			nextFold = started.Add(foldGap(orFloat64(deps.foldRandom)))
			continue
		}
		active, err := deps.recountUpkeep(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			deps.log().Error("dispatch embedqueue: upkeep recount failed; it runs again later", "error", err, "retryIn", upkeepRecountRetry)
			next = c.Now().Add(upkeepRecountRetry)
		case !active:
			next = c.Now().Add(time.Second)
		default:
			next = started.Add(upkeepRecountInterval)
		}
	}
}

const upkeepRecountLock = `select pg_try_advisory_xact_lock(hashtext('search-upkeep-recount'))`

func lockRecountInputs(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, upkeep.LockInputs)
}

func (d CountsDeps) recountUpkeep(parent context.Context) (bool, error) {
	c, bound := d.clock(), cmp.Or(d.recountBound, upkeep.WholeInputTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	ctx, cancel := c.WithDeadline(parent, deadline)
	defer cancel()

	readCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return false, err
	}

	var measured upkeepRecount
	var active, counted bool
	err = countsTransaction(ctx, c, deadline, d.Store, func(guard pgx.Tx) error {
		if _, err := guard.Exec(ctx, upkeep.EndWithClient); err != nil {
			return err
		}
		gate, err := upkeep.ReadGateInTx(ctx, guard)
		if err != nil || !gate.On {
			return err
		}
		active = true
		var locked bool
		if err := guard.QueryRow(ctx, upkeepRecountLock).Scan(&locked); err != nil || !locked {
			return err
		}
		if err := lockRecountInputs(ctx, guard); err != nil {
			return err
		}
		d.log().Info("dispatch embedqueue: upkeep recount started", "timeout", bound)
		measured, err = d.measureUpkeepRecount(readCtx, deadline, c)
		if err != nil || measured.activatedAt.IsZero() {
			active = false
			return err
		}
		counted, err = sameUpkeepActivation(ctx, guard, measured.activatedAt)
		if err != nil || !counted {
			active = false
			return err
		}
		return upkeep.AddCounts(ctx, guard, measured.differences)
	})
	if err != nil || !counted {
		return active, err
	}

	for keys := range slices.Chunk(measured.issues, coverageRefreshBatch) {
		if err := countsTransaction(ctx, c, deadline, d.Store, func(tx pgx.Tx) error {
			return repairUpkeepIssues(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair issue coverage state: %w", err)
		}
	}
	repairWindows := func(windows []upkeep.WindowKey, rows int, repair func(context.Context, pgx.Tx, []upkeep.WindowKey, time.Time) error) error {
		for keys := range slices.Chunk(windows, rows) {
			if err := countsTransaction(ctx, c, deadline, d.Store, func(tx pgx.Tx) error {
				return repair(ctx, tx, keys, measured.activatedAt)
			}); err != nil {
				return fmt.Errorf("repair stored window ages: %w", err)
			}
		}
		return nil
	}
	var queued, aged []upkeep.WindowKey
	for _, window := range measured.windows {
		if window.Queued {
			queued = append(queued, window)
		} else {
			aged = append(aged, window)
		}
	}
	if err := repairWindows(queued, commitChunkRows, settleQueuedWindows); err != nil {
		return active, err
	}
	if err := repairWindows(aged, coverageStatementRows, refreshWindowAges); err != nil {
		return active, err
	}
	d.log().Info("dispatch embedqueue: upkeep recounted", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return active, nil
}

func sameUpkeepActivation(ctx context.Context, tx pgx.Tx, at time.Time) (bool, error) {
	var same bool
	err := tx.QueryRow(ctx, `select coalesce(marking and activated_at = $1, false)
		from search_upkeep_state where id for share`, at).Scan(&same)
	return same, err
}

type upkeepRecount struct {
	differences map[upkeep.Class]int64
	issues      []string
	windows     []upkeep.WindowKey
	activatedAt time.Time
}

func (d CountsDeps) measureUpkeepRecount(ctx context.Context, deadline time.Time, c clock.Clock) (upkeepRecount, error) {
	var measured upkeepRecount
	begin := "begin isolation level repeatable read read only; " +
		store.StatementTimeoutSetting(deadline.Sub(c.Now())) + "; " + idleTimeoutSetting(upkeepMeasureIdleTimeout) + "; " + upkeep.EndWithClient
	tx, err := d.Store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: begin})
	if err != nil {
		return measured, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, upkeep.LockInputs+` nowait`); err != nil {
		return measured, err
	}
	if d.measuring != nil {
		d.measuring()
	}
	gate, err := upkeep.ReadGateInTx(ctx, tx)
	if err != nil || !gate.On {
		return measured, err
	}
	if err := tx.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&measured.activatedAt); err != nil {
		return measured, err
	}
	measured.differences = make(map[upkeep.Class]int64)
	marked, err := readUpkeepRecountMarks(ctx, tx, &measured)
	if err != nil {
		return measured, fmt.Errorf("measure unapplied marks: %w", err)
	}
	rows, err := tx.Query(ctx, upkeepIssueDrift, marked)
	if err == nil {
		measured.issues, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return measured, fmt.Errorf("find stale issue coverage state: %w", err)
	}
	measured.windows, err = upkeep.MeasureDrift(ctx, tx, measured.differences)
	if err != nil {
		return measured, fmt.Errorf("measure coverage counts and ages: %w", err)
	}
	return measured, tx.Commit(ctx)
}

func readUpkeepRecountMarks(ctx context.Context, tx pgx.Tx, measured *upkeepRecount) ([]string, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := probe.Exec(ctx, store.PlanByKey); err != nil {
		return nil, err
	}
	rows, err := probe.Query(ctx, upkeepRecountMarks, upkeep.OwnSources)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var marked []string
	for rows.Next() {
		var kind, issueKeyOrModel string
		var matched, dead bool
		var items int64
		if err := rows.Scan(&kind, &issueKeyOrModel, &matched, &dead, &items); err != nil {
			return nil, err
		}
		if kind == issueKind {
			marked = append(marked, issueKeyOrModel)
		} else {
			measured.differences[upkeep.Class{Kind: kind, Model: issueKeyOrModel, Matched: matched, Dead: dead}] += items
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return marked, probe.Rollback(ctx)
}

const upkeepRecountMarks = `with marks as materialized (
	select source, kind, key, items from search_upkeep_marks where source = any($1::text[])
), ` + markedIssues + `,
numeric_marks(kind, model, matched, dead, items) as (` + numericMarkClasses + `)
select 'issue', key, false, false, 0::bigint from marked_issues
union all
select kind, model, matched, dead, -sum(items)::bigint from numeric_marks
group by 1, 2, 3, 4 having sum(items) <> 0`

const upkeepIssueDrift = `
	select coalesce(c.key, s.key) as key
	from search_upkeep_issue_classes(null) c full join search_upkeep_issues s using (key)
	where (c.has_text, c.matched, c.model, c.dead, c.waited_since) is distinct from
	      (s.has_text, s.matched, s.model, s.dead, s.waited_since)
	and not exists (select from unnest($1::text[]) m(key) where m.key = coalesce(c.key, s.key))
	order by key`

func repairUpkeepIssues(ctx context.Context, tx pgx.Tx, keys []string, at time.Time) error {
	if err := lockRecountInputs(ctx, tx); err != nil {
		return err
	}
	keys, err := upkeep.LockIssues(ctx, tx, keys)
	if err != nil || len(keys) == 0 {
		return err
	}
	same, err := sameUpkeepActivation(ctx, tx, at)
	if err != nil || !same {
		return err
	}
	if _, err := tx.Exec(ctx, store.PlanByKey); err != nil {
		return err
	}
	return upkeep.RepairIssueClasses(ctx, tx, keys)
}

func refreshWindowAges(ctx context.Context, tx pgx.Tx, keys []upkeep.WindowKey, at time.Time) error {
	kinds, ids, err := lockRecountedWindows(ctx, tx, keys, at)
	if err != nil || len(ids) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, upkeep.RefreshWindowAges, kinds, ids)
	return err
}

func settleQueuedWindows(ctx context.Context, tx pgx.Tx, keys []upkeep.WindowKey, at time.Time) error {
	kinds, ids, err := lockRecountedWindows(ctx, tx, keys, at)
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, statement := range []string{
		`update embeddings e
		set text_snapshot = q.text_snapshot, content_hash = q.content_hash, covers = q.covers,
			project_key = q.project_key, pending_since = q.pending_since
		from embedding_queue q, unnest($1::text[], $2::text[]) k(kind, id)
		where q.kind = k.kind and q.id = k.id and e.kind = k.kind and e.id = k.id
		and e.embedding is not null and e.embedded_hash = q.content_hash
		and (e.text_snapshot, e.content_hash, e.covers) is distinct from (q.text_snapshot, q.content_hash, q.covers)`,
		`delete from embedding_queue q using embeddings e,
		unnest($1::text[], $2::text[]) k(kind, id)
		where q.kind = k.kind and q.id = k.id and e.kind = k.kind and e.id = k.id
		and e.embedding is not null and e.embedded_hash = q.content_hash`,
		upkeep.RefreshWindowAges,
	} {
		if _, err := tx.Exec(ctx, statement, kinds, ids); err != nil {
			return err
		}
	}
	return nil
}

func lockRecountedWindows(ctx context.Context, tx pgx.Tx, keys []upkeep.WindowKey, at time.Time) (kinds, ids []string, err error) {
	if err := lockRecountInputs(ctx, tx); err != nil {
		return nil, nil, err
	}
	kinds, ids = make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		kinds[i], ids[i] = key.Kind, key.ID
	}
	kept, err := upkeep.TakeItems(ctx, tx, kinds, ids)
	if err != nil || len(kept) == 0 {
		return nil, nil, err
	}
	kinds, ids = keepOnly(kinds, kept), keepOnly(ids, kept)
	if same, err := sameUpkeepActivation(ctx, tx, at); err != nil || !same {
		return nil, nil, err
	}
	if err := lockVectorRows(ctx, tx, kinds, ids); err != nil {
		return nil, nil, err
	}
	if err := lockQueueItemRows(ctx, tx, kinds, ids); err != nil {
		return nil, nil, err
	}
	return kinds, ids, nil
}
