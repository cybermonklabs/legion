package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// SetLastSeenBucket gives the registry the last-seen bucket (bus.LastSeenBucket) from here on,
// where every registration write also records the session's last-seen time under
// `seen.<session token>` (bus.LastSeenKey), the one record every listener pod answers LastSeen
// for a lapsed session from, a pod that started after the session lapsed included. A registry is
// opened without it and keeps last-seen times in process until then (SessionRegistry.seenLocal),
// which a restart forgets: the listener opens the bucket on its own, after the registry, and calls
// this once an open succeeds, at its start or at a later try for a pod that found no bucket or
// whose grant, cluster or account refused it at first (cmd/listener's startLastSeenBucket). From
// then on every registration write records the session's last-seen time in the bucket, and
// LastSeen answers a lapsed session from the bucket's record alone, as every other pod of the
// fleet does: the times this process kept before (seenLocal), those its watcher delivered before
// the call included, answer nothing more, and each goes at its own deadline.
//
// The handle is on one NATS connection. The listener calls this again with a handle on each
// connection its bus client dials to replace a closed one, and with the zero bus.KeyValue when a
// try on that replacement fails: a registry given the zero value has no bucket and keeps
// last-seen times in process again, as before its first call, until a later call gives it one.
func (r *SessionRegistry) SetLastSeenBucket(kv bus.KeyValue) {
	r.mu.Lock()
	r.seen = kv
	r.mu.Unlock()
}

// LastSeen is sessionID's last registration write, in Unix milliseconds, or 0 when there is none to
// report. While the session is live it is the live registration's UpdatedAt. Once the session lapsed
// (its registration expired or was deleted) it is the time its last registration write recorded
// (recordSeen), for the registry's retention (WithLastSeenRetention, LastSeenMemory by default,
// and never less than one TTL) after that registration's expiry, so callers can report why an
// otherwise durable reference stopped resolving.
//
// With the last-seen bucket (SetLastSeenBucket) that time is the session's `seen.` record alone,
// the server's timestamp of the write, which every pod reads alike, a pod started after the
// session lapsed included: every pod of the fleet answers one time for one session through the
// whole window, and a record the bucket has not got (it was never written, a bucket MaxAge shorter
// than the window removed it, or it could not be read) is no answer on any of them. The bucket
// must keep a record for this registry's LastSeenWindow and the interest reaper's allowance past
// its last write (cmd/listener's lastSeenAge), so the window, not the bucket, ends the answer, and
// every pod ends it at the same moment. The listener does not set the bucket's age, and logs a
// WARN when it finds a shorter one. Without the bucket the time is this process's own record
// (seenLocal), the UpdatedAt of every registration this process wrote or its watcher saw, which a
// restart forgets. The window is measured on this process's clock against the server's
// timestamp; a skew of seconds against a TTL of minutes moves its end by that skew.
//
// Its read of the bucket waits no longer than ctx (bus.BoundedOn), so a caller answering a request
// keeps its own budget: a bucket that does not answer costs that budget once, and every further
// row of the same request finds ctx ended, reads nothing and answers no time at once. The read that
// ctx's end stopped is a WARN and no time, as an unreadable record is; the rows after it log none.
//
// It takes only the shared lock and changes nothing: an expired entry the expiry timer has not
// removed yet answers the lapsed session's record, which is what its removal leaves in place, so
// the answer is the same before and after the removal.
func (r *SessionRegistry) LastSeen(ctx context.Context, sessionID string) int64 {
	now := r.now()
	r.mu.RLock()
	cs, cached := r.cache.Get(sessionID)
	at := r.seenLocal[sessionID]
	ttl, retention, seen := r.ttl, r.retention(), r.seen
	r.mu.RUnlock()
	if cached && !cs.expired(now) {
		return cs.entry.UpdatedAt
	}
	if ttl <= 0 {
		return 0
	}
	if seen.Opened() {
		if ctx.Err() != nil {
			return 0
		}
		stored, err := readSeen(ctx, seen, sessionID)
		if err != nil {
			r.logger().Warn("session last-seen unavailable: its record in the last-seen bucket could not be read",
				slog.String("session_id", sessionID), slog.String("key", bus.LastSeenKey(sessionID)), slog.String("error", err.Error()))
		}
		at = stored
	}
	if at <= 0 || !now.Before(seenUntil(at, ttl, retention)) {
		return 0
	}
	return at
}

func seenUntil(at int64, ttl, retention time.Duration) time.Time {
	return time.UnixMilli(at).Add(ttl + retention)
}

func (r *SessionRegistry) lastSeenUntilLocked(sessionID string, left time.Time) time.Time {
	until := left.Add(r.retention())
	if at, ok := r.seenLocal[sessionID]; ok {
		if end := seenUntil(at, r.ttl, r.retention()); end.After(until) {
			return end
		}
	}
	return until
}

const lastSeenRecordBudget = 2 * time.Second

type seenRecord struct {
	At int64 `json:"at"`
}

// recordSeen records the registration write at revision written as sessionID's last-seen time in
// the last-seen bucket, when the registry has it: it reads the write back from the session bucket
// for the server's timestamp, the clock the registration's expiry runs on, and writes it under
// bus.LastSeenKey only over an earlier time, at the revision of the record it read by key; when
// the bucket refuses that revision (another write took it, or a copy behind answered the read) it
// reads again, up to entryWriteLosses times, so a registration that stalled while a newer one
// recorded never moves the time back. Each bucket call waits no longer than ctx (bus.BoundedOn),
// and all of them together no longer than lastSeenRecordBudget within it, so a bucket that does not
// answer leaves the caller the rest of ctx for the reads it makes after the registration.
// A failure logs a WARN and leaves the registration, which is written, as it is; a write that
// ctx's end or its connection's loss abandoned may still land, at the revision it read alone. The
// read back is by key, a direct get on the key's own subject, which the listener's grant allows; a
// get by revision is a direct get on the stream's bare subject, which it does not. With
// ENVOY_NATS_REPLICAS above 1 a copy up to one write behind the stream's leader may answer that
// direct get (bus.KeyValue.Get), with the revision before this write or, for a first registration,
// no record. So a read that finds an older revision or no record reads the key again from the
// leader (bus.KeyValue.NewestFromLeader, a stream message get, which the listener's grant allows on
// the session bucket as on every bucket natsgrant.KVWrite grants), which holds every write the
// bucket took; a leader's answer that holds neither this write nor a newer one, like a failed read,
// is the WARN. A read back that finds a newer revision, a deregistration's delete marker among
// them, records nothing: a newer registration records its own time, and a rewrite of the stored
// entry (rewriteStoredEntry: a gap mark, its clear, or a renewal) records none.
func (r *SessionRegistry) recordSeen(ctx context.Context, kv bus.KeyValue, sessionID string, written uint64) {
	r.mu.RLock()
	seen, budget := r.seen, r.seenBudget
	r.mu.RUnlock()
	if !seen.Opened() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(budget, lastSeenRecordBudget))
	defer cancel()
	stored, _, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(sessionID) })
	if errors.Is(err, nats.ErrKeyNotFound) || err == nil && stored.Revision() < written {
		stored, _, err = bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.NewestFromLeader(ctx, sessionID) })
	}
	if err == nil && stored.Revision() > written {
		return
	}
	if err == nil && stored.Revision() < written {
		err = fmt.Errorf("the session bucket stream's leader holds revision %d of the key", stored.Revision())
	}
	if err != nil {
		r.logger().Warn("session last-seen not recorded: the registration write could not be read back",
			slog.String("session_id", sessionID), slog.Uint64("revision", written), slog.String("error", err.Error()))
		return
	}
	if err = putSeenIfNewer(ctx, seen, bus.LastSeenKey(sessionID), stored.Created().UnixMilli()); err != nil {
		r.logger().Warn("session last-seen not recorded in the last-seen bucket",
			slog.String("session_id", sessionID), slog.String("key", bus.LastSeenKey(sessionID)), slog.String("error", err.Error()))
	}
}

func putSeenIfNewer(ctx context.Context, seen bus.KeyValue, key string, at int64) error {
	value, err := json.Marshal(seenRecord{At: at})
	if err != nil {
		return err
	}
	for range entryWriteLosses {
		held, _, err := bus.BoundedOn(ctx, seen, func() (nats.KeyValueEntry, error) { return seen.Get(key) })
		var record seenRecord
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			_, _, err = bus.BoundedOn(ctx, seen, func() (uint64, error) { return seen.CreateWithin(ctx, key, value) })
		case err != nil:
			return err
		case json.Unmarshal(held.Value(), &record) == nil && record.At >= at:
			return nil
		default:
			_, _, err = bus.BoundedOn(ctx, seen, func() (uint64, error) { return seen.UpdateWithin(ctx, key, value, held.Revision()) })
		}
		if !bus.IsCASConflict(err) {
			return err
		}
	}
	return fmt.Errorf("the record changed under each of %d writes at the revision read", entryWriteLosses)
}

func readSeen(ctx context.Context, seen bus.KeyValue, sessionID string) (int64, error) {
	key := bus.LastSeenKey(sessionID)
	entry, answered, err := bus.BoundedOn(ctx, seen, func() (nats.KeyValueEntry, error) { return seen.Get(key) })
	if !answered {
		return 0, fmt.Errorf("read %s from the last-seen bucket: %w", key, err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var record seenRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		return 0, fmt.Errorf("decode %s: %w", entry.Key(), err)
	}
	return record.At, nil
}
