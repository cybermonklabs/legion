package events

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LogChannel is the channel on which every process's readers of the event log are woken: by the
// notification that the insert triggers of events and search_items_queue send, and by a LogWaker.
const LogChannel = "dispatch_events"

const (
	wakeReadEvery = 250 * time.Millisecond
	wakeReadBound = time.Second
)

const logStandingSQL = `
	select coalesce((select max(id) from public.events), 0),
	       (select created_at from public.events order by id desc limit 1),
	       ` + store.SearchItemsQueuedSQL

// LogWaker wakes one process's readers of the event log for every commit, whichever process or
// statement made it, and needs no notification of any: every 250 ms it reads how far the log and
// the search queue have come.
//
// It calls Readers when the newest event or H moved, at each read that finds H below the newest
// id, since an event can commit between two others and move neither, and when the search queue
// stops being empty. The newest event moved where its id did, or its created_at under the same id,
// which is a log that was reset and written again. It calls SearchItems at each read that finds a
// row in the queue, and Failed once for each read that failed. It keeps what a read found only
// after it has called them, so a read that fails, or does not answer within a second, leaves its
// wake to the next.
//
// It works through a database of its own (NewLogWaker) and proves H for itself there, taking an
// observation, which consumes a transaction id, only while the newest id stands above its H. So it
// waits for no other caller of a pool, and it cancels a statement that runs past its bound, which
// frees the one connection it needs for the next read.
type LogWaker struct {
	Readers, SearchItems func()
	Failed               func()

	horizon      *Horizon
	seen         logStanding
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
	return &LogWaker{Readers: func() {}, SearchItems: func() {}, Failed: func() {}, horizon: NewHorizon(db)}
}

// Run reads and wakes until ctx ends. It logs once when its reads begin to fail and once when one
// succeeds again.
func (w *LogWaker) Run(ctx context.Context) {
	for w.horizon.clock.Sleep(ctx, wakeReadEvery) == nil {
		now, read, err := w.read(ctx)
		if ctx.Err() != nil {
			return
		}
		w.note(err)
		if !read {
			continue
		}
		if !now.sameNewest(w.seen) || now.safe != w.seen.safe || now.safe < now.newest || now.queued && !w.seen.queued {
			w.Readers()
		}
		if now.queued {
			w.SearchItems()
		}
		w.seen = now
	}
}

func (w *LogWaker) read(ctx context.Context) (now logStanding, read bool, err error) {
	h := w.horizon
	bounded, cancel := h.clock.WithTimeout(ctx, wakeReadBound)
	defer cancel()
	var newestAt *time.Time
	if err := h.db.QueryRow(bounded, logStandingSQL).Scan(&now.newest, &newestAt, &now.queued); err != nil {
		return logStanding{}, false, fmt.Errorf("read the newest event and the search queue: %w", err)
	}
	if newestAt != nil {
		now.newestAt = *newestAt
	}
	if now.newest < h.Proven() || now.newest == w.seen.newest && !now.sameNewest(w.seen) {
		h.Reset()
	}
	if now.newest > h.Proven() {
		err = h.observeAlone(bounded)
	}
	now.safe = h.Proven()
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
