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

// ErrStopNotAdmitted is StopWithinAdmitted's answer when a revision it read is one its stopper may
// not remove.
var ErrStopNotAdmitted = errors.New("session: the stopper may not remove the registration the stop read")

// ErrStopContended is StopWithinAdmitted's answer when the registration moved under each of its
// tries: it deleted nothing.
var ErrStopContended = errors.New("session: the registration changed under each try of the stop, which deleted nothing")

// admittedStopTries bounds the revisions StopWithinAdmitted reads and tries to delete.
const admittedStopTries = 3

// StopWithinAdmitted is StopWithin for a stopper that may remove only some registrations: it
// deletes only a revision it read and admits judged. Each try reads the registration's newest
// revision at the leader, judges it with admits before the conditions and beforeDelete see it, and
// deletes with that revision as the delete's precondition. Stopping.Stands judges the revision it
// finds as well when that is another one. A delete that loses to a write, or a Stopping that no
// longer stands, starts the next try, which reads and judges again. The first revision admits
// refuses ends the stop with ErrStopNotAdmitted, deleting nothing, whatever the conditions would
// answer; a registration that moves under each of admittedStopTries tries ends it with
// ErrStopContended, deleting nothing. A key the leader holds no registration under is
// EntryDeleted.
func (r *SessionRegistry) StopWithinAdmitted(ctx context.Context, sessionID string, conditions DeleteConditions, admits func(SessionEntry) bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	read := func(ctx context.Context) (nats.KeyValueEntry, error) {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, sessionID) })
		if !answered {
			return nil, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
		}
		return entry, err
	}
	judge := func(entry nats.KeyValueEntry) (SessionEntry, bool, error) {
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
			return SessionEntry{}, false, ErrStopNotAdmitted
		}
		return stored, err == nil, nil
	}
	for range admittedStopTries {
		entry, err := read(ctx)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			return EntryDeleted, nil
		case err != nil:
			return EntryUnanswered, err
		}
		revision := entry.Revision()
		stored, record, err := judge(entry)
		if err != nil {
			return EntryUnanswered, err
		}
		if kept := conditions.keeps(stored); kept != EntryDeleted {
			return kept, nil
		}
		if beforeDelete != nil {
			stands := func(ctx context.Context) (bool, error) {
				held, err := read(ctx)
				switch {
				case errors.Is(err, nats.ErrKeyNotFound):
					return false, nil
				case err != nil:
					return false, err
				case held.Revision() == revision:
					return true, nil
				}
				_, _, err = judge(held)
				return false, err
			}
			err := beforeDelete(ctx, Stopping{Entry: stored, Record: record, stands: stands})
			switch {
			case errors.Is(err, ErrStopRevisionMoved):
				continue
			case err != nil:
				return EntryUnanswered, err
			}
		}
		_, answered, err := bus.BoundedOn(ctx, kv, func() (struct{}, error) {
			return struct{}{}, kv.DeleteWithin(ctx, sessionID, jetstream.LastRevision(revision))
		})
		switch {
		case !answered:
			return EntryUnanswered, fmt.Errorf("delete session %s from the bucket at revision %d: %w", sessionID, revision, err)
		case err == nil:
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, revision))
			return EntryDeleted, nil
		case !bus.IsCASConflict(err):
			return EntryUnanswered, err
		}
	}
	return EntryUnanswered, ErrStopContended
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
