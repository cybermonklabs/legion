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

func ExceptedSourceIntoHelpers(ctx context.Context, db *store.Pool, use func(any) error) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return errors.Join(writeForAnExceptedSource(ctx, pool), writeInATransactionOnAnExceptedPool(ctx, pool),
		writeOnAnExceptedPool(ctx, pool), writeOnAPoolPassedOrTaken(ctx, pool), use(pool))
}

func writeForAnExceptedSource(ctx context.Context, db execer) error {
	_, err := db.Exec(ctx, `delete from artifacts where id = 'excepted'`)
	return err
}

func writeInATransactionOnAnExceptedPool(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := writeForAnExceptedSource(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func writeOnAnExceptedPool(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `update artifacts set title = 'excepted'`)
	return err
}

func writeOnAPoolPassedOrTaken(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from artifacts where id = 'taken'`)
	return err
}

func withPool(ctx context.Context, db *store.Pool, fn func(context.Context, *pgxpool.Pool) error) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return fn(ctx, pool)
}

func TakesAWriterAsAValue(ctx context.Context, db *store.Pool) error {
	return withPool(ctx, db, writeOnAPoolPassedOrTaken)
}

type poolWriter interface {
	WritePool(context.Context, *pgxpool.Pool) error
}

type interfaceWriter struct{}

func (interfaceWriter) WritePool(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from artifacts where id = 'interface'`)
	return err
}

func WriteThroughAnInterfaceMethodValue(ctx context.Context, db *store.Pool, w poolWriter) error {
	return withPool(ctx, db, w.WritePool)
}

type poolSweeper interface {
	SweepPool(context.Context, *pgxpool.Pool) error
}

type parameterSweeper struct{}

func (parameterSweeper) SweepPool(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from artifacts where id = 'type parameter'`)
	return err
}

func WriteThroughATypeParameterMethodValue[S poolSweeper](ctx context.Context, db *store.Pool, s S) error {
	return withPool(ctx, db, s.SweepPool)
}

func PassesAPool(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return writeOnAPassedPool(ctx, pool)
}

func writeOnAPassedPool(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from artifacts where id = 'passed'`)
	return err
}

func OpensAPoolIntoATupleArgument(ctx context.Context, dsn string) error {
	return beginOnATupleArgument(pgxpool.New(ctx, dsn))
}

func beginOnATupleArgument(pool *pgxpool.Pool, err error) error {
	if err != nil {
		return err
	}
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from artifacts where id = 'tuple argument'`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type worker struct{}

func inputs() (*worker, *pgxpool.Pool) {
	return &worker{}, new(pgxpool.Pool)
}

func MethodExpressionWithATupleArgument() error {
	return (*worker).write(inputs())
}

func (w *worker) write(pool *pgxpool.Pool) error {
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return tx.Commit(ctx)
}

type compactionWorker struct{ pool *pgxpool.Pool }

func (w *compactionWorker) Start(db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	w.pool = pool
	return nil
}

func (w *compactionWorker) Handle(ctx context.Context, use func(any) error) error {
	if _, err := w.pool.Exec(ctx, `delete from artifacts where id = 'handled'`); err != nil {
		return err
	}
	return use(w.pool)
}

func acquireOrPool(ctx context.Context, pool *pgxpool.Pool, acquire bool) (execer, error) {
	if acquire {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
	return pool, nil
}

func WriteOnAPoolAnExceptedHelperReturns(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	conn, err := acquireOrPool(ctx, pool, false)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, `delete from artifacts where id = 'returned'`)
	return err
}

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

type positionalWriter struct {
	write func(context.Context, execer) error
}

func NewPositionalWriter() positionalWriter {
	return positionalWriter{writeThroughAPositionalField}
}

func (w positionalWriter) RawPoolIntoAPositionalField(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.write(ctx, pool)
}

func writeThroughAPositionalField(ctx context.Context, db execer) error {
	_, err := db.Exec(ctx, `delete from artifacts where id = 'positional'`)
	return err
}

type checkWriter struct {
	read, write func(context.Context, execer) error
}

func NewCheckWriter(read, write func(context.Context, execer) error) *checkWriter {
	return &checkWriter{read: read, write: write}
}

func (w *checkWriter) RawPoolIntoAnExceptedField(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.read(ctx, pool)
}

func (w *checkWriter) RawPoolIntoAField(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.write(ctx, pool)
}

type handlerCheckWriter struct {
	check func(context.Context, execer) error
}

func NewHandlerCheckWriter(check func(context.Context, execer) error) *handlerCheckWriter {
	return &handlerCheckWriter{check: check}
}

func (w *handlerCheckWriter) RawPoolIntoAnExceptedFieldFromAHandler(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.check(ctx, pool)
}

type blankCheckWriter struct {
	check func(context.Context, execer) error
}

func NewBlankCheckWriter(check func(context.Context, execer) error) *blankCheckWriter {
	return &blankCheckWriter{check: check}
}

func (w *blankCheckWriter) RawPoolIntoAFieldWithABlankReason(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.check(ctx, pool)
}

type tupleWriter struct {
	write func(context.Context, execer) error
}

func newTupleWrite() (func(context.Context, execer) error, error) {
	return writeThroughATupleField, nil
}

func (w *tupleWriter) RawPoolIntoAFieldFromATuple(ctx context.Context, db *store.Pool) error {
	var err error
	if w.write, err = newTupleWrite(); err != nil {
		return err
	}
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	return w.write(ctx, pool)
}

func writeThroughATupleField(ctx context.Context, db execer) error {
	_, err := db.Exec(ctx, `delete from artifacts where id = 'tuple'`)
	return err
}

func WriteOnAParameterNoServerCodePasses(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `delete from artifacts where id = 'parameter'`)
	return err
}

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

func OutsideAttemptHandler(ctx context.Context, db *store.Pool) error {
	if err := pgx.BeginFunc(store.WithoutAttempt(ctx), db, func(pgx.Tx) error { return nil }); err != nil {
		return err
	}
	return pgx.BeginFunc(store.AsideFromAttempt(ctx), db, func(pgx.Tx) error { return nil })
}

var (
	typedNotify         = store.NewStatement("writeguards.notify", `select pg_notify('fixture', '')`, store.Read)
	typedNotifyTemplate = store.NewStatement("writeguards.notifyWhere", `select pg_notify('fixture', '') where {{changed}}`, store.Read)
	typedChanged        = store.NewFragment("changed", `$1::boolean`)
	typedNotifyChanged  = typedNotifyTemplate.Compose(typedChanged)
	typedWriteNotify    = store.NewStatement("writeguards.writeNotify", `with gone as (delete from artifacts returning id) select pg_notify('fixture', '') from gone`, store.Write)
	typedLockNotify     = store.NewStatement("writeguards.lockNotify", `select pg_advisory_xact_lock(1), pg_notify('fixture', '')`, store.Lock)
)

func TypedNotifyHandler(ctx context.Context, db *store.Pool) error {
	if err := errors.Join(notifyOnThePool(ctx, db), typedNotifyExecOnThePool(ctx, db), typedNotifyQueryOnThePool(ctx, db),
		typedNotifyRowOnThePool(ctx, db), typedNotifyLockOnThePool(ctx, db), typedNotifyThroughAnInterface(ctx, db), typedNotifyWriteOnThePool(ctx, db)); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return errors.Join(typedNotifyRead(ctx, tx), typedNotifyComposed(ctx, tx), typedNotifyQueued(ctx, tx),
			typedNotifyPassed(ctx, tx, typedNotify), typedNotifyWrite(ctx, tx),
			typedStatementsRanged(ctx, tx, []store.Statement{typedNotify}))
	})
}

type statementRunner interface {
	ExecStatement(context.Context, store.Statement, ...any) (pgconn.CommandTag, error)
}

func notifyOnThePool(ctx context.Context, db *store.Pool) error {
	_, err := db.Exec(ctx, `select pg_notify('fixture', '')`)
	return err
}

func typedNotifyExecOnThePool(ctx context.Context, db *store.Pool) error {
	_, err := db.ExecStatement(ctx, typedNotify)
	return err
}

func typedNotifyQueryOnThePool(ctx context.Context, db *store.Pool) error {
	rows, err := db.QueryStatement(ctx, typedNotify)
	if err == nil {
		rows.Close()
	}
	return err
}

func typedNotifyRowOnThePool(ctx context.Context, db *store.Pool) error {
	return db.QueryRowStatement(ctx, typedNotify).Scan()
}

func typedNotifyLockOnThePool(ctx context.Context, db *store.Pool) error {
	return db.ExecLockWaitStatement(ctx, typedLockNotify)
}

func typedNotifyThroughAnInterface(ctx context.Context, db statementRunner) error {
	_, err := db.ExecStatement(ctx, typedNotify)
	return err
}

func typedNotifyWriteOnThePool(ctx context.Context, db *store.Pool) error {
	_, err := db.ExecStatement(ctx, typedWriteNotify)
	return err
}

func typedNotifyRead(ctx context.Context, tx pgx.Tx) error {
	_, err := typedNotify.Exec(ctx, tx)
	return err
}

func typedNotifyComposed(ctx context.Context, tx pgx.Tx) error {
	_, err := typedNotifyChanged.Exec(ctx, tx, true)
	return err
}

func typedNotifyQueued(ctx context.Context, tx pgx.Tx) error {
	var batch store.Batch
	batch.Queue(typedNotify)
	return batch.Send(ctx, tx).Close()
}

func typedNotifyPassed(ctx context.Context, tx pgx.Tx, statement store.Statement) error {
	_, err := statement.Exec(ctx, tx)
	return err
}

func typedNotifyWrite(ctx context.Context, tx pgx.Tx) error {
	_, err := typedWriteNotify.Exec(ctx, tx)
	return err
}

func typedStatementsRanged(ctx context.Context, tx pgx.Tx, statements []store.Statement) error {
	for _, statement := range statements {
		if _, err := statement.Exec(ctx, tx); err != nil {
			return err
		}
	}
	return nil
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
