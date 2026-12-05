package vectorsets

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CountsLock takes the one transaction-scoped advisory lock (pg_advisory_xact_lock) under which
// every coverage count is folded and recounted, the embeddings store's (embedqueue's fold, recount
// and fill) and each set's of the new store (Fold, Recount) alike, which ends with the transaction
// that took it. So no fold adds a delta to a base row a recount is replacing, and the move (Move),
// which runs in the fold's transaction, reads the counts no fold or recount is changing.
const CountsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

// foldSetDeltas moves every delta row of a set of the new store that its snapshot sees into the
// base, as embedqueue's foldDeltas moves the embeddings store's: it deletes them and adds their sums
// to the base rows of their classes, in one statement, so a reader sees the delta rows or the base
// they were folded into, never both and never neither. A delta of a transaction that has not
// committed at its snapshot is not visible to the delete and stays for the next fold.
const foldSetDeltas = `
	with moved as (delete from public.embedding_set_count_deltas returning set_id, kind, matched, dead, items)
	insert into public.embedding_set_counts (set_id, kind, matched, dead, items)
	select set_id, kind, matched, dead, sum(items)::bigint from moved group by set_id, kind, matched, dead
	on conflict (set_id, kind, matched, dead) do update set items = embedding_set_counts.items + excluded.items`

// unfilledSets is every live set of the new store not yet filled whose owners are all marked and
// which holds a row of every issue: the sets Fold may record filled.
const unfilledSets = selectSets + ` s
	where s.store = 'embedding_set_rows' and s.dropped_at is null and s.filled_at is null
	  and s.marked_at is not null and s.issues_filled_at is not null
	order by s.id`

// noOwnerOwed is the condition that no owner is owed its windows in the set whose id is the SQL
// expression id: recordFilled's check, which the move reads again for the set it moves to
// (moveStatement), since filled_at is recorded once and a rename or a retitle can mark an owner
// after it.
func noOwnerOwed(id string) string {
	return `not exists (select 1 from public.embedding_windows_owed o where o.set_id = ` + id + `)`
}

// recordFilled records set $1 filled (embedding_sets.filled_at) while no owner is owed its windows
// in it. The first record stands.
var recordFilled = `
	update public.embedding_sets s set filled_at = now()
	where s.id = $1 and s.filled_at is null
	  and ` + noOwnerOwed("s.id")

// Fold folds the delta rows of every set of the new store into its counts (foldSetDeltas), then
// records filled each live set whose indexes stand in pg_index (indexed), whose owners were all
// marked (marked_at) and are owed nothing now, and which holds a row of every issue
// (issues_filled_at): so its counts are folded when it is recorded filled, and it stays filled. tx
// is embedqueue's fold's transaction, which holds CountsLock.
func Fold(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, foldSetDeltas); err != nil {
		return fmt.Errorf("fold the vector sets' counts: %w", err)
	}
	rows, err := tx.Query(ctx, unfilledSets)
	if err != nil {
		return fmt.Errorf("read the vector sets not filled yet: %w", err)
	}
	sets, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return fmt.Errorf("read the vector sets not filled yet: %w", err)
	}
	for _, set := range sets {
		names := IndexNames(set)
		states, err := indexed(ctx, tx, names)
		if err != nil {
			return fmt.Errorf("read whether the indexes of %s stand: %w", set, err)
		}
		if !allStand(names, states) {
			continue
		}
		if _, err := tx.Exec(ctx, recordFilled, set.ID); err != nil {
			return fmt.Errorf("record %s filled: %w", set, err)
		}
	}
	return nil
}

// recountBound bounds one set's recount, as embedqueue's coverageRecountTimeout bounds the
// recount of the embeddings store's counts.
const recountBound = 80 * time.Second

// recountSet counts set $1's classes from its rows at the statement's one snapshot, as
// embedqueue's recountStatement counts embeddings': it replaces the set's base rows with the
// counts, a class the rows no longer hold at 0, and deletes the set's delta rows. A delta of a
// transaction that committed before that snapshot is in the rows counted and goes; one of any
// other transaction is not visible to the delete and stays for the next fold. A row is an item
// when its text has something to embed, and matched when it holds a vector of its current text,
// as the count triggers of migration 20261130135509 class it.
const recountSet = `
	with counted (kind, matched, dead, items) as (
	       select kind, coalesce(embedding is not null and embedded_hash = content_hash, false), dead, count(*)
	       from public.embedding_set_rows
	       where set_id = $1 and text_snapshot ~ '[^[:space:]]'
	       group by 1, 2, 3),
	     moved as (delete from public.embedding_set_count_deltas where set_id = $1),
	     kept as (select kind, matched, dead from public.embedding_set_counts where set_id = $1)
	insert into public.embedding_set_counts (set_id, kind, matched, dead, items)
	select $1, kind, matched, dead, coalesce(counted.items, 0)
	from counted full join kept using (kind, matched, dead)
	on conflict (set_id, kind, matched, dead) do update set items = excluded.items
	where embedding_set_counts.items is distinct from excluded.items`

// recount counts every class of set from its rows again (recountSet), in one transaction under the
// counts lock, bounded by recountBound. A load that fired no trigger, such as a restore of a
// night, which the count triggers never saw, is counted by it.
func recount(ctx context.Context, database *store.Store, set Set) error {
	ctx, cancel := context.WithTimeout(ctx, recountBound)
	defer cancel()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(recountBound)+"; "+CountsLock); err != nil {
			return fmt.Errorf("bound the statements and take the counts lock: %w", err)
		}
		return RecountIn(ctx, tx, set)
	}); err != nil {
		return fmt.Errorf("recount %s: %w", set, err)
	}
	return nil
}

// RecountIn counts every class of set from its rows again (recountSet) in tx, a transaction that
// holds CountsLock: recount's, or one of embedqueue's recount, which recounts every live set of the
// new store on the schedule it recounts the embeddings store's counts on (LiveSets).
func RecountIn(ctx context.Context, tx pgx.Tx, set Set) error {
	_, err := tx.Exec(ctx, recountSet, set.ID)
	return err
}

// LiveSets is every live set of the new store, in the order of their ids.
func LiveSets(ctx context.Context, database *store.Store) ([]Set, error) {
	rows, err := database.Pool.Query(ctx, liveSetsOfTheNewStore)
	if err != nil {
		return nil, fmt.Errorf("read the live vector sets: %w", err)
	}
	sets, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return nil, fmt.Errorf("read the live vector sets: %w", err)
	}
	return sets, nil
}

// uncountedSets is every live set of the new store that holds no row of embedding_set_counts.
const uncountedSets = selectSets + ` s
	where s.store = 'embedding_set_rows' and s.dropped_at is null
	  and not exists (select 1 from public.embedding_set_counts c where c.set_id = s.id)
	order by s.id`

// RecountUncounted recounts (recount) every live set of the new store that holds no counts row: a
// set restored from a night, whose counts the export does not carry and whose rows no trigger
// counted, or a set with no row yet, whose recount writes nothing. cmd/dispatch runs it at boot,
// before the process serves, so no count of such a set is read before it is counted.
func RecountUncounted(ctx context.Context, database *store.Store) error {
	rows, err := database.Pool.Query(ctx, uncountedSets)
	if err != nil {
		return fmt.Errorf("read the vector sets that hold no counts: %w", err)
	}
	sets, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return fmt.Errorf("read the vector sets that hold no counts: %w", err)
	}
	for _, set := range sets {
		started := time.Now()
		if err := recount(ctx, database, set); err != nil {
			return err
		}
		slog.Info("dispatch vectorsets: recounted a vector set that held no counts", "set", set.ID,
			"elapsed_ms", time.Since(started).Milliseconds())
	}
	return nil
}
