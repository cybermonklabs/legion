package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

func (r *SessionRegistry) Delete(ctx context.Context, sessionID string) error {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	revision := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	read, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.DeleteAtRead(ctx, sessionID) })
	if !answered {
		return fmt.Errorf("delete session %s from the bucket: %w", sessionID, err)
	}
	if err != nil {
		return err
	}
	r.reconcileDeleted(ctx, kv, epoch, sessionID, max(revision, read.Revision))
	if r.endsRegistration(sessionID, read, read.Revision) {
		eventline.NewSessionEnd(sessionID, eventline.SessionEndCleanStop).Write()
	}
	return nil
}

func (r *SessionRegistry) recordOf(sessionID string) func(value []byte) bool {
	return func(value []byte) bool {
		_, err := DecodeEntry(sessionID, value)
		return err == nil
	}
}

func (r *SessionRegistry) endsRegistration(sessionID string, read bus.LeaderEntry, deleted uint64) bool {
	return deletedPut(read, deleted) && r.recordOf(sessionID)(read.Value)
}

func deletedPut(read bus.LeaderEntry, deleted uint64) bool {
	return read.Kind == bus.LeaderPut && read.Revision == deleted
}

type DeleteOutcome uint8

const (
	EntryUnanswered DeleteOutcome = iota
	EntryDeleted
	EntryKeptForAnotherInstance
	EntryKeptForALaterRegistration
	EntryKeptAfterLostRace
)

func (o DeleteOutcome) String() string {
	switch o {
	case EntryDeleted:
		return "deleted"
	case EntryKeptForAnotherInstance:
		return "kept for another client instance"
	case EntryKeptForALaterRegistration:
		return "kept for a later registration"
	case EntryKeptAfterLostRace:
		return "kept after a lost compare-and-swap"
	default:
		return "unanswered"
	}
}

type DeleteConditions struct {
	ClientInstanceID   string
	NotRegisteredAfter int64
}

func (c DeleteConditions) keeps(stored SessionEntry) DeleteOutcome {
	switch {
	case !InstanceMatches(stored.ClientInstanceID, c.ClientInstanceID):
		return EntryKeptForAnotherInstance
	case c.NotRegisteredAfter > 0 && stored.UpdatedAt > c.NotRegisteredAfter:
		return EntryKeptForALaterRegistration
	default:
		return EntryDeleted
	}
}

func (r *SessionRegistry) DeleteIf(ctx context.Context, sessionID string, conditions DeleteConditions) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, false, nil, nil)
}

type Stopping struct {
	Entry  SessionEntry
	Record bool
	stands func(ctx context.Context) (bool, error)
}

func (s Stopping) Stands(ctx context.Context) (bool, error) {
	return s.stands(ctx)
}

var ErrStopRevisionMoved = errors.New("session: the live revision the stop read is no longer the one the bucket holds")

func (r *SessionRegistry) StopWithin(ctx context.Context, sessionID string, conditions DeleteConditions, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, true, nil, beforeDelete)
}

// StopWithinJudged is StopWithin for a stopper that may remove only some registrations: it deletes
// only a revision that admits judged, and only at that revision. It keeps StopWithin's reads, its
// tries and its answers. Each try reads the registration's newest revision at the stream's leader
// and judges it before the conditions: a revision admits refuses is ErrStopNotAdmitted, whatever
// the conditions would answer, and a malformed value is judged as an empty entry. A key the leader
// refuses to read is the bus's error, since the stop has no revision of it to judge. A write that
// lands after the read, which beforeDelete's Stopping.Stands or the delete's compare-and-swap
// finds, starts one more try, which reads and judges again; a second such write ends the stop as
// EntryKeptAfterLostRace. StopWithinAdmitted is the form for a Legion daemon's clean stop, whose
// last observation chooses its answer and whose tries only ctx bounds.
func (r *SessionRegistry) StopWithinJudged(ctx context.Context, sessionID string, conditions DeleteConditions, admits func(SessionEntry) bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, true, admits, beforeDelete)
}

func (r *SessionRegistry) deleteIf(ctx context.Context, sessionID string, conditions DeleteConditions, fromLeader bool, admits func(SessionEntry) bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	lost := false
	for {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (stopRead, error) { return r.readForStop(ctx, kv, sessionID, fromLeader) })
		if !answered {
			return EntryUnanswered, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
			return EntryDeleted, nil
		}
		if admits == nil && beforeDelete != nil && conditions == (DeleteConditions{}) && errors.Is(err, bus.ErrRefused) {
			if _, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) { return struct{}{}, kv.DeleteWithin(ctx, sessionID) }); !answered || err != nil {
				return EntryUnanswered, fmt.Errorf("delete session %s from the bucket: %w", sessionID, err)
			}
			r.reconcileDeleted(ctx, kv, epoch, sessionID, fence)
			return EntryDeleted, nil
		}
		if err != nil {
			return EntryUnanswered, err
		}
		revision := entry.Revision()
		stored, err := DecodeEntry(sessionID, entry.Value())
		record := err == nil
		if err != nil {
			stored = SessionEntry{}
			r.logger().Warn("session registry deleting a malformed value under a stop or a conditional delete",
				slog.String("key", entry.Key()),
				slog.Uint64("revision", revision),
				slog.String("error", err.Error()),
			)
		}
		if admits != nil && !admits(stored) {
			return EntryUnanswered, ErrStopNotAdmitted
		}
		if kept := conditions.keeps(stored); kept != EntryDeleted {
			if !fromLeader {
				fromLeader = true
				continue
			}
			return kept, nil
		}
		if beforeDelete != nil {
			stands := func(ctx context.Context) (bool, error) {
				held, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, sessionID) })
				switch {
				case !answered:
					return false, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
				case errors.Is(err, nats.ErrKeyNotFound):
					return false, nil
				case err != nil:
					return false, err
				}
				return held.Revision() == revision, nil
			}
			err := beforeDelete(ctx, Stopping{Entry: stored, Record: record, stands: stands})
			switch {
			case errors.Is(err, ErrStopRevisionMoved) && !lost:
				lost, fromLeader = true, true
				continue
			case errors.Is(err, ErrStopRevisionMoved):
				return EntryKeptAfterLostRace, nil
			case err != nil:
				return EntryUnanswered, err
			}
		}
		deletedAt, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
			return kv.DeleteAt(ctx, sessionID, revision)
		})
		if !answered {
			return EntryUnanswered, fmt.Errorf("delete session %s from the bucket at revision %d: %w", sessionID, revision, err)
		}
		switch {
		case err == nil:
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, deletedAt))
			if record && deletedPut(entry.leader, deletedAt) {
				eventline.NewSessionEnd(sessionID, eventline.SessionEndCleanStop).Write()
			}
			return EntryDeleted, nil
		case bus.IsCASConflict(err):
			if !lost {
				lost, fromLeader = true, true
				continue
			}
			return EntryKeptAfterLostRace, nil
		default:
			return EntryUnanswered, err
		}
	}
}

// ErrStopNotAdmitted is the answer of StopWithinAdmitted and of StopWithinJudged when a read of the
// stop found a revision its stopper may not remove: the stop deleted nothing.
var ErrStopNotAdmitted = errors.New("session: the stopper may not remove the registration the stop read")

// ErrStopContended is StopWithinAdmitted's answer when it knows a write changed the registration
// after the stop read it and a delete at the revision it read can no longer land.
var ErrStopContended = errors.New("session: a write changed the registration after the stop read it, and the stop can no longer delete at the revision it read")

// ErrStopDeadline is StopWithinAdmitted's answer when its deadline ended before it could delete: no
// read had answered yet, or its last read found a revision it may delete and no later call found
// that revision changed. The stop deleted nothing.
var ErrStopDeadline = errors.New("session: the stop's deadline ended before it could delete the registration; the stop deleted nothing")

// ErrStopDeleteUnanswered is StopWithinAdmitted's answer when its delete may have been sent, got
// no answer, and no confirming observation ruled out a late delete.
var ErrStopDeleteUnanswered = errors.New("session: the stop sent its delete and got no answer; the delete may have landed")

// stopObservation is what the last read or delete of a stop answered (StopWithinAdmitted). A record
// write is not one, and neither is a call that failed.
type stopObservation uint8

const (
	// stopObservedNothing: no read of the stop has answered yet.
	stopObservedNothing stopObservation = iota
	// stopFoundAdmitted: a read found a revision the stop may delete, and no later call found it
	// changed.
	stopFoundAdmitted
	// stopFoundChanged: a delete lost on its revision, or a recheck found a different revision
	// the stop may remove.
	stopFoundChanged
	// stopFoundAbsent: a read found no registration.
	stopFoundAbsent
	// stopFoundRefused: a read found a revision the stopper may not remove.
	stopFoundRefused
	// stopFoundKept: a read found a revision the conditions keep.
	stopFoundKept
	// stopDeleted: the stop's delete was answered as done.
	stopDeleted
)

// ends answers whether a stop whose last observation is o has its answer.
func (o stopObservation) ends() bool {
	return o >= stopFoundAbsent
}

// StoredListedByWriter is StoredByWriter read as StopWithinAdmitted reads, as the stream's leader
// lists the key (bus.KeyValue.GetListedFromLeader), for a stopper's first read: a key that the
// leader lists and cannot read is a failed read (bus.ErrUnreadableSubject), not a missing
// registration. A key that is gone, a refused read and a malformed value answer no writer's
// registration, as they do for StoredByWriter.
func (r *SessionRegistry) StoredListedByWriter(ctx context.Context, sessionID string) (SessionEntry, bool, error) {
	return r.leaderSeam.storedListedByWriter(ctx, r, sessionID)
}

func (r *SessionRegistry) readStoredListedByWriter(ctx context.Context, sessionID string) (SessionEntry, bool, error) {
	kv, _ := r.watcher.Handle()
	got, _, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, sessionID) })
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, err)
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, bus.ErrRefused):
		return SessionEntry{}, false, nil
	case err != nil:
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, err)
	}
	if bus.LeaderEntryOf(got).WrittenByServer() {
		return SessionEntry{}, false, nil
	}
	entry, err := DecodeEntry(sessionID, got.Value())
	if err != nil {
		return SessionEntry{}, false, nil
	}
	return entry, true, nil
}

// StopWithinAdmitted is StopWithin for a stopper that may remove only some registrations: it
// deletes only a revision it read and admits judged, and its answer is chosen by its last
// observation, what its last read or delete of the registration answered. Each try reads the
// registration's newest revision at the leader, as the leader lists it: a key that the leader
// lists and cannot read is a failed read (bus.ErrUnreadableSubject), not an absent key. No
// registration is EntryDeleted; a revision admits refuses is ErrStopNotAdmitted, whatever the
// conditions would answer, and a malformed value is judged as an empty entry; a revision the
// conditions keep is their answer; any other goes to beforeDelete, and the delete takes it as its
// precondition. Stopping.Stands reads and judges the registration again. A different revision the
// stop may remove starts the next try, as a
// delete that loses to a write does. A delete answered as done is EntryDeleted, and where it took a
// writer's registration of the session it writes one clean_stop session-end line, as StopWithin's
// delete does; a delete with no answer writes none. No count bounds the tries, only ctx: each try
// that loses follows a write that won.
//
// If a delete gets no answer, also where its NATS connection closes or is lost after the delete
// started (deleteAnswerLost), one leader read within the remaining budget can confirm that the
// registration is gone or has changed revision. A read that finds the same revision leaves open
// whether the delete might still land. If there is no such confirmation, the stop answers
// ErrStopDeleteUnanswered when the delete may have been sent. A delete that never started answers
// ErrStopDeadline where the deadline ended, and the bus's own error otherwise.
// Other calls that fail end the stop. At the request's deadline the last observation decides the
// answer: ErrStopContended if the revision changed, or ErrStopDeadline if no read answered or the
// last read found a revision the stop could delete. A failed write of beforeDelete is no observation.
func (r *SessionRegistry) StopWithinAdmitted(ctx context.Context, sessionID string, conditions DeleteConditions, admits func(SessionEntry) bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	var (
		last    stopObservation
		kept    DeleteOutcome
		failure error
	)
	// read returns a revision only if the scope and conditions allow the stop to remove it.
	read := func(ctx context.Context) (uint64, SessionEntry, bool, bool, bool) {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetListedFromLeader(ctx, sessionID) })
		switch {
		case answered && errors.Is(err, nats.ErrKeyNotFound):
			last = stopFoundAbsent
			return 0, SessionEntry{}, false, false, false
		case !answered || err != nil:
			failure = fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
			return 0, SessionEntry{}, false, false, false
		}
		stored, err := DecodeEntry(sessionID, entry.Value())
		if err == nil && bus.LeaderEntryOf(entry).WrittenByServer() {
			err = errors.New("the NATS server wrote it, not a session")
		}
		if err != nil {
			stored = SessionEntry{}
			r.logger().Warn("session registry judging a malformed value under an admitted stop",
				slog.String("key", entry.Key()),
				slog.Uint64("revision", entry.Revision()),
				slog.String("error", err.Error()),
			)
		}
		if !admits(stored) {
			last = stopFoundRefused
			return 0, SessionEntry{}, false, false, false
		}
		if kept = conditions.keeps(stored); kept != EntryDeleted {
			last = stopFoundKept
			return 0, SessionEntry{}, false, false, false
		}
		return entry.Revision(), stored, err == nil, deletedPut(bus.LeaderEntryOf(entry), entry.Revision()), true
	}
	for !last.ends() && failure == nil {
		revision, stored, record, put, removable := read(ctx)
		if !removable {
			continue
		}
		last = stopFoundAdmitted
		if beforeDelete != nil {
			stands := func(ctx context.Context) (bool, error) {
				held, _, _, _, removable := read(ctx)
				switch {
				case failure != nil:
					return false, failure
				case last == stopFoundRefused:
					return false, ErrStopNotAdmitted
				case !removable:
					return false, nil
				case held != revision:
					last = stopFoundChanged
					return false, nil
				}
				return true, nil
			}
			err := beforeDelete(ctx, Stopping{Entry: stored, Record: record, stands: stands})
			if failure == nil && last == stopFoundAdmitted && err != nil {
				failure = err
			}
			if failure != nil || last != stopFoundAdmitted {
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			failure = err
			continue
		}
		var deleteClaimed atomic.Bool
		_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
			if err := ctx.Err(); err != nil {
				return struct{}{}, err
			}
			// The waiter can return before the closure runs. Prevent a late delete in that case.
			if deleteClaimed.Swap(true) {
				return struct{}{}, context.Canceled
			}
			return struct{}{}, kv.DeleteWithin(ctx, sessionID, jetstream.LastRevision(revision))
		})
		switch {
		case !answered || errors.Is(err, context.DeadlineExceeded) || (ctx.Err() != nil && errors.Is(err, ctx.Err())) || deleteAnswerLost(err):
			claimed := deleteClaimed.Swap(true)
			if ctx.Err() == nil {
				entry, confirmed, readErr := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) {
					return kv.GetListedFromLeader(ctx, sessionID)
				})
				switch {
				case confirmed && errors.Is(readErr, nats.ErrKeyNotFound):
					r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, revision))
					return EntryDeleted, nil
				case confirmed && readErr == nil && entry.Revision() != revision:
					return EntryUnanswered, ErrStopContended
				}
			}
			if !claimed {
				return EntryUnanswered, unsentDelete(ctx, sessionID, revision, err)
			}
			return EntryUnanswered, fmt.Errorf("%w: delete session %s from the bucket at revision %d: %w", ErrStopDeleteUnanswered, sessionID, revision, err)
		case err == nil:
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, revision))
			if record && put {
				eventline.NewSessionEnd(sessionID, eventline.SessionEndCleanStop).Write()
			}
			last = stopDeleted
		case bus.IsCASConflict(err):
			last = stopFoundChanged
		default:
			failure = err
		}
	}
	switch {
	case failure == nil && last == stopFoundRefused:
		return EntryUnanswered, ErrStopNotAdmitted
	case failure == nil && last == stopFoundKept:
		return kept, nil
	case failure == nil:
		return EntryDeleted, nil
	case ctx.Err() == nil || !errors.Is(failure, ctx.Err()):
		return EntryUnanswered, failure
	case last == stopFoundChanged:
		return EntryUnanswered, ErrStopContended
	}
	return EntryUnanswered, ErrStopDeadline
}

// unsentDelete is the stop's answer for a delete that the bus answered before it ran, so nothing was
// deleted: ErrStopDeadline where the request's deadline ended, else the bus's own error, such as a
// connection lost before the delete started.
func unsentDelete(ctx context.Context, sessionID string, revision uint64, err error) error {
	if ctx.Err() != nil {
		return ErrStopDeadline
	}
	return fmt.Errorf("delete session %s from the bucket at revision %d: %w", sessionID, revision, err)
}

// deleteAnswerLost reports whether err ends a delete whose request may have reached the stream and
// whose answer was lost with its NATS connection: the client closed the connection, or the
// connection was lost after the request was sent. A request the bus never sent is not such a delete
// (bus.RequestUnsent).
func deleteAnswerLost(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected) ||
		(errors.Is(err, bus.ErrRequestLostWithConnection) && !bus.RequestUnsent(err))
}

type stopRead struct {
	nats.KeyValueEntry
	leader bus.LeaderEntry
}

func (r *SessionRegistry) readForStop(ctx context.Context, kv bus.KeyValue, sessionID string, fromLeader bool) (stopRead, error) {
	if !fromLeader {
		entry, err := kv.ReadStored(ctx, sessionID, r.recordOf(sessionID))
		if !errors.Is(err, nats.ErrKeyNotFound) {
			return stopRead{KeyValueEntry: entry}, err
		}
	}
	entry, err := kv.GetFromLeader(ctx, sessionID)
	if err != nil {
		return stopRead{}, err
	}
	return stopRead{KeyValueEntry: entry, leader: bus.LeaderEntryOf(entry)}, nil
}

func (r *SessionRegistry) reconcileDeleted(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, revision uint64) {
	historyCtx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	entries, err := kv.ReadHistory(historyCtx, sessionID)
	cancel()
	r.mu.Lock()
	defer r.unlockAndNotify()
	if err != nil || len(entries) == 0 {
		r.cache.Evict(r.watcher, epoch, sessionID, revision+1)
		return
	}
	latest := kvwatch.JetStreamEntry(entries[len(entries)-1])
	if _, malformed := r.cache.Apply(r.watcher, epoch, latest); malformed != nil {
		r.logger().Warn("session registry cache evicted malformed value",
			slog.String("key", latest.Key),
			slog.Uint64("revision", latest.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

func (r *SessionRegistry) beginOwnDeleteLocked(sessionID string) {
	if r.ownDeletes == nil {
		r.ownDeletes = map[string]int{}
	}
	r.ownDeletes[sessionID]++
}

func (r *SessionRegistry) endOwnDelete(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ownDeletes[sessionID]--
	if r.ownDeletes[sessionID] == 0 {
		delete(r.ownDeletes, sessionID)
	}
}
