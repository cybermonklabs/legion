package upkeep

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LockInputs locks the tables that the counts and ages of search upkeep are measured from. A measurement runs it before it
// takes its snapshot: a table that a migration rewrites while the measurement waits for it reads as empty.
const LockInputs = `lock table issues, artifacts, artifact_versions, embeddings, components, check_results, handoffs, embedding_queue
	in access share mode`

func lockInputs(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, LockInputs)
}

func (r *runner) activate(ctx context.Context) error {
	if err := r.write(ctx, func(tx pgx.Tx) error {
		if err := lockState(ctx, tx); err != nil {
			return err
		}
		g, err := ReadGateInTx(ctx, tx)
		if err != nil {
			return err
		}
		if g.On || !g.canStart {
			return errGateChanged
		}
		_, err = tx.Exec(ctx, `update search_upkeep_state set marking = true, holder = $1 where id`, r.holder)
		return err
	}); err != nil {
		return err
	}
	if err := r.awaitWriters(ctx); err != nil {
		return err
	}
	if err := r.reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile the earlier search queue: %w", err)
	}
	for {
		done, held, err := r.fillAges(ctx)
		if err != nil {
			return fmt.Errorf("fill search window ages: %w", err)
		}
		if done {
			break
		}
		if held {
			if err := r.waitForHeld(ctx); err != nil {
				return err
			}
		}
	}
	return r.fillCounts(ctx)
}

func (r *runner) awaitWriters(ctx context.Context) error {
	writers, err := store.OpenWriters(ctx, r.Leases, r.activity)
	if err != nil {
		return fmt.Errorf("when marking began: %w", err)
	}
	started := time.Now()
	r.Logger.Info("dispatch upkeep: activation waits for the transactions open when marking began",
		"transactions", len(writers))
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		var marking bool
		if err := r.Leases.QueryRow(ctx, `select coalesce(marking and holder = $1, false) from search_upkeep_state where id`,
			r.holder).Scan(&marking); err != nil {
			return err
		}
		if !marking {
			return errGateChanged
		}
		done, err := store.WritersEnded(ctx, r.Leases, writers)
		if err != nil {
			return err
		}
		if done {
			r.Logger.Info("dispatch upkeep: activation waited for the transactions open when marking began",
				"transactions", len(writers), "waited", time.Since(started))
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}
}

func (r *runner) requireActivation(ctx context.Context, tx pgx.Tx, lock bool) error {
	query := `select coalesce(marking and holder = $1, false) from search_upkeep_state where id`
	if lock {
		query += ` for share`
	}
	var running bool
	if err := tx.QueryRow(ctx, query, r.holder).Scan(&running); err != nil {
		return err
	}
	if !running {
		return errGateChanged
	}
	return nil
}

type item struct{ kind, id string }

type pendingKey struct {
	at pgtype.Timestamptz
	item
}

var windowKindAlternation = func() string {
	kinds := strings.Split(strings.Trim(refs.WindowKinds, "()"), ",")
	for i, kind := range kinds {
		kinds[i] = strings.Trim(strings.TrimSpace(kind), "'")
	}
	return strings.Join(kinds, "|")
}()

var reconcilePending = `select next_attempt_at, kind, id from embeddings
	where (next_attempt_at, kind, id) > ($1, $2, $3)
	  and kind ~ '^(issue|` + windowKindAlternation + `)$'
	  and embedded_hash is distinct from content_hash and not dead
	order by next_attempt_at, kind, id limit $4`

var reconcileItems = `with dead_windows as (
	select kind, id from embeddings
	where (kind, id) > ($1, $2)
	  and kind ~ '^(` + windowKindAlternation + `)$'
	  and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash) and dead
	order by kind, id limit $3
), dead_issues as (
	select 'issue'::text as kind, key as id from search_coverage_issues
	where ('issue'::text, key) > ($1, $2) and has_text and not matched and dead
	order by key limit $3
), queued as (
	select kind, id from embedding_queue where (kind, id) > ($1, $2) order by kind, id limit $3
)
select kind, id from (
	select * from dead_windows union select * from dead_issues union select * from queued
) candidates order by kind, id limit $3`

func (r *runner) reconcile(ctx context.Context) error {
	pending := pendingKey{at: pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}}
	held := heldItems{}
	for {
		var last pendingKey
		page, left, err := r.reconcileBatch(ctx, func(tx pgx.Tx) ([]item, error) {
			rows, err := tx.Query(ctx, reconcilePending, pending.at, pending.kind, pending.id, r.reconcileLimit())
			if err != nil {
				return nil, err
			}
			items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (item, error) {
				err := row.Scan(&last.at, &last.kind, &last.id)
				return last.item, err
			})
			if err != nil || len(items) == 0 {
				return nil, err
			}
			slices.SortFunc(items, compareItems)
			return items, nil
		})
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		pending = last
		held.settle(page, left)
		if err := r.runAfterPendingBatch(ctx, pending.at, pending.kind, pending.id); err != nil {
			return err
		}
	}
	for cursor := (item{}); ; {
		var last item
		page, left, err := r.reconcileBatch(ctx, func(tx pgx.Tx) ([]item, error) {
			rows, err := tx.Query(ctx, reconcileItems, cursor.kind, cursor.id, r.reconcileLimit())
			if err != nil {
				return nil, err
			}
			items, err := collectItems(rows)
			if err == nil && len(items) != 0 {
				last = items[len(items)-1]
			}
			return items, err
		})
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return r.reconcileHeld(ctx, held)
		}
		cursor = last
		held.settle(page, left)
	}
}

func compareItems(a, b item) int {
	return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.id, b.id))
}

type heldItems map[item]struct{}

func (h heldItems) settle(page, left []item) {
	for _, item := range page {
		delete(h, item)
	}
	for _, item := range left {
		h[item] = struct{}{}
	}
}

func (r *runner) reconcileHeld(ctx context.Context, held heldItems) error {
	for logged := false; len(held) != 0; {
		before := len(held)
		for tried := range slices.Chunk(slices.SortedFunc(maps.Keys(held), compareItems), r.reconcileLimit()) {
			page, left, err := r.reconcileBatch(ctx, func(pgx.Tx) ([]item, error) { return tried, nil })
			if err != nil {
				return err
			}
			if len(page) == 0 {
				r.Logger.Warn("dispatch upkeep: the kept triggers are gone; the reconcile ends with items that other writers held", "items", len(held))
				return nil
			}
			held.settle(page, left)
		}
		if len(held) < before {
			continue
		}
		if !logged {
			logged = true
			r.Logger.Info("dispatch upkeep: other writers hold the last items of the reconcile; it tries them again each second until it has done each one", "items", len(held))
		}
		if err := r.waitForHeld(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) reconcileLimit() int {
	return cmp.Or(r.reconcileBatchSize, batchSize)
}

func (r *runner) waitForHeld(ctx context.Context) error {
	r.runBeforeHeldRetry()
	if clock.Real().Sleep(ctx, pollInterval) != nil {
		return context.Cause(ctx)
	}
	return nil
}

func (r *runner) reconcileBatch(ctx context.Context, read func(pgx.Tx) ([]item, error)) (page, left []item, err error) {
	err = r.write(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, PlanByKey); err != nil {
			return err
		}
		if err := r.requireActivation(ctx, tx, false); err != nil {
			return err
		}
		kept, err := HoldKeptTriggers(ctx, tx)
		if err != nil || !kept {
			return err
		}
		if err := lockReconcileIssues(ctx, tx); err != nil {
			return err
		}
		page, err = read(tx)
		if err != nil || len(page) == 0 {
			return err
		}
		if err := lockReconcileEmbeddings(ctx, tx); err != nil {
			return err
		}
		kinds, ids := itemInputs(page)
		taken, err := TakeItems(ctx, tx, kinds, ids)
		if err != nil {
			return err
		}
		left = without(page, taken)
		if len(taken) == 0 {
			return nil
		}
		kinds, ids = pick(kinds, taken), pick(ids, taken)
		if err := lockReconcileVectors(ctx, tx, kinds, ids); err != nil {
			return err
		}
		if err := r.runBeforeReconcileWrite(ctx); err != nil {
			return err
		}
		if err := r.requireActivation(ctx, tx, true); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, reconcileQueue, kinds, ids, OwnSources)
		return err
	})
	return page, left, err
}

func lockReconcileIssues(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table issues in access share mode`)
}

func lockReconcileEmbeddings(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table embeddings in access share mode`)
}

func lockReconcileVectors(ctx context.Context, tx pgx.Tx, kinds, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select e.kind, e.id from embeddings e
		join unnest($1::text[], $2::text[]) as k(kind, id) using (kind, id)
		order by e.kind, e.id for share of e`, kinds, ids)
}

const reconcileQueue = `with candidates as materialized (
	select k.kind, k.id from unnest($1::text[], $2::text[]) as k(kind, id)
	where k.kind <> 'issue' or not exists (
		select from search_upkeep_marks m
		where m.source = any($3) and m.source = 'issue_text' and m.key = k.id
	)
), pending as materialized (
	select e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.project_key,
		e.attempt_count, e.confirmed_failures, e.next_attempt_at, e.dead, e.dead_model, e.pending_since
	from embeddings e join candidates k using (kind, id)
	where e.embedded_hash is distinct from e.content_hash
), removed as (
	delete from embedding_queue q using candidates k where q.kind = k.kind and q.id = k.id
	and not exists (select from pending p where p.kind = k.kind and p.id = k.id)
)
insert into embedding_queue as q (kind, id, text_snapshot, content_hash, covers, project_key,
	attempt_count, confirmed_failures, next_attempt_at, dead, dead_model, pending_since)
select kind, id, text_snapshot, content_hash, covers, project_key, attempt_count,
	confirmed_failures, next_attempt_at, dead, dead_model, coalesce(pending_since, now())
from pending order by kind, id
on conflict (kind, id) do update set
	text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
	covers = excluded.covers, project_key = excluded.project_key,
	attempt_count = case when q.content_hash = excluded.content_hash then q.attempt_count else excluded.attempt_count end,
	confirmed_failures = case when q.content_hash = excluded.content_hash then q.confirmed_failures else excluded.confirmed_failures end,
	next_attempt_at = case when q.content_hash = excluded.content_hash then greatest(q.next_attempt_at, excluded.next_attempt_at) else excluded.next_attempt_at end,
	pending_since = case when q.content_hash = excluded.content_hash then q.pending_since else excluded.pending_since end,
	dead = excluded.dead or (q.content_hash = excluded.content_hash and q.dead),
	dead_model = case when excluded.dead or q.content_hash <> excluded.content_hash then excluded.dead_model else q.dead_model end
where q.content_hash <> excluded.content_hash or excluded.next_attempt_at > q.next_attempt_at
   or (excluded.dead and (not q.dead or q.dead_model is distinct from excluded.dead_model))
   or (q.covers, q.project_key) is distinct from (excluded.covers, excluded.project_key)`

func collectItems(rows pgx.Rows) ([]item, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (item, error) {
		var i item
		err := row.Scan(&i.kind, &i.id)
		return i, err
	})
}

func itemInputs(items []item) (kinds, ids []string) {
	kinds, ids = make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		kinds[i], ids[i] = item.kind, item.id
	}
	return kinds, ids
}

var ageFillBatch = `select kind, id from embeddings
	where (kind, id) > ($1, $2) and kind ~ '^(` + windowKindAlternation + `)$'
	order by kind, id limit $3`

func (r *runner) fillAges(ctx context.Context) (done, held bool, err error) {
	err = r.write(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, PlanByKey); err != nil {
			return err
		}
		if err := r.requireActivation(ctx, tx, false); err != nil {
			return err
		}
		var cursor []string
		if err := tx.QueryRow(ctx, `select ages_filled_at is not null, coalesce(ages_cursor, array['', ''])
			from search_upkeep_state where id`).Scan(&done, &cursor); err != nil || done {
			return err
		}
		rows, err := tx.Query(ctx, ageFillBatch, cursor[0], cursor[1], batchSize)
		if err != nil {
			return err
		}
		items, err := collectItems(rows)
		if err != nil {
			return err
		}
		if len(items) != 0 {
			kinds, ids := itemInputs(items)
			taken, err := TakeItems(ctx, tx, kinds, ids)
			if err != nil {
				return err
			}
			free := 0
			for free < len(taken) && taken[free] == free {
				free++
			}
			if held = free == 0; held {
				return nil
			}
			if err := r.requireActivation(ctx, tx, true); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, RefreshWindowAges, kinds[:free], ids[:free]); err != nil {
				return err
			}
			last := items[free-1]
			_, err = tx.Exec(ctx, `update search_upkeep_state set ages_cursor = array[$1, $2]::text[] where id`, last.kind, last.id)
			return err
		}
		if err := r.requireActivation(ctx, tx, true); err != nil {
			return err
		}
		done = true
		_, err = tx.Exec(ctx, `update search_upkeep_state set ages_filled_at = clock_timestamp(), ages_cursor = null where id`)
		return err
	})
	return done, held, err
}

const RefreshWindowAges = `with keys as materialized (
	select k.kind, k.id from unnest($1::text[], $2::text[]) k(kind, id)
), kept as materialized (
	select e.kind, e.id, e.model, e.pending_since as written_at
	from embeddings e join keys k using (kind, id)
	where e.embedding is not null and e.embedded_hash = e.content_hash and e.text_snapshot ~ '[^[:space:]]'
	  and not exists (select from embedding_queue q where q.kind = k.kind and q.id = k.id)
), removed as (
	delete from search_upkeep_window_ages a using keys k where a.kind = k.kind and a.id = k.id
	and not exists (select from kept w where w.kind = k.kind and w.id = k.id)
)
insert into search_upkeep_window_ages as a (kind, id, model, written_at)
select kind, id, model, written_at from kept order by kind, id
on conflict (kind, id) do update set model = excluded.model, written_at = excluded.written_at
where (a.model, a.written_at) is distinct from (excluded.model, excluded.written_at)`

const inputsLockTimeout = 80 * time.Second

// WholeInputTimeout bounds what reads search upkeep's whole input tables: each statement of the
// activation's counts fill (fillCounts), and embedqueue's upkeep recount. A fill that it cuts starts
// the activation over, and no process embeds queued items until an activation has ended.
//
// fillCounts is the counts fill of an activation of search upkeep. It locks its tables with
// LockInputs before its first read, because that read takes the one snapshot of the whole fill.
// Before them it takes search_upkeep_switched (HoldUpkeepSwitch), because its commit records the
// switch there, and a removal of the older upkeep locks that table first and the inputs after it.
// Keep that order. With the read first, the fill would miss what another session commits
// between the snapshot and the lock, and a table that the session truncates, or rewrites with
// alter table, would read as empty.
const WholeInputTimeout = 30 * time.Minute

// EndWithClient has the server end a statement within a second of its client's connection closing.
// Without it a killed process leaves a statement of WholeInputTimeout running, and the next
// activation waits for that transaction (awaitWriters).
const EndWithClient = `set local client_connection_check_interval = '1s'`

// PlanByKey keeps a statement that takes its rows by key from reading a whole table. PostgreSQL keeps
// one plan of a statement for each connection, and a plan made while a table was empty reads all of
// it, however large it grows, until the table is analyzed.
const PlanByKey = `set local enable_seqscan = off; set local enable_bitmapscan = off`

const hasText = `case when left(text_snapshot, 64) ~ '[^[:space:]]' then true else text_snapshot ~ '[^[:space:]]' end`

func (r *runner) fillCounts(ctx context.Context) error {
	tx, err := r.Leases.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin isolation level repeatable read; " + store.StatementTimeoutSetting(WholeInputTimeout) +
		fmt.Sprintf("; set local lock_timeout = %d; ", inputsLockTimeout.Milliseconds()) + EndWithClient})
	if err != nil {
		return err
	}
	defer rollback(ctx, tx)
	if err := HoldUpkeepSwitch(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, LockInputs); err != nil {
		return err
	}
	if err := r.checkHold(ctx, tx, false); err != nil {
		return err
	}
	if err := r.requireActivation(ctx, tx, false); err != nil {
		return err
	}
	for _, statement := range []string{
		`delete from search_upkeep_issues`,
		`insert into search_upkeep_issues (key, has_text, matched, model, dead, waited_since)
		 select * from search_upkeep_issue_classes(null) order by key`,
		`delete from search_upkeep_counts`,
		initialCounts,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `delete from search_upkeep_marks where source = any($1) and source in ('count', 'window')`, OwnSources); err != nil {
		return err
	}
	if err := r.runBeforeActivationFill(ctx, tx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update search_upkeep_state set activated_at = clock_timestamp()
		where id and holder = $1 and marking and ages_filled_at is not null`, r.holder)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errGateChanged
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return tx.Commit(ctx)
}

const initialCounts = `with windows as (
	select coalesce(q.kind, e.kind) as kind,
		coalesce(e.embedding is not null and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched,
		e.model, coalesce(q.dead, false) as dead,
		coalesce(q.has_text, e.has_text) as has_text
	from (select kind, id, content_hash, embedded_hash, embedding, model, ` + hasText + ` as has_text
		from embeddings where kind in ` + refs.WindowKinds + `) e
	full join (select kind, id, content_hash, dead, ` + hasText + ` as has_text
		from embedding_queue where kind in ` + refs.WindowKinds + `) q
	using (kind, id)
), counts(kind, model, matched, dead, items) as (` + sourceCounts + `)
insert into search_upkeep_counts (kind, model, matched, dead, items)
select kind, model, matched, dead, items from counts order by kind, model, matched, dead`

const sourceCounts = `
	select kind, case when matched then coalesce(model, '') else '' end as model, matched, dead, count(*) as items
	from windows where has_text group by 1, 2, 3, 4
	union all select 'issue', model, matched, dead, count(*) from search_upkeep_issues where has_text group by model, matched, dead
	union all select 'document_version', '', false, false, count(*) from artifact_versions
	union all select 'result', '', false, false, count(*) from check_results
	union all select 'handoff', '', false, false, count(*) from handoffs
	union all select 'component', '', false, false, count(*) from components`

const sourceDrift = `
	with windows as materialized (
		select coalesce(e.kind, q.kind) as kind, coalesce(e.id, q.id) as id,
			e.model, e.pending_since, q.id is not null as queued, coalesce(q.dead, false) as dead,
			coalesce(q.has_text, e.has_text) as has_text,
			coalesce(e.has_vector and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched
		from (
			select kind, id, model, pending_since, content_hash, embedded_hash,
				embedding is not null as has_vector, ` + hasText + ` as has_text
			from embeddings where kind in ` + refs.WindowKinds + ` offset 0
		) e full join (
			select kind, id, dead, content_hash, ` + hasText + ` as has_text
			from embedding_queue where kind in ` + refs.WindowKinds + ` offset 0
		) q using (kind, id)
	), expected_ages as (
		select kind, id, model, pending_since, queued
		from windows where matched and (queued or has_text)
	), differences(kind, model, matched, dead, items) as (` + sourceCounts + `
		union all select kind, model, matched, dead, -items from search_upkeep_counts
	)
	select false as age, kind, model, matched, dead, sum(items)::bigint, false as queued
	from differences group by kind, model, matched, dead having sum(items) <> 0
	union all
	select true, coalesce(w.kind, a.kind), coalesce(w.id, a.id), false, false, 0, coalesce(w.queued, false)
	from expected_ages w full join search_upkeep_window_ages a using (kind, id)
	where w.queued or (w.model, w.pending_since) is distinct from (a.model, a.written_at)`

// WindowKey names a window whose kept age is wrong. Queued is whether the queue still holds a text that its vector is of.
type WindowKey struct {
	Kind, ID string
	Queued   bool
}

func MeasureDrift(ctx context.Context, tx pgx.Tx, deltas map[Class]int64) ([]WindowKey, error) {
	rows, err := tx.Query(ctx, sourceDrift)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windows []WindowKey
	for rows.Next() {
		var age, matched, dead, queued bool
		var kind, windowIDOrModel string
		var items int64
		if err := rows.Scan(&age, &kind, &windowIDOrModel, &matched, &dead, &items, &queued); err != nil {
			return nil, err
		}
		if age {
			windows = append(windows, WindowKey{Kind: kind, ID: windowIDOrModel, Queued: queued})
		} else {
			deltas[Class{Kind: kind, Model: windowIDOrModel, Matched: matched, Dead: dead}] += items
		}
	}
	return windows, rows.Err()
}
