package events

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EventsChannel is the channel on which every process's readers of the event log are woken. No write
// of an event notifies it: the process's LogWaker signals it after a commit, and so does each new
// connection of the process's listener hub. The trigger of outbox_architect_returns notifies it, with
// the payload outbox_architect_returns, which the listener hub hands to LogWaker.WakeReaders.
const EventsChannel = "dispatch_events"

// SearchQueueChannel is the channel on which a process's LogWaker wakes the loops that read
// search_items_queue. Nothing notifies it.
const SearchQueueChannel = "dispatch_search_items_queue"

const (
	wakeReadEvery     = 125 * time.Millisecond
	wakeStandingEvery = 250 * time.Millisecond
	wakeReadBound     = time.Second

	wakeQueueEvery = 500 * time.Millisecond
	wakeQueueBound = 400 * time.Millisecond
	wakeQueueRetry = 250 * time.Millisecond
)

var wakeQueueBegin = pgx.TxOptions{BeginQuery: "begin read only; " + store.StatementTimeoutSetting(wakeQueueBound)}

const newestEventSQL = `
	select coalesce(newest.id, 0), newest.created_at
	  from (select) look
	  left join (select id, created_at from public.events order by id desc limit 1) newest on true`

const searchQueueHeldSQL = `select exists (select from public.search_items_queue)`

// LogWaker wakes one process's readers of the event log for every commit, whichever process or
// statement made it, and needs no notification of any: every 125 ms it reads how far the log has
// come.
//
// It calls Readers when the newest event or H moved. The newest event moved where its id did, or
// its created_at under the same id, which is a log that was reset and written again. It calls
// Readers for what stands too, every 250 ms for H below the newest id, since an event can commit
// between two others and move neither.
//
// It calls QueueReaders each time it calls Readers, and every 500 ms for a row that stands in the
// search queue. It reads the queue only where it has not called QueueReaders for 500 ms, because until a
// vacuum each read passes over the rows that the drains deleted. That read is a transaction of its own,
// sent after the readers of the log are woken, whose statement_timeout is 400 ms: a lock on the queue,
// or its dead rows, then hold back no wake for an event by more than that, and a row that commits right
// after one read of the queue is found within a second by the next. The read prepares nothing, since
// Postgres counts the limit anew for the message that prepares. Postgres ends that read, and not a cancel
// by the client: a cancel closes the one connection, whose place the pool can keep for up to 15 s, and no
// reader is woken meanwhile. After a read of the queue that failed it calls QueueReaders, which then look
// for themselves, and waits 250 ms. After a read of the log that failed it leaves the queue to the next
// look, since the queue's read could take the one connection before the log's next read does.
//
// It calls Failed once for each read of the log that failed, and QueueFailed for each of the queue. It
// keeps what a read found only after it has called the readers, so a read of the log that fails, or
// runs past its bound of a second, leaves its wake to the next.
//
// It works through a database of its own (NewLogWaker) and proves H for itself there, only while the
// newest id stands above its H. It does so at each look for 250 ms after H began to stand there or
// moved, since most writes that overlap end within a few ms, and then every 250 ms, since a proof
// consumes a transaction id and costs Postgres several times what the look does. So it waits for no
// other caller of a pool. It cancels a read that Postgres has not ended within a second, which closes
// the one connection, and the next read waits for a new one.
type LogWaker struct {
	Readers      func()
	QueueReaders func()
	Failed       func()
	QueueFailed  func()

	horizon           *Horizon
	transactions      logWakerTransactions
	seen              logStanding
	standingDue       time.Time
	queueDue          time.Time
	proveUntil        time.Time
	failingSince      time.Time
	queueFailingSince time.Time
	owed              atomic.Bool
}

type logStanding struct {
	newest, safe int64
	newestAt     time.Time
}

func (s logStanding) sameNewest(other logStanding) bool {
	return s.newest == other.newest && s.newestAt.Equal(other.newestAt)
}

type logWakerTransactions interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// LogWakerDB is what a LogWaker needs from the store: the event wakes' pool (store.Pool.EventWakes)
// satisfies it, with *pgxpool.Conn as C.
type LogWakerDB[C HorizonConn] interface {
	HorizonDB[C]
	logWakerTransactions
}

// NewLogWaker returns a LogWaker that reads through db, one of whose connections it alone uses.
func NewLogWaker[C HorizonConn](db LogWakerDB[C]) *LogWaker {
	return &LogWaker{Readers: func() {}, QueueReaders: func() {}, Failed: func() {}, QueueFailed: func() {}, horizon: NewHorizon[C](db), transactions: db}
}

// Run reads and wakes until ctx ends. For the log and for the queue, it logs once when its reads begin
// to fail and once when one succeeds again.
func (w *LogWaker) Run(ctx context.Context) {
	clock := w.horizon.clock
	for clock.Sleep(ctx, wakeReadEvery) == nil {
		if !w.lookAtLog(ctx, clock.Now()) {
			continue
		}
		if at := clock.Now(); !at.Before(w.queueDue) {
			w.lookAtQueue(ctx, at)
		}
	}
}

// WakeReaders has the next read of the log that succeeds call Readers and QueueReaders, whether or not
// the log moved, and once where it moved too. It may be called from any goroutine.
func (w *LogWaker) WakeReaders() { w.owed.Store(true) }

func (w *LogWaker) lookAtLog(ctx context.Context, at time.Time) (succeeded bool) {
	standing := !at.Before(w.standingDue)
	now, read, err := w.read(ctx, at, standing)
	if ctx.Err() != nil {
		return false
	}
	w.note("the event log", "its readers wait for a read that succeeds", err, w.Failed, &w.failingSince)
	if !read {
		return false
	}
	if w.owed.Swap(false) || !now.sameNewest(w.seen) || now.safe != w.seen.safe || standing && now.safe < now.newest {
		w.Readers()
		w.QueueReaders()
		w.queueDue = at.Add(wakeQueueEvery)
	}
	w.seen = now
	if standing {
		w.standingDue = at.Add(wakeStandingEvery)
	}
	return err == nil
}

func (w *LogWaker) lookAtQueue(ctx context.Context, at time.Time) {
	bounded, cancel := w.horizon.clock.WithTimeout(ctx, wakeReadBound)
	defer cancel()
	var held bool
	err := pgx.BeginTxFunc(bounded, w.transactions, wakeQueueBegin, func(tx pgx.Tx) error {
		return tx.QueryRow(bounded, searchQueueHeldSQL, pgx.QueryExecModeExec).Scan(&held)
	})
	if ctx.Err() != nil {
		return
	}
	w.note("the search queue", "each such read wakes the queue's readers, which look for themselves", err, w.QueueFailed, &w.queueFailingSince)
	if err != nil {
		w.QueueReaders()
		w.queueDue = w.horizon.clock.Now().Add(wakeQueueRetry)
		return
	}
	if held {
		w.QueueReaders()
	}
	w.queueDue = at.Add(wakeQueueEvery)
}

func (w *LogWaker) read(ctx context.Context, at time.Time, standing bool) (now logStanding, read bool, err error) {
	h := w.horizon
	bounded, cancel := h.clock.WithTimeout(ctx, wakeReadBound)
	defer cancel()
	var newestAt *time.Time
	if err := h.db.QueryRow(bounded, newestEventSQL).Scan(&now.newest, &newestAt); err != nil {
		return logStanding{}, false, fmt.Errorf("read the newest event: %w", err)
	}
	if newestAt != nil {
		now.newestAt = *newestAt
	}
	if now.newest < h.Proven() || now.newest == w.seen.newest && !now.sameNewest(w.seen) {
		h.Reset()
	}
	proven := h.Proven()
	if now.newest > proven {
		if w.seen.safe >= w.seen.newest || proven < w.seen.safe {
			w.proveUntil = at.Add(wakeStandingEvery)
		}
		if standing || at.Before(w.proveUntil) {
			err = h.observeAlone(bounded)
		}
	}
	if now.safe = h.Proven(); now.safe != proven {
		w.proveUntil = at.Add(wakeStandingEvery)
	}
	return now, true, err
}

func (w *LogWaker) note(what, meanwhile string, err error, failed func(), since *time.Time) {
	h := w.horizon
	switch {
	case err != nil:
		failed()
		if since.IsZero() {
			*since = h.clock.Now()
			h.log().Warn("dispatch: the process's read of "+what+" fails; "+meanwhile, "error", err)
		}
	case !since.IsZero():
		h.log().Info("dispatch: the process reads "+what+" again", "failed_for", h.clock.Now().Sub(*since))
		*since = time.Time{}
	}
}
