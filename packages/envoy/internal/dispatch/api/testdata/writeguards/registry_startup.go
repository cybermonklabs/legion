package writeguards

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type rawStartupWorker struct{ sender advisorystore.BatchSender }
type recordedStartupWorker struct{ sender advisorystore.BatchSender }

func bindRawStartupWorker(ctx context.Context, db *store.Pool) (rawStartupWorker, error) {
	pool, err := db.Compaction()
	if err != nil {
		return rawStartupWorker{}, err
	}
	return rawStartupWorker{sender: pool}, nil
}

func bindRecordedStartupWorker(db *store.Pool) recordedStartupWorker {
	return recordedStartupWorker{sender: db}
}

func (w rawStartupWorker) Handle(ctx context.Context) error {
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'startup-raw'")
	var locks advisorystore.Batch
	return locks.Send(ctx, w.sender, batch).Close()
}

func (w recordedStartupWorker) Handle(ctx context.Context) error {
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'startup-recorded'")
	var locks advisorystore.Batch
	return locks.Send(ctx, w.sender, batch).Close()
}

func registryReader(ctx context.Context, conn *pgxpool.Conn) error {
	_, err := conn.Exec(ctx, "select 1")
	return err
}

func RegistryListedReader(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registryReader(ctx, conn)
}
