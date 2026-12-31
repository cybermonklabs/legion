package events

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EventsChannel is the channel on which every process's readers of the event log are woken: by the
// notification that the insert triggers of events and search_items_queue send, and by a LogWaker.
const EventsChannel = "dispatch_events"

const (
	wakeReadEvery     = 50 * time.Millisecond
	wakeStandingEvery = 250 * time.Millisecond
	wakeQueueEvery    = 500 * time.Millisecond
	wakeReadBound     = time.Second
	wakeQueueRows     = 1000
)

const logStandingSQL = `
	select coalesce((select max(id) from public.events), 0),
	       (select created_at from public.events order by id desc limit 1),
	       ` + store.SearchItemsQueueColumns + `
	  from (select id from public.search_items_queue where $1 limit $2) q`

// LogWaker wakes one process's readers of the event log for every commit, whichever process or
// statement made it, and needs no notification of any: every 50 ms it reads how far the log has
// come.
//
// It calls Readers when the newest event or H moved. The newest event moved where its id did, or
// its created_at under the same id, which is a log that was reset and written again. It calls
// Readers for what stands too: every 250 ms for H below the newest id, since an event can commit
// between two others and move neither. Every 500 ms it reads the search queue, and calls Readers where
// rows stand there that are not those of its last read (store.SearchItemsQueue), or more than it
// compares, 1,000. It reads the queue no more often than that, because until a vacuum each read passes
// over the rows that the drains deleted. It calls Failed once for each read that failed. It keeps what
// a read found only after it has called Readers, so a read that fails, or does not answer within a
// second, leaves its wake to the next.
//
// It works through a database of its own (NewLogWaker) and proves H for itself there, only while the
// newest id stands above its H. It does so at each look for 250 ms after H began to stand there or
// moved, since most writes that overlap end within a few ms, and then every 250 ms, since a proof
// consumes a transaction id and costs Postgres several times what the look does. So it waits for no
// other caller of a pool, and it cancels a statement that runs past its bound, which frees the one
// connection it needs for the next read.
type LogWaker struct {
	Readers func()
	Failed  func()

	horizon      *Horizon
	seen         logStanding
	standingDue  time.Time
	queueDue     time.Time
	proveUntil   time.Time
	failingSince time.Time
}

type logStanding struct {
	newest, safe int64
	newestAt     time.Time
	queue        store.SearchItemsQueue
}

func (s logStanding) sameNewest(other logStanding) bool {
	return s.newest == other.newest && s.newestAt.Equal(other.newestAt)
}

// NewLogWaker returns a LogWaker that reads through db, one of whose connections it alone uses.
func NewLogWaker[C HorizonConn](db HorizonDB[C]) *LogWaker {
	return &LogWaker{Readers: func() {}, Failed: func() {}, horizon: NewHorizon(db)}
}

// Run reads and wakes until ctx ends. It logs once when its reads begin to fail and once when one
// succeeds again.
func (w *LogWaker) Run(ctx context.Context) {
	clock := w.horizon.clock
	for clock.Sleep(ctx, wakeReadEvery) == nil {
		at := clock.Now()
		standing, queue := !at.Before(w.standingDue), !at.Before(w.queueDue)
		now, read, err := w.read(ctx, at, standing, queue)
		if ctx.Err() != nil {
			return
		}
		w.note(err)
		if !read {
			continue
		}
		if !now.sameNewest(w.seen) || now.safe != w.seen.safe || standing && now.safe < now.newest ||
			queue && now.queue.Rows > 0 && (now.queue.Rows > wakeQueueRows || now.queue != w.seen.queue) {
			w.Readers()
		}
		w.seen = now
		if standing {
			w.standingDue = at.Add(wakeStandingEvery)
		}
		if queue {
			w.queueDue = at.Add(wakeQueueEvery)
		}
	}
}

func (w *LogWaker) read(ctx context.Context, at time.Time, standing, queue bool) (now logStanding, read bool, err error) {
	h := w.horizon
	bounded, cancel := h.clock.WithTimeout(ctx, wakeReadBound)
	defer cancel()
	var newestAt *time.Time
	if err := h.db.QueryRow(bounded, logStandingSQL, queue, wakeQueueRows+1).Scan(&now.newest, &newestAt, &now.queue.Rows, &now.queue.IDs); err != nil {
		return logStanding{}, false, fmt.Errorf("read the newest event and the search queue: %w", err)
	}
	if !queue {
		now.queue = w.seen.queue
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

func (w *LogWaker) note(err error) {
	h := w.horizon
	switch {
	case err != nil:
		w.Failed()
		if w.failingSince.IsZero() {
			w.failingSince = h.clock.Now()
			h.log().Warn("dispatch: the process's read of the event log fails; its readers wait for a read that succeeds", "error", err)
		}
	case !w.failingSince.IsZero():
		h.log().Info("dispatch: the process reads the event log again", "failed_for", h.clock.Now().Sub(w.failingSince))
		w.failingSince = time.Time{}
	}
}
