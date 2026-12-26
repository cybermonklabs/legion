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
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/poolguard"
)

const coverageBackoffCeiling = 10 * time.Minute

const CoverageFirstBackoff = 10 * time.Second

const coverageRecountTimeout = upkeep.RecountTimeout

var coverageFirstBackoff = CoverageFirstBackoff

func recountSchedule(timeout time.Duration) (interval, jitter time.Duration) {
	if timeout < time.Minute {
		return 10 * time.Minute, time.Minute - timeout
	}
	return 11*time.Minute - timeout, 0
}

func recountGap(random func() float64, timeout time.Duration) time.Duration {
	interval, jitter := recountSchedule(timeout)
	return interval + time.Duration(random()*float64(jitter))
}

const countsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

func lockCounts(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, countsLock); err != nil {
		return fmt.Errorf("take the counts lock: %w", err)
	}
	return nil
}

func countsTransaction(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, locked bool, fn func(pgx.Tx) error) error {
	left := deadline.Sub(c.Now())
	setup := store.StatementTimeoutSetting(left) + "; " + idleTimeoutSetting(store.StatementTimeout(left)+coverageRollbackTimeout)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; " + setup})
	if err != nil {
		return fmt.Errorf("begin and bound the statements and the idle time: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if locked {
		if err := lockCounts(ctx, tx); err != nil {
			return err
		}
	}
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
	Store                                    *store.Store
	Serving                                  <-chan struct{}
	Clock                                    clock.Clock
	Logger                                   *slog.Logger
	fillBound, recountBound                  time.Duration
	foldRandom, recountRandom, backoffRandom func() float64
	waiting                                  func(until time.Time)
	measuring                                func()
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

func (d CountsDeps) backoff() retry.Backoff {
	return retry.Backoff{
		Base:   coverageFirstBackoff,
		Cap:    coverageBackoffCeiling,
		Jitter: retry.DrawBelowCeiling(orFloat64(d.backoffRandom)),
	}
}

func RunUpkeepRecount(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = poolguard.ForConcurrentWorker(ctx)
	c := deps.clock()
	random, backoff := orFloat64(deps.recountRandom), deps.backoff()
	failures := 0
	for started := c.Now(); ctx.Err() == nil; started = c.Now() {
		active, err := deps.recountUpkeep(ctx)
		var next time.Time
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failures++
			wait := backoff.Wait(failures)
			deps.log().Error("dispatch embedqueue: upkeep recount failed; it runs again later", "error", err, "retryIn", wait)
			next = c.Now().Add(wait)
		case !active:
			failures = 0
			next = c.Now().Add(time.Second)
		default:
			failures = 0
			next = started.Add(recountGap(random, coverageRecountTimeout))
		}
		if !deps.wait(ctx, next) {
			return
		}
	}
}

const upkeepRecountLock = `select pg_try_advisory_xact_lock(hashtext('search-upkeep-recount'))`
const upkeepRecountInputs = `lock table issues, artifacts, artifact_versions, embeddings,
	components, check_results, handoffs, embedding_queue in access share mode`

const upkeepRecountInputsNoWait = upkeepRecountInputs + ` nowait`

func lockRecountInputs(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, upkeepRecountInputs)
}

func (d CountsDeps) recountUpkeep(parent context.Context) (bool, error) {
	c, bound := d.clock(), cmp.Or(d.recountBound, coverageRecountTimeout)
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
	err = countsTransaction(ctx, c, deadline, d.Store, false, func(guard pgx.Tx) error {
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
		if err := countsTransaction(ctx, c, deadline, d.Store, false, func(tx pgx.Tx) error {
			return repairUpkeepIssues(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair issue coverage state: %w", err)
		}
	}
	for keys := range slices.Chunk(measured.windows, coverageStatementRows) {
		if err := countsTransaction(ctx, c, deadline, d.Store, false, func(tx pgx.Tx) error {
			return repairUpkeepWindowAges(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair stored window ages: %w", err)
		}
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
		store.StatementTimeoutSetting(deadline.Sub(c.Now())) + "; " + idleTimeoutSetting(upkeepMeasureIdleTimeout)
	tx, err := d.Store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: begin})
	if err != nil {
		return measured, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, upkeepRecountInputsNoWait); err != nil {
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
	if _, err := probe.Exec(ctx, planGuard); err != nil {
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

const planGuard = `set local enable_seqscan = off; set local enable_bitmapscan = off`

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
	if _, err := tx.Exec(ctx, planGuard); err != nil {
		return err
	}
	return upkeep.RepairIssueClasses(ctx, tx, keys)
}

func repairUpkeepWindowAges(ctx context.Context, tx pgx.Tx, keys []upkeep.WindowKey, at time.Time) error {
	if err := lockRecountInputs(ctx, tx); err != nil {
		return err
	}
	rows := make([]pendingRow, len(keys))
	for i, key := range keys {
		rows[i] = pendingRow{kind: key.Kind, id: key.ID}
	}
	kept, err := takeItemOwners(ctx, tx, rows)
	if err != nil || len(kept) == 0 {
		return err
	}
	kinds, ids, slots := make([]string, len(kept)), make([]string, len(kept)), make([]upkeep.Slot, len(kept))
	for i, k := range kept {
		kinds[i], ids[i], slots[i] = rows[k].kind, rows[k].id, upkeep.ItemSlot(rows[k].kind, rows[k].id)
	}
	if err := upkeep.LockSlots(ctx, tx, slots...); err != nil {
		return err
	}
	same, err := sameUpkeepActivation(ctx, tx, at)
	if err != nil || !same {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from embedding_queue q using embeddings e,
		unnest($1::text[], $2::text[]) k(kind, id)
		where q.kind = k.kind and q.id = k.id and e.kind = k.kind and e.id = k.id
		and e.embedding is not null and e.embedded_hash = q.content_hash`, kinds, ids); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, upkeep.RefreshWindowAges, kinds, ids)
	return err
}
