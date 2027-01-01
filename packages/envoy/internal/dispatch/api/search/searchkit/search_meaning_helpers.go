package searchkit

import (
	"cmp"
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	meaningQueueHelpers           = 4
	meaningQueueOneProjectHelpers = 1
)

const meaningArmsAcquireWait = 5 * time.Millisecond

func (s *Server) meaningHelperMarks(ctx context.Context, parameters SearchParameters) []context.Context {
	count := meaningQueueHelpers
	switch {
	case s.MeaningArmsInline:
		count = 0
	case s.MeaningQueueHelpers != 0:
		count = max(s.MeaningQueueHelpers, 0)
	case parameters.Project != "":
		count = meaningQueueOneProjectHelpers
	}
	var marks []context.Context
	for range count {
		mark, err := poolguard.ForConcurrentRead(ctx)
		if err != nil {
			break
		}
		marks = append(marks, connwait.Apart(mark))
	}
	return marks
}

func (q *meaningQueue) startHelpers(marks []context.Context, snapshot string, embedding *QueryEmbedding) {
	q.mu.Lock()
	q.opening = len(marks)
	q.mu.Unlock()
	for _, mark := range marks {
		ctx, cancel := context.WithCancelCause(mark)
		q.cancels = append(q.cancels, cancel)
		q.wait.Go(func() { q.helper(ctx, snapshot, embedding) })
	}
}

func (q *meaningQueue) helper(ctx context.Context, snapshot string, embedding *QueryEmbedding) {
	role, number, conn, release, ok := q.claim(ctx, snapshot, embedding)
	if !ok {
		return
	}
	defer func() { q.released(role, release()) }()
	defer q.leave(role)
	if role == meaningFirstHelper {
		read, err := q.readReach(ctx, conn, meaningFirstHelper)
		if err != nil {
			q.mu.Lock()
			q.ending, q.readerFailed = true, true
			q.changed.Broadcast()
			q.mu.Unlock()
			return
		}
		q.build(read, false)
	} else if !q.awaitBuilt() {
		return
	}
	_ = q.serve(ctx, conn, &meaningConnState{conn: number, role: role})
}

func (q *meaningQueue) claim(ctx context.Context, snapshot string, embedding *QueryEmbedding) (core.MeaningRole, int, pgx.Tx, func() error, bool) {
	defer func() {
		q.mu.Lock()
		q.opening--
		q.changed.Broadcast()
		q.mu.Unlock()
	}()
	vector, err := embedding.vectorFor(ctx)
	if err != nil {
		return 0, 0, nil, nil, false
	}
	q.setVector(ctx, vector)
	closed := func() bool { return q.ending || q.fatal != nil || (q.readerSet && q.reader == meaningConn0) }
	q.mu.Lock()
	shut := closed()
	if !shut {
		q.asked++
	}
	q.mu.Unlock()
	if shut {
		return 0, 0, nil, nil, false
	}
	conn, release, err := q.openHelper(ctx, snapshot)
	if err != nil {
		return 0, 0, nil, nil, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.opened++
	if closed() {
		_ = release()
		return 0, 0, nil, nil, false
	}
	q.held++
	if !q.readerSet {
		q.readerSet, q.reader, q.firstHeld = true, meaningFirstHelper, true
		return meaningFirstHelper, q.opened, conn, release, true
	}
	return meaningOtherHelper, q.opened, conn, release, true
}

func (q *meaningQueue) openHelper(ctx context.Context, snapshot string) (pgx.Tx, func() error, error) {
	left := q.timeLeft()
	settings := append(searchScanSettings(searchMeaningScan, left), meaningArmsLockTimeout, store.AllowIdleSetting(left))
	wait := cmp.Or(q.s.MeaningArmsAcquire, meaningArmsAcquireWait)
	opening := q.clock.Now()
	tx, err := q.importSnapshot(ctx, wait, snapshot, settings)
	if err != nil {
		return nil, nil, err
	}
	return tx, q.timingRelease(opening, func() error { return tx.Rollback(context.WithoutCancel(ctx)) }), nil
}

func (q *meaningQueue) timingHold(from time.Time, release func()) func() {
	return func() {
		release()
		q.helpersHeld.Add(int64(q.clock.Now().Sub(from)))
	}
}

func (q *meaningQueue) timingRelease(from time.Time, release func() error) func() error {
	var err error
	timed := q.timingHold(from, func() { err = release() })
	return func() error {
		timed()
		return err
	}
}

func (q *meaningQueue) leave(role core.MeaningRole) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held--
	if role == meaningFirstHelper {
		q.firstHeld = false
		q.conn0Own = append(q.conn0Own, q.firstOwn...)
		q.firstOwn = nil
		if !q.idle() {
			q.ending = true
		}
	}
	q.changed.Broadcast()
}

func (q *meaningQueue) released(role core.MeaningRole, err error) {
	if role != meaningFirstHelper {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.readerReleased, q.readerKept = true, err == nil && !q.ending
	q.changed.Broadcast()
}

func (q *meaningQueue) awaitBuilt() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for !q.built && !q.ending && q.fatal == nil {
		q.changed.Wait()
	}
	return q.built && !q.ending && q.fatal == nil
}
