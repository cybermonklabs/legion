package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func (p *PgVersioned) headAfterPrune(ctx context.Context, tx pgx.Tx, room string) (int64, *pendingRoom, error) {
	if pending := pendingRoomOf(ctx, tx, room); pending != nil {
		return pending.head, pending, nil
	}
	ceiling, recovering, err := p.recoverPruneTx(ctx, tx, room)
	if err != nil {
		return 0, nil, err
	}
	recovered := ceilingOf(ceiling, recovering)
	var stored historyHead
	var deletes int64
	if err := tx.QueryRow(ctx, `
		select coalesce(max(version), 0), `+historyGenerationSQL+`,
			(select coalesce(max(d.delete_count), 0) from artifact_deletions d where d.artifact_id = $1)
		from doc_updates
		where artifact_id = $1 and ($2::bigint is null or version <= $2)
	`, room, recovered).Scan(&stored.head, &stored.generation, &deletes); err != nil {
		return 0, nil, fmt.Errorf("read latest document update: %w", err)
	}
	return stored.head, recordPendingRoom(ctx, tx, room, stored, deletes, recovered), nil
}

func ceilingOf(ceiling int64, recovering bool) *int64 {
	if !recovering {
		return nil
	}
	return &ceiling
}

func (p *PgVersioned) PruneAfter(ctx context.Context, room string, target persistence.Version, rolledBack []byte) error {
	held, err := p.takeRoom(ctx, p.pool(), room)
	if err != nil {
		return fmt.Errorf("take the document to prune: %w", err)
	}
	defer p.giveUpUnlessOpen(p.pool(), room)
	p.persistenceSeams.onPruneLock(room)
	conn, release, err := p.holdPruneRoom(ctx, room)
	if err != nil {
		return err
	}
	defer release()
	lock := advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Session)
	if _, err := lock.Exec(ctx, conn); err != nil {
		return fmt.Errorf("lock document room: %w", err)
	}
	if err := p.pruneTransactions(ctx, conn, room, held, target, rolledBack); err != nil {
		return err
	}
	unlockCtx, cancel := duty.LeaseCall()
	defer cancel()
	if _, err := lock.Unlock().Try(unlockCtx, conn); err != nil {
		p.log().Warn("dispatch: free the document prune's room lock; the close of its connection frees it instead", "room", room, "error", err)
	}
	return nil
}

func (p *PgVersioned) pruneTransactions(ctx context.Context, conn *pgx.Conn, room string, held roomowner.Held, target persistence.Version, rolledBack []byte) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin checkpoint document prune: %w", err)
	}
	defer func(tx pgx.Tx) {
		cleanup, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(cleanup)
	}(tx)
	if err := p.owners.Check(ctx, tx, held); err != nil {
		return fmt.Errorf("checkpoint document prune: %w", err)
	}
	var exists bool
	var head int64
	if err := tx.QueryRow(ctx, `
		select count(*) > 0, coalesce(max(version) filter (where version <= $2), 0)
		from doc_updates where artifact_id = $1
	`, room, int64(target)).Scan(&exists, &head); err != nil {
		return fmt.Errorf("check document room: %w", err)
	}
	if !exists && target != 0 {
		return persistence.ErrRoomNotFound
	}
	if _, err := tx.Exec(ctx, `
		insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, $3)
		on conflict (artifact_id) do update set ceiling = excluded.ceiling, state = excluded.state
	`, room, head, rolledBack); err != nil {
		return fmt.Errorf("checkpoint document prune: %w", err)
	}
	generation, err := announceDocumentReplacement(ctx, tx, room, head)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit checkpoint document prune: %w", err)
	}
	p.publishDocumentHead(room, generation, head)

	tx, err = conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin finish document prune: %w", err)
	}
	defer func(tx pgx.Tx) {
		cleanup, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(cleanup)
	}(tx)
	if err := p.owners.Check(ctx, tx, held); err != nil {
		return fmt.Errorf("finish document prune: %w", err)
	}
	if _, err := tx.Exec(ctx, finishPruneStatement, room, head); err != nil {
		return fmt.Errorf("delete pruned document updates: %w", err)
	}
	if _, err := tx.Exec(ctx, DeleteCheckpointStatement, room); err != nil {
		return fmt.Errorf("clear document prune checkpoint: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit document prune: %w", err)
	}
	p.publishDocumentHead(room, generation, head)
	return nil
}

const takePruneCheckpointStatement = `delete from doc_checkpoints where artifact_id = $1 returning ceiling`

const takePruneCheckpointWhat = "take the document's prune checkpoint"

const readPruneCheckpointStatement = `select ceiling from doc_checkpoints where artifact_id = $1`

const clearPruneCheckpointWhat = "clear recovered document checkpoint"

const finishPruneStatement = `
	with owed as (
		update doc_guarded_ranges set version = original, owed = true
		where artifact_id = $1 and version > $2 and original <= $2
	), markers as (
		delete from doc_guarded_ranges where artifact_id = $1 and version > $2 and coalesce(original, version) > $2
	)
	delete from doc_updates where artifact_id = $1 and version > $2`

const finishPruneWhat = "recover pruned document updates"

type pruneCheckpoint struct {
	found   bool
	ceiling int64
}

func (c *pruneCheckpoint) scan(row pgx.Row) error {
	switch err := row.Scan(&c.ceiling); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read document prune checkpoint: %w", err)
	}
	c.found = true
	return nil
}

func (p *PgVersioned) recoverPruneTx(ctx context.Context, tx pgx.Tx, room string) (int64, bool, error) {
	var checkpoint pruneCheckpoint
	if err := checkpoint.scan(tx.QueryRow(ctx, readPruneCheckpointStatement, room)); err != nil {
		return 0, false, err
	}
	if !checkpoint.found {
		return 0, false, nil
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue(finishPruneWhat, finishPruneStatement, room, checkpoint.ceiling)
		b.Queue(clearPruneCheckpointWhat, DeleteCheckpointStatement, room)
		return nil
	}); err != nil {
		return 0, false, err
	}
	return checkpoint.ceiling, true, nil
}

func (p *PgVersioned) holdPruneRoom(ctx context.Context, room string) (*pgx.Conn, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	lock := p.acquireRoomLock(room)
	lock.Lock()
	unhold := func() {
		lock.Unlock()
		p.releaseRoomLock(room, lock)
	}
	select {
	case p.pruneSlots <- struct{}{}:
	case <-ctx.Done():
		unhold()
		return nil, nil, ctx.Err()
	}
	conn, err := p.store.Pool.Dedicated(ctx, pruneApplicationPrefix+p.processID)
	if err != nil {
		<-p.pruneSlots
		unhold()
		return nil, nil, fmt.Errorf("acquire document prune connection: %w", err)
	}
	return conn, func() {
		closeCtx, cancel := duty.LeaseCall()
		defer cancel()
		if err := conn.Close(closeCtx); err != nil {
			logTo(p.logger).Error("dispatch: close the document prune's connection", "room", room, "error", err)
		}
		advisorystore.ReportClosed(conn)
		<-p.pruneSlots
		unhold()
	}, nil
}

const pruneApplicationPrefix = "dispatch-prune "
