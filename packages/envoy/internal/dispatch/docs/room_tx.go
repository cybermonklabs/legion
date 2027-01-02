package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/poolguard"
)

type roomLock struct {
	sem   *semaphore.Weighted
	users int
}

func lockDocumentRoom(ctx context.Context, tx pgx.Tx, room string) error {
	if _, err := advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Transaction).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock document room: %w", err)
	}
	return nil
}

func LockDocumentRoom(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return lockDocumentRoom(ctx, tx, artifactID)
}

// TryLockDocumentRoom tries the room lock of document artifactID for tx's transaction without
// waiting, through the registry's document-room row, and answers whether it was granted; the lock
// ends with the transaction. It is the room try that versions.Pass takes.
func TryLockDocumentRoom(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	return advisorystore.LockDocumentRoom(artifactID, advisorystore.Tried, advisorystore.Transaction).Try(ctx, tx)
}

func historyHeadUnderDocumentLock(ctx context.Context, tx pgx.Tx, room string) (historyHead, int64, error) {
	if pending := pendingRoomOf(ctx, tx, room); pending != nil {
		return pending.historyHead(), pending.deletes, nil
	}
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return historyHead{}, 0, err
	}
	read, err := readAppendGate(ctx, tx, room, nil)
	if err != nil {
		return historyHead{}, 0, err
	}
	keepLockedRoom(ctx, tx, room, read)
	return read.historyHead(), read.deletes, nil
}

func keepLockedRoom(ctx context.Context, tx pgx.Tx, room string, read appendGateRead) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return
	}
	if ledger.lockedRooms == nil {
		ledger.lockedRooms = make(map[string]*appendGateRead, 1)
	}
	ledger.lockedRooms[room] = &read
}

func takeLockedRoom(ctx context.Context, tx pgx.Tx, room string) (bool, *appendGateRead) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return false, nil
	}
	read, locked := ledger.lockedRooms[room]
	if read != nil {
		ledger.lockedRooms[room] = nil
	}
	return locked, read
}

func (p *PgVersioned) takeRoom(ctx context.Context, q store.Queryer, room string) (roomowner.Held, error) {
	claim, err := p.owners.Judge(ctx, q, room)
	if err != nil {
		return roomowner.Held{}, err
	}
	return p.owners.Take(ctx, q, claim)
}

func (p *PgVersioned) giveUpUnlessOpen(q store.Queryer, room string) {
	if p.openHere != nil && p.openHere(room) {
		return
	}
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	if err := p.owners.Release(ctx, q, room); err != nil {
		p.log().Warn("dispatch: give up a document that no room holds open", "room", room, "error", err)
	}
}

var errRoomLockBusy = errors.New("document room lock is held")

type connectionSource interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

func (p *PgVersioned) withRoomTx(ctx context.Context, room string, wait bool, source connectionSource, bound time.Duration, fn func(context.Context, pgx.Tx) error) error {
	conn, ctx, release, err := p.holdRoom(ctx, room, wait, func(ctx context.Context) (*pgxpool.Conn, error) {
		conn, err := source.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("acquire document connection: %w", err)
		}
		return conn, nil
	})
	if err != nil {
		return err
	}
	defer release()
	defer store.ReleaseAsNew(ctx, conn)
	opening := &pgx.Batch{}
	opening.Queue(`begin`)
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
		deadline, _ := ctx.Deadline()
		left := max(time.Until(deadline), time.Millisecond)
		opening.Queue(store.LimitTransactionToDeadlineQuery, fmt.Sprintf("%dms", store.AtLeastMilliseconds(left)))
	}
	var locks advisorystore.Batch
	locked := true
	if wait {
		locks.Queue(opening, advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Transaction))
	} else {
		try := advisorystore.LockDocumentRoom(room, advisorystore.Tried, advisorystore.Transaction)
		sql, args := try.SQL()
		queued := opening.Queue(sql, args...)
		queued.QueryRow(func(row pgx.Row) error { return row.Scan(&locked) })
		locks.Track(queued, try)
	}
	tx := &roomTx{roomConn: conn.Conn()}
	if err := locks.Send(ctx, conn, opening).Close(); err != nil {
		tx.end()
		return fmt.Errorf("lock document room: %w", err)
	}
	defer tx.end()
	if !locked {
		return errRoomLockBusy
	}
	return fn(ctx, tx)
}

type roomTx struct {
	*roomConn
	closed bool
}

type roomConn = pgx.Conn

var _ pgx.Tx = (*roomTx)(nil)

// Begin opens no nested transaction. pgx would open a savepoint here, which no room writer wants:
// each is one transaction of a few statements, and a savepoint would be another round trip under
// the document's lock.
func (tx *roomTx) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("a room writer's transaction opens no nested transaction")
}

// Commit ends the transaction, as pgx's own does: a COMMIT the database answers with ROLLBACK -
// a transaction already aborted - is reported as pgx.ErrTxCommitRollback rather than taken for a
// commit. A COMMIT that the database answers with COMMIT is stored, whatever error follows that
// answer (store.AnsweredCommit). A COMMIT pgx never sent, since ctx had ended, leaves the transaction
// open with the document's lock, for its writer's rollback to end (end); any other failure ended the
// transaction or the connection.
func (tx *roomTx) Commit(ctx context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tag, err := tx.Exec(ctx, `commit`)
	tx.closed = err == nil || !pgconn.SafeToRetry(err)
	if store.AnsweredCommit(tag) {
		return nil
	}
	if err != nil {
		return err
	}
	if tag.String() == "ROLLBACK" {
		return pgx.ErrTxCommitRollback
	}
	return nil
}

// Rollback ends a transaction that did not commit, and answers pgx.ErrTxClosed for one already
// ended, so a caller may defer it beside its commit as it defers pgx's own.
func (tx *roomTx) Rollback(ctx context.Context) error {
	if tx.closed {
		return pgx.ErrTxClosed
	}
	tx.closed = true
	_, err := tx.Exec(ctx, `rollback`)
	return err
}

func (tx *roomTx) end() {
	if tx.closed {
		return
	}
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	_ = tx.Rollback(ctx)
}

// LargeObjects is the one method of pgx.Tx this transaction cannot answer: pgx builds the handle
// from a transaction of its own. No room writer reads or writes a large object.
func (tx *roomTx) LargeObjects() pgx.LargeObjects {
	panic("a room writer's transaction has no large objects")
}

func (tx *roomTx) Conn() *pgx.Conn {
	return tx.roomConn
}

func (p *PgVersioned) holdRoom(ctx context.Context, room string, wait bool, acquire func(context.Context) (*pgxpool.Conn, error)) (*pgxpool.Conn, context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, ctx, nil, err
	}
	lock := p.acquireRoomLock(room)
	if wait {
		if err := lock.sem.Acquire(ctx, 1); err != nil {
			p.releaseRoomLock(room, lock)
			return nil, ctx, nil, err
		}
	}
	conn, err := acquire(ctx)
	if err != nil {
		if wait {
			lock.sem.Release(1)
		}
		p.releaseRoomLock(room, lock)
		return nil, ctx, nil, err
	}
	if !wait && !lock.sem.TryAcquire(1) {
		store.ReleaseAsNew(ctx, conn)
		p.releaseRoomLock(room, lock)
		return nil, ctx, nil, errRoomLockBusy
	}
	marked, releaseMark := poolguard.HoldsConnection(ctx)
	return conn, marked, func() {
		releaseMark()
		conn.Release()
		lock.sem.Release(1)
		p.releaseRoomLock(room, lock)
	}, nil
}

func (p *PgVersioned) acquireRoomLock(room string) *roomLock {
	p.locksMu.Lock()
	defer p.locksMu.Unlock()
	if p.locks == nil {
		p.locks = make(map[string]*roomLock)
	}
	lock := p.locks[room]
	if lock == nil {
		lock = &roomLock{sem: semaphore.NewWeighted(1)}
		p.locks[room] = lock
	}
	lock.users++
	return lock
}

func (p *PgVersioned) releaseRoomLock(room string, lock *roomLock) {
	p.locksMu.Lock()
	defer p.locksMu.Unlock()
	lock.users--
	if lock.users == 0 {
		delete(p.locks, room)
	}
}
