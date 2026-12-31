package embedqueue

import (
	"context"
	"iter"
	"sync"
)

type unrecordedFailure struct {
	permanent      bool
	attemptsBefore int
}

type unrecordedFailures struct {
	mu   sync.Mutex
	kept map[pendingKey]unrecordedFailure
}

func newUnrecordedFailures() *unrecordedFailures {
	return &unrecordedFailures{kept: map[pendingKey]unrecordedFailure{}}
}

func (u *unrecordedFailures) keep(rows []pendingRow, permanent bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		u.kept[row.key()] = unrecordedFailure{permanent, row.attempts}
	}
}

func (u *unrecordedFailures) forget(written iter.Seq[pendingKey]) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for key := range written {
		delete(u.kept, key)
	}
}

func (u *unrecordedFailures) split(rows []pendingRow) (permanent, transient, rest []pendingRow) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		switch failure, kept := u.kept[row.key()]; {
		case !kept || failure.attemptsBefore != row.attempts:
			delete(u.kept, row.key())
			rest = append(rest, row)
		case failure.permanent:
			permanent = append(permanent, row)
		default:
			transient = append(transient, row)
		}
	}
	return permanent, transient, rest
}

func recordKeptFailures(ctx context.Context, deps Deps, rows []pendingRow) (rest []pendingRow) {
	permanent, transient, rest := deps.unrecorded.split(rows)
	if len(permanent) != 0 {
		retryRows(ctx, deps, permanent, true)
	}
	if len(transient) != 0 {
		retryRows(ctx, deps, transient, false)
	}
	return rest
}
