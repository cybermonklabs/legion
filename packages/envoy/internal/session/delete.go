package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// Delete deletes a settled shared entry at the revision the bucket stream's leader reports.
// An edge-bound entry requires DeleteIf with the matching edge token. Only the first registration
// can release its pending shared reservation, using its revision.
// /v1/sessions/<session_id> passes its request's own context. A delete ctx abandoned once sent may
// still land after this answer, and that is safe: it deletes only the revision it read, so a
// registration that landed since is kept, and an entry the read found absent is left alone rather
// than deleted at no revision, which would take the entry a registration wrote between that read
// and the delete. One still waiting for a connection nats.go is reconnecting when ctx ends is
// never sent.
func (r *SessionRegistry) Delete(ctx context.Context, sessionID string) error {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	revision := r.cache.FenceFor(epoch, sessionID)
	cached, cachedKnown := r.cache.Get(sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	read, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) {
		leader, err := kv.ReadFromLeader(ctx, sessionID)
		switch {
		case errors.Is(err, bus.ErrTooLarge) && revision != 0 && cachedKnown:
			leader = bus.LeaderEntry{Kind: bus.LeaderPut, Revision: revision}
			if err := sharedDeleteRefusal(cached.entry); err != nil {
				return leader, err
			}
		case err != nil:
			return bus.LeaderEntry{}, err
		case leader.Kind == bus.LeaderAbsent || leader.Kind == bus.LeaderMarker:
			return bus.LeaderEntry{}, nil
		case leader.Kind == bus.LeaderPut:
			if stored, err := DecodeEntry(sessionID, leader.Value); err == nil {
				if err := sharedDeleteRefusal(stored); err != nil {
					return leader, err
				}
			}
		}
		revision, err := kv.DeleteAt(ctx, sessionID, leader.Revision)
		if revision != leader.Revision {
			leader = bus.LeaderEntry{Kind: bus.LeaderServerWritten, Revision: revision}
		}
		return leader, err
	})
	if !answered {
		return fmt.Errorf("delete session %s from the bucket: %w", sessionID, err)
	}
	if err != nil {
		return err
	}
	r.reconcileDeleted(ctx, kv, epoch, sessionID, max(revision, read.Revision))
	return nil
}

func sharedDeleteRefusal(entry SessionEntry) error {
	switch {
	case entry.RegistrationPending:
		return ErrRegistrationPending
	case entry.Edge != nil:
		return ErrEdgeNotBound
	default:
		return nil
	}
}

// DeleteOutcome is what a conditional delete (DeleteIf) did with the entry it was asked to
// remove, and what DELETE /v1/sessions/<session_id> words for the client that named a condition.
// The outcomes that keep the entry are told apart because they are separate facts: one says
// another client instance's registration is stored under that session id, one that the stored
// registration is newer than the delete that asked for it, and the last that the stored value
// kept changing under the conditional delete, which says nothing about what is stored now.
// One "kept" answer for all three would make the route's reason false for whichever case it did
// not describe.
type DeleteOutcome uint8

const (
	// EntryUnanswered goes with an error: a bucket call did not answer, so nothing is known
	// about the entry. It is the zero value, so a caller that reads the outcome without the
	// error never reads a delete that did not happen as one that did.
	EntryUnanswered DeleteOutcome = iota
	// EntryDeleted: the entry is gone, which a key that was already absent counts as, since
	// Delete is idempotent.
	EntryDeleted
	// EntryKeptForAnotherInstance: the stored entry carries another client instance's id, so
	// it is another process's registration and this caller does not remove it.
	EntryKeptForAnotherInstance
	// EntryKeptForALaterRegistration: the stored entry was written after the moment the
	// delete belongs to (DeleteConditions.NotRegisteredAfter), so it is the registration of a
	// process that started since and this caller does not remove it.
	EntryKeptForALaterRegistration
	// EntryKeptAfterLostRace: the entry matched, and both conditional deletes lost to a write
	// that landed between the read and the delete — most often the deleting instance's own
	// heartbeat. The entry stayed, and whose registration it holds now is exactly what this
	// call did not learn.
	EntryKeptAfterLostRace
	EntryKeptNotBound
)

// String names the outcome, for the log line or test failure that reports one.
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
	case EntryKeptNotBound:
		return "kept for another credential"
	default:
		return "unanswered"
	}
}

// DeleteConditions are what a conditional delete compares the stored registration against before
// it removes it (DeleteIf). A zero field is no condition at all, and a caller that names none
// compares nothing and calls Delete instead.
type DeleteConditions struct {
	ClientInstanceID   string
	NotRegisteredAfter int64
	EdgeToken          string
}

func (c DeleteConditions) keeps(stored SessionEntry) DeleteOutcome {
	switch {
	case stored.Edge != nil && !stored.BoundTo(c.EdgeToken), stored.Edge == nil && c.EdgeToken != "":
		return EntryKeptNotBound
	case !InstanceMatches(stored.ClientInstanceID, c.ClientInstanceID):
		return EntryKeptForAnotherInstance
	case c.NotRegisteredAfter > 0 && stored.UpdatedAt > c.NotRegisteredAfter:
		return EntryKeptForALaterRegistration
	default:
		return EntryDeleted
	}
}

// DeleteIf deletes sessionID's entry only while the stored entry meets every condition conditions
// names (DeleteConditions.keeps), and reports what it did, each bucket call waiting no longer
// than ctx (bus.BoundedOn).
//
// Every comparison holds at the revision it deletes: the entry is read for its value and its
// revision together, and the delete names that revision (nats.LastRevision), so a registration
// that landed in between is kept rather than deleted on the strength of a value that is no longer
// stored. JetStream refuses that delete with wrong last sequence (bus.IsCASConflict: 10071, or
// 10164 from a replicated bucket whose winning write is still being replicated), and the whole
// sequence runs once more: the common cause is the deleting instance's own heartbeat landing
// between the read and the delete, and answering "kept" for it would leave the predecessor's entry
// alive and turn the role claim that follows into a 409 for no reason. A second lost
// compare-and-swap answers EntryKeptAfterLostRace and no error, the outcome that says the entry
// stayed without claiming whose registration it is now.
//
// EntryDeleted and no error means the entry is gone; any kept outcome and no error means the
// entry stayed, and the caller keeps whatever it names; an error means the bucket did not answer,
// ctx's end among them, and the outcome is EntryUnanswered. The cache follows the bucket
// afterwards exactly as it does after Delete. A delete ctx abandoned may still land after this
// answer, and that is safe: it deletes only the revision it compared.
//
// A keep, and the run after a refused delete, read the entry from the bucket stream's leader.
// A replica behind the leader answers the entry as it stood before the leader's newest write: another client
// instance's registration that the stopping instance has since replaced under the same session
// id, which a keep judged on the copy would answer EntryKeptForAnotherInstance for while the
// leader holds the stopping instance's own entry; or an entry a heartbeat replaced, whose
// revision the bucket refuses at every attempt that reads the copy again. A keep the leader's
// record confirms is answered; a record the leader's read admits is deleted at its revision.
func (r *SessionRegistry) DeleteIf(ctx context.Context, sessionID string, conditions DeleteConditions) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, false, nil)
}

// Stopping is the live revision a clean stop is about to delete, which StopWithin hands its
// beforeDelete. Entry is the registration if Record is true; a server-written
// or malformed value names no credential. Stands checks whether the leader still holds that revision.
type Stopping struct {
	Entry  SessionEntry
	Record bool
	stands func(ctx context.Context) (bool, error)
}

// Stands reads sessionID's live entry from the bucket stream's leader and reports whether it is
// still the revision s was read at: false for a newer revision, and for an entry deleted since, a
// newer registration that stopped among them. A read that did not answer is its error.
func (s Stopping) Stands(ctx context.Context) (bool, error) {
	return s.stands(ctx)
}

// ErrStopRevisionMoved is what a clean stop's beforeDelete answers, KnownSessions.RecordStopScopeWithin
// among them, where the live revision the stop read is no longer the one the leader holds: it
// copied nothing, and StopWithin reads the live entry again, as after a delete that lost.
var ErrStopRevisionMoved = errors.New("session: the live revision the stop read is no longer the one the bucket holds")

// StopWithin is the clean stop's delete of sessionID's live entry (DELETE /v1/sessions/<id>),
// with the same conditions as DeleteIf. It reads the leader and calls beforeDelete
// on an admitted revision before deleting it (Stopping). A stop that keeps
// the entry runs it never, and the delete it precedes is fenced on that same revision: a write that
// lands between - a registration, a claim's credential, a heartbeat, another stop - makes the
// delete lose, and the stop reads the leader again, judges the conditions again, runs beforeDelete
// on the new revision and deletes that, once; a second lost delete is EntryKeptAfterLostRace, as
// DeleteIf answers it. A beforeDelete that answers ErrStopRevisionMoved - its revision moved before
// it wrote anything - is read again the same way, out of the same one retry, and a read that then
// finds no live entry is EntryDeleted: a newer registration that stopped since leaves nothing to
// stop. The stop copies the live entry's scope onto the known-session record there
// (KnownSessions.RecordStopScopeWithin), so the scope it copies is always the scope of the revision
// it deletes, and never over a newer registration's record. Any other error beforeDelete returns
// ends the stop with nothing deleted, as EntryUnanswered and that error.
//
// With no condition, a legacy key too long for a leader read can be deleted at
// its cached revision if that revision holds a settled shared entry. In that case
// the scope callback does not run.
func (r *SessionRegistry) StopWithin(ctx context.Context, sessionID string, conditions DeleteConditions, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, true, beforeDelete)
}

func (r *SessionRegistry) deleteIf(ctx context.Context, sessionID string, conditions DeleteConditions, fromLeader bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	cached, cachedKnown := r.cache.Get(sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	legacyStop := fromLeader && conditions == (DeleteConditions{})
	fromLeader = fromLeader || conditions.EdgeToken != ""
	lost := false
	for {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) {
			if fromLeader {
				return kv.ReadFromLeader(ctx, sessionID)
			}
			row, err := kv.Get(sessionID)
			if err != nil {
				return bus.LeaderEntry{}, err
			}
			return bus.LeaderEntry{Kind: bus.LeaderPut, Revision: row.Revision(), Value: row.Value()}, nil
		})
		if !answered {
			return EntryUnanswered, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
		}
		if errors.Is(err, nats.ErrKeyNotFound) && !fromLeader {
			fromLeader = true
			continue
		}
		if legacyStop && errors.Is(err, bus.ErrTooLarge) && fence != 0 && cachedKnown {
			if cached.entry.Edge != nil {
				return EntryKeptNotBound, nil
			}
			if cached.entry.RegistrationPending {
				return EntryUnanswered, ErrRegistrationPending
			}
			deletedAt, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
				return kv.DeleteAt(ctx, sessionID, fence)
			})
			if !answered || err != nil {
				return EntryUnanswered, fmt.Errorf("delete session %s from the bucket at revision %d: %w", sessionID, fence, err)
			}
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, deletedAt))
			return EntryDeleted, nil
		}
		if err != nil {
			return EntryUnanswered, err
		}
		if entry.Kind == bus.LeaderAbsent || entry.Kind == bus.LeaderMarker {
			return EntryDeleted, nil
		}
		revision := entry.Revision
		var stored SessionEntry
		record := false
		if entry.Kind == bus.LeaderPut {
			decoded, err := DecodeEntry(sessionID, entry.Value)
			if err == nil {
				stored, record = decoded, true
			} else if !fromLeader {
				fromLeader = true
				continue
			} else {
				r.logger().Warn("session registry deleting a malformed value under a stop or a conditional delete",
					slog.String("key", sessionID),
					slog.Uint64("revision", revision),
					slog.String("error", err.Error()),
				)
			}
		}
		if stored.RegistrationPending {
			if !fromLeader {
				fromLeader = true
				continue
			}
			return EntryUnanswered, ErrRegistrationPending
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
