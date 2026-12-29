package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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
	return nil
}

func (r *SessionRegistry) recordOf(sessionID string) func(value []byte) bool {
	return func(value []byte) bool {
		_, err := DecodeEntry(sessionID, value)
		return err == nil
	}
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
	return r.deleteIf(ctx, sessionID, conditions, false, nil)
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
	return r.deleteIf(ctx, sessionID, conditions, true, beforeDelete)
}

func (r *SessionRegistry) deleteIf(ctx context.Context, sessionID string, conditions DeleteConditions, fromLeader bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	lost := false
	for {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return r.readForStop(ctx, kv, sessionID, fromLeader) })
		if !answered {
			return EntryUnanswered, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
			return EntryDeleted, nil
		}
		if beforeDelete != nil && conditions == (DeleteConditions{}) && errors.Is(err, bus.ErrRefused) {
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

// ErrStopNotAdmitted is StopWithinAdmitted's answer when a read of the stop found a revision its
// stopper may not remove: the stop deleted nothing.
var ErrStopNotAdmitted = errors.New("session: the stopper may not remove the registration the stop read")

// ErrStopContended is StopWithinAdmitted's answer when a write changed the registration after the
// stop read it, a delete that lost on its revision or a read just before the delete that found
// another revision, and the stop's deadline ended before its next read answered: it deleted nothing.
var ErrStopContended = errors.New("session: a write changed the registration after the stop read it, and the stop's deadline ended before it could read the registration again; the stop deleted nothing")

// ErrStopDeadline is StopWithinAdmitted's answer when its deadline ended before it could delete: no
// read had answered yet, or its last read found a revision it may delete and no later call found
// that revision changed. The stop deleted nothing.
var ErrStopDeadline = errors.New("session: the stop's deadline ended before it could delete the registration; the stop deleted nothing")

// ErrStopDeleteUnanswered is StopWithinAdmitted's answer when the stop sent its delete and got no
// answer: the delete may have landed.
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
	// stopFoundChanged: a write changed the registration after the stop read it: a delete lost on
	// its revision, or the read just before the delete found another revision admits admits.
	stopFoundChanged
	// stopFoundAbsent: a read found no registration.
	stopFoundAbsent
	// stopFoundRefused: a read found a revision admits refuses.
	stopFoundRefused
	// stopFoundKept: a try's first read found a revision the conditions keep.
	stopFoundKept
	// stopDeleted: the stop's delete was answered as done.
	stopDeleted
)

// ends answers whether a stop whose last observation is o has its answer.
func (o stopObservation) ends() bool {
	return o >= stopFoundAbsent
}

// StopWithinAdmitted is StopWithin for a stopper that may remove only some registrations: it
// deletes only a revision it read and admits judged, and its answer is chosen by its last
// observation, what its last read or delete of the registration answered. Each try reads the
// registration's newest revision at the leader: no registration is EntryDeleted; a revision admits
// refuses is ErrStopNotAdmitted, whatever the conditions would answer, and a malformed value is
// judged as an empty entry; a revision the conditions keep is their answer; any other goes to
// beforeDelete, and the delete takes it as its precondition. Stopping.Stands reads the registration
// again and answers no registration and a revision admits refuses as the try's first read does;
// another revision starts the next try, as a delete that loses to a write does. A delete answered
// as done is EntryDeleted. No count bounds the tries, only ctx: each try that loses follows a write
// that won, so the stop's calls grow only with the writes it meets.
//
// A call that fails ends the stop. A delete that was sent and got no answer is
// ErrStopDeleteUnanswered, since it may have landed. Any other error the bus answered, or a read it
// did not answer while ctx stands, is that error, whatever came before. The end of ctx answers by
// the last observation: ErrStopContended where a write changed the registration after the stop read
// it, and ErrStopDeadline where the last read found a revision the stop may delete or no read had
// answered. A failed write of beforeDelete is no observation and ends the stop the same way.
func (r *SessionRegistry) StopWithinAdmitted(ctx context.Context, sessionID string, conditions DeleteConditions, admits func(SessionEntry) bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	var (
		last stopObservation
		kept DeleteOutcome
		// failure is the error of the call that failed, which ends the stop, and sent marks it as
		// a delete's that was sent.
		failure error
		sent    bool
	)
	// read reads the registration's newest revision at the leader and sets last, or failure, by
	// its answer. It answers the revision and its entry where admits admits that revision.
	read := func(ctx context.Context) (uint64, SessionEntry, bool, bool) {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, sessionID) })
		switch {
		case answered && errors.Is(err, nats.ErrKeyNotFound):
			last = stopFoundAbsent
			return 0, SessionEntry{}, false, false
		case !answered || err != nil:
			failure = fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
			return 0, SessionEntry{}, false, false
		}
		stored, err := DecodeEntry(sessionID, entry.Value())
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
			return 0, SessionEntry{}, false, false
		}
		return entry.Revision(), stored, err == nil, true
	}
	for !last.ends() && failure == nil {
		revision, stored, record, admitted := read(ctx)
		if !admitted {
			continue
		}
		if kept = conditions.keeps(stored); kept != EntryDeleted {
			last = stopFoundKept
			continue
		}
		last = stopFoundAdmitted
		if beforeDelete != nil {
			stands := func(ctx context.Context) (bool, error) {
				held, _, _, admitted := read(ctx)
				switch {
				case failure != nil:
					return false, failure
				case last == stopFoundRefused:
					return false, ErrStopNotAdmitted
				case !admitted:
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
		_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
			return struct{}{}, kv.DeleteWithin(ctx, sessionID, jetstream.LastRevision(revision))
		})
		switch {
		case !answered || (ctx.Err() != nil && errors.Is(err, ctx.Err())):
			failure, sent = fmt.Errorf("delete session %s from the bucket at revision %d: %w", sessionID, revision, err), true
		case err == nil:
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, revision))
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
	case sent:
		return EntryUnanswered, fmt.Errorf("%w: %w", ErrStopDeleteUnanswered, failure)
	case ctx.Err() == nil || !errors.Is(failure, ctx.Err()):
		return EntryUnanswered, failure
	case last == stopFoundChanged:
		return EntryUnanswered, ErrStopContended
	}
	return EntryUnanswered, ErrStopDeadline
}

func (r *SessionRegistry) readForStop(ctx context.Context, kv bus.KeyValue, sessionID string, fromLeader bool) (nats.KeyValueEntry, error) {
	if fromLeader {
		return kv.GetFromLeader(ctx, sessionID)
	}
	entry, err := kv.ReadStored(ctx, sessionID, r.recordOf(sessionID))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return kv.GetFromLeader(ctx, sessionID)
	}
	return entry, err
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
