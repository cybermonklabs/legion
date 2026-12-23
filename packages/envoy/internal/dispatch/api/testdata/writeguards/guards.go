// Package writeguards supplies code the static checks must refuse. It is never run.
package writeguards

import (
	"context"
	"errors"
	"net/http"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/provider"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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

// batchSender and execer are satisfied by a raw pool or connection as well as by the store.
type batchSender interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func WriteTransactionThroughAnInterface(ctx context.Context, conn batchSender) error {
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`insert into artifacts (id) values ('planted')`)
	batch.Queue(`commit`)
	return conn.SendBatch(ctx, batch).Close()
}

func WriteThroughAnInterface(ctx context.Context, db execer) error {
	_, err := db.Exec(ctx, `delete from artifacts`)
	return err
}

func WriteTransactionThroughATypeParameter[C batchSender](ctx context.Context, conn C) error {
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`update artifacts set title = 'planted'`)
	batch.Queue(`commit`)
	return conn.SendBatch(ctx, batch).Close()
}

func SelfContainedReadThroughAnInterface(ctx context.Context, conn batchSender) error {
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`set local synchronous_commit = off`)
	batch.Queue(`select pg_current_xact_id()::text`)
	batch.Queue(`commit`)
	return conn.SendBatch(ctx, batch).Close()
}

// compactionConn hands out the compaction pool behind an interface, so the trace finds the raw
// value that reaches the statements above only through its result.
func compactionConn(db *store.Pool) (interface {
	batchSender
	execer
}, error) {
	pool, err := db.Compaction()
	if err != nil {
		return nil, err
	}
	return pool, nil
}

func PlantedThroughInterfaces(ctx context.Context, db *store.Pool) error {
	conn, err := compactionConn(db)
	if err != nil {
		return err
	}
	return errors.Join(
		WriteTransactionThroughAnInterface(ctx, conn),
		WriteThroughAnInterface(ctx, conn),
		WriteTransactionThroughATypeParameter(ctx, conn),
		SelfContainedReadThroughAnInterface(ctx, conn),
	)
}

func RawPoolIntoAFunctionValue(ctx context.Context, db *store.Pool, use func(any) error) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return use(pool)
}

// ExceptedSourceIntoHelpers makes a raw pool under the self-check's exception and hands it on: to
// helpers that write on it and on a transaction begun on it, and into a function value. The
// exception covers each.
func ExceptedSourceIntoHelpers(ctx context.Context, db *store.Pool, use func(any) error) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return errors.Join(writeForAnExceptedSource(ctx, pool), writeForAnExceptedSource(ctx, tx), writeOnAnExceptedPool(ctx, pool), use(pool))
}

func writeForAnExceptedSource(ctx context.Context, db execer) error {
	_, err := db.Exec(ctx, `delete from artifacts where id = 'excepted'`)
	return err
}

func writeOnAnExceptedPool(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `update artifacts set title = 'excepted'`)
	return err
}

// fieldWriter holds writes in function-typed fields: NewFieldWriter assigns assigned, and no code
// assigns unassigned, so a raw value passed to unassigned reaches no code.
type fieldWriter struct {
	assigned, unassigned func(context.Context, execer) error
}

func NewFieldWriter() *fieldWriter {
	return &fieldWriter{assigned: writeThroughAnAssignedField}
}

func (w *fieldWriter) RawPoolIntoAnAssignedField(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.assigned(ctx, pool)
}

func (w *fieldWriter) RawPoolIntoAnUnassignedField(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.unassigned(ctx, pool)
}

func writeThroughAnAssignedField(ctx context.Context, db execer) error {
	_, err := db.Exec(ctx, `delete from artifacts where id = 'field'`)
	return err
}

// WriteOnAParameterNoServerCodePasses writes on a raw pool only its callers can make, and no code
// calls it.
func WriteOnAParameterNoServerCodePasses(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from artifacts where id = 'parameter'`)
	return err
}

// withConnection hands a connection of the compaction pool to fn, as a lock helper does.
func withConnection(ctx context.Context, db *store.Pool, fn func(*pgxpool.Conn) error) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return fn(conn)
}

// WriteInACallbackThroughAFunctionParameter opens a raw write transaction in a literal that
// withConnection runs through its function-typed parameter.
func WriteInACallbackThroughAFunctionParameter(ctx context.Context, db *store.Pool) error {
	return withConnection(ctx, db, func(conn *pgxpool.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `delete from artifacts where id = 'callback'`); err != nil {
			return err
		}
		return tx.Commit(ctx)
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
