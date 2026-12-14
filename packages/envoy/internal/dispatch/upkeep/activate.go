package upkeep

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lockUpkeepInputs is the relation lock of every input of the counts.
const lockUpkeepInputs = `lock table issues, artifacts, artifact_versions, embeddings,
	components, check_results, handoffs in access share mode`

// lockInputs takes lockUpkeepInputs in tx, as a worker batch does, a wait that lifts only the
// session's default statement_timeout (store.ExecLockWait): a truncate or a migration ahead holds
// its relations through its whole transaction.
func lockInputs(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, lockUpkeepInputs)
}

// fillInputsLock is lockUpkeepInputs as the activation's fill (fillCounts) takes it: the first
// statement of its repeatable-read transaction, sent alone, so the snapshot its counts share is
// taken once the relations are held. A lift of the default (store.ExecLockWait) is a select,
// which would take the snapshot before the wait, and a truncate that committed in between would
// read as empty under it; so this wait stays under the role's default, and a fill it cuts fails
// and runs again.
const fillInputsLock = lockUpkeepInputs

func (r *runner) activate(ctx context.Context) error {
	if err := r.write(ctx, func(tx pgx.Tx) error {
		// A registration can disable marking as soon as this transaction releases
		// the state row, but it cannot be overwritten by an activation's older read.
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

// awaitWriters waits for each client transaction of this database that was open when marking
// began, and then until the database holds no prepared transaction. It logs how many open
// transactions it waits for as it starts, and how long it waited once it is done.
func (r *runner) awaitWriters(ctx context.Context) error {
	// The cluster's snapshot xmin includes transactions in other databases and
	// can miss a local writer that took a repeatable-read snapshot without an xid.
	// Capture virtual transactions after enabling marking; a backend's next
	// transaction has a different virtual xid and does not extend this wait.
	// Only a client backend writes a source row (store.ClientBackend): an autovacuum
	// worker, which holds its virtual xid through the whole run of a table, is not waited for.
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
		// Check prepared transactions after the live locks: PREPARE lists the
		// transaction before it releases the virtual lock.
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

// pendingKey is a row's key in embeddings_pending, the cursor of the reconcile's first pass.
type pendingKey struct {
	at pgtype.Timestamptz
	item
}

// windowKindAlternation is refs.WindowKinds, a literal SQL list of quoted kinds, as a regex
// alternation, for statements whose index condition must not take `kind = ANY (...)`.
var windowKindAlternation = func() string {
	kinds := strings.Split(strings.Trim(refs.WindowKinds, "()"), ",")
	for i, kind := range kinds {
		kinds[i] = strings.Trim(strings.TrimSpace(kind), "'")
	}
	return strings.Join(kinds, "|")
}()

// reconcilePending reads the next batch of the old shape's pending issues and windows after the
// cursor ($1, $2, $3), through embeddings_pending in that index's key order. The kind test is a
// filter: Postgres does not start a scan at a row comparison that it holds beside
// `kind = ANY (...)` in the index condition, which `kind in (...)` would join.
var reconcilePending = `select next_attempt_at, kind, id from embeddings
	where (next_attempt_at, kind, id) > ($1, $2, $3)
	  and kind ~ '^(issue|` + windowKindAlternation + `)$'
	  and embedded_hash is distinct from content_hash and not dead
	order by next_attempt_at, kind, id limit $4`

// reconcileItems reads the next batch after the cursor ($1, $2) of the old shape's dead windows,
// its dead issues and the queue's rows, in (kind, id) order.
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

// reconcile reconciles the queue with the old shape in two passes of batches, each batch a
// transaction of its own (reconcileBatch). The first pass reads the old shape's pending rows
// through embeddings_pending in that index's key order, (next_attempt_at, kind, id): Postgres
// cannot estimate `embedded_hash is distinct from content_hash`, so it plans a read of those
// rows in (kind, id) order as a walk of embeddings_pkey with a heap fetch for every row, which
// reads to the table's end where few rows are pending. The second pass reads the dead windows,
// the dead issues and the queue rows in (kind, id) order. A row whose next_attempt_at moves
// ahead of the first pass's cursor is read again, to the same result. A row whose
// next_attempt_at moves behind it took a write after marking began, whose mark or queue write
// carries it.
func (r *runner) reconcile(ctx context.Context) error {
	pending := pendingKey{at: pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}}
	for {
		var last pendingKey
		found, err := r.reconcileBatch(ctx, func(tx pgx.Tx) ([]item, error) {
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
			// Hand the batch on in (kind, id) order, the order the second pass reads in: the
			// owner locks, the slots and the rows of embeddings each take an order of their
			// own, but the queue's delete takes its rows in the order of the items.
			slices.SortFunc(items, func(a, b item) int {
				return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.id, b.id))
			})
			return items, nil
		})
		if err != nil {
			return err
		}
		if !found {
			break
		}
		pending = last
		if r.afterPendingBatch != nil {
			if err := r.afterPendingBatch(ctx, pending.at, pending.kind, pending.id); err != nil {
				return err
			}
		}
	}
	for cursor := (item{}); ; {
		var last item
		found, err := r.reconcileBatch(ctx, func(tx pgx.Tx) ([]item, error) {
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
		if err != nil || !found {
			return err
		}
		cursor = last
	}
}

// reconcileLimit is the number of items each reconcile batch reads: batchSize, unless a test set
// another.
func (r *runner) reconcileLimit() int {
	return cmp.Or(r.reconcileBatchSize, batchSize)
}

// reconcileBatch reconciles one batch of items with the old shape. read reads the batch once
// the kept triggers are known to stand; the batch then takes the items' owner locks, their slots
// and their rows of embeddings, and writes their queue rows. It answers whether read found any
// item.
func (r *runner) reconcileBatch(ctx context.Context, read func(pgx.Tx) ([]item, error)) (bool, error) {
	var found bool
	err := r.write(ctx, func(tx pgx.Tx) error {
		if err := r.requireActivation(ctx, tx, false); err != nil {
			return err
		}
		// The contract drops its first trigger on issues. Hold that relation from
		// the probe to commit so the legacy tables/columns cannot disappear meanwhile.
		if err := store.ExecLockWait(ctx, tx, `lock table issues in access share mode`); err != nil {
			return err
		}
		kept, err := KeptTriggers(ctx, tx)
		if err != nil || !kept {
			return err
		}
		items, err := read(tx)
		if err != nil || len(items) == 0 {
			return err
		}
		found = true
		kinds, ids, slots := itemInputs(items)
		owners, err := reconcileOwners(ctx, tx, kinds, ids)
		if err != nil {
			return err
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return err
		}
		if err := store.ExecLockWait(ctx, tx, `lock table embeddings in access share mode`); err != nil {
			return err
		}
		if err := LockSlots(ctx, tx, slots...); err != nil {
			return err
		}
		// Read the vector rows after the slots, before writing queue rows. Do not
		// read the text or the vectors over the connection.
		if err := store.ExecLockWait(ctx, tx, `select e.kind, e.id from embeddings e
			join unnest($1::text[], $2::text[]) as k(kind, id) using (kind, id)
			order by e.kind, e.id for share of e`, kinds, ids); err != nil {
			return err
		}
		if r.beforeReconcileWrite != nil {
			if err := r.beforeReconcileWrite(ctx); err != nil {
				return err
			}
		}
		if err := r.requireActivation(ctx, tx, true); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, reconcileQueue, kinds, ids, OwnSources)
		return err
	})
	return found, err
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
	next_attempt_at = case when q.content_hash = excluded.content_hash then q.next_attempt_at else excluded.next_attempt_at end,
	pending_since = case when q.content_hash = excluded.content_hash then q.pending_since else excluded.pending_since end,
	dead = excluded.dead or (q.content_hash = excluded.content_hash and q.dead),
	dead_model = case when excluded.dead or q.content_hash <> excluded.content_hash then excluded.dead_model else q.dead_model end
where q.content_hash <> excluded.content_hash or (excluded.dead and (not q.dead or q.dead_model is distinct from excluded.dead_model))
   or (q.covers, q.project_key) is distinct from (excluded.covers, excluded.project_key)`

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

func reconcileOwners(ctx context.Context, tx pgx.Tx, kinds, ids []string) ([]store.Owner, error) {
	rows, err := tx.Query(ctx, `with keys as materialized (
		select distinct kind, case when kind = 'document_block' then split_part(id, '#', 1)
			when kind = 'issue' then id else split_part(split_part(id, '#', 1), '/', 2) end as id
		from unnest($1::text[], $2::text[]) as k(kind, id)
	)
	select 'issue', id from keys where kind = 'issue'
	union select case when a.issue_key is not null then 'issue' else 'artifact' end,
		coalesce(a.issue_key, a.id::text) from keys k join artifacts a
		on a.id = case when k.kind = 'document_block' then case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end end
	union select case when c.issue_key is not null then 'issue' else 'artifact' end,
		coalesce(c.issue_key, c.artifact_id::text) from keys k join comments c
		on c.id = case when k.kind = 'comment_block' then case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end end
		where c.issue_key is not null or c.artifact_id is not null
	union select 'issue', m.issue_key from keys k join messages m
		on m.id = case when k.kind = 'message_block' then case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end end
		where m.issue_key is not null
	union select case when a.issue_key is not null then 'issue' else 'artifact' end,
		coalesce(a.issue_key, a.artifact_id::text) from keys k join asks a
		on a.id = case when k.kind = 'ask_part' then case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end end
		where a.issue_key is not null or a.artifact_id is not null`, kinds, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Owner, error) {
		var o store.Owner
		err := row.Scan(&o.Kind, &o.Key)
		return o, err
	})
}

// ageFillBatch reads the age fill's next batch of windows after the cursor ($1, $2), in
// embeddings_pkey's order. The kind test is a filter: Postgres does not start a scan at a row
// comparison that it holds beside `kind = ANY (...)` in the index condition, so with
// `kind in (...)` each batch would read every key before its cursor.
var ageFillBatch = `select kind, id from embeddings
	where (kind, id) > ($1, $2) and kind ~ '^(` + windowKindAlternation + `)$'
	order by kind, id limit $3`

func (r *runner) fillAges(ctx context.Context) (bool, error) {
	var done bool
	err := r.write(ctx, func(tx pgx.Tx) error {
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
			kinds, ids, slots := itemInputs(items)
			if err := LockSlots(ctx, tx, slots...); err != nil {
				return err
			}
			if err := r.requireActivation(ctx, tx, true); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, RefreshWindowAges, kinds, ids); err != nil {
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

// RefreshWindowAges repairs the age rows of the supplied (kind, id) pairs under their slot locks.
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

func (r *runner) fillCounts(ctx context.Context) error {
	tx, err := r.Leases.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer rollback(ctx, tx)
	if _, err := tx.Exec(ctx, fillInputsLock); err != nil {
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
	if r.beforeActivationFill != nil {
		if err := r.beforeActivationFill(ctx); err != nil {
			return err
		}
	}
	// The state holder fences this repeatable-read fill. Locking duty_holds at
	// this snapshot would either block renewal throughout the fill or fail when
	// renewal replaced the row. Every new holder must stamp state in step 1,
	// which conflicts with this update, and underHold cancels ctx on hold loss.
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
		coalesce(q.text_snapshot, e.text_snapshot) ~ '[^[:space:]]' as has_text
	from (select kind, id, text_snapshot, content_hash, embedded_hash, embedding, model
		from embeddings where kind in ` + refs.WindowKinds + `) e
	full join (select kind, id, text_snapshot, content_hash, dead from embedding_queue where kind in ` + refs.WindowKinds + `) q
	using (kind, id)
), counts(kind, model, matched, dead, items) as (` + sourceCounts + `)
insert into search_upkeep_counts (kind, model, matched, dead, items)
select kind, model, matched, dead, items from counts order by kind, model, matched, dead`

// sourceCounts totals the searchable items, as (kind, model, matched, dead, items), from a CTE
// windows of the window kinds' rows (kind, model, matched, dead, has_text) and the other upkeep
// inputs. The activation's fill (initialCounts) and the recount's measurement (sourceDrift) count
// from it.
const sourceCounts = `
	select kind, case when matched then coalesce(model, '') else '' end as model, matched, dead, count(*) as items
	from windows where has_text group by 1, 2, 3, 4
	union all select 'issue', model, matched, dead, count(*) from search_upkeep_issues where has_text group by model, matched, dead
	union all select 'document_version', '', false, false, count(*) from artifact_versions
	union all select 'result', '', false, false, count(*) from check_results
	union all select 'handoff', '', false, false, count(*) from handoffs
	union all select 'component', '', false, false, count(*) from components`

// sourceDrift reads, at its one snapshot, where the base stands apart from the source. A row whose
// first column is false is a class whose source total (sourceCounts) differs from its base count,
// as (kind, model, matched, dead, the source total less the base count). A row whose first column
// is true is a window, as (kind, id), whose vector holds its current text and whose stored age is
// not the one its vector and queue row name, or whose text is still queued.
//
// The worker writes source classes of marked issues minus their state classes. The recount's
// repairs (RepairIssueClasses) write that same difference for unmarked issues. Subtracting both
// from the source's issue total leaves exactly the state classes to compare with the base;
// comparing those directly avoids counting each unmarked repair twice.
const sourceDrift = `
	with windows as materialized (
		select coalesce(e.kind, q.kind) as kind, coalesce(e.id, q.id) as id,
			e.model, e.pending_since, q.id is not null as queued, coalesce(q.dead, false) as dead,
			coalesce(q.has_text, e.has_text) as has_text,
			coalesce(e.has_vector and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched
		from (
			select kind, id, model, pending_since, content_hash, embedded_hash,
				embedding is not null as has_vector, text_snapshot ~ '[^[:space:]]' as has_text
			from embeddings where kind in ` + refs.WindowKinds + ` offset 0
		) e full join (
			select kind, id, dead, content_hash, text_snapshot ~ '[^[:space:]]' as has_text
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

// WindowKey is a window's key in embeddings, embedding_queue and search_upkeep_window_ages.
type WindowKey struct{ Kind, ID string }

// MeasureDrift reads in tx where the base stands apart from the source, in one statement
// (sourceDrift): it adds to deltas, for each class whose source total differs from its base count,
// the source total less the base count, and answers each window whose stored age
// RefreshWindowAges would change, or whose text is still queued though its vector holds it.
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
