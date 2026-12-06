package vectorsets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// MovedChannel is the channel a move notifies in the transaction that records it (Move), and that
// each process listens on to read its state again (Follow): a move recorded by one process's fold
// moves the search of every process configured with the same two sets.
const MovedChannel = "dispatch_embedding_sets"

// setClasses is the classes of the counts of the set of the new store whose id is the literal id,
// summed over its base rows and its delta rows not yet folded, as (kind, current, dead, items): a
// row of the set is current when it holds a vector of its current text, since the set fixes its
// identity.
func setClasses(id string) string {
	return `select kind, matched, dead, sum(items)::bigint
		from (select kind, matched, dead, items from public.embedding_set_counts where set_id = ` + id + `
		      union all
		      select kind, matched, dead, items from public.embedding_set_count_deltas where set_id = ` + id + `) kept
		group by kind, matched, dead`
}

// embeddingsClasses is the classes of the embeddings store's counts (migration
// 20261124011834_search_coverage_counts) of the kinds the meaning arms read, summed over the base
// rows and the delta rows not yet folded, as (kind, current, dead, items): a class is current where
// it is matched under identity, the text expression of the current embedder's identity, as
// embedqueue's coverage report counts the embeddings store's current items.
func embeddingsClasses(identity string) string {
	return `select kind, matched and model = ` + identity + `, dead, sum(items)::bigint
		from (select kind, model, matched, dead, items from public.search_coverage_counts
		      union all
		      select kind, model, matched, dead, items from public.search_coverage_deltas) kept
		where kind in ` + MeaningKinds + `
		group by kind, matched and model = ` + identity + `, dead`
}

// moveStatement is the move from current to next, its arguments numbered from $1, as one insert
// into embedding_set_moves. It reads the two sets' counts (setClasses, or embeddingsClasses for the
// embeddings store's set), the catalog's rows of the two sets and pg_index (IndexesStand), and no
// row of the sets themselves, and inserts the move only where:
//
//   - the next set is filled (embedding_sets.filled_at, which Fold records), no owner is owed its
//     windows in it (noOwnerOwed, Fold's own check, read again here because filled_at is recorded
//     once and never cleared: a rename or a retitle after it marks an owner whose windows the set
//     holds at the name or the title before, and the move must wait for that owner's write), and
//     neither set is dropped;
//   - every index of the next set that its reads need stands valid in pg_index: the base indexes
//     of IndexStatements, its HNSW indexes and its B-tree on kind and project (case B of
//     dispatch://INFRA-5538's plan: main makes no per-project index);
//   - every kind's lacking is 0 in the next set, and the next set holds at least the current set's
//     items of each kind: a set of the new store counts its own rows alone, so an issue its trigger
//     missed, or an owner the backfill and the trigger both missed, would lack from nothing, while
//     every item of the current set has a row in the next at either text version (a window's text
//     at version 2 carries a context, so a window with nothing to embed at version 1 is an item at
//     version 2, never the other way);
//   - the next set's failed items in all are at most the current set's, over the whole set rather
//     than kind by kind (RC4).
//
// The move records its counts as it read them: the next set's lacking (0) and failed items and the
// current set's failed items. A move already recorded for the pair is left as it is.
func moveStatement(current, next Set, identity string) (string, []any) {
	var args []any
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	currentID, nextID := strconv.FormatInt(current.ID, 10), strconv.FormatInt(next.ID, 10)
	currentClasses := setClasses(currentID)
	if current.Store == EmbeddingsStore {
		currentClasses = embeddingsClasses(bind(identity) + "::text")
	}
	names := bind(IndexNames(next)) + "::text[]"
	return `
	with current_classes (kind, current, dead, items) as (` + currentClasses + `),
	     next_classes (kind, current, dead, items) as (` + setClasses(nextID) + `),
	     current_kinds as (
	       select kind, sum(items) as items, coalesce(sum(items) filter (where dead and not current), 0) as failed
	       from current_classes group by kind),
	     next_kinds as (
	       select kind, sum(items) as items,
	              coalesce(sum(items) filter (where not current and not dead), 0) as lacking,
	              coalesce(sum(items) filter (where dead and not current), 0) as failed
	       from next_classes group by kind),
	     kinds as (
	       select coalesce(n.items, 0) as next_items, coalesce(n.lacking, 0) as lacking, coalesce(n.failed, 0) as next_failed,
	              coalesce(c.items, 0) as current_items, coalesce(c.failed, 0) as current_failed
	       from next_kinds n full join current_kinds c using (kind))
	insert into public.embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed)
	select ` + currentID + `, ` + nextID + `, coalesce(sum(lacking), 0), coalesce(sum(next_failed), 0), coalesce(sum(current_failed), 0)
	from kinds
	having coalesce(bool_and(lacking = 0 and next_items >= current_items), true)
	   and coalesce(sum(next_failed), 0) <= coalesce(sum(current_failed), 0)
	   and exists (select 1 from public.embedding_sets s where s.id = ` + nextID + ` and s.filled_at is not null and s.dropped_at is null)
	   and exists (select 1 from public.embedding_sets s where s.id = ` + currentID + ` and s.dropped_at is null)
	   and ` + IndexesStand(names) + `
	   and ` + noOwnerOwed(nextID) + `
	on conflict (from_set_id, to_set_id) do nothing
	returning to_lacking`, args
}

// Move runs the move from the process's current set to its next one (moveStatement) in tx,
// embedqueue's fold's transaction, which holds CountsLock and has folded every count it sees, and
// notifies MovedChannel in the same transaction when it records one, so every process reads its
// state again once the move commits (Follow). identity is the current embedder's identity, which
// the embeddings store's counts class its current items by. A state with no next set, or whose move
// is recorded already, runs nothing. It answers whether it recorded the move.
func Move(ctx context.Context, tx pgx.Tx, state *State, identity string) (bool, error) {
	if state == nil || state.Current == nil || state.Next == nil || state.Moved {
		return false, nil
	}
	statement, args := moveStatement(*state.Current, *state.Next, identity)
	var lacking int64
	switch err := tx.QueryRow(ctx, statement, args...).Scan(&lacking); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("move search from %s to %s: %w", state.Current, state.Next, err)
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MovedChannel); err != nil {
		return false, fmt.Errorf("announce the move from %s to %s: %w", state.Current, state.Next, err)
	}
	return true, nil
}

// Follow reads the process's state again (Reload) each time wake is signalled, until ctx ends:
// cmd/dispatch's wake on MovedChannel, which a move notifies and which the listener hub also
// signals after each LISTEN it makes, so a move recorded while the listener was down is read once
// it is up again. A failed read is logged, and the next wake, or the counts loop's next fold, which
// reads the state too, reads it again.
func (s *Sets) Follow(ctx context.Context, wake <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			if err := s.Reload(ctx); err != nil && ctx.Err() == nil {
				slog.Error("dispatch vectorsets: read the vector sets again after a move was announced", "error", err)
			}
		}
	}
}
