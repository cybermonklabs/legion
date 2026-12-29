package mergestate

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	holdRetry     = 10 * time.Second
	holdTimeout   = 5 * time.Second
	brokenMost    = 10
	brokenLongest = 4 * time.Minute
	brokenRest    = time.Minute
	// wakeGap is how long a woken reader waits before it lists the records: the writes of one push
	// or one discovery land within it, so one query asks for all of them.
	wakeGap = time.Second
)

const tooManyFailures = "too many failures in a row"

type health int

const (
	unclear health = iota
	well
	bucketLost
	gitHubLost
)

type failures struct {
	inRow int
	since time.Time
}

func (f *failures) count(found health, now time.Time) {
	switch found {
	case well:
		*f = failures{}
	case bucketLost:
		f.inRow++
	case gitHubLost:
		f.inRow++
		if f.since.IsZero() {
			f.since = now
		}
	}
}

func (f failures) tooMany(now time.Time) bool {
	return f.inRow >= brokenMost || !f.since.IsZero() && now.Sub(f.since) >= brokenLongest
}

// Hold is the right to ask GitHub, which one process has at a time. It ends at Deadline unless it is
// renewed, and Lost is closed when it has ended.
type Hold interface {
	Deadline() time.Time
	Lost() <-chan struct{}
	Release(context.Context) error
}

// Run calls Pass, and ResolveTopics beside it, while this process has the hold, until ctx ends.
// takeHold answers nil, nil while another process has it.
//
// A new holder first waits QueryTimeout, the longest rest that the last one's final query can still
// owe, since only the last holder's memory had it. A process whose reads fail brokenMost times in a
// row, or that GitHub gave no answer for brokenLongest since the first failure, leaves the hold to
// the other one for brokenRest, since that one may be well.
func (r *Reader) Run(ctx context.Context, takeHold func(context.Context) (Hold, error)) {
	for ctx.Err() == nil {
		taking, cancel := context.WithTimeout(ctx, holdTimeout)
		hold, err := takeHold(taking)
		cancel()
		if err != nil && ctx.Err() == nil {
			r.log().Warn("merge state hold not taken", slog.String("error", err.Error()))
		}
		again := holdRetry
		if hold != nil {
			r.log().Info("merge state hold taken")
			reason := r.runHeld(ctx, hold)
			releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), holdTimeout)
			if err := hold.Release(releasing); err != nil {
				r.log().Warn("merge state hold not released", slog.String("error", err.Error()))
			}
			cancel()
			r.log().Info("merge state hold ended", slog.String("reason", reason))
			if reason == tooManyFailures {
				again = brokenRest
			}
		}
		pause(ctx, again)
	}
}

func (r *Reader) runHeld(ctx context.Context, hold Hold) (reason string) {
	held, cancel := context.WithCancel(ctx)
	var topics sync.WaitGroup
	defer topics.Wait()
	defer cancel()
	go func() {
		select {
		case <-hold.Lost():
			cancel()
		case <-held.Done():
		}
	}()
	r.start, r.until = r.now().Add(QueryTimeout), hold.Deadline
	clear(r.rest)
	r.recs, r.listed, r.failures = nil, time.Time{}, failures{}
	for p, last := range r.tried {
		last.next = time.Time{}
		r.tried[p] = last
	}
	topics.Go(func() { r.resolveWhile(held) })
	for held.Err() == nil && !r.failures.tooMany(r.now()) {
		woken := r.woken()
		if r.waitFor(held, r.Pass(held), woken) {
			r.listed = time.Time{}
		}
	}
	switch {
	case ctx.Err() != nil:
		return "shutdown"
	case held.Err() != nil:
		return "lost"
	}
	return tooManyFailures
}

// woken answers the channel that the next write to the records closes, or nil when no write wakes
// the reader. Taken before a pass, it holds a write made during the pass.
func (r *Reader) woken() <-chan struct{} {
	if r.Wake == nil {
		return nil
	}
	return r.Wake()
}

// waitFor waits until next, a write, or the end of ctx, and answers whether a write ended the wait.
// After a write it waits up to wakeGap more, for the rest of the writes that came with it, but not
// past next. A write that is there when next comes gives the same answer and no wait, whichever of the
// two the select takes first.
func (r *Reader) waitFor(ctx context.Context, next time.Time, woken <-chan struct{}) bool {
	woken = nil
	timer := time.NewTimer(next.Sub(r.now()))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		select {
		case <-woken:
			return true
		default:
			return false
		}
	case <-woken:
		pause(ctx, min(wakeGap, next.Sub(r.now())))
		return true
	}
}

func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
