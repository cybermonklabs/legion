package session

// The session registry's deletes: the plain one DELETE /v1/sessions/<session_id> makes, the
// conditional one a caller that names a client instance or a moment makes (DeleteIf), the
// outcomes that answer it, and the cache reconciliation both end with. They live apart from
// registry.go because they are one decision read together: what a delete compares, what it
// answers for an entry it keeps, and what the cache holds afterwards.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// Delete deletes sessionID's entry at the revision the bucket stream's leader reports
// (bus.KeyValue.DeleteAtRead, whose read is never a copy's: a copy that has not applied the
// registration made a moment ago answers that the entry is absent, and the stop would delete
// nothing), each bucket call waiting no longer than ctx (bus.BoundedOn): DELETE
// /v1/sessions/<session_id> passes its request's own context. A delete ctx abandoned once sent may
// still land after this answer, and that is safe: it deletes only the revision it read, so a
// registration that landed since is kept, and an entry the read found absent is left alone rather
// than deleted at no revision, which would take the entry a registration wrote between that read
// and the delete. One still waiting for a connection nats.go is reconnecting when ctx ends is
// never sent.
func (r *SessionRegistry) Delete(ctx context.Context, sessionID string) error {
	// The fence read before the delete is the bucket's this handle reaches only when the read under
	// way began in its epoch (kvwatch.Copy.FenceFor). The session is marked as this registry's own
	// delete under the same lock, until the copy is fixed (beginOwnDeleteLocked).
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
	// The delete ended the session only where it took a writer's record DecodeEntry binds to it: an
	// absent key, a delete marker, a record the server wrote and a writer's value that is no
	// registration of the session are no session to end, so a repeated stop writes none.
	if read.Kind == bus.LeaderPut && r.recordOf(sessionID)(read.Value) {
		eventline.NewSessionEnd(sessionID, eventline.SessionEndCleanStop).Write()
	}
	return nil
}

// recordOf is whether a value is a record of sessionID (DecodeEntry), the test a read fenced on a
// revision takes (bus.KeyValue.ReadStored): a value it refuses is read again from the stream's
// leader, whose revision is the one the value is stored at.
func (r *SessionRegistry) recordOf(sessionID string) func(value []byte) bool {
	return func(value []byte) bool {
		_, err := DecodeEntry(sessionID, value)
		return err == nil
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
	default:
		return "unanswered"
	}
}

// DeleteConditions are what a conditional delete compares the stored registration against before
// it removes it (DeleteIf). A zero field is no condition at all, and a caller that names none
// compares nothing and calls Delete instead.
type DeleteConditions struct {
	// ClientInstanceID is the client instance the caller deregisters for: the entry is
	// removed only while it carries that id or carries none (InstanceMatches). It is the
	// deregistration of a caller that mints an instance id of its own: a Claude Code /clear
	// handoff deletes the session it is handing off from before it claims that session's
	// role, and must not delete the live entry another process wrote after it resumed the
	// same session id. Empty compares no instance.
	ClientInstanceID string
	// NotRegisteredAfter is the moment the delete belongs to, in unix milliseconds: the entry
	// is removed only while it was last written at or before it (SessionEntry.UpdatedAt). It
	// is what the Legion daemon's clean stop of a dead role's session carries — the moment
	// its probe judged the agent process gone (dispatch://INFRA-392) — so the registration
	// the relaunch of that claim writes under the same session id, which is newer than the
	// stop, stays. Zero or negative compares no moment.
	NotRegisteredAfter int64
}

// keeps is the outcome that keeps stored, or EntryDeleted for an entry every condition admits.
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
// A keep, and the run after a refused delete, read the entry from the bucket stream's leader
// (readForStop), as a decline of cistore's casState does. A copy of a replicated bucket behind the
// leader answers the entry as it stood before the leader's newest write: another client
// instance's registration that the stopping instance has since replaced under the same session
// id, which a keep judged on the copy would answer EntryKeptForAnotherInstance for while the
// leader holds the stopping instance's own entry; or an entry a heartbeat replaced, whose
// revision the bucket refuses at every attempt that reads the copy again. A keep the leader's
// record confirms is answered; a record the leader's read admits is deleted at its revision.
func (r *SessionRegistry) DeleteIf(ctx context.Context, sessionID string, conditions DeleteConditions) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, false, nil)
}

// Stopping is the live revision a clean stop is about to delete, which StopWithin hands its
// beforeDelete: Entry, that revision's entry, and Record, whether it decodes as the session's
// registration (DecodeEntry; a value that does not is deleted as DeleteIf deletes it, and names no
// credential). Stands says whether the bucket stream's leader still holds that very revision.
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
// conditional as DeleteIf is where conditions names any condition, and every read the leader's
// (readForStop's fromLeader), with beforeDelete run on the revision it is about to delete
// (Stopping). beforeDelete runs only once the conditions admit that revision, so a stop that keeps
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
// With no condition, a key whose read the bucket refuses is deleted at no revision, as Delete
// deletes it (bus.KeyValue.DeleteAtRead): a key this listener may not read holds no record a
// registration wrote, and beforeDelete is not run for it.
func (r *SessionRegistry) StopWithin(ctx context.Context, sessionID string, conditions DeleteConditions, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, true, beforeDelete)
}

// deleteIf is DeleteIf and StopWithin: fromLeader is whether the first read is the leader's, and
// beforeDelete what runs on an admitted revision before its delete, nil for none.
func (r *SessionRegistry) deleteIf(ctx context.Context, sessionID string, conditions DeleteConditions, fromLeader bool, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	// The handle and the fence are read together before the bucket calls, as Delete reads them:
	// the fence is the bucket's this handle reaches only when the read under way began in its
	// epoch (kvwatch.Copy.FenceFor). The session is marked as this registry's own delete with
	// them, as Delete marks it (beginOwnDeleteLocked).
	r.mu.Lock()
	kv, epoch := r.watcher.Handle()
	fence := r.cache.FenceFor(epoch, sessionID)
	r.beginOwnDeleteLocked(sessionID)
	r.mu.Unlock()
	defer r.endOwnDelete(sessionID)
	// fromLeader is whether the next read is the leader's alone; lost is whether a fenced delete
	// has lost its compare-and-swap already.
	lost := false
	for {
		entry, answered, err := bus.BoundedOn(ctx, kv, func() (stopRead, error) { return r.readForStop(ctx, kv, sessionID, fromLeader) })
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
		// A server-written record that does not decode as sessionID's registration is read as no
		// record here (DecodeEntry refuses it) and, where the delete runs, deleted at the fenced
		// delete's leader read (DeleteAt below). One that does decode as the registration is judged
		// like the registration it looks like, its conditions and beforeDelete's Record alike, and
		// no reader trusts it: every reader confirms a session by the leader read (StoredByWriter),
		// which reads such a record as absent. Only the end line tells the two apart (stopRead).
		stored, err := DecodeEntry(sessionID, entry.Value())
		record := err == nil
		if err != nil {
			// A value this build cannot read names no instance and no moment, so it belongs
			// to nobody and is older than every stop: it is deleted as an entry that meets
			// every condition is, and the delete is not blocked by a record no reader can act
			// on. A value that is not this session's registration (DecodeEntry: another
			// session's record copied here, a JetStream answer, a message the server wrote)
			// is the same: every reader reads it as no record, and the instance and moment it
			// names are another session's, a writer's choice or none. What json.Unmarshal
			// decoded before an error is dropped for that reason: on a type error it still
			// fills every field it could read, wherever the bad field sits, so a value
			// carrying a client instance id or a heartbeat would otherwise be compared against
			// the caller's and kept — the opposite of what this branch decides. Its revision
			// is the one the stream's leader reports (ReadStored), the sequence the value is
			// stored at: a copy the server stored carries its source's Nats-Sequence header
			// ahead of its own, and a delete fenced on the revision a direct get reports for it
			// is refused at every attempt.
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
			// DeleteAt landed the fenced delete, or deleted a record the server wrote at the
			// sequence it is stored at (bus.KeyValue.DeleteAt's leader read): the entry is gone.
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, deletedAt))
			// The delete ended the session only where it took the revision it read, and the
			// leader's read answered that revision as a writer's put DecodeEntry binds to sessionID:
			// a record the server wrote that DeleteAt deleted in its place, and a revision a direct
			// get alone read, prove no registration ended.
			if entry.writer && record && deletedAt == revision {
				eventline.NewSessionEnd(sessionID, eventline.SessionEndCleanStop).Write()
			}
			return EntryDeleted, nil
		case bus.IsCASConflict(err):
			// A write landed between the read and the delete, or the read was a copy's one write
			// behind the leader: the sequence runs once more, reading the leader, judging the
			// conditions and running beforeDelete again, and after a retry the row is reported
			// kept to that write.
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

// stopRead is the entry readForStop answers, with writer: whether the bucket stream's leader
// answered it as a writer's put (bus.LeaderEntryOf). It is false for a put the server wrote, and
// for an entry a direct get answered, which carries none of the headers that tell the two apart.
type stopRead struct {
	nats.KeyValueEntry
	writer bool
}

// readForStop is the read a conditional stop (DeleteIf) judges sessionID's entry by. Its first read
// is the entry as bus.KeyValue.ReadStored reads it, a value that is no record of sessionID read
// again from the stream's leader (recordOf), and an entry the direct get answered absent read again
// from the leader too (GetFromLeader): on a replicated bucket a copy that has not applied the
// registration made a moment ago answers that the entry is absent, and the stop would answer
// EntryDeleted over an entry the bucket still holds. A read after a keep or after a fenced delete
// the bucket refused (fromLeader) is the leader's alone: a copy behind answers the entry as it
// stood before the leader's newest write, and a direct get may reach that copy again. Only an
// entry readForStop's own GetFromLeader answered is classified (stopRead.writer): one ReadStored
// answered, by either of its reads, is left unclassified, so DeleteIf proves a registration only
// on a read of the leader's alone, which StopWithin makes at every read.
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
	return stopRead{KeyValueEntry: entry, writer: bus.LeaderEntryOf(entry).Kind == bus.LeaderPut}, nil
}

// reconcileDeleted brings the cache up to what the bucket holds for sessionID after a delete this
// registry made: the key's history has the last word, so a registration that landed since the
// delete is cached rather than dropped, and a value this build cannot read is evicted and logged.
// A history that does not answer leaves the fence revision+1 behind instead, above the revision
// the delete acted on, so the watcher's own in-flight update for an older revision cannot restore
// the entry. revision is the newest revision the caller knows of for the key, and epoch the one
// the kv handle was read in: a result through a handle of an earlier epoch reaches the copy no
// more here than anywhere else (kvwatch.Copy). It calls OnChange's functions for sessionID once it
// has released r.mu, when it changed the cache.
func (r *SessionRegistry) reconcileDeleted(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, revision uint64) {
	// A history that does not answer falls back to the fence below: the delete itself answered.
	// ReadHistory ends with ctx; bus.RequestTimeout bounds it for a caller that answers no request
	// and so passes a context that never ends.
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

// beginOwnDeleteLocked marks sessionID as the session of a delete of this registry's own, from
// before the bucket call that can send its delete. Such a delete makes its bucket calls outside
// r.mu and fixes the copy only afterwards (reconcileDeleted, or the reaper's Evict in deleteGone),
// so the watcher can deliver the delete's own marker in between, and the mark keeps that delivery
// from reading as a delete another listener made (OnDelete). The marks count, so two deletes of
// one session that overlap keep it until the later one ends. Every delete that takes one defers
// endOwnDelete.
// Callers hold r.mu for writing.
func (r *SessionRegistry) beginOwnDeleteLocked(sessionID string) {
	if r.ownDeletes == nil {
		r.ownDeletes = map[string]int{}
	}
	r.ownDeletes[sessionID]++
}

// endOwnDelete ends one mark beginOwnDeleteLocked made, once its delete has fixed the copy or
// returned any other way.
func (r *SessionRegistry) endOwnDelete(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ownDeletes[sessionID]--
	if r.ownDeletes[sessionID] == 0 {
		delete(r.ownDeletes, sessionID)
	}
}
