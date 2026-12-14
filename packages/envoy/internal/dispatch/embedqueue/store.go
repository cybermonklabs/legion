package embedqueue

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// writeHeld fences a result before any change. The share lock keeps a takeover from passing an
// accepted write. The final gate check serializes its commit against registration by the release before.
func (d Deps) writeHeld(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := d.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if err := duty.CheckHolder(ctx, tx, HoldName, d.Holder, true); err != nil {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	on, err := upkeep.LockActiveState(ctx, tx)
	if err != nil {
		return err
	}
	if !on {
		return errQueueGateOff
	}
	return tx.Commit(ctx)
}

// lockItems takes the source locks before either item's row. Take relation locks first so a
// truncate (which holds the relations before touching slots) cannot deadlock with a store. The
// two relation locks go in one round trip, each a wait that lifts only the session's default
// statement_timeout (store.QueueLockWait): a truncate or a migration ahead holds its relations
// through its whole transaction.
func lockItems(ctx context.Context, tx pgx.Tx, rows []pendingRow) error {
	batch := &pgx.Batch{}
	store.QueueLockWait(batch, "", `lock table issues, artifacts, artifact_versions in access share mode`)
	store.QueueLockWait(batch, "", `lock table embeddings, embedding_queue in row exclusive mode`)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	var owners []store.Owner
	slots := make([]upkeep.Slot, len(rows))
	for i, row := range rows {
		if row.kind == issueKind {
			owners = append(owners, store.IssueOwner(row.id))
		}
		slots[i] = upkeep.ItemSlot(row.kind, row.id)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	return upkeep.LockSlots(ctx, tx, slots...)
}

func itemKeys(rows []pendingRow) (kinds, ids, hashes []string) {
	kinds = make([]string, len(rows))
	ids = make([]string, len(rows))
	hashes = make([]string, len(rows))
	for i, row := range rows {
		kinds[i], ids[i], hashes[i] = row.kind, row.id, row.contentHash
	}
	return kinds, ids, hashes
}

// lockVectors and lockQueueRows take the vector rows and the queue rows of a take, each a wait
// that lifts only the session's default statement_timeout (store.ExecLockWait): a writer of the
// same item ahead holds its rows through its whole transaction.
const lockVectors = `select from embeddings e
	join unnest($1::text[], $2::text[]) v(kind, id) using (kind, id)
	order by e.kind, e.id for update of e`

const lockQueueRows = `select from embedding_queue q
	join unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash) using (kind, id, content_hash)
	order by q.kind, q.id for update of q`

// lockStore takes the locks a store takes, in its order, for rows: the source locks (lockItems),
// then their vector rows, then their queue rows. It answers rows' keys (itemKeys).
func lockStore(ctx context.Context, tx pgx.Tx, rows []pendingRow) (kinds, ids, hashes []string, err error) {
	if err = lockItems(ctx, tx, rows); err != nil {
		return nil, nil, nil, err
	}
	kinds, ids, hashes = itemKeys(rows)
	if err = store.ExecLockWait(ctx, tx, lockVectors, kinds, ids); err != nil {
		return nil, nil, nil, err
	}
	if err = store.ExecLockWait(ctx, tx, lockQueueRows, kinds, ids, hashes); err != nil {
		return nil, nil, nil, err
	}
	return kinds, ids, hashes, nil
}

var currentQueueHash = `q.content_hash = v.content_hash and case when q.kind = 'issue' then
	q.content_hash = (select ` + issueTextHash + ` from issues i where i.key = q.id)
	else true end`

// storeQueuedVector writes one row version per result. The subsequent queue delete must be a
// separate statement: the two transition triggers read each other's tables in write order.
var storeQueuedVector = `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash,
	covers, project_key, model, embedding, embedded_at, pending_since)
	select q.kind, q.id, q.text_snapshot, q.content_hash, q.content_hash,
		q.covers, q.project_key, $5, v.embedding::vector, now(), q.pending_since
	from unnest($1::text[], $2::text[], $3::text[], $4::text[]) v(kind, id, content_hash, embedding)
	join embedding_queue q using (kind, id)
	where ` + currentQueueHash + ` and ($6 or not q.dead)
	on conflict (kind,id) do update set text_snapshot = excluded.text_snapshot,
		content_hash = excluded.content_hash, embedded_hash = excluded.embedded_hash,
		covers = excluded.covers, project_key = excluded.project_key, model = excluded.model,
		embedding = excluded.embedding, embedded_at = excluded.embedded_at, pending_since = excluded.pending_since
	returning kind, id, content_hash`

const deleteStoredQueueRows = `delete from embedding_queue q using
	unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash)
	where (q.kind, q.id, q.content_hash) = (v.kind, v.id, v.content_hash)`

// storeQueued writes rows' vectors under the hold (writeHeld), after the locks a store takes
// (lockStore), and deletes the queue rows it stored. The vector write runs under
// commitStatementTimeout, set before it and given back after it in its own round trip
// (store.QueueStatementTimeout), so the transaction's other statements keep the bound they had.
func storeQueued(ctx context.Context, deps Deps, rows []pendingRow, vectors []string, allowDead bool) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	var stored int
	err := deps.writeHeld(ctx, func(tx pgx.Tx) error {
		kinds, ids, hashes, err := lockStore(ctx, tx, rows)
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		restore := store.QueueStatementTimeout(batch, commitStatementTimeout)
		batch.Queue(storeQueuedVector, kinds, ids, hashes, vectors, deps.Embedder.Identity(), allowDead).Query(func(written pgx.Rows) error {
			for written.Next() {
				if err := written.Scan(&kinds[stored], &ids[stored], &hashes[stored]); err != nil {
					return err
				}
				stored++
			}
			return written.Err()
		})
		restore()
		if err := tx.SendBatch(ctx, batch).Close(); err != nil || stored == 0 {
			return err
		}
		_, err = tx.Exec(ctx, deleteStoredQueueRows, kinds[:stored], ids[:stored], hashes[:stored])
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("store embeddings: %w", err)
	}
	return stored, nil
}

// vectorHoldsQueuedText tests that the vector row e already holds a vector of the queued text q
// for the embedder whose identity the parameter identity names, as a store of that text would
// leave it: what scanPending reads a row as stored by, false where its left join finds q no
// vector row and coalesced to false where the test is null, and what settleStoredQueueRows
// deletes a queue row by.
func vectorHoldsQueuedText(identity string) string {
	return `e.embedding is not null and e.embedded_hash = q.content_hash and e.model = ` + identity
}

// settleStoredQueueRows deletes each queue row of a take that still holds the hash the take read
// (for an issue, still its current text), is not dead, and whose vector row holds a vector of it
// for this embedder (vectorHoldsQueuedText). It writes no row of embeddings.
var settleStoredQueueRows = `delete from embedding_queue q
	using unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash), embeddings e
	where (q.kind, q.id) = (v.kind, v.id) and ` + currentQueueHash + ` and not q.dead
	  and e.kind = q.kind and e.id = q.id and ` + vectorHoldsQueuedText("$4")

// settleStored takes out of rows each row scanPending read as stored, one whose vector row
// already holds a vector of its queued text for this embedder, and settles it with no model call
// and no store: settleStoredQueueRows deletes its queue row under the hold (writeHeld), after the
// locks a store takes and in the store's order (lockStore), so a queue row whose text changed
// since the read, or whose vector changed, stays for the next read. The release before's scanner
// leaves such a row when its store lands after the activation copied its claim into the queue. It
// answers the other rows and how many queue rows it settled.
func settleStored(ctx context.Context, deps Deps, rows []pendingRow) ([]pendingRow, int, error) {
	if !slices.ContainsFunc(rows, func(row pendingRow) bool { return row.stored }) {
		return rows, 0, nil
	}
	var pending, stored []pendingRow
	for _, row := range rows {
		if row.stored {
			stored = append(stored, row)
		} else {
			pending = append(pending, row)
		}
	}
	var settled int64
	err := deps.writeHeld(ctx, func(tx pgx.Tx) error {
		kinds, ids, hashes, err := lockStore(ctx, tx, stored)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, settleStoredQueueRows, kinds, ids, hashes, deps.Embedder.Identity())
		settled = tag.RowsAffected()
		return err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("settle stored embeddings: %w", err)
	}
	return pending, int(settled), nil
}

const retryUpdate = `update embedding_queue q set attempt_count = q.attempt_count + 1, next_attempt_at = v.due`

var retryInput = ` from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[]) v(kind, id, content_hash, due)
	where (q.kind, q.id) = (v.kind, v.id) and ` + currentQueueHash + ` and not q.dead`

var retryQueueRows = retryUpdate + retryInput

var confirmQueueFailures = retryUpdate + `, confirmed_failures = q.confirmed_failures + 1,
	dead = q.confirmed_failures + 1 >= $5, dead_model = case when q.confirmed_failures + 1 >= $5 then $6::text end` +
	retryInput + ` returning q.kind, q.id, q.dead`

var markKeptRowsDead = `update embeddings e set dead = true, dead_model = $4
	from unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash)
	join embedding_queue q using (kind, id)
	where (e.kind,e.id,e.content_hash) = (q.kind,q.id,q.content_hash)
	  and ` + currentQueueHash + ` and not q.dead and q.confirmed_failures + 1 >= $5`

// retryRows leaves the vector untouched. Only a confirmed failure advances that separate
// counter. In the expand release, reaching the dead threshold also tells the old scanner.
func retryRows(ctx context.Context, deps Deps, rows []pendingRow, permanent bool) bool {
	if ctx.Err() != nil {
		return true
	}
	var dead []pendingKey
	err := deps.writeHeld(ctx, func(tx pgx.Tx) error {
		if err := lockItems(ctx, tx, rows); err != nil {
			return err
		}
		kinds, ids, hashes := itemKeys(rows)
		if permanent {
			if err := store.ExecLockWait(ctx, tx, lockVectors, kinds, ids); err != nil {
				return err
			}
		}
		if err := store.ExecLockWait(ctx, tx, lockQueueRows, kinds, ids, hashes); err != nil {
			return err
		}
		identity := deps.Embedder.Identity()
		if permanent {
			kept, err := upkeep.KeptTriggers(ctx, tx)
			if err != nil {
				return err
			}
			if kept {
				if _, err := tx.Exec(ctx, markKeptRowsDead,
					kinds, ids, hashes, identity, retry.DeadLetterAttempts); err != nil {
					return err
				}
			}
		}
		next := make([]time.Time, len(rows))
		for i, row := range rows {
			_, delay := nextAttempt(row)
			next[i] = deps.clock().Now().Add(delay)
		}
		if !permanent {
			_, err := tx.Exec(ctx, retryQueueRows, kinds, ids, hashes, next)
			return err
		}
		updated, err := tx.Query(ctx, confirmQueueFailures, kinds, ids, hashes, next, retry.DeadLetterAttempts, identity)
		if err != nil {
			return err
		}
		defer updated.Close()
		for updated.Next() {
			var key pendingKey
			var isDead bool
			if err := updated.Scan(&key.kind, &key.id, &isDead); err != nil {
				return err
			}
			if isDead {
				dead = append(dead, key)
			}
		}
		return updated.Err()
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch embedqueue: schedule retry", "rows", len(rows), "error", err)
		}
		return true
	}
	for _, key := range dead {
		slog.Error("dispatch embedqueue: row reached the dead-letter threshold, no further automatic retry", "kind", key.kind, "id", key.id, "confirmedFailures", retry.DeadLetterAttempts)
	}
	return false
}
