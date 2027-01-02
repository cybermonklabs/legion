package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const meaningVectorStaleSweepCopies = 2000

const meaningVectorStaleSweepBatches = 10

// SweepStaleMeaningVectorCopies runs one bounded pass of the sweep that deletes the copies an
// earlier release left unreadable: each copy whose owner is not, as it is now, of the copy's
// partition's project (meaning_vectors_owner, which also gives no owner for a document carrying a
// delete mark an earlier build wrote). It answers the copies it deleted and whether the sweep is
// done.
//
// It reads its progress row first (meaning_vectors_stale_sweep, migration 20261222230009), and a
// done sweep returns there, after one read. Otherwise each batch, a transaction of its own, reads
// the next owners after the cursor in (kind, owner_id) order through the owner index, whole owners
// until they hold at least meaningVectorStaleSweepCopies copies, so that a batch can pass that number
// by the rest of its last owner, tries each owner's advisory key exclusively (the key the
// sync holds shared and the hides take exclusively), deletes the stale copies of the owners before
// the first whose key another session holds, and records the last of them as the cursor; a batch
// that finds no owner after the cursor marks the sweep done. It never waits for a key, since it
// holds the keys it has, and each write to those owners waits for them. A batch whose first owner is
// held moves nothing and ends the pass, so the next pass starts at that owner. No transaction stays
// open between batches, so the sweep holds back no repair's wait and keeps no deleted row recently
// dead for a rebuild.
func SweepStaleMeaningVectorCopies(ctx context.Context, pool *Pool) (deleted int64, done bool, err error) {
	if err := pool.QueryRow(ctx, `select done from public.meaning_vectors_stale_sweep`).Scan(&done); err != nil {
		return 0, false, fmt.Errorf("read the stale meaning vector sweep's progress: %w", err)
	}
	for batch := 0; !done && batch < meaningVectorStaleSweepBatches; batch++ {
		var n int64
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			n, done, err = sweepStaleMeaningVectorBatch(ctx, tx)
			return err
		})
		var held staleSweepOwnerHeldError
		if errors.As(err, &held) {
			slog.Info(staleSweepOwnerBusyLine, "kind", held.kind, "owner", held.owner)
			return deleted, false, nil
		}
		if err != nil {
			return deleted, false, fmt.Errorf("sweep stale meaning vector copies: %w", err)
		}
		deleted += n
	}
	return deleted, done, nil
}

var errStaleSweepMoved = errors.New("the stale meaning vector sweep's progress moved under this batch")

const staleSweepOwnerBusyLine = "dispatch: another session holds the key of the stale meaning vector sweep's next owner; the next pass goes on from that owner"

type staleSweepOwnerHeldError struct{ kind, owner string }

func (held staleSweepOwnerHeldError) Error() string {
	return fmt.Sprintf("another session holds the key of %s %s", held.kind, held.owner)
}

func lockStaleSweepProgress(ctx context.Context, tx pgx.Tx) error {
	return ExecLockWait(ctx, tx, `select 1 from public.meaning_vectors_stale_sweep for update`)
}

func tryStaleSweepOwners(ctx context.Context, tx pgx.Tx, kinds, keys []string) (taken int, err error) {
	err = advisorystore.TryMeaningVectorsOwners(`
		select coalesce(min(k.place) filter (where not k.taken), count(*) + 1) - 1
		  from (select o.place, `+advisorystore.MeaningVectorsOwnerTry("o.kind", "o.key")+` as taken
		          from unnest($1::text[], $2::text[]) with ordinality as o(kind, key, place)) k`, kinds, keys).Scan(ctx, tx, &taken)
	return taken, err
}

func sweepStaleMeaningVectorBatch(ctx context.Context, tx pgx.Tx) (int64, bool, error) {
	var afterKind, afterOwner *string
	var done bool
	if err := lockStaleSweepProgress(ctx, tx); err != nil {
		return 0, false, err
	}
	if err := tx.QueryRow(ctx, `select after_kind, after_owner, done from public.meaning_vectors_stale_sweep`).Scan(&afterKind, &afterOwner, &done); err != nil {
		return 0, false, err
	}
	if done {
		return 0, true, nil
	}
	rows, err := tx.Query(ctx, `
		with owners as (
		  select kind, owner_id, count(*) as copies, min(split_part(id, '#', 1)) as owner_key
		    from public.meaning_vectors
		   where $1::text is null or (kind, owner_id) > ($1::text, $2::text)
		   group by kind, owner_id
		   order by kind, owner_id
		   limit $3
		)
		select kind, owner_id, owner_key
		  from (select o.*, sum(copies) over (order by kind, owner_id) - copies as before from owners o) o
		 where before < $3
		 order by kind, owner_id`, afterKind, afterOwner, meaningVectorStaleSweepCopies)
	if err != nil {
		return 0, false, err
	}
	var kinds, owners, keys []string
	for rows.Next() {
		var kind, owner, key string
		if err := rows.Scan(&kind, &owner, &key); err != nil {
			rows.Close()
			return 0, false, err
		}
		kinds, owners, keys = append(kinds, kind), append(owners, owner), append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	if len(owners) == 0 {
		_, err := tx.Exec(ctx, `update public.meaning_vectors_stale_sweep set done = true, done_at = now()`)
		return 0, true, err
	}
	taken, err := tryStaleSweepOwners(ctx, tx, kinds, keys)
	if err != nil {
		return 0, false, err
	}
	if taken == 0 {
		return 0, false, staleSweepOwnerHeldError{kinds[0], owners[0]}
	}
	kinds, owners = kinds[:taken], owners[:taken]
	tag, err := tx.Exec(ctx, `
		delete from public.meaning_vectors v
		 using unnest($1::text[], $2::text[]) as b(kind, owner_id)
		 where v.kind = b.kind and v.owner_id = b.owner_id
		   and not exists (
		     select 1 from public.embeddings e
		      cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
		      where e.kind = v.kind and e.id = v.id
		        and e.embedding is not null and e.model is not null
		        and o.project_key = v.project_key
		   )`, kinds, owners)
	if err != nil {
		return 0, false, err
	}
	last := len(owners) - 1
	moved, err := tx.Exec(ctx, `update public.meaning_vectors_stale_sweep set after_kind = $1, after_owner = $2
		 where after_kind is not distinct from $3 and after_owner is not distinct from $4`, kinds[last], owners[last], afterKind, afterOwner)
	if err != nil {
		return 0, false, err
	}
	if moved.RowsAffected() != 1 {
		return 0, false, errStaleSweepMoved
	}
	return tag.RowsAffected(), false, nil
}
