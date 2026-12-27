package writeguards

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func registryRawConnection(ctx context.Context, db *store.Pool) (*pgxpool.Conn, error) {
	pool, err := db.Compaction()
	if err != nil {
		return nil, err
	}
	return pool.Acquire(ctx)
}

func queueRegistryFixtureWrite(batch *pgx.Batch, sql string) {
	store.QueueExec(batch, "planted helper write", sql)
}

func DirectHelperWriteInTransaction(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("begin")
	queueRegistryFixtureWrite(batch, "delete from artifacts where id = 'direct-helper-transaction'")
	batch.Queue("commit")
	return conn.SendBatch(ctx, batch).Close()
}

func DirectHelperWriteBesideRead(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	queueRegistryFixtureWrite(batch, "delete from artifacts where id = 'direct-helper-read'")
	return conn.SendBatch(ctx, batch).Close()
}

func RegistryHelperWriteInTransaction(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("begin")
	queueRegistryFixtureWrite(batch, "delete from artifacts where id = 'registry-helper-transaction'")
	batch.Queue("commit")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryHelperWriteBesideRead(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	queueRegistryFixtureWrite(batch, "delete from artifacts where id = 'registry-helper-read'")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryEmbeddedWrite(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	take := advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction)
	_, err = take.Embed("with held as (select pg_advisory_xact_lock(1)) delete from artifacts where id = 'registry-embedded'", nil).Exec(ctx, conn)
	return err
}

func RegistryUnknownSQL(ctx context.Context, db *store.Pool, sql string) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	take := advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction)
	_, err = take.Embed(sql).Exec(ctx, conn)
	return err
}

func registrySharedSend(ctx context.Context, sender advisorystore.BatchSender, sql string) error {
	batch := &pgx.Batch{}
	batch.Queue(sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryMixedRawCaller(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registrySharedSend(ctx, conn, "delete from artifacts where id = 'registry-mixed-raw'")
}

func RegistryMixedClassedCaller(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return registryRecordedSend(ctx, tx, "delete from artifacts where id = 'registry-mixed-classed'")
}

func RegistryReturnedRaw(ctx context.Context, db *store.Pool) error {
	pool, err := db.Compaction()
	if err != nil {
		return err
	}
	raw, err := registryExceptedResult(ctx, pool)
	if err != nil {
		return err
	}
	take := advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction)
	_, err = take.Embed("delete from artifacts where id = 'registry-returned-raw'").Exec(ctx, raw)
	return err
}

func registryExceptedResult(ctx context.Context, pool *pgxpool.Pool) (advisorystore.Execer, error) {
	return pool.Acquire(ctx)
}

func RegistryRawLock(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction).Exec(ctx, conn)
	return err
}

func RegistryClassedWrites(ctx context.Context, db *store.Pool, unknown string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	queueRegistryFixtureWrite(batch, "delete from artifacts where id = 'registry-classed-helper'")
	var locks advisorystore.Batch
	if err := locks.Send(ctx, tx, batch).Close(); err != nil {
		return err
	}
	take := advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction)
	_, first := take.Embed("delete from artifacts where id = 'registry-classed-embedded'").Exec(ctx, tx)
	_, second := take.Embed(unknown).Exec(ctx, tx)
	return errors.Join(first, second)
}

func RegistryAssertedRaw(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	var opaque any = conn
	sender := opaque.(advisorystore.BatchSender)
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-asserted-raw'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func registryBackgroundSend(ctx context.Context, sender advisorystore.BatchSender, sql string) error {
	batch := &pgx.Batch{}
	batch.Queue(sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryBackgroundRaw(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registryBackgroundSend(ctx, conn, "delete from artifacts where id = 'registry-background-raw'")
}

var sharedRegistryWrite = "delete from artifacts where id = 'shared-variable'"

func sharedSQLOnRaw(ctx context.Context, conn *pgxpool.Conn, sql string) error {
	_, err := conn.Exec(ctx, sql)
	return err
}

func UnreachedSharedSQL(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return sharedSQLOnRaw(ctx, conn, sharedRegistryWrite)
}

func ReachedSharedSQL(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return sharedSQLOnRaw(ctx, conn, sharedRegistryWrite)
}

func RegistryUnresolvedSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	var sender any = conn
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-unresolved-sender'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender.(advisorystore.BatchSender), batch).Close()
}

type registrySQLBox struct {
	sql string
}

type registryPromotedSQL struct {
	registrySQLBox
}

func RegistryStoredSQL(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	items := []registrySQLBox{{sql: "select 1"}}
	items[0].sql = "delete from artifacts where id = 'registry-indexed-store'"
	box := registrySQLBox{sql: "select 1"}
	pointer := &box
	*pointer = registrySQLBox{sql: "delete from artifacts where id = 'registry-dereferenced-store'"}
	promoted := registryPromotedSQL{registrySQLBox{sql: "select 1"}}
	promoted.sql = "delete from artifacts where id = 'registry-promoted-store'"
	var locks advisorystore.Batch
	batch := &pgx.Batch{}
	batch.Queue(items[0].sql)
	batch.Queue(box.sql)
	batch.Queue(promoted.sql)
	return locks.Send(ctx, conn, batch).Close()
}

type registryQueue interface {
	Queue(string, ...any) *pgx.QueuedQuery
}

func queueRegistryInterfaceWrite(batch registryQueue, sql string) {
	batch.Queue(sql)
}

func DirectInterfaceHelperWrite(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("begin")
	queueRegistryInterfaceWrite(batch, "delete from artifacts where id = 'direct-interface-helper'")
	batch.Queue("commit")
	return conn.SendBatch(ctx, batch).Close()
}

type registrySQLNode struct {
	sql  string
	next *registrySQLNode
}

func RegistryRecursiveSQL(ctx context.Context, db *store.Pool, node *registrySQLNode) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	for ; node != nil; node = node.next {
		take := advisorystore.LockDocumentRoom("fixture", advisorystore.Exclusive, advisorystore.Transaction)
		if _, err := take.Embed(node.sql).Exec(ctx, conn); err != nil {
			return err
		}
	}
	return nil
}

type registrySenderFactory interface {
	Sender() advisorystore.BatchSender
}

type registryRawFactory struct{ conn *pgxpool.Conn }

func (f registryRawFactory) Sender() advisorystore.BatchSender { return f.conn }

func RegistryInterfaceResult(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	var factory registrySenderFactory = registryRawFactory{conn: conn}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-interface-result'")
	var locks advisorystore.Batch
	return locks.Send(ctx, factory.Sender(), batch).Close()
}

func registryNamedSender(conn *pgxpool.Conn) (sender advisorystore.BatchSender) {
	sender = conn
	return
}

func RegistryNamedResult(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-named-result'")
	var locks advisorystore.Batch
	return locks.Send(ctx, registryNamedSender(conn), batch).Close()
}

func RegistryEmbeddedPointerStore(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	box := registryPromotedSQL{registrySQLBox{sql: "select 1"}}
	pointer := &box.registrySQLBox
	*pointer = registrySQLBox{sql: "delete from artifacts where id = 'registry-embedded-pointer'"}
	batch := &pgx.Batch{}
	batch.Queue(box.sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryRecordedNotify(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	batch := &pgx.Batch{}
	batch.Queue("select pg_notify('registry-recorded-notify', '')")
	var locks advisorystore.Batch
	return locks.Send(ctx, tx, batch).Close()
}

func sharedSQLThroughRegistry(ctx context.Context, db *store.Pool, sql string) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue(sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func UnreachedSharedRegistrySQL(ctx context.Context, db *store.Pool) error {
	return sharedSQLThroughRegistry(ctx, db, sharedRegistryWrite)
}

func ReachedSharedRegistrySQL(ctx context.Context, db *store.Pool) error {
	return sharedSQLThroughRegistry(ctx, db, sharedRegistryWrite)
}

func DirectCopiedBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	alias := batch
	alias.Queue("delete from artifacts where id = 'direct-copied-batch'")
	return conn.SendBatch(ctx, batch).Close()
}

func RegistryStoredBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	holder := struct{ batch *pgx.Batch }{batch: batch}
	holder.batch.Queue("delete from artifacts where id = 'registry-stored-batch'")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func DirectUnaliasedReadBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("begin")
	batch.Queue("select 1")
	batch.Queue("commit")
	return conn.SendBatch(ctx, batch).Close()
}

func RegistryUnaliasedReadBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("begin")
	batch.Queue("select 1")
	batch.Queue("commit")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryFieldElementStore(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	box := struct{ items []registrySQLBox }{items: []registrySQLBox{{sql: "select 1"}}}
	box.items[0] = registrySQLBox{sql: "delete from artifacts where id = 'registry-field-element'"}
	batch := &pgx.Batch{}
	batch.Queue(box.items[0].sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryIndexedSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := []advisorystore.BatchSender{conn}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-indexed-sender'")
	var locks advisorystore.Batch
	return locks.Send(ctx, senders[0], batch).Close()
}

func registryOwnedWrite(ctx context.Context, conn advisorystore.BatchSender) error {
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-owned-write'")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryCallerOfOwnedWrite(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registryOwnedWrite(ctx, conn)
}

func RegistryMapSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := map[string]advisorystore.BatchSender{"raw": conn}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-map-sender'")
	var locks advisorystore.Batch
	return locks.Send(ctx, senders["raw"], batch).Close()
}

func RegistryAliasedElementStore(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	box := struct{ items []registrySQLBox }{items: []registrySQLBox{{sql: "select 1"}}}
	items := box.items
	items[0] = registrySQLBox{sql: "delete from artifacts where id = 'registry-aliased-element'"}
	batch := &pgx.Batch{}
	batch.Queue(box.items[0].sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

type registryElementHolder struct {
	items []registrySQLBox
}

func (holder *registryElementHolder) write() {
	holder.items[0] = registrySQLBox{sql: "delete from artifacts where id = 'registry-receiver-element'"}
}

func RegistryReceiverElementStore(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	holder := registryElementHolder{items: []registrySQLBox{{sql: "select 1"}}}
	holder.write()
	batch := &pgx.Batch{}
	batch.Queue(holder.items[0].sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryFieldPointerStore(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	box := registrySQLBox{sql: "select 1"}
	pointer := &box.sql
	*pointer = "delete from artifacts where id = 'registry-field-pointer'"
	batch := &pgx.Batch{}
	batch.Queue(box.sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

type registryBatchHolder struct {
	batch *pgx.Batch
}

func fillRegistryStoredBatch(holder *registryBatchHolder) {
	holder.batch.Queue("delete from artifacts where id = 'registry-call-stored-batch'")
}

func RegistryCallStoredBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	fillRegistryStoredBatch(&registryBatchHolder{batch: batch})
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryAppendedBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	var list []*pgx.Batch
	list = append(list, batch)
	list[0].Queue("delete from artifacts where id = 'registry-appended-batch'")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryClosureStoredBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	get := func() *pgx.Batch { return batch }
	get().Queue("delete from artifacts where id = 'registry-closure-stored-batch'")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

type registryWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

func runRegistryWriter(ctx context.Context, db registryWriter, write func(registryWriter) error) error {
	return write(db)
}

func RegistryRecordedCallback(ctx context.Context, db *store.Pool) error {
	return runRegistryWriter(ctx, db, func(q registryWriter) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-recorded-callback'")
		var locks advisorystore.Batch
		return locks.Send(ctx, q, batch).Close()
	})
}

func registryTupleCallback(ctx context.Context) (func(pgx.Tx) error, error) {
	return func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-recorded-tuple-callback'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	}, nil
}

func RegistryRecordedTupleCallback(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	write, err := registryTupleCallback(ctx)
	if err != nil {
		return err
	}
	var steps []func(pgx.Tx) error
	steps = append(steps, write)
	return registryRecordedRunSteps(steps, tx)
}

func registryRunSteps(steps []func(pgx.Tx) error, tx pgx.Tx) error {
	for _, apply := range steps {
		if err := apply(tx); err != nil {
			return err
		}
	}
	return nil
}

func registryRawBeginCallback(ctx context.Context, conn *pgxpool.Conn, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, conn, write)
}

func RegistryRawBeginCaller(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registryRawBeginCallback(ctx, conn, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-raw-begin-callback'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	})
}

func RegistryRawTupleCallback(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	write, err := registryRawTupleStep(ctx)
	if err != nil {
		return err
	}
	var steps []func(pgx.Tx) error
	steps = append(steps, write)
	return registryRunSteps(steps, tx)
}

func registryRawTupleStep(ctx context.Context) (func(pgx.Tx) error, error) {
	return func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-raw-tuple-callback'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	}, nil
}

func registryMixedBegin(ctx context.Context, db beginner, apply func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return apply(tx) })
}

func RegistryMixedBeginRecorded(ctx context.Context, db *store.Pool) error {
	return registryRecordedMixedBegin(ctx, db, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-recorded-mixed-begin'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	})
}

func RegistryMixedBeginRaw(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registryMixedBegin(ctx, conn, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-raw-mixed-begin'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	})
}

func RegistryUnresolvedBegin(ctx context.Context, pool *store.Pool) error {
	conn, err := registryRawConnection(ctx, pool)
	if err != nil {
		return err
	}
	defer conn.Release()
	var db beginner = conn
	return pgx.BeginFunc(ctx, db, func(pgx.Tx) error { return nil })
}

func RegistryCommaOKRecorded(ctx context.Context, db *store.Pool) error {
	var value any = db
	sender, ok := value.(advisorystore.BatchSender)
	if !ok {
		return nil
	}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-recorded-comma-ok'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryCommaOKRaw(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	var value any = conn
	sender, ok := value.(advisorystore.BatchSender)
	if !ok {
		return nil
	}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-raw-comma-ok'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryAssignedQueries(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("begin")
	batch.QueuedQueries = append(batch.QueuedQueries, &pgx.QueuedQuery{SQL: "delete from artifacts where id = 'registry-assigned-queries'"})
	batch.Queue("commit")
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryReassignedMapSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := map[string]advisorystore.BatchSender{"raw": conn}
	var sender advisorystore.BatchSender = db
	var ok bool
	sender, ok = senders["raw"]
	if !ok {
		return nil
	}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-reassigned-map'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryReassignedReceiveSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := make(chan advisorystore.BatchSender, 1)
	senders <- conn
	close(senders)
	var sender advisorystore.BatchSender = db
	var ok bool
	sender, ok = <-senders
	if !ok {
		return nil
	}
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-reassigned-receive'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryReassignedRangeSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := []advisorystore.BatchSender{conn}
	var sender advisorystore.BatchSender = db
	for _, sender = range senders {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-reassigned-range'")
		var locks advisorystore.Batch
		if err := locks.Send(ctx, sender, batch).Close(); err != nil {
			return err
		}
	}
	return nil
}

func RegistryReassignedSQL(ctx context.Context, db *store.Pool, statements map[string]string) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	sql := "select 1"
	var ok bool
	sql, ok = statements["write"]
	if !ok {
		return nil
	}
	batch := &pgx.Batch{}
	batch.Queue(sql)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryAliasedRangeSQL(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	texts := []string{"select 1"}
	alias := texts
	alias[0] = "delete from artifacts where id = 'registry-aliased-range'"
	batch := &pgx.Batch{}
	for _, sql := range texts {
		batch.Queue(sql)
	}
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

type registryCopier interface {
	CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error)
}

func registrySharedCopy(ctx context.Context, conn registryCopier) error {
	_, err := conn.CopyFrom(ctx, pgx.Identifier{"artifacts"}, []string{"id"}, pgx.CopyFromRows([][]any{{"registry-copy"}}))
	return err
}

func RegistryRecordedCopy(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return registryRecordedCopy(ctx, tx)
}

func RegistryRawCopy(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registrySharedCopy(ctx, conn)
}

func registryCallbackStep(ctx context.Context) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-late-callback'")
		var locks advisorystore.Batch
		return locks.Send(ctx, tx, batch).Close()
	}
}

func registryWrappedStep(step func(pgx.Tx) error) func(pgx.Tx) error {
	return step
}

func registryIndexedSteps(tx pgx.Tx, steps []func(pgx.Tx) error) error {
	return steps[0](tx)
}

func registryWrappedSteps(tx pgx.Tx, step func(pgx.Tx) error) error {
	return registryWrappedStep(step)(tx)
}

func RegistryRecordedLateCallback(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	step := registryRecordedCallbackStep(ctx)
	if err := step(tx); err != nil {
		return err
	}
	if err := registryRecordedIndexedSteps(tx, []func(pgx.Tx) error{step}); err != nil {
		return err
	}
	return registryRecordedWrappedSteps(tx, step)
}

func RegistryRawLateCallback(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	step := registryCallbackStep(ctx)
	if err := registryIndexedSteps(tx, []func(pgx.Tx) error{step}); err != nil {
		return err
	}
	return registryWrappedSteps(tx, step)
}

func registryMaybeCallback(ctx context.Context, unknown func() func(pgx.Tx) error) func(pgx.Tx) error {
	if unknown != nil {
		return unknown()
	}
	return registryCallbackStep(ctx)
}

func registryBothWays(ctx context.Context, tx pgx.Tx) error {
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-both-ways'")
	var locks advisorystore.Batch
	return locks.Send(ctx, tx, batch).Close()
}

func registryApply(ctx context.Context, tx pgx.Tx, step func(context.Context, pgx.Tx) error) error {
	return step(ctx, tx)
}

func RegistryDirectBothWays(ctx context.Context, db *store.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return registryRecordedBothWays(ctx, tx)
}

func RegistryRawBothWays(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return registryApply(ctx, tx, registryBothWays)
}

func RegistryLimitedEscape(db *store.Pool) []advisorystore.BatchSender {
	var limited advisorystore.BatchSender = db
	return []advisorystore.BatchSender{limited}
}

func registryRunBegin(db beginner, step func(beginner) error) error { return step(db) }

func RegistryRecordedBeginStep(ctx context.Context, db *store.Pool) error {
	return registryRecordedRunBegin(db, func(db beginner) error {
		return pgx.BeginFunc(ctx, db, func(pgx.Tx) error { return nil })
	})
}

func RegistryRawBeginStep(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	return registryRunBegin(conn, func(db beginner) error {
		return pgx.BeginFunc(ctx, db, func(pgx.Tx) error { return nil })
	})
}

func DirectAliasedRangeSQL(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	texts := []string{"select 1"}
	alias := texts
	alias[0] = "delete from artifacts where id = 'direct-aliased-range'"
	for _, sql := range texts {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func RegistryPointerSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	var sender advisorystore.BatchSender = db
	pointer := &sender
	*pointer = conn
	batch := &pgx.Batch{}
	batch.Queue("delete from artifacts where id = 'registry-pointer-sender'")
	var locks advisorystore.Batch
	return locks.Send(ctx, sender, batch).Close()
}

func RegistryChannelRangeSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := make(chan advisorystore.BatchSender, 1)
	senders <- conn
	close(senders)
	var sender advisorystore.BatchSender = db
	for sender = range senders {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-channel-range'")
		var locks advisorystore.Batch
		if err := locks.Send(ctx, sender, batch).Close(); err != nil {
			return err
		}
	}
	return nil
}

func registryFillBatches(batches ...*pgx.Batch) {
	for _, batch := range batches {
		batch.Queue("delete from artifacts where id = 'registry-variadic-batch'")
	}
}

func RegistryVariadicBatch(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	registryFillBatches(batch)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryAliasedMapSQL(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	statements := map[string]string{"k": "select 1"}
	alias := statements
	alias["k"] = "delete from artifacts where id = 'registry-aliased-map-sql'"
	text, ok := statements["k"]
	if !ok {
		return nil
	}
	batch := &pgx.Batch{}
	batch.Queue(text)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func registryBatchFiller() func(*pgx.Batch) {
	return func(batch *pgx.Batch) {
		batch.Queue("delete from artifacts where id = 'registry-late-batch'")
	}
}

func registryApplyBatch(batch *pgx.Batch, fill func(*pgx.Batch)) {
	fill(batch)
}

func RegistryLateBatchMutation(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	registryApplyBatch(batch, registryBatchFiller())
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryIteratorRangeSender(ctx context.Context, db *store.Pool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders := func(yield func(advisorystore.BatchSender) bool) { yield(conn) }
	var sender advisorystore.BatchSender = db
	for sender = range senders {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-iterator-range'")
		var locks advisorystore.Batch
		if err := locks.Send(ctx, sender, batch).Close(); err != nil {
			return err
		}
	}
	return nil
}

func RegistryChannelRangeSQL(ctx context.Context, db *store.Pool, statements <-chan string) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	text := "select 1"
	for text = range statements {
		batch := &pgx.Batch{}
		batch.Queue(text)
		var locks advisorystore.Batch
		if err := locks.Send(ctx, conn, batch).Close(); err != nil {
			return err
		}
	}
	return nil
}

func registryReadBatchFiller() func(*pgx.Batch) {
	return func(batch *pgx.Batch) { batch.Queue("select 1") }
}

func RegistryPartlyKnownBatch(ctx context.Context, db *store.Pool, fillers <-chan func(*pgx.Batch), replace bool) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	fill := registryReadBatchFiller()
	if replace {
		fill = <-fillers
	}
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	fill(batch)
	var locks advisorystore.Batch
	return locks.Send(ctx, conn, batch).Close()
}

func RegistryGenericMapSender[T ~map[advisorystore.BatchSender]int](ctx context.Context, db *store.Pool, senders T) error {
	conn, err := registryRawConnection(ctx, db)
	if err != nil {
		return err
	}
	defer conn.Release()
	senders = make(T)
	senders[conn] = 1
	var sender advisorystore.BatchSender = db
	for sender = range senders {
		batch := &pgx.Batch{}
		batch.Queue("delete from artifacts where id = 'registry-generic-map'")
		var locks advisorystore.Batch
		if err := locks.Send(ctx, sender, batch).Close(); err != nil {
			return err
		}
	}
	return nil
}
