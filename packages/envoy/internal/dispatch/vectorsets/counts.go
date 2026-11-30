package vectorsets

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// countsLock is the transaction advisory lock under which the coverage counts are folded and
// recounted, embedqueue's countsLock word for word: a recount of a set takes it, so no fold adds
// a delta to a base row the recount is replacing.
const countsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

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

// Recount counts every class of set from its rows again (recountSet), in one transaction under the
// counts lock, bounded by recountBound. A load that fired no trigger, such as a restore of a
// night, which the count triggers never saw, is counted by it.
func Recount(ctx context.Context, database *store.Store, set Set) error {
	ctx, cancel := context.WithTimeout(ctx, recountBound)
	defer cancel()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(recountBound)+"; "+countsLock); err != nil {
			return fmt.Errorf("bound the statements and take the counts lock: %w", err)
		}
		_, err := tx.Exec(ctx, recountSet, set.ID)
		return err
	}); err != nil {
		return fmt.Errorf("recount %s: %w", set, err)
	}
	return nil
}

// uncountedSets is every live set of the new store that holds no row of embedding_set_counts.
const uncountedSets = selectSets + ` s
	where s.store = 'embedding_set_rows' and s.dropped_at is null
	  and not exists (select 1 from public.embedding_set_counts c where c.set_id = s.id)
	order by s.id`

// RecountUncounted recounts (Recount) every live set of the new store that holds no counts row: a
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
		if err := Recount(ctx, database, set); err != nil {
			return err
		}
		slog.Info("dispatch vectorsets: recounted a vector set that held no counts", "set", set.ID,
			"elapsed_ms", time.Since(started).Milliseconds())
	}
	return nil
}
