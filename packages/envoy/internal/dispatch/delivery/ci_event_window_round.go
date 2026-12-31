package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type viewWrite struct {
	head    int
	ref     cievents.HeadRef
	number  int
	read    windowRead
	refused bool
	err     error
}

const (
	roundLockWait       = `set local lock_timeout = '10ms'`
	readDeadlockTimeout = `select current_setting('deadlock_timeout')::interval`

	saveView    = `savepoint window_view`
	undoView    = `rollback to savepoint window_view`
	releaseView = `release savepoint window_view`

	checkViewCause = `set constraints pull_request_event_window_checks_cause_insert, pull_request_event_window_checks_cause_update immediate`
	deferViewCause = `set constraints pull_request_event_window_checks_cause_insert, pull_request_event_window_checks_cause_update deferred`

	saveJournal = `savepoint window_journal`
	undoJournal = `rollback to savepoint window_journal`
)

func (w CIWindow) writeViews(ctx context.Context, pool *store.Pool, writes []viewWrite) {
	for len(writes) > 0 {
		writes = writes[w.writeRound(ctx, pool, writes):]
	}
}

func (w CIWindow) writeRound(ctx context.Context, pool *store.Pool, writes []viewWrite) (settled int) {
	lost := func(err error) int {
		for i := range writes {
			writes[i].err = errors.Join(writes[i].err, err)
		}
		return len(writes)
	}
	began := time.Now()
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return lost(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var deadlockTimeout time.Duration
	old := func() bool { return time.Since(began) > deadlockTimeout/2 }
	for ; settled < len(writes); settled++ {
		open := &pgx.Batch{}
		switch settled {
		case 0:
			open.Queue(readDeadlockTimeout).QueryRow(func(row pgx.Row) error { return row.Scan(&deadlockTimeout) })
		case 1:
			open.Queue(roundLockWait)
		}
		if settled > 0 && old() {
			break
		}
		locked, err := w.writeView(ctx, pool, tx, open, &writes[settled], settled > 0)
		if err != nil {
			return lost(err)
		}
		if locked {
			break
		}
	}
	writes = writes[:settled]
	journaled := !old() && journalRound(ctx, pool, tx, writes)
	if err := tx.Commit(ctx); err != nil {
		return lost(err)
	}
	if journaled {
		return settled
	}
	for i := range writes {
		write := &writes[i]
		if err := journalWindowCheckRuns(ctx, pool, write.ref.Repo, write.number, write.ref.SHA, write.read.head); err != nil {
			write.err = errors.Join(write.err, fmt.Errorf("journal the check runs of %s#%d at %s: %w", write.ref.Repo, write.number, write.ref.SHA, err))
		}
	}
	return settled
}

func (w CIWindow) writeView(ctx context.Context, pool *store.Pool, tx pgx.Tx, open *pgx.Batch, write *viewWrite, later bool) (locked bool, lost error) {
	open.Queue(saveView)
	if err := pool.SendTxBatchInOneTrip(ctx, tx, open).Close(); err != nil {
		return false, err
	}
	askErr, err := w.recordPull(context.WithValue(ctx, windowRefusedKey{}, &write.refused), tx, write.ref.Repo, write.number, write.ref.SHA, write.read.view)
	blocked := func(err error) bool { return later && store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) }
	if err == nil && blocked(askErr) {
		askErr, err = nil, askErr
	}
	if err == nil {
		keep := &pgx.Batch{}
		keep.Queue(checkViewCause)
		keep.Queue(deferViewCause)
		keep.Queue(releaseView)
		err = pool.SendTxBatchInOneTrip(ctx, tx, keep).Close()
	}
	if err != nil {
		if _, undoErr := tx.Exec(ctx, undoView); undoErr != nil {
			return false, errors.Join(err, undoErr)
		}
		if blocked(err) {
			write.refused = false
			return true, nil
		}
	}
	if err := errors.Join(askErr, err); err != nil {
		write.err = fmt.Errorf("record the window's view of %s#%d at %s: %w", write.ref.Repo, write.number, write.ref.SHA, err)
	}
	return false, nil
}

func journalRound(ctx context.Context, pool *store.Pool, tx pgx.Tx, writes []viewWrite) bool {
	reads, inserts := &pgx.Batch{}, &pgx.Batch{}
	reads.Queue(roundLockWait)
	reads.Queue(saveJournal)
	for _, write := range writes {
		reads.Queue(requiredWindowChecks, write.ref.Repo, write.number, write.ref.SHA).QueryRow(func(row pgx.Row) error {
			events, err := windowCheckRunEvents(row, write.number, write.ref.SHA, write.read.head)
			for _, event := range events {
				inserts.Queue(insertWindowEvent, windowEventRow(write.ref.Repo, event)...)
			}
			return err
		})
	}
	err := pool.SendTxBatchInOneTrip(ctx, tx, reads).Close()
	if err == nil && inserts.Len() > 0 {
		err = pool.SendTxBatchInOneTrip(ctx, tx, inserts).Close()
	}
	if err == nil {
		return true
	}
	_, _ = tx.Exec(ctx, undoJournal)
	return false
}
