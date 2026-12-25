package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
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

const reachStopHeader = "Envoy-Reach-Stop"

func (r *SessionRegistry) StopWithin(ctx context.Context, sessionID string, conditions DeleteConditions, beforeDelete func(ctx context.Context, stopping Stopping) error) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, true, beforeDelete, nil)
}

// StopWithReachWitness records evidence of a bound registration's confirmed delete.
func (r *SessionRegistry) StopWithReachWitness(ctx context.Context, sessionID string, conditions DeleteConditions, beforeDelete func(context.Context, Stopping) error, witness func(context.Context, string, ReachStopWitness) error) (DeleteOutcome, error) {
	return r.deleteIf(ctx, sessionID, conditions, true, beforeDelete, witness)
}

func (r *SessionRegistry) deleteIf(ctx context.Context, sessionID string, conditions DeleteConditions, fromLeader bool, beforeDelete func(context.Context, Stopping) error, witness func(context.Context, string, ReachStopWitness) error) (DeleteOutcome, error) {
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
		generation, stopTag := stored.ReachGeneration(), ""
		if witness != nil && generation != "" {
			stopTag = id.New()
		}
		deletedAt, answered, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
			if stopTag != "" {
				header := make(nats.Header)
				header.Set(reachStopHeader, stopTag)
				return revision, kv.DeleteWithHeader(ctx, sessionID, revision, header)
			}
			return kv.DeleteAt(ctx, sessionID, revision)
		})
		if !answered {
			return EntryUnanswered, fmt.Errorf("delete session %s from the bucket at revision %d: %w", sessionID, revision, err)
		}
		switch {
		case err == nil:
			r.reconcileDeleted(ctx, kv, epoch, sessionID, max(fence, deletedAt))
			if stopTag != "" {
				marker, err := kv.ReadFromLeader(ctx, sessionID)
				if err == nil && (marker.Kind != bus.LeaderMarker || marker.Header.Get(reachStopHeader) != stopTag) {
					err = ErrStopRevisionMoved
				}
				if err == nil {
					err = witness(ctx, generation, ReachStopWitness{Revision: marker.Revision, Tag: stopTag})
				}
				if err != nil && !errors.Is(err, ErrStopRevisionMoved) {
					r.logger().Warn("the stopped registration's reach witness was not recorded",
						slog.String("session_id", sessionID), slog.String("error", err.Error()))
				}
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
