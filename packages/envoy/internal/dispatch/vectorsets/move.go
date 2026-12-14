package vectorsets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MovedChannel is the channel a move notifies in the transaction that records it (Move), and that
// each process listens on to read its state again (Follow): a move recorded by one process's fold
// moves the search of every process configured with the same two sets.
const MovedChannel = "dispatch_embedding_sets"

// missingKept is the most required items of the current set with no row in the next set that the
// move's check answers (moveStatement), and so the most that Move holds and probes again at each
// fold (missingStatement). The check reads every key of both sets only while none of those it
// found is still missing; a probe of each costs a few reads of a key.
const missingKept = 1000

// item is one item of a set: its kind and its id, the key it is stored under in either store.
type item struct {
	kind, id string
}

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

// moveCounts is what the move reads of the two sets but their rows, its arguments numbered from
// $1: the with list whose last member, kinds, is the two sets' counts by kind (setClasses, or
// embeddingsClasses for the embeddings store's set), and the condition, over kinds, that holds
// only where:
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
//     missed, or an owner the backfill and the trigger both missed, would lack from nothing. A
//     whole next set holds at least as many, since each counted item of the current set has a row
//     in it at either text version, and that row is an item too (a window's text at version 2
//     carries a context, so a window with nothing to embed at version 1 is an item at version 2,
//     never the other way). The counts alone do not prove that row there, since another owner's
//     surplus can make up a kind's count: the move's check of each item does (moveStatement);
//   - the next set's failed items in all are at most the current set's, over the whole set rather
//     than kind by kind (RC4).
//
// It reads the two sets' counts, the catalog's rows of the two sets, pg_index (IndexesStand) and
// the next set's owed marks, and no row of either store.
func moveCounts(current, next Set, identity string) (with, holds string, args []any) {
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
	with = `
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
	       from next_kinds n full join current_kinds c using (kind))`
	holds = `coalesce(bool_and(lacking = 0 and next_items >= current_items), true)
	   and coalesce(sum(next_failed), 0) <= coalesce(sum(current_failed), 0)
	   and exists (select 1 from public.embedding_sets s where s.id = ` + nextID + ` and s.filled_at is not null and s.dropped_at is null)
	   and exists (select 1 from public.embedding_sets s where s.id = ` + currentID + ` and s.dropped_at is null)
	   and ` + IndexesStand(names) + `
	   and ` + noOwnerOwed(nextID)
	return with, holds, args
}

// readyStatement is the move's first read at each fold, its arguments numbered from $1: a row
// where the counts hold the move (moveCounts) and no move from current to next is recorded yet,
// none otherwise. It reads no row of either store, so it costs a fold what the counts cost.
func readyStatement(current, next Set, identity string) (string, []any) {
	with, holds, args := moveCounts(current, next, identity)
	return with + `
	select true from kinds
	having ` + holds + `
	   and not exists (select 1 from public.embedding_set_moves m
	                   where m.from_set_id = ` + strconv.FormatInt(current.ID, 10) + ` and m.to_set_id = ` + strconv.FormatInt(next.ID, 10) + `)`, args
}

// required is the condition that the item whose kind and id are the SQL expressions kind and id is
// one the next set must hold a row of before search moves to it: an item the current set's counts
// count (Counted) whose source a meaning search still answers it from (live). kind and id name no
// alias the conditions read their tables under (e, s, c, i, a, ds, ad, m, k, n).
func required(current Set, kind, id string) string {
	return Counted(current, kind, id) + `
	  and ` + live(kind, id)
}

// Counted is the condition that the item whose kind and id are the SQL expressions kind and id is
// one the current set's counts count: in the embeddings store, a window of a kind its count
// triggers count (refs.WindowKinds) whose text has something to embed, or an issue whose state row
// counts it (search_coverage_issues.has_text), as migration 20261124011834 counts them; in a set of
// the new store, a row of the set whose text has something to embed, as recountSet counts it. Each
// reads one row by its key. kind and id name no alias it reads its tables under (e, s, c).
//
// A subquery keyed on one column ends in offset 0 here and in live: Postgres may otherwise run it
// as a hashed subplan, which reads the whole table into a hash for the few items tested.
func Counted(current Set, kind, id string) string {
	if current.Store == EmbeddingsStore {
		return `case when ` + kind + ` = 'issue'
		  then exists (select 1 from public.search_coverage_issues s where s.key = ` + id + ` and s.has_text offset 0)
		  else exists (select 1 from public.embeddings e
		               where e.kind = ` + kind + ` and e.id = ` + id + ` and e.kind in ` + refs.WindowKinds + `
		                 and e.text_snapshot ~ '[^[:space:]]') end`
	}
	return `exists (select 1 from public.embedding_set_rows c
	               where c.kind = ` + kind + ` and c.id = ` + id + ` and c.set_id = ` + strconv.FormatInt(current.ID, 10) + `
	                 and c.text_snapshot ~ '[^[:space:]]')`
}

// live is the condition that the source of the item whose kind and id are the SQL expressions kind
// and id stands as the meaning arm of its kind reads it, whichever set it reads (api's
// searchMeaningArms): an issue's row; a document window's artifact, a document with its
// document_search row and no delete marked (artifact_deletions); a comment window's comment; a
// message window's message and that message's issue; an ask window's ask. A row of a source that
// is gone, or of a document whose delete is marked, is one no meaning search answers, so the next
// set holds nothing back from search by lacking it. Each arm's tests of who searches (a project the
// caller reads, a node the caller sees) are no part of it. Each reads its source by its key, the
// owner key or the item's id read out of the window's id as the arms read them.
func live(kind, id string) string {
	owner := `split_part(` + id + `, '#', 1)`
	item := store.CanonicalUUID(`split_part(` + owner + `, '/', 2)`)
	return `case ` + kind + `
	  when 'issue' then exists (select 1 from public.issues i where i.key = ` + id + ` offset 0)
	  when '` + refs.DocumentWindowKind + `' then exists (
	    select 1 from public.artifacts a
	    where a.id = ` + store.CanonicalUUID(owner) + ` and a.kind = 'doc'
	      and exists (select 1 from public.document_search ds where ds.artifact_id = a.id)
	      and not exists (select 1 from public.artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	    offset 0)
	  when 'comment_block' then exists (select 1 from public.comments c where c.id = ` + item + ` offset 0)
	  when 'message_block' then exists (
	    select 1 from public.messages m join public.issues i on i.key = m.issue_key where m.id = ` + item + ` offset 0)
	  when 'ask_part' then exists (select 1 from public.asks k where k.id = ` + item + ` offset 0)
	  else false end`
}

// inNext is the condition that the next set, whose id is the literal nextID, holds a row of the
// item whose kind and id are the SQL expressions kind and id: a probe of embedding_set_rows' key,
// (kind, id, set_id).
func inNext(nextID, kind, id string) string {
	return `exists (select 1 from public.embedding_set_rows n where n.kind = ` + kind + ` and n.id = ` + id + ` and n.set_id = ` + nextID + `)`
}

// uncovered is every key of the current set whose item may be required and that the next set holds
// no row of, as (kind, id): the embeddings store's windows of the counted kinds and the issues of
// search_coverage_issues, or the rows of a set of the new store. It reads keys alone, so a store's
// key serves both sides: an item's text and its source, which decide whether it is required
// (required), are read only for a key the next set lacks.
func uncovered(current, next Set) string {
	nextID := strconv.FormatInt(next.ID, 10)
	if current.Store == EmbeddingsStore {
		return `select e.kind, e.id from public.embeddings e
		  where e.kind in ` + refs.WindowKinds + ` and not ` + inNext(nextID, "e.kind", "e.id") + `
		union all
		select 'issue', s.key from public.search_coverage_issues s where not ` + inNext(nextID, "'issue'", "s.key")
	}
	return `select c.kind, c.id from public.embedding_set_rows c
	  where c.set_id = ` + strconv.FormatInt(current.ID, 10) + ` and not ` + inNext(nextID, "c.kind", "c.id")
}

// RequiredMissingStatement is every item the move from current to next requires (required) whose
// kind and id next holds no row of, as one select of (kind, id) with no argument, no
// limit and no order: the move's check (moveStatement) reads its first missingKept rows. The keys
// the next set lacks are read first behind offset 0, so the planner tests each of them (required)
// after the anti-join of the two keys, and reads no row's text and no source where the next set
// holds the key.
func RequiredMissingStatement(current, next Set) string {
	return `select u.kind, u.id from (` + uncovered(current, next) + ` offset 0) u
	where ` + required(current, "u.kind", "u.id")
}

// moveStatement is the move from current to next, its arguments numbered from $1, as one insert
// into embedding_set_moves, which it makes only where the counts hold it (moveCounts) and, at the
// statement's one snapshot, every item the current set's counts count whose source a meaning
// search still answers it from has a row of its kind and id in the next set
// (RequiredMissingStatement). A window's id and covers are read from its blocks alone
// (itemblocks.Windows), so an owner's windows carry the same ids at either text version, and the
// next set holds one row of each key: a row is the item's row, whatever its text. An owner the
// current set counts no item of, one of empty blocks alone, and a row whose source is gone, hold
// the move back on no row. missing keeps the first missingKept of the items it lacks.
//
// It answers those required items, as an array of their kinds and one of their ids, empty where
// every one has its row, and whether it recorded the move: it records the move's counts as it read
// them, the next set's lacking (0) and failed items and the current set's failed items. A move
// already recorded for the pair is left as it is.
func moveStatement(current, next Set, identity string) (string, []any) {
	with, holds, args := moveCounts(current, next, identity)
	currentID, nextID := strconv.FormatInt(current.ID, 10), strconv.FormatInt(next.ID, 10)
	return with + `,
	     missing (kind, id) as materialized (` + RequiredMissingStatement(current, next) + `
	       limit ` + strconv.Itoa(missingKept) + `),
	     moved as (
	       insert into public.embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed)
	       select ` + currentID + `, ` + nextID + `, coalesce(sum(lacking), 0), coalesce(sum(next_failed), 0), coalesce(sum(current_failed), 0)
	       from kinds
	       having ` + holds + `
	          and not exists (select 1 from missing)
	       on conflict (from_set_id, to_set_id) do nothing
	       returning 1)
	select coalesce(array_agg(kind), '{}'), coalesce(array_agg(id), '{}'), (select count(*) from moved) > 0
	from missing`, args
}

// missingStatement answers whether one of the items whose kinds and ids are $1 and $2 is still an
// item the next set must hold (required) that it holds no row of (inNext): a probe of each item's
// key in either set and of its source.
func missingStatement(current, next Set) string {
	return `select exists (
	  select 1 from unnest($1::text[], $2::text[]) as held (kind, id)
	  where ` + required(current, "held.kind", "held.id") + ` and not ` + inNext(strconv.FormatInt(next.ID, 10), "held.kind", "held.id") + `)`
}

// Move runs the move from sets' current set to its next one in tx, embedqueue's fold's
// transaction, which holds CountsLock and has folded every count it sees, and notifies
// MovedChannel in the same transaction when it records one, so every process reads its state
// again once the move commits (Follow). A state with no next set, or whose move is recorded
// already, runs nothing. It answers whether it recorded the move.
//
// The move's statement reads every key of both sets (moveStatement), which at the corpus's size is
// a read of millions of keys under the counts lock, so Move runs it only where the counts hold the
// move (readyStatement), and keeps the required items it found missing (Sets.missing). While one
// of those is still missing (missingStatement), the next set is not whole, and Move reads no more.
// So a fold reads every key again only once the next set holds a row of each item last found
// missing, or the item is required no more, and each of those is a write. Only moveStatement
// records the move, at its own snapshot, so an item the current set gained since the check that
// held the others holds the move back too. A statement that fails leaves the items held as they
// were: embedqueue's fold bounds Move behind a savepoint, and the next fold probes them again.
func Move(ctx context.Context, tx pgx.Tx, sets *Sets) (bool, error) {
	state := sets.State()
	if state == nil || state.Current == nil || state.Next == nil || state.Moved {
		return false, nil
	}
	current, next := *state.Current, *state.Next
	sets.moving.Lock()
	defer sets.moving.Unlock()
	statement, args := readyStatement(current, next, sets.current.Identity)
	var ready bool
	switch err := tx.QueryRow(ctx, statement, args...).Scan(&ready); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read whether search may move from %s to %s: %w", current, next, err)
	}
	if len(sets.missing) > 0 {
		kinds, ids := make([]string, len(sets.missing)), make([]string, len(sets.missing))
		for i, missing := range sets.missing {
			kinds[i], ids[i] = missing.kind, missing.id
		}
		var stillMissing bool
		if err := tx.QueryRow(ctx, missingStatement(current, next), kinds, ids).Scan(&stillMissing); err != nil {
			return false, fmt.Errorf("read whether %s still lacks an item of %s: %w", next, current, err)
		}
		if stillMissing {
			return false, nil
		}
	}
	statement, args = moveStatement(current, next, sets.current.Identity)
	var kinds, ids []string
	var moved bool
	if err := tx.QueryRow(ctx, statement, args...).Scan(&kinds, &ids, &moved); err != nil {
		return false, fmt.Errorf("move search from %s to %s: %w", current, next, err)
	}
	sets.missing = sets.missing[:0]
	for i := range kinds {
		sets.missing = append(sets.missing, item{kind: kinds[i], id: ids[i]})
	}
	if !moved {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MovedChannel); err != nil {
		return false, fmt.Errorf("announce the move from %s to %s: %w", current, next, err)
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
