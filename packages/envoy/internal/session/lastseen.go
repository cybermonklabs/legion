package session

import (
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
// where every registration write (PutWithin, PutSettingTold, PutAt, PutClearingGap and
// PutClearingGapKeepingMachine) and every renewal (RenewWithin) also records the session's
// last-seen time under `seen.<session token>` (bus.LastSeenKey), the one record every listener pod
// answers LastSeen for a lapsed session from, a pod that started after the session lapsed included.
// A registry is opened without it and answers LastSeen from its own process until then
// (lastSeenLocked), which a restart forgets: the listener opens the bucket on its own, after the
// registry, and calls this once an open succeeds, at its start or at a later try for a pod that
// found no bucket or whose grant, cluster or account refused it at first (cmd/listener's
// startLastSeenBucket). From then on LastSeen answers a lapsed session from the bucket's record
// alone, as every other pod of the fleet does: the registrations this process kept before answer
// nothing more.
//
// The handle is on one NATS connection. The listener calls this again with a handle on each
// connection its bus client dials to replace a closed one, and with the zero bus.KeyValue when a
// try on that replacement fails: a registry given the zero value has no bucket and answers from
// its own process again, as before its first call, until a later call gives it one.
func (r *SessionRegistry) SetLastSeenBucket(kv bus.KeyValue) {
	r.mu.Lock()
	r.seen = kv
	r.mu.Unlock()
}

// LastSeen is sessionID's last registration write, in Unix milliseconds, or 0 when there is none to
// report, so callers can report why an otherwise durable reference stopped resolving: the UpdatedAt
// of LastSeenEntry.
func (r *SessionRegistry) LastSeen(ctx context.Context, sessionID string) int64 {
	return r.LastSeenEntry(ctx, sessionID).UpdatedAt
}

// LastSeenEntry is the registration whose write LastSeen reports, whose scope says which callers
// may see that time (cmd/listener's lastSeenOf), or the zero SessionEntry when there is none to
// report.
//
// With the last-seen bucket (SetLastSeenBucket) it is the registration this process's cache holds,
// until that registration expires (one that Lookup reads gone included). Otherwise, once the
// session lapsed (its registration expired or was deleted, or this pod's cache does not hold it),
// it is an entry that holds the session's `seen.` record alone, as its UpdatedAt: the server's
// timestamp of its last registration write (recordSeen), until LastSeenWindow after that write. The
// record holds no projects, so that entry has no recorded scope (SessionEntry.ScopeRecorded), and
// the private-project rule shows its time only to a caller from whom it hides no project. Every pod
// reads that record alike, a pod started after the session lapsed included, and a record the bucket
// has not got (it was never written, a bucket MaxAge shorter than the window removed it, or it
// could not be read) is no answer on any of them; neither is anything of a registry with no TTL.
// The bucket must keep a record for this registry's LastSeenWindow and the interest reaper's
// allowance past its last write (cmd/listener's lastSeenAge), so the window, not the bucket, ends
// the answer, and every pod ends it at the same moment. The listener does not set the bucket's age,
// and logs a WARN when it finds a shorter one. The window is measured on this process's clock
// against the server's timestamp; a skew of seconds against a TTL of minutes moves its end by that
// skew. Its read of the bucket waits no longer than ctx (bus.BoundedOn), so a caller answering a
// request keeps its own budget: a bucket that does not answer costs that budget once, and every
// further row of the same request finds ctx ended, reads nothing and answers no time at once. The
// read that ctx's end stopped is a WARN and no time, as an unreadable record is; the rows after it
// log none.
//
// Without the bucket it is the zero entry until the registration this process's cache holds
// expires. Once the session lapsed it is the registration this process last held, for the
// registry's retention (WithLastSeenRetention, LastSeenMemory by default, and never less than one
// TTL) after the session left; while the registry's watch does not follow the session bucket
// (kvwatch.Watcher.Following), it is the expired registration its cache still holds, with no such
// limit. A registry with no TTL answers none.
//
// It takes only the shared lock and changes nothing.
func (r *SessionRegistry) LastSeenEntry(ctx context.Context, sessionID string) SessionEntry {
	now := r.now()
	r.mu.RLock()
	seen := r.seen
	if !seen.Opened() {
		defer r.mu.RUnlock()
		return r.lastSeenLocked(sessionID, now)
	}
	cs, cached := r.cache.Get(sessionID)
	ttl, retention := r.ttl, r.retention()
	r.mu.RUnlock()
	if cached && !cs.expired(now) {
		return cs.entry
	}
	if ttl <= 0 || ctx.Err() != nil {
		return SessionEntry{}
	}
	at, err := readSeen(ctx, seen, sessionID)
	if err != nil {
		r.logger().Warn("session last-seen unavailable: its record in the last-seen bucket could not be read",
			slog.String("session_id", sessionID), slog.String("key", bus.LastSeenKey(sessionID)), slog.String("error", err.Error()))
	}
	if at <= 0 || !now.Before(seenUntil(at, ttl, retention)) {
		return SessionEntry{}
	}
	return SessionEntry{UpdatedAt: at}
}

func seenUntil(at int64, ttl, retention time.Duration) time.Time {
	return time.UnixMilli(at).Add(ttl + retention)
}

const lastSeenRecordBudget = 2 * time.Second

type seenRecord struct {
	At int64 `json:"at"`
}

func (r *SessionRegistry) recordSeen(ctx context.Context, kv bus.KeyValue, sessionID string, written uint64) {
	r.mu.RLock()
	seen, budget := r.seen, r.seenBound.aroundBudget(lastSeenRecordBudget)
	r.mu.RUnlock()
	if !seen.Opened() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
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
