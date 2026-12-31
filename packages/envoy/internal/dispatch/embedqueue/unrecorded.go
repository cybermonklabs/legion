package embedqueue

import (
	"context"
	"sync"
)

type unrecordedFailures struct {
	mu        sync.Mutex
	permanent map[pendingKey]bool
}

func newUnrecordedFailures() *unrecordedFailures {
	return &unrecordedFailures{permanent: map[pendingKey]bool{}}
}

func (u *unrecordedFailures) keep(rows []pendingRow, permanent bool) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		u.permanent[row.key()] = permanent
	}
}

func (u *unrecordedFailures) forget(rows []pendingRow) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		delete(u.permanent, row.key())
	}
}

func (u *unrecordedFailures) split(rows []pendingRow) (permanent, transient, rest []pendingRow) {
	if u == nil {
		return nil, nil, rows
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		switch isPermanent, kept := u.permanent[row.key()]; {
		case !kept:
			rest = append(rest, row)
		case isPermanent:
			permanent = append(permanent, row)
		default:
			transient = append(transient, row)
		}
	}
	return permanent, transient, rest
}

func recordKeptFailures(ctx context.Context, deps Deps, rows []pendingRow) (rest []pendingRow, blocked bool) {
	permanent, transient, rest := deps.unrecorded.split(rows)
	if len(permanent) != 0 {
		if _, blocked := retryRows(ctx, deps, permanent, true); blocked {
			return nil, true
		}
	}
	if len(transient) != 0 {
		if _, blocked := retryRows(ctx, deps, transient, false); blocked {
			return nil, true
		}
	}
	return rest, false
}
