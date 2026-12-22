// Package writeguards supplies code the static checks must refuse. It is never run.
package writeguards

import (
	"context"
	"net/http"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/provider"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"golang.org/x/sync/errgroup"
)

func RawHandler(ctx context.Context, db *store.Pool) error {
	rooms, err := db.Rooms()
	if err != nil {
		return err
	}
	tx, err := rooms.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from artifacts`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

func InterfaceHandler(ctx context.Context, db *store.Pool) error {
	rooms, err := db.Rooms()
	if err != nil {
		return err
	}
	return writeThroughInterface(ctx, rooms)
}

func writeThroughInterface(ctx context.Context, db beginner) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from artifacts`)
		return err
	})
}

func BackgroundWithNoReason(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `with gone as (delete from artifacts returning id) select id from gone`)
	return err
}

func SnapshotOptions(ctx context.Context, db *store.Pool) error {
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return pgx.BeginTxFunc(ctx, db, options, func(pgx.Tx) error { return nil })
}

type reader interface{ Fetch() }
type externalReader struct{}

func (externalReader) Fetch() { _, _ = http.Get("https://example.invalid") }

func ExternalInTransaction(ctx context.Context, db *store.Pool, files files.Store, r reader) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	fetch := http.Get
	_, _ = fetch("https://example.invalid")
	_ = files.Put(ctx, "hash", "text/plain", nil)
	r.Fetch()
	return tx.Commit(ctx)
}

func StreamTextInTransaction(ctx context.Context, db *store.Pool, model provider.LanguageModel, opts ...aisdk.StreamOption) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_ = aisdk.StreamText(ctx, model, opts...)
	return tx.Commit(ctx)
}

func BatchExternalInTransaction(ctx context.Context, db *store.Pool) error {
	batch := &pgx.Batch{}
	queued := batch.Queue("select 1")
	queued.QueryRow(func(pgx.Row) error {
		response, err := http.DefaultClient.Get("https://example.invalid")
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	})
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func AfterTransaction(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	_, _ = http.Get("https://example.invalid")
	return nil
}

func ReworkHandler(ctx context.Context, db *store.Pool) error {
	_, _ = http.Get("https://example.invalid")
	go func() {}()
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return tx.Commit(ctx)
}

// OutsideAttemptHandler begins transactions on contexts that carry no write attempt, which a new
// attempt begins again.
func OutsideAttemptHandler(ctx context.Context, db *store.Pool) error {
	if err := pgx.BeginFunc(store.WithoutAttempt(ctx), db, func(pgx.Tx) error { return nil }); err != nil {
		return err
	}
	return pgx.BeginFunc(store.AsideFromAttempt(ctx), db, func(pgx.Tx) error { return nil })
}

func JoinedWorker() error {
	var g errgroup.Group
	g.Go(func() error { return nil })
	return g.Wait()
}

func SometimesJoinedWorker(wait bool) error {
	var g errgroup.Group
	g.Go(func() error { return nil })
	if wait {
		return g.Wait()
	}
	return nil
}

type detachedWorker struct{ detached duty.Work }

func (s *detachedWorker) UnrecordedDetached() {
	s.detached.Go(func() {})
}

func ConnOfAStoreTransaction(ctx context.Context, db *store.Pool) (byte, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	return tx.Conn().PgConn().TxStatus(), nil
}

func ConnAsAValue(tx pgx.Tx) func() *pgx.Conn { return tx.Conn }

func LargeObjectsOfATransaction(tx pgx.Tx) pgx.LargeObjects { return tx.LargeObjects() }

func ConnOfATransactionsRows(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select 1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	return rows.Conn().Ping(ctx)
}
