package embedqueue

import (
	"context"
	"iter"
	"sync"
	"time"
)

type queueItem struct{ kind, id string }

type unrecordedFailure struct {
	hash         string
	attempts     int
	pendingSince time.Time
	permanent    bool
}

func (f unrecordedFailure) isOf(row pendingRow) bool {
	return f.hash == row.contentHash && f.attempts == row.attempts && f.pendingSince.Equal(row.pendingSince)
}

type unrecordedFailures struct {
	mu   sync.Mutex
	kept map[queueItem]unrecordedFailure
}

func newUnrecordedFailures() *unrecordedFailures {
	return &unrecordedFailures{kept: map[queueItem]unrecordedFailure{}}
}

func (u *unrecordedFailures) keep(rows []pendingRow, permanent bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		item := queueItem{row.kind, row.id}
		if u.kept[item].pendingSince.After(row.pendingSince) {
			continue
		}
		u.kept[item] = unrecordedFailure{row.contentHash, row.attempts, row.pendingSince, permanent}
	}
}

func (u *unrecordedFailures) forget(written iter.Seq[pendingKey]) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for key := range written {
		if item := (queueItem{key.kind, key.id}); u.kept[item].hash == key.hash {
			delete(u.kept, item)
		}
	}
}

func (u *unrecordedFailures) split(rows []pendingRow) (permanent, transient, rest []pendingRow) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		item := queueItem{row.kind, row.id}
		switch failure, kept := u.kept[item]; {
		case !kept || !failure.isOf(row):
			delete(u.kept, item)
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
