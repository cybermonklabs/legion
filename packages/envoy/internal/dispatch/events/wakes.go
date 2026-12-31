package events

import (
	"context"
	"fmt"
	"time"
)

// EventsChannel is the channel on which every process's readers of the event log are woken. In a
// server a LogWaker alone wakes them, so that one commit wakes a reader once. The insert triggers of
// events and search_items_queue notify the channel too, for a process that listens on it.
const EventsChannel = "dispatch_events"

// SearchQueueChannel is the channel on which a process's LogWaker wakes the loops that read
// search_items_queue. Nothing notifies it.
const SearchQueueChannel = "dispatch_search_items_queue"

const (
	wakeReadEvery     = 125 * time.Millisecond
	wakeStandingEvery = 250 * time.Millisecond
	wakeQueueEvery    = 500 * time.Millisecond
	wakeReadBound     = time.Second
)

const logStandingSQL = `
	select coalesce(newest.id, 0), newest.created_at,
	       case when $1 then exists (select from public.search_items_queue) else false end
	  from (select) look
	  left join (select id, created_at from public.events order by id desc limit 1) newest on true`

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
// search queue. It reads the queue no more often than that, because until a vacuum each read passes
// over the rows that the drains deleted.
//
// It calls Failed once for each read that failed. It keeps what a read found only after it has called
// the readers, so a read that fails, or does not answer within a second, leaves its wake to the next.
//
// It works through a database of its own (NewLogWaker) and proves H for itself there, only while the
// newest id stands above its H. It does so at each look for 250 ms after H began to stand there or
// moved, since most writes that overlap end within a few ms, and then every 250 ms, since a proof
// consumes a transaction id and costs Postgres several times what the look does. So it waits for no
// other caller of a pool, and it cancels a statement that runs past its bound, which frees the one
// connection it needs for the next read.
type LogWaker struct {
	Readers      func()
	QueueReaders func()
	Failed       func()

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
	queued       bool
}

func (s logStanding) sameNewest(other logStanding) bool {
	return s.newest == other.newest && s.newestAt.Equal(other.newestAt)
}

// NewLogWaker returns a LogWaker that reads through db, one of whose connections it alone uses.
func NewLogWaker[C HorizonConn](db HorizonDB[C]) *LogWaker {
	return &LogWaker{Readers: func() {}, QueueReaders: func() {}, Failed: func() {}, horizon: NewHorizon(db)}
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
		moved := !now.sameNewest(w.seen) || now.safe != w.seen.safe || standing && now.safe < now.newest
		if moved {
			w.Readers()
		}
		if moved || now.queued {
			w.QueueReaders()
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
	if err := h.db.QueryRow(bounded, logStandingSQL, queue).Scan(&now.newest, &newestAt, &now.queued); err != nil {
		return logStanding{}, false, fmt.Errorf("read the newest event and the search queue: %w", err)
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
