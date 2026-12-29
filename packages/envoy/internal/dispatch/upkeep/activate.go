package upkeep

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const upkeepInputTables = `issues, artifacts, artifact_versions, embeddings, components, check_results, handoffs`

const lockUpkeepInputs = `lock table ` + upkeepInputTables + ` in access share mode`

func lockInputs(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, lockUpkeepInputs)
}

// activate starts the upkeep. Where only the older upkeep records some work it leaves marking off, since
// nothing applies the marks of a database that cannot activate.
func (r *runner) activate(ctx context.Context) error {
	err := r.tryActivation(ctx)
	if errors.Is(err, store.ErrOlderUpkeepOwed) {
		return errors.Join(err, r.stopMarking(ctx))
	}
	return err
}

func (r *runner) tryActivation(ctx context.Context) error {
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
		if err := requireOlderUpkeepSettled(ctx, tx); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update search_upkeep_state set marking = true, holder = $1 where id`, r.holder)
		return err
	}); err != nil {
		return err
	}
	if err := r.awaitWriters(ctx); err != nil {
		return err
	}
	if err := r.dropRemovedWindows(ctx); err != nil {
		return fmt.Errorf("drop the queued windows whose text is gone: %w", err)
	}
	for {
		done, err := r.fillAges(ctx)
		if err != nil {
			return fmt.Errorf("fill search window ages: %w", err)
		}
		if done {
			break
		}
	}
	return r.fillCounts(ctx)
}

// requireOlderUpkeepSettled runs in a savepoint of tx, which PlanByKey ends with.
func requireOlderUpkeepSettled(ctx context.Context, tx pgx.Tx) error {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := probe.Exec(ctx, PlanByKey); err != nil {
		return err
	}
	if err := store.RequireOlderUpkeepSettled(ctx, probe); err != nil {
		return err
	}
	return probe.Rollback(ctx)
}

func (r *runner) stopMarking(ctx context.Context) error {
	if err := r.write(ctx, func(tx pgx.Tx) error {
		if err := lockState(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update search_upkeep_state set marking = false where id and marking and activated_at is null`)
		return err
	}); err != nil {
		return err
	}
	return r.gateOff(ctx)
}

func (r *runner) awaitWriters(ctx context.Context) error {
	var writers []string
	if err := r.Leases.QueryRow(ctx, `select coalesce(array_agg(l.virtualxid), '{}')
		from pg_catalog.pg_locks l join `+cmp.Or(r.activity, "pg_catalog.pg_stat_activity")+` a on a.pid = l.pid
		where a.datname = current_database() and l.pid <> pg_backend_pid()
		  and l.locktype = 'virtualxid' and l.granted and l.mode = 'ExclusiveLock'
		  and `+store.ClientBackend).Scan(&writers); err != nil {
		return fmt.Errorf("read transactions open when marking began: %w", err)
	}
	started := time.Now()
	r.Logger.Info("dispatch upkeep: activation waits for the transactions open when marking began",
		"transactions", len(writers))
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		var done, marking bool
		err := r.Leases.QueryRow(ctx, `select case
			when exists (select from pg_locks where locktype = 'virtualxid' and granted
				and mode = 'ExclusiveLock' and virtualxid = any($1)) then false
			else not exists (select from pg_prepared_xacts where database = current_database()) end,
			coalesce(marking and holder = $2, false) from search_upkeep_state where id`, writers, r.holder).
			Scan(&done, &marking)
		if err != nil {
			return err
		}
		if !marking {
			return errGateChanged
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

var windowKindAlternation = func() string {
	kinds := strings.Split(strings.Trim(refs.WindowKinds, "()"), ",")
	for i, kind := range kinds {
		kinds[i] = strings.Trim(strings.TrimSpace(kind), "'")
	}
	return strings.Join(kinds, "|")
}()

// queuedWindows marks as removed a queued window without a row of embeddings. Until the switch each
// writer of a queued window also writes that row, so its text was removed by a writer that left the
// queue alone. After the switch the queue alone may hold a window. The lookup is a scalar subquery
// because PostgreSQL may answer an exists there from a hash of the whole of embeddings.
var queuedWindows = `select q.kind, q.id, (select true from embeddings e where e.kind = q.kind and e.id = q.id) is null
	from (select kind, id from embedding_queue
		where (kind, id) > ($1, $2) and kind ~ '^(` + windowKindAlternation + `)$'
		order by kind, id limit $3) q
	order by q.kind, q.id`

const deleteRemovedWindows = `delete from embedding_queue q
	using unnest($1::text[], $2::text[]) k(kind, id)
	where q.kind = k.kind and q.id = k.id
	  and not exists (select from embeddings e where e.kind = q.kind and e.id = q.id)`

var errWindowOwnerHeld = errors.New("another writer holds the owner lock of a queued window whose text is gone, so the activation starts again at the next poll")

func (r *runner) dropRemovedWindows(ctx context.Context) error {
	for cursor := (item{}); ; {
		last, err := r.dropRemovedWindowsAfter(ctx, cursor)
		if err != nil || last == (item{}) {
			return err
		}
		cursor = last
	}
}

// dropRemovedWindowsAfter returns the last window it read after cursor, or the zero item at the queue's end.
func (r *runner) dropRemovedWindowsAfter(ctx context.Context, cursor item) (last item, err error) {
	err = r.write(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, PlanByKey); err != nil {
			return err
		}
		if err := r.requireActivation(ctx, tx, false); err != nil {
			return err
		}
		kept, err := KeptTriggers(ctx, tx)
		if err != nil || !kept {
			return err
		}
		rows, err := tx.Query(ctx, queuedWindows, cursor.kind, cursor.id, batchSize)
		if err != nil {
			return err
		}
		var removed []item
		var gone bool
		if _, err := pgx.ForEachRow(rows, []any{&last.kind, &last.id, &gone}, func() error {
			if gone {
				removed = append(removed, last)
			}
			return nil
		}); err != nil {
			return err
		}
		kinds, ids, slots := itemInputs(removed)
		taken, err := TakeItemOwners(ctx, tx, kinds, ids)
		if err != nil {
			return err
		}
		if len(taken) != len(removed) {
			return errWindowOwnerHeld
		}
		if err := LockSlots(ctx, tx, slots...); err != nil {
			return err
		}
		if r.beforeWindowsDrop != nil {
			if err := r.beforeWindowsDrop(ctx); err != nil {
				return err
			}
		}
		if err := r.requireActivation(ctx, tx, true); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, deleteRemovedWindows, kinds, ids)
		return err
	})
	return last, err
}

func collectItems(rows pgx.Rows) ([]item, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (item, error) {
		var i item
		err := row.Scan(&i.kind, &i.id)
		return i, err
	})
}

func itemInputs(items []item) ([]string, []string, []Slot) {
	kinds, ids := make([]string, len(items)), make([]string, len(items))
	slots := make([]Slot, len(items))
	for i, item := range items {
		kinds[i], ids[i], slots[i] = item.kind, item.id, ItemSlot(item.kind, item.id)
	}
	return kinds, ids, slots
}

var ageFillBatch = `select kind, id from embeddings
	where (kind, id) > ($1, $2) and kind ~ '^(` + windowKindAlternation + `)$'
	order by kind, id limit $3`

func (r *runner) fillAges(ctx context.Context) (bool, error) {
	var done bool
	err := r.write(ctx, func(tx pgx.Tx) error {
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
			kinds, ids, _ := itemInputs(items)
			kept, err := TakeItemOwners(ctx, tx, kinds, ids)
			if err != nil {
				return err
			}
			keptKinds, keptIDs, slots := make([]string, len(kept)), make([]string, len(kept)), make([]Slot, len(kept))
			for i, k := range kept {
				keptKinds[i], keptIDs[i], slots[i] = kinds[k], ids[k], ItemSlot(kinds[k], ids[k])
			}
			if err := LockSlots(ctx, tx, slots...); err != nil {
				return err
			}
			if err := r.requireActivation(ctx, tx, true); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, RefreshWindowAges, keptKinds, keptIDs); err != nil {
				return err
			}
			last := items[len(items)-1]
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
	return done, err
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
// the activation over, and no process embeds until an activation has ended.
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
	if _, err := tx.Exec(ctx, `lock table `+upkeepInputTables+` in access share mode`); err != nil {
		return err
	}
	if err := r.checkHold(ctx, tx, false); err != nil {
		return err
	}
	if err := r.requireActivation(ctx, tx, false); err != nil {
		return err
	}
	if err := requireOlderUpkeepSettled(ctx, tx); err != nil {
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
	if r.beforeActivationFill != nil {
		if err := r.beforeActivationFill(ctx, tx); err != nil {
			return err
		}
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
	select false, kind, model, matched, dead, sum(items)::bigint
	from differences group by kind, model, matched, dead having sum(items) <> 0
	union all
	select true, coalesce(w.kind, a.kind), coalesce(w.id, a.id), false, false, 0
	from expected_ages w full join search_upkeep_window_ages a using (kind, id)
	where w.queued or (w.model, w.pending_since) is distinct from (a.model, a.written_at)`

type WindowKey struct{ Kind, ID string }

func MeasureDrift(ctx context.Context, tx pgx.Tx, deltas map[Class]int64) ([]WindowKey, error) {
	rows, err := tx.Query(ctx, sourceDrift)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windows []WindowKey
	for rows.Next() {
		var age, matched, dead bool
		var kind, windowIDOrModel string
		var items int64
		if err := rows.Scan(&age, &kind, &windowIDOrModel, &matched, &dead, &items); err != nil {
			return nil, err
		}
		if age {
			windows = append(windows, WindowKey{Kind: kind, ID: windowIDOrModel})
		} else {
			deltas[Class{Kind: kind, Model: windowIDOrModel, Matched: matched, Dead: dead}] += items
		}
	}
	return windows, rows.Err()
}
