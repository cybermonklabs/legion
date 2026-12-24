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

type DeleteOutcome uint8

const (
	EntryUnanswered DeleteOutcome = iota
	EntryDeleted
	EntryKeptForAnotherInstance
	EntryKeptForALaterRegistration
	EntryKeptAfterLostRace
	EntryKeptNotBound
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
	case EntryKeptNotBound:
		return "kept for another credential"
	default:
		return "unanswered"
	}
}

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
