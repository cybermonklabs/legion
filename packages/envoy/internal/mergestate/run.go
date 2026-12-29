package mergestate

import (
	"context"
	"log/slog"
	"time"
)

const (
	holdRetry   = 10 * time.Second
	holdTimeout = 5 * time.Second
	brokenMost  = 10
	brokenRest  = time.Minute
)

// Hold is the right to ask GitHub, which one process has at a time. It ends at Deadline unless it is
// renewed, and Lost is closed when it has ended.
type Hold interface {
	Deadline() time.Time
	Lost() <-chan struct{}
	Release(context.Context) error
}

// Run calls Pass while this process has the hold, until ctx ends. takeHold answers nil, nil while
// another process has it.
//
// A new holder first waits QueryTimeout, the longest rest that the last one's final query can still
// owe, since only the last holder's memory had it. A process whose reads fail brokenMost times in a
// row leaves the hold to the other one for brokenRest, since that one may be well.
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
			if r.broken >= brokenMost {
				again = brokenRest
			}
		}
		pause(ctx, again)
	}
}

func (r *Reader) runHeld(ctx context.Context, hold Hold) (reason string) {
	held, cancel := context.WithCancel(ctx)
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
	r.recs, r.listed, r.broken = nil, time.Time{}, 0
	for held.Err() == nil && r.broken < brokenMost {
		pause(held, r.Pass(held).Sub(r.now()))
	}
	switch {
	case ctx.Err() != nil:
		return "shutdown"
	case held.Err() != nil:
		return "lost"
	}
	return "too many failures in a row"
}

func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
