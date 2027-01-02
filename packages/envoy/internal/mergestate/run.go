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
	wakeGap       = time.Second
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
// the other one for brokenRest, since that one may be well. Records that its failures parked keep
// that count going, so a process that is cut off still leaves the hold.
//
// At its first hold a process makes each record that waits (FailedMost, UnknownRereads) due once.
// At each later hold it makes due once each record that has failed FailedMost times and not since.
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
	swept := false
	for held.Err() == nil && !r.failures.tooMany(r.now()) {
		woken := r.woken()
		if !swept {
			swept = r.wakeWaiting(held)
		}
		next := r.Pass(held)
		if !r.failures.since.IsZero() {
			next = earlierDeadline(next, r.failures.since.Add(brokenLongest))
		}
		if r.waitFor(held, next, woken) {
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

func (r *Reader) woken() <-chan struct{} {
	if r.Wake == nil {
		return nil
	}
	return r.Wake()
}

func (r *Reader) waitFor(ctx context.Context, next time.Time, woken <-chan struct{}) bool {
	var deadline <-chan time.Time
	if !next.IsZero() {
		timer := time.NewTimer(next.Sub(r.now()))
		defer timer.Stop()
		deadline = timer.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-deadline:
		select {
		case <-woken:
			return true
		default:
			return false
		}
	case <-woken:
		gap := wakeGap
		if !next.IsZero() {
			gap = min(gap, next.Sub(r.now()))
		}
		pause(ctx, gap)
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
