package events

import (
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// Taken is the events that a reader of the log has taken above its position. A reader that acts on
// a committed event without waiting for the writes below it keeps its position at or below the safe
// horizon (Horizon), because an event under a gap can still commit, and keeps the events it took
// above that position here, in memory, until the horizon passes them. A reader that starts again
// has lost them and takes those events a second time, so what it does with an event must hold when
// it is done twice.
//
// It also remembers the newest event taken, by which the reader tells a log that was reset
// (LogWasReset): the ids it holds name nothing in the new log.
type Taken struct {
	ids      []int64
	newest   int64
	newestAt time.Time
}

// Take adds the event id, created at at.
func (t *Taken) Take(id int64, at time.Time) {
	t.ids = append(t.ids, id)
	t.Reached(id, at)
}

// Reached makes id, created at at, the newest event taken where it is above the one held, and adds
// no id: a reader's position already covers it.
func (t *Taken) Reached(id int64, at time.Time) {
	if id > t.newest {
		t.newest, t.newestAt = id, at
	}
}

// PassedBy forgets the ids that a position now covers.
func (t *Taken) PassedBy(position int64) {
	t.ids = slices.DeleteFunc(t.ids, func(id int64) bool { return id <= position })
}

// IDs is the ids held, for a statement that leaves them out:
//
//	id not in (select unnest($n::bigint[]))
//
// Postgres hashes that list also in the generic plan of a prepared statement. Written id <> all($n),
// that plan compares each row with each id, so a read above a long open write takes seconds.
func (t *Taken) IDs() []int64 { return t.ids }

// Newest is the newest event taken and its created_at, both zero where none was.
func (t *Taken) Newest() (int64, time.Time) { return t.newest, t.newestAt }

// LogWasReset reads whether the log was reset since the newest event was taken (EventLogWasReset).
func (t *Taken) LogWasReset(ctx context.Context, q store.Queryer) (bool, error) {
	maxID, at, err := EventCursorCheck(ctx, q, t.newest)
	if err != nil {
		return false, err
	}
	return EventLogWasReset(t.newest, t.newestAt, maxID, at), nil
}
