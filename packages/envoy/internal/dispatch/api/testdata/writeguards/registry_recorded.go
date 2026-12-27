package writeguards

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func registryRecordedSend(ctx context.Context, sender advisorystore.BatchSender, sql string) error {
	batch := &pgx.Batch{}
	batch.Queue(sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistrySharedClassedCaller(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return registrySharedSend(ctx, tx, "delete from artifacts where id = 'registry-shared-classed'")
}

func registryRecordedRunSteps(steps []func(pgx.Tx) error, tx pgx.Tx) error {
	for _, apply := range steps {
		if err := apply(tx); err != nil {
			return err
		}
	}
	return nil
}

func registryRecordedMixedBegin(ctx context.Context, db beginner, apply func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return apply(tx) })
}

func registryRecordedCopy(ctx context.Context, conn registryCopier) error {
	_, err := conn.CopyFrom(ctx, pgx.Identifier{"artifacts"}, []string{"id"}, pgx.CopyFromRows([][]any{{"registry-copy"}}))
	return err
}

func registryRecordedCallbackStep(ctx context.Context) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-late-callback'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	}
}

func registryRecordedWrappedStep(step func(pgx.Tx) error) func(pgx.Tx) error { return step }

func registryRecordedIndexedSteps(tx pgx.Tx, steps []func(pgx.Tx) error) error { return steps[0](tx) }

func registryRecordedWrappedSteps(tx pgx.Tx, step func(pgx.Tx) error) error {
	return registryRecordedWrappedStep(step)(tx)
}

func registryRecordedBothWays(ctx context.Context, tx pgx.Tx) error {
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-both-ways'")
	var locks advisorystore.Batch
	return locks.Send(ctx, tx, batch).Close()
}

func registryRecordedRunBegin(db beginner, step func(beginner) error) error { return step(db) }

func RegistryRecordedQueuedTake(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	batch := &pgx.Batch{}
	var locks advisorystore.Batch
	item := locks.Queue(batch, advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction))
	results := locks.Send(ctx, tx, batch)
	if _, err := item.Exec(results); err != nil {
		_ = results.Close()
		return err
	}
	return results.Close()
}
