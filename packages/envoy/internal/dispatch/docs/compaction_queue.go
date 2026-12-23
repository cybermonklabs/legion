package docs

import (
	"container/heap"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/poolguard"
)

const compactMinRows = 16

const compactMaxTailAge = 15 * time.Minute

type compactionTiming struct {
	firstCheck time.Duration
	backoff    time.Duration
	backoffCap time.Duration
}

var defaultCompactionTiming = compactionTiming{firstCheck: compactTail, backoff: time.Second, backoffCap: time.Minute}

func (t compactionTiming) retryBackoff() retry.Backoff {
	return retry.Backoff{Base: t.backoff, Cap: t.backoffCap}
}

func (s *Service) noteStoredUpdates(room string, head int64) {
	if head <= 1 {
		return
	}
	s.compactions.note(room)
}

// SchedulesCompaction reports whether the service's compaction queue has not been shut, so it can
// schedule a compaction of a document a load or a commit notes. It is false for a service built
// with Deps.NoCompactionQueue, whose queue New shuts as it starts it, and for one whose Shutdown
// has begun. A pause by Quiesce leaves it true: the queue resumes when Quiesce returns. It reads
// the queue's state under the queue's lock.
// kept for one release: decisions-step
func (s *Service) SchedulesCompaction() bool {
	q := s.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.shut
}

type compactionCheck struct {
	later    int64
	due      bool
	aged     bool
	untilDue time.Duration
}

func (s *Service) checkCompaction(ctx context.Context, room string) (compactionCheck, error) {
	pool, err := s.store.Pool.Compaction()
	if err != nil {
		return compactionCheck{}, err
	}
	var check compactionCheck
	var aged int64
	var pastMaxAge bool
	var seconds *float64
	if err := pool.QueryRow(ctx, `
		with later as (
			select created_at, row_number() over (order by created_at, version) as age_rank
			from doc_updates
			where artifact_id = $1 and version <= `+headVersion+`
				and version > (select min(version) from doc_updates where artifact_id = $1)
		)
		select count(*),
			count(*) filter (where created_at < now() - make_interval(secs => $2)),
			coalesce(min(created_at) < now() - make_interval(secs => $3), false),
			extract(epoch from least(
				min(created_at) + make_interval(secs => $3),
				min(created_at) filter (where age_rank = $4) + make_interval(secs => $2)
			) - now())::float8
		from later
	`, room, compactTail.Seconds(), compactMaxTailAge.Seconds(), int64(compactMinRows)).Scan(&check.later, &aged, &pastMaxAge, &seconds); err != nil {
		return compactionCheck{}, fmt.Errorf("check the document's compaction: %w", err)
	}
	check.aged = aged > 0
	check.due = pastMaxAge || aged >= compactMinRows
	if seconds != nil {
		check.untilDue = time.Duration(*seconds * float64(time.Second))
	}
	return check, nil
}

type compactionNextKind int

const (
	compactionDone compactionNextKind = iota
	compactionAgain
	compactionLater
	compactionRetry
)

type compactionNext struct {
	kind  compactionNextKind
	after time.Duration
}

type compactionTry int

const (
	tryNotDue compactionTry = iota
	tryCompacted
	tryLater
	tryDone
	// tryUnfoldable: the compaction left the rows as stored, since they do not fold
	// (compactUnfoldable); the attempt holds how many rows and bytes it left.
	tryUnfoldable
)

type compactionAttempt struct {
	try             compactionTry
	check           compactionCheck
	deleted         int
	unfoldableRows  int
	unfoldableBytes int64
}

func (s *Service) tryCompaction(ctx context.Context, room string, retrying bool) compactionAttempt {
	check, err := s.checkCompaction(ctx, room)
	if err != nil {
		s.warnCompaction(ctx, warnCompactionCheck, room, err)
		return compactionAttempt{try: tryLater}
	}
	if (retrying && !check.aged) || (!retrying && !check.due) {
		return compactionAttempt{try: tryNotDue, check: check}
	}
	result, err := s.persistence.compactRoom(ctx, room, tailRule, false)
	if err != nil {
		s.warnCompaction(ctx, warnCompactionCompact, room, err)
		return compactionAttempt{try: tryLater, check: check}
	}
	switch result.outcome {
	case compactCompacted:
		return compactionAttempt{try: tryCompacted, check: check, deleted: result.deleted}
	case compactDropped, compactBusy:
		return compactionAttempt{try: tryLater, check: check}
	case compactUnfoldable:
		return compactionAttempt{try: tryUnfoldable, check: check, unfoldableRows: result.unfoldableRows, unfoldableBytes: result.unfoldableBytes}
	default:
		return compactionAttempt{try: tryDone, check: check}
	}
}

func (s *Service) compactionStep(ctx context.Context, room string, retrying bool) compactionNext {
	attempt := s.tryCompaction(ctx, room, retrying)
	switch attempt.try {
	case tryCompacted:
		return compactionNext{kind: compactionAgain}
	case tryLater:
		return compactionNext{kind: compactionRetry}
	case tryDone, tryUnfoldable:
		return compactionNext{kind: compactionDone}
	}
	if attempt.check.later == 0 {
		return compactionNext{kind: compactionDone}
	}
	return compactionNext{kind: compactionLater, after: attempt.check.untilDue}
}

const (
	warnCompactionCheck   = "dispatch: check whether a document is due a compaction"
	warnCompactionCompact = "dispatch: compact a document"
)

func (s *Service) warnCompaction(ctx context.Context, message, room string, err error) {
	if ctx.Err() == nil {
		s.log().Warn(message, "room", room, "error", err)
	}
}

type compactionQueue struct {
	step      func(ctx context.Context, room string, retrying bool) compactionNext
	cancel    context.CancelFunc
	clock     clock.Clock
	wake      chan struct{}
	done      chan struct{}
	afterStep func(room string, retry time.Duration, next compactionNext)

	mu      sync.Mutex
	timing  compactionTiming
	rooms   map[string]*compactionEntry
	due     compactionHeap
	current *compactionEntry
	idle    chan struct{}
	shut    bool
	paused  bool
}

type compactionEntry struct {
	room    string
	at      time.Time
	retry   time.Duration
	renoted bool
	index   int
}

func startCompactionQueue(c clock.Clock, step func(ctx context.Context, room string, retrying bool) compactionNext) *compactionQueue {
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	q := &compactionQueue{
		step:   step,
		cancel: cancel,
		clock:  c,
		wake:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		timing: defaultCompactionTiming,
		rooms:  make(map[string]*compactionEntry),
	}
	go q.run(ctx)
	return q
}

func (q *compactionQueue) note(room string) {
	q.mu.Lock()
	if q.shut || q.paused {
		q.mu.Unlock()
		return
	}
	at := q.clock.Now().Add(q.timing.firstCheck)
	if held := q.rooms[room]; held != nil {
		moved := false
		switch {
		case held == q.current:
			held.renoted = true
		case at.Before(held.at):
			held.at = at
			heap.Fix(&q.due, held.index)
			moved = true
		}
		q.mu.Unlock()
		if moved {
			q.signal()
		}
		return
	}
	entry := &compactionEntry{room: room, at: at}
	q.rooms[room] = entry
	heap.Push(&q.due, entry)
	q.mu.Unlock()
	q.signal()
}

func (q *compactionQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *compactionQueue) run(ctx context.Context) {
	defer close(q.done)
	var timer clock.Timer
	for {
		entry, wait, ok := q.take()
		if !ok {
			return
		}
		if entry == nil {
			var fire <-chan time.Time
			if wait > 0 {
				if timer == nil {
					timer = q.clock.NewTimer(wait)
				} else {
					timer.Reset(wait)
				}
				fire = timer.C()
			}
			select {
			case <-q.wake:
			case <-fire:
			}
			if timer != nil {
				timer.Stop()
			}
			continue
		}
		next := q.step(ctx, entry.room, entry.retry > 0)
		if q.afterStep != nil {
			q.afterStep(entry.room, entry.retry, next)
		}
		q.settle(entry, next)
	}
}

func (q *compactionQueue) take() (*compactionEntry, time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.shut {
		return nil, 0, false
	}
	if q.paused || len(q.due) == 0 {
		return nil, 0, true
	}
	entry := q.due[0]
	if wait := entry.at.Sub(q.clock.Now()); wait > 0 {
		return nil, wait, true
	}
	heap.Pop(&q.due)
	q.current, q.idle = entry, make(chan struct{})
	return entry, 0, true
}

func (q *compactionQueue) settle(entry *compactionEntry, next compactionNext) {
	q.mu.Lock()
	defer q.mu.Unlock()
	close(q.idle)
	q.current, q.idle = nil, nil
	renoted := entry.renoted
	entry.renoted = false
	if q.shut || q.paused || (next.kind == compactionDone && !renoted) {
		if q.rooms[entry.room] == entry {
			delete(q.rooms, entry.room)
		}
		return
	}
	timing := q.timing
	if next.kind == compactionDone {
		next = compactionNext{kind: compactionLater, after: timing.firstCheck}
	}
	var after time.Duration
	switch next.kind {
	case compactionAgain:
		entry.retry = 0
	case compactionLater:
		entry.retry = 0
		after = max(next.after, timing.backoff)
	case compactionRetry:
		entry.retry = timing.retryBackoff().Next(entry.retry)
		after = entry.retry
	}
	if renoted {
		after = min(after, timing.firstCheck)
	}
	entry.at = q.clock.Now().Add(after)
	heap.Push(&q.due, entry)
}

func (q *compactionQueue) dropQueuedLocked() {
	for room, entry := range q.rooms {
		if entry != q.current {
			delete(q.rooms, room)
		}
	}
	q.due = nil
}

func (q *compactionQueue) shutDown() {
	q.mu.Lock()
	q.shut = true
	q.dropQueuedLocked()
	q.mu.Unlock()
	q.signal()
}

func (q *compactionQueue) awaitStopped(ctx context.Context) {
	select {
	case <-q.done:
	case <-ctx.Done():
		q.cancel()
		<-q.done
	}
}

func (q *compactionQueue) pause(ctx context.Context) (resume func()) {
	q.mu.Lock()
	q.paused = true
	idle := q.idle
	q.mu.Unlock()
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
		}
	}
	q.mu.Lock()
	q.dropQueuedLocked()
	q.mu.Unlock()
	return func() {
		q.mu.Lock()
		q.paused = false
		q.mu.Unlock()
		q.signal()
	}
}

type compactionHeap []*compactionEntry

func (h compactionHeap) Len() int           { return len(h) }
func (h compactionHeap) Less(i, j int) bool { return h[i].at.Before(h[j].at) }
func (h compactionHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *compactionHeap) Push(x any) {
	entry := x.(*compactionEntry)
	entry.index = len(*h)
	*h = append(*h, entry)
}

func (h *compactionHeap) Pop() any {
	old := *h
	entry := old[len(old)-1]
	entry.index = -1
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	return entry
}
