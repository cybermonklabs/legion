package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
)

var errNoRowFree = errors.New("other transactions hold every row of this pass")

func (d Deps) writeHeld(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := d.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer store.RollbackDetached(ctx, tx)
	if err := duty.CheckHolder(ctx, tx, HoldName, d.Holder, false); err != nil {
		return err
	}
	if err := write(tx); errors.Is(err, errNoRowFree) {
		return nil
	} else if err != nil {
		return err
	}
	on, err := upkeep.LockActiveState(ctx, tx)
	if err != nil {
		return err
	}
	if !on {
		return errQueueGateOff
	}
	if err := duty.CheckHolder(ctx, tx, HoldName, d.Holder, true); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockItems(ctx context.Context, tx pgx.Tx, rows []pendingRow) ([]int, error) {
	batch := &store.LockBatch{}
	store.QueueLockWait(batch, "lock the queue's input tables", `lock table issues, artifacts, artifact_versions in access share mode`)
	store.QueueLockWait(batch, "lock the queue's own tables", `lock table embeddings, embedding_queue in row exclusive mode`)
	if err := store.SendBatch(ctx, tx, batch); err != nil {
		return nil, err
	}
	kinds, ids, _ := itemKeys(rows)
	kept, err := upkeep.TakeItems(ctx, tx, kinds, ids)
	if err != nil {
		return nil, err
	}
	if kept, err = keepFreeCoverageRows(ctx, tx, rows, kept); err != nil {
		return nil, err
	}
	if len(kept) == 0 {
		return nil, errNoRowFree
	}
	return kept, nil
}

const lockFreeCoverageRows = `select key from search_coverage_issues where key = any($1) order by key for update skip locked`

const presentCoverageRows = `select key from search_coverage_issues where key = any($1)`

func keepFreeCoverageRows(ctx context.Context, tx pgx.Tx, rows []pendingRow, kept []int) ([]int, error) {
	var keys []string
	for _, k := range kept {
		if rows[k].kind == issueKind {
			keys = append(keys, rows[k].id)
		}
	}
	if len(keys) == 0 {
		return kept, nil
	}
	stand, err := upkeep.KeptTriggers(ctx, tx)
	if err != nil || !stand {
		return kept, err
	}
	locked, err := coverageKeys(ctx, tx, lockFreeCoverageRows, keys)
	if err != nil {
		return nil, fmt.Errorf("try the coverage rows of the kept issues: %w", err)
	}
	present, err := coverageKeys(ctx, tx, presentCoverageRows, keys)
	if err != nil {
		return nil, fmt.Errorf("read the coverage rows of the kept issues: %w", err)
	}
	free := kept[:0]
	for _, k := range kept {
		if id := rows[k].id; rows[k].kind != issueKind || locked[id] || !present[id] {
			free = append(free, k)
		}
	}
	return free, nil
}

func coverageKeys(ctx context.Context, tx pgx.Tx, query string, keys []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, query, keys)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(found))
	for _, key := range found {
		set[key] = true
	}
	return set, nil
}

func takeItemOwners(ctx context.Context, q store.Queryer, rows []pendingRow) ([]int, error) {
	kinds, ids, _ := itemKeys(rows)
	return upkeep.TakeItemOwners(ctx, q, kinds, ids)
}

func keepOnly[T any](values []T, kept []int) []T {
	if values == nil || len(kept) == len(values) {
		return values
	}
	picked := make([]T, len(kept))
	for i, k := range kept {
		picked[i] = values[k]
	}
	return picked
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

const lockVectors = `select from embeddings e
	join unnest($1::text[], $2::text[]) v(kind, id) using (kind, id)
	order by e.kind, e.id for update of e`

const lockQueueRows = `select from embedding_queue q
	join unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash) using (kind, id, content_hash)
	order by q.kind, q.id for update of q`

func lockVectorRows(ctx context.Context, tx pgx.Tx, kinds, ids []string) error {
	return store.ExecLockWait(ctx, tx, lockVectors, kinds, ids)
}

func lockQueuedRows(ctx context.Context, tx pgx.Tx, kinds, ids, hashes []string) error {
	return store.ExecLockWait(ctx, tx, lockQueueRows, kinds, ids, hashes)
}

func lockStore(ctx context.Context, tx pgx.Tx, rows []pendingRow) (kept []int, kinds, ids, hashes []string, err error) {
	if kept, err = lockItems(ctx, tx, rows); err != nil {
		return nil, nil, nil, nil, err
	}
	kinds, ids, hashes = itemKeys(keepOnly(rows, kept))
	if err = lockVectorRows(ctx, tx, kinds, ids); err != nil {
		return nil, nil, nil, nil, err
	}
	if err = lockQueuedRows(ctx, tx, kinds, ids, hashes); err != nil {
		return nil, nil, nil, nil, err
	}
	return kept, kinds, ids, hashes, nil
}

var currentQueueHash = `q.content_hash = v.content_hash and case when q.kind = 'issue' then
	q.content_hash = (select ` + issueTextHash + ` from issues i where i.key = q.id)
	else true end`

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

func storeQueued(ctx context.Context, deps Deps, rows []pendingRow, vectors []string, allowDead bool) (stored, held int, err error) {
	if len(rows) == 0 {
		return 0, 0, nil
	}
	err = deps.writeHeld(ctx, func(tx pgx.Tx) error {
		stored, held = 0, len(rows)
		kept, kinds, ids, hashes, err := lockStore(ctx, tx, rows)
		if err != nil {
			return err
		}
		held = len(rows) - len(kept)
		written, err := tx.Query(ctx, storeQueuedVector, kinds, ids, hashes, keepOnly(vectors, kept), deps.Embedder.Identity(), allowDead)
		if err != nil {
			return err
		}
		for written.Next() {
			if err := written.Scan(&kinds[stored], &ids[stored], &hashes[stored]); err != nil {
				written.Close()
				return err
			}
			stored++
		}
		if err := written.Err(); err != nil || stored == 0 {
			return err
		}
		_, err = tx.Exec(ctx, deleteStoredQueueRows, kinds[:stored], ids[:stored], hashes[:stored])
		return err
	})
	if err != nil {
		return 0, 0, fmt.Errorf("store embeddings: %w", err)
	}
	return stored, held, nil
}

func vectorHoldsQueuedText(identity string) string {
	return `e.embedding is not null and e.embedded_hash = q.content_hash and e.model = ` + identity
}

var settledQueueRow = `(q.kind, q.id) = (v.kind, v.id) and ` + currentQueueHash + ` and not q.dead
	  and e.kind = q.kind and e.id = q.id and ` + vectorHoldsQueuedText("$4")

var restoreSettledText = `update embeddings e set text_snapshot = q.text_snapshot, content_hash = q.content_hash,
	covers = q.covers, project_key = q.project_key, pending_since = q.pending_since
	from unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash), embedding_queue q
	where (e.text_snapshot, e.content_hash, e.covers) is distinct from (q.text_snapshot, q.content_hash, q.covers)
	  and ` + settledQueueRow

var settleStoredQueueRows = `delete from embedding_queue q
	using unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash), embeddings e
	where ` + settledQueueRow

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
	settled := 0
	for chunk := range slices.Chunk(stored, commitChunkRows) {
		n, err := settleChunk(ctx, deps, chunk)
		if err != nil {
			return nil, 0, fmt.Errorf("settle stored embeddings: %w", err)
		}
		settled += n
	}
	return pending, settled, nil
}

func settleChunk(ctx context.Context, deps Deps, rows []pendingRow) (settled int, err error) {
	err = deps.writeHeld(ctx, func(tx pgx.Tx) error {
		settled = 0
		_, kinds, ids, hashes, err := lockStore(ctx, tx, rows)
		if err != nil {
			return err
		}
		identity := deps.Embedder.Identity()
		if _, err := tx.Exec(ctx, restoreSettledText, kinds, ids, hashes, identity); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, settleStoredQueueRows, kinds, ids, hashes, identity)
		settled = int(tag.RowsAffected())
		return err
	})
	return settled, err
}

const retryUpdate = `update embedding_queue q set attempt_count = q.attempt_count + 1, next_attempt_at = v.due`

var retryInput = ` from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::int[], $6::timestamptz[]) v(kind, id, content_hash, pending_since, attempts, due)
	where (q.kind, q.id, q.pending_since, q.attempt_count) = (v.kind, v.id, v.pending_since, v.attempts) and ` + currentQueueHash + ` and not q.dead`

const retryWritten = ` returning q.kind, q.id, q.content_hash, q.dead, q.attempt_count`

var retryQueueRows = retryUpdate + retryInput + retryWritten

var confirmQueueFailures = retryUpdate + `, confirmed_failures = q.confirmed_failures + 1,
	dead = q.confirmed_failures + 1 >= $7, dead_model = case when q.confirmed_failures + 1 >= $7 then $8::text end` +
	retryInput + retryWritten

var markKeptRowsDead = `update embeddings e set dead = true, dead_model = $6
	from unnest($1::text[], $2::text[], $3::text[], $4::timestamptz[], $5::int[]) v(kind, id, content_hash, pending_since, attempt_count)
	join embedding_queue q using (kind, id, pending_since, attempt_count)
	where (e.kind,e.id,e.content_hash) = (q.kind,q.id,q.content_hash)
	  and ` + currentQueueHash + ` and not q.dead and q.confirmed_failures + 1 >= $7`

func retryRows(ctx context.Context, deps Deps, rows []pendingRow, permanent bool) (map[pendingKey]int, bool) {
	if ctx.Err() != nil {
		return nil, true
	}
	deps.unrecorded.keep(rows, permanent)
	var dead []pendingKey
	var written map[pendingKey]int
	err := deps.writeHeld(ctx, func(tx pgx.Tx) error {
		dead, written = nil, nil
		took, err := lockItems(ctx, tx, rows)
		if err != nil {
			return err
		}
		taken := keepOnly(rows, took)
		kinds, ids, hashes := itemKeys(taken)
		queued, next, attempts := make([]time.Time, len(taken)), make([]time.Time, len(taken)), make([]int, len(taken))
		for i, row := range taken {
			queued[i], next[i], attempts[i] = row.pendingSince, deps.clock().Now().Add(retryDelay(row)), row.attempts
		}
		if permanent {
			if err := lockVectorRows(ctx, tx, kinds, ids); err != nil {
				return err
			}
		}
		if err := lockQueuedRows(ctx, tx, kinds, ids, hashes); err != nil {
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
					kinds, ids, hashes, queued, attempts, identity, retry.DeadLetterAttempts); err != nil {
					return err
				}
			}
		}
		query, args := retryQueueRows, []any{kinds, ids, hashes, queued, attempts, next}
		if permanent {
			query, args = confirmQueueFailures, append(args, retry.DeadLetterAttempts, identity)
		}
		updated, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer updated.Close()
		written = make(map[pendingKey]int, len(taken))
		for updated.Next() {
			var key pendingKey
			var isDead bool
			var attempt int
			if err := updated.Scan(&key.kind, &key.id, &key.hash, &isDead, &attempt); err != nil {
				return err
			}
			written[key] = attempt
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
		return nil, true
	}
	deps.unrecorded.forget(maps.Keys(written))
	for _, key := range dead {
		slog.Error("dispatch embedqueue: row reached the dead-letter threshold, no further automatic retry", "kind", key.kind, "id", key.id, "confirmedFailures", retry.DeadLetterAttempts)
	}
	return written, false
}
