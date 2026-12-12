package vectorsets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// namedGrace is how long after a registration took a set (embedding_sets.named_at) the drop keeps
// it, whatever the registry of live processes says. A process registers its sets early in its boot
// (Register) and records them in server_processes only when the registry admits it, after the rest
// of its boot and a wait of up to processes.LiveWindow and one processes.HeartbeatInterval for a
// refusing peer; a restarted process takes its sets again before its row is live. Ten minutes is
// far past that span, and a set no process names stays that much longer at no cost but its rows.
const namedGrace = 10 * time.Minute

// dropBatch is how many rows of a dropped set one statement deletes, of its rows and of its marks:
// each statement is a short transaction of its own, so a writer that meets one of those rows waits
// for one batch at most.
const dropBatch = 1000

// The truncate of the embeddings store once its set is dropped (truncateEmbeddingsStore): each try
// waits at most truncateLockTimeout for its locks, since a truncate waiting for ACCESS EXCLUSIVE
// holds every later reader and writer of the two tables behind it, and the tries are
// truncateTries, each pause twice the one before from truncateFirstPause. A recheck whose tries all
// met a lock is logged, and the next recheck tries again.
const (
	truncateLockTimeout = 500 * time.Millisecond
	truncateTries       = 5
	truncateFirstPause  = time.Second
)

// markDropped records dropped each live set that no process names: no id of $2 (this process's own
// sets and every live process's vector_set_ids), named no later than $1 seconds ago (namedGrace),
// and, for the embeddings store's set, only once a move from it is recorded and while no live
// process of a build before the column names it ($3, a null vector_set_ids). A dropped set's rows
// are no set's any more: no trigger and no window writer writes it again, the enqueue functions of
// the embeddings store included (migration 20261130135509), and no registration takes it again.
const markDropped = `
	update public.embedding_sets s set dropped_at = now()
	where s.dropped_at is null
	  and s.named_at < now() - make_interval(secs => $1)
	  and s.id <> all($2::integer[])
	  and (s.store = 'embedding_set_rows'
	       or (not $3 and exists (select 1 from public.embedding_set_moves m where m.from_set_id = s.id)))
	returning s.id, s.store`

// droppedSetsOfTheNewStore is every dropped set of the new store, in the order of their ids: the
// sets whose storage the drop takes away, once, and again where something was left of it.
const droppedSetsOfTheNewStore = selectSets + ` where store = 'embedding_set_rows' and dropped_at is not null order by id`

// droppedSetsHoldingStorage is the id of each dropped set of the new store that still holds a row,
// an owed mark or a count row, which the drop has storage to take away from. A dropped set's
// catalog row is kept as history, so without this read the drop would run every step over every
// set a deployment ever dropped at each recheck, for ever; a set whose indexes alone are left is
// taken by the index read beside it (Drop).
const droppedSetsHoldingStorage = `
	select s.id from public.embedding_sets s
	where s.store = 'embedding_set_rows' and s.dropped_at is not null
	  and (exists (select 1 from public.embedding_set_rows r where r.set_id = s.id)
	       or exists (select 1 from public.embedding_windows_owed o where o.set_id = s.id)
	       or exists (select 1 from public.embedding_set_counts c where c.set_id = s.id))`

// deleteSetRows deletes up to $2 rows of the dropped set $1, through the table's key.
const deleteSetRows = `
	with batch as (select kind, id from public.embedding_set_rows where set_id = $1 limit $2)
	delete from public.embedding_set_rows e using batch
	where e.set_id = $1 and e.kind = batch.kind and e.id = batch.id`

// deleteSetMarks deletes up to $2 owed marks of the dropped set $1, which it locks first in the
// mark order every statement takes marks in (migration 20261130135509's header,
// embedding_windows_owed), since a delete takes its rows in no set order.
const deleteSetMarks = `
	with locked as (
	  select o.set_id, o.kind, o.owner_key from public.embedding_windows_owed o
	  where o.set_id = $1
	  order by o.set_id, o.kind, o.owner_key
	  limit $2
	  for update)
	delete from public.embedding_windows_owed o using locked
	where o.set_id = locked.set_id and o.kind = locked.kind and o.owner_key = locked.owner_key`

// deleteSetCounts deletes the base rows and the delta rows of the dropped set $1's counts.
const deleteSetCounts = `
	with deltas as (delete from public.embedding_set_count_deltas where set_id = $1)
	delete from public.embedding_set_counts where set_id = $1`

// embeddingsStoreToEmpty reads whether the embeddings store's set is dropped while embeddings still
// holds a row.
const embeddingsStoreToEmpty = `
	select exists (select 1 from public.embedding_sets where store = 'embeddings' and dropped_at is not null)
	   and exists (select 1 from public.embeddings)`

// Drop is the coverage loop's drop of the vector sets no process names (embedqueue's recheck): own
// is the ids of this process's own sets (Sets.IDs). It records dropped, under registrationLock, so
// no registration takes a set while it is being dropped, each set no live process names and none
// named within namedGrace (markDropped); then it takes away the storage of every dropped set of the
// new store that still holds some, its indexes first, concurrently, so the deletes of its rows
// maintain none of them, then its rows and its owed marks in batches, then its count rows, and
// keeps its catalog row as history; and it empties the embeddings store once its set is dropped
// (truncateEmbeddingsStore). Each step finds what an earlier drop that stopped part way left, and
// finishes it.
//
// Which dropped sets have storage left is two reads of its own, since the catalog keeps a dropped
// set's row: the sets holding a row, a mark or a count (droppedSetsHoldingStorage), and the
// indexes of every dropped set that pg_index still holds (indexed, one read for all of them), so a
// set whose rows a drop took away before it failed to drop an index is taken here too. A set with
// none of them left costs nothing at this recheck or any later one.
func Drop(ctx context.Context, database *store.Store, own []int64) error {
	if err := markUnnamedDropped(ctx, database, own); err != nil {
		return err
	}
	rows, err := database.Pool.Query(ctx, droppedSetsOfTheNewStore)
	if err != nil {
		return fmt.Errorf("read the dropped vector sets: %w", err)
	}
	dropped, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return fmt.Errorf("read the dropped vector sets: %w", err)
	}
	if len(dropped) > 0 {
		left, indexes, err := droppedSetsLeft(ctx, database, dropped)
		if err != nil {
			return err
		}
		for _, set := range dropped {
			if !left[set.ID] && !anyIndexLeft(indexes, IndexNames(set)) {
				continue
			}
			if err := dropSetStorage(ctx, database, set); err != nil {
				return err
			}
		}
	}
	return truncateEmbeddingsStore(ctx, database)
}

// droppedSetsLeft is what the dropped sets still hold: the id of each that holds a row, a mark or
// a count (droppedSetsHoldingStorage), and the state of each index of theirs pg_index holds
// (indexed), by name.
func droppedSetsLeft(ctx context.Context, database *store.Store, dropped []Set) (map[int64]bool, map[string]bool, error) {
	rows, err := database.Pool.Query(ctx, droppedSetsHoldingStorage)
	if err != nil {
		return nil, nil, fmt.Errorf("read which dropped vector sets still hold rows: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, nil, fmt.Errorf("read which dropped vector sets still hold rows: %w", err)
	}
	left := make(map[int64]bool, len(ids))
	for _, id := range ids {
		left[id] = true
	}
	var names []string
	for _, set := range dropped {
		names = append(names, IndexNames(set)...)
	}
	indexes, err := indexed(ctx, database.Pool, names)
	if err != nil {
		return nil, nil, fmt.Errorf("read the indexes of the dropped vector sets: %w", err)
	}
	return left, indexes, nil
}

// anyIndexLeft reports whether states, as indexed read them, holds one of the indexes names
// names, valid or not: the test that a dropped set has an index left to drop.
func anyIndexLeft(states map[string]bool, names []string) bool {
	for _, name := range names {
		if _, present := states[name]; present {
			return true
		}
	}
	return false
}

// markUnnamedDropped is Drop's first step: markDropped, in one transaction under registrationLock,
// over the sets the live processes name (processes.Live) and own.
func markUnnamedDropped(ctx context.Context, database *store.Store, own []int64) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registrationLock); err != nil {
			return fmt.Errorf("drop the vector sets no process names: take the registration lock: %w", err)
		}
		live, err := processes.Live(ctx, tx)
		if err != nil {
			return fmt.Errorf("drop the vector sets no process names: %w", err)
		}
		named := append([]int64{}, own...)
		namesEmbeddingsStore := false
		for _, process := range live {
			if process.VectorSetIDs == nil {
				namesEmbeddingsStore = true
			}
			named = append(named, process.VectorSetIDs...)
		}
		rows, err := tx.Query(ctx, markDropped, namedGrace.Seconds(), named, namesEmbeddingsStore)
		if err != nil {
			return fmt.Errorf("drop the vector sets no process names: %w", err)
		}
		var id int64
		var storeName string
		_, err = pgx.ForEachRow(rows, []any{&id, &storeName}, func() error {
			slog.Info("dispatch vectorsets: dropped a vector set no live process names", "set", id, "store", storeName)
			return nil
		})
		if err != nil {
			return fmt.Errorf("drop the vector sets no process names: %w", err)
		}
		return nil
	})
}

// dropSetStorage takes away what is left of the storage of set, a dropped set of the new store:
// its indexes (dropSetIndexes), then its rows and its owed marks a batch at a time, then its count
// rows under CountsLock, so no fold adds a delta to a base row it is deleting.
func dropSetStorage(ctx context.Context, database *store.Store, set Set) error {
	if err := dropSetIndexes(ctx, database, set); err != nil {
		return err
	}
	for _, batch := range []struct{ what, statement string }{{"rows", deleteSetRows}, {"owed marks", deleteSetMarks}} {
		var deleted int64
		for {
			tag, err := database.Pool.Exec(ctx, batch.statement, set.ID, dropBatch)
			if err != nil {
				return fmt.Errorf("delete the %s of the dropped %s: %w", batch.what, set, err)
			}
			if tag.RowsAffected() == 0 {
				break
			}
			deleted += tag.RowsAffected()
		}
		if deleted > 0 {
			slog.Info("dispatch vectorsets: deleted the "+batch.what+" of a dropped vector set", "set", set.ID, "deleted", deleted)
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, CountsLock); err != nil {
			return fmt.Errorf("take the counts lock: %w", err)
		}
		_, err := tx.Exec(ctx, deleteSetCounts, set.ID)
		return err
	}); err != nil {
		return fmt.Errorf("delete the counts of the dropped %s: %w", set, err)
	}
	return nil
}

// dropSetIndexes drops each index of IndexStatements(set) that the catalog still holds, valid or
// not, concurrently, on a connection of its own under indexBuilderLock, with the session the
// builder pins (BuildIndexes): so a builder that read set live before its drop finishes its build
// first, and builds nothing for it after. A drop that fails leaves the index INVALID, and the next
// drop drops it again.
//
// Which indexes the catalog holds is read under that lock and nowhere else: a builder that
// selected the set while it was live creates its indexes while it holds the lock, so a read
// before the lock could find none and let the rows be deleted under an index that stands a moment
// later. Drop's own read of them decides only whether a set with no row, mark or count left is
// worth this connection at all.
func dropSetIndexes(ctx context.Context, database *store.Store, set Set) error {
	indexes := IndexStatements(set)
	pooled, err := database.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("drop the indexes of %s: %w", set, err)
	}
	conn := pooled.Hijack()
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		defer cancel()
		_ = conn.Close(closing)
	}()
	if err := lockIndexBuilder(ctx, conn); err != nil {
		return err
	}
	if err := pgmigrate.PinIndexBuildSession(ctx, conn); err != nil {
		return fmt.Errorf("drop the indexes of %s: pin the session: %w", set, err)
	}
	present, err := indexed(ctx, conn, IndexNames(set))
	if err != nil {
		return fmt.Errorf("read the indexes of the dropped %s: %w", set, err)
	}
	for _, index := range indexes {
		if _, ok := present[index.Name]; !ok {
			continue
		}
		if _, err := conn.Exec(ctx, "drop index concurrently if exists "+pgx.Identifier{"public", index.Name}.Sanitize(), pgx.QueryExecModeExec); err != nil {
			return fmt.Errorf("drop the index %s of the dropped %s: %w", index.Name, set, err)
		}
		slog.Info("dispatch vectorsets: dropped an index of a dropped vector set", "set", set.ID, "index", index.Name)
	}
	return nil
}

// truncateEmbeddingsStore empties embeddings and embedding_issue_sources once the embeddings
// store's set is dropped (embeddingsStoreToEmpty), in a transaction whose locks each try waits at
// most truncateLockTimeout for, tried truncateTries times. The drop has stopped every writer of
// the table first: the enqueue functions write nothing once the set is dropped, and no process
// fills the set, since none names it and no registration takes it again.
func truncateEmbeddingsStore(ctx context.Context, database *store.Store) error {
	var toEmpty bool
	if err := database.Pool.QueryRow(ctx, embeddingsStoreToEmpty).Scan(&toEmpty); err != nil {
		return fmt.Errorf("read whether the dropped embeddings store holds rows: %w", err)
	}
	if !toEmpty {
		return nil
	}
	pause := truncateFirstPause
	for try := 1; ; try++ {
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf("set local lock_timeout = %d", truncateLockTimeout.Milliseconds())); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `truncate public.embeddings, public.embedding_issue_sources`)
			return err
		})
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			slog.Info("dispatch vectorsets: emptied the embeddings store, whose vector set is dropped", "tries", try)
			return nil
		case !errors.As(err, &pgErr) || pgErr.Code != "55P03" || try == truncateTries:
			return fmt.Errorf("empty the embeddings store, whose vector set is dropped (try %d): %w", try, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		pause *= 2
	}
}
