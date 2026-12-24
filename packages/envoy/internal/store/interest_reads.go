package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/routing"
)

// ErrMalformedInterest is an interest record the bucket holds and this build cannot decode. The bus
// answered it, so it is not a read that failed, and reading it again returns the same record; the
// error wrapping it carries the decode failure.
var ErrMalformedInterest = errors.New("malformed interest record")

// ErrInterestUnbound is an interest record that is no session's row of the key it is stored
// under: one naming another session (Interest.SessionID), no machine without the stopped mark,
// a machine with the stopped mark, or no update time. The server itself can store an unbound
// record when a request names the key's subject as its reply subject: a copy of another
// session's row, or a JetStream answer naming none. No reader takes its topics: the
// cache keeps no such row (decodeStoredLocked), and a bucket read answers it as ErrMalformedInterest
// wrapping this error, so every writer replaces it with the session's own row, under the
// session's own key, as it replaces a record it cannot decode.
var ErrInterestUnbound = errors.New("the interest record is no row of its key")

// ErrInterestRefusedUnread is a bucket read whose direct get answered a value that is no row of
// its key this build can take (rowOf), and whose read of the key again from the stream's leader
// (bus.KeyValue.ReadStored) did not answer; the error wrapping it carries that read's failure, so a
// lost connection still reads as one. It is never ErrMalformedInterest: the leader may hold a row
// this build decodes, and a removal of every topic deletes a record it reads as malformed
// (removeInterestTopics). A caller that holds a read of the row missing as its own case, as the
// listener's relay restart does, can read this as one.
var ErrInterestRefusedUnread = errors.New("the direct get answered a value that is no row of the key, and its read again from the leader did not answer")

func boundInterest(key string, value []byte) (Interest, error) {
	item, err := decodeInterestValue(value)
	if err != nil {
		return Interest{}, err
	}
	switch {
	case item.SessionID != key:
		return Interest{}, fmt.Errorf("%w: stored under %s, it names session %q", ErrInterestUnbound, key, item.SessionID)
	case item.MachineID == "" && !item.Stopped:
		return Interest{}, fmt.Errorf("%w: stored under %s, it names no machine", ErrInterestUnbound, key)
	case item.Stopped && item.MachineID != "":
		return Interest{}, fmt.Errorf("%w: stored under %s, it is marked stopped but names machine %q", ErrInterestUnbound, key, item.MachineID)
	case item.UpdatedAt <= 0:
		return Interest{}, fmt.Errorf("%w: stored under %s, it names no update time", ErrInterestUnbound, key)
	}
	return item, nil
}

// Get returns the Interest for a session. Cache first, direct KV read on miss.
// The KV fallback also repopulates the cache, bridging the warm-up window after
// Open() before watch() has fully populated the cache. A cache hit answers in the
// caller's goroutine; only the bucket read on a miss waits on ctx (bus.BoundedOn), and it
// ends at once with bus.ErrRequestLostWithConnection when its connection is lost before the answer
// comes, rather than waiting out ctx for an answer nothing will send. The cache holds
// only records it decoded (interestCache.Apply evicts the rest), so only the bucket read can meet
// a record this build cannot decode: that is ErrMalformedInterest, logged at WARN with the session
// it belongs to. A record stored in chunks reads whole or not at all (decodeEntry). A read of a
// bucket since recreated, or one the revision fence drops, is answered but not cached: the new
// bucket's read delivers what it holds.
func (r *Registry) Get(ctx context.Context, sessionID string) (Interest, error) {
	item, _, err := r.getWithRevision(ctx, sessionID, readCache)
	return item, err
}

// RefreshAt is Get read from the bucket and never from the cache, with the bucket revision the
// row it answers was read at, for a caller whose answer must hold a write its own cache need not
// hold yet: the listener's repair of a session's consumer, which filters it on the row of a
// registration made on another listener (cmd/listener's registeredTarget, which reads that
// session's record beside this row through session.SessionRegistry.Refresh). The row read is
// cached as Get's own bucket read is, and a row this build cannot decode is ErrMalformedInterest
// here too. The read of the session's key is a direct get: bus.KeyValue.Get states that limit and
// why this build leaves it standing, and registeredTarget what it costs the repair reading this.
// The chunks of a record stored in chunks are read from the stream's leader (decodeEntry).
//
// The revision is what a write of the filter built from this row is fenced on (cmd/listener's
// fenceFilterWrite): a row the bucket answers at a higher revision afterwards moved under that
// write, so the filter it carries may be an older row's, over a newer registration's. A session
// the bucket holds no row for answers revision 0 with nats.ErrKeyNotFound, a session whose row a
// delete or purge marker ended included, since that fence reads a row gone as a row that never
// was; a row this build cannot decode answers the revision a write of it is fenced on with
// ErrMalformedInterest.
func (r *Registry) RefreshAt(ctx context.Context, sessionID string) (Interest, uint64, error) {
	return r.getWithRevision(ctx, sessionID, readBucket)
}

// RefreshAtLeader is RefreshAt read from the bucket stream's leader (bus.KeyValue.ReadFromLeader)
// rather than whichever copy a direct get reaches: for a caller that acts on a missing row, which a
// copy one write behind the leader can answer for a row the leader holds (cmd/listener's
// holdForMissingRow). A session the stream holds no row for answers nats.ErrKeyNotFound, a delete
// or purge marker included, and a row this build cannot decode answers ErrMalformedInterest, each
// with the revision RefreshAt would fence a write of it on.
func (r *Registry) RefreshAtLeader(ctx context.Context, sessionID string) (Interest, uint64, error) {
	interest, revision, err := r.getWithRevision(ctx, sessionID, readLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return interest, 0, err
	}
	return interest, revision, err
}

// FromLeader is Get read from the bucket stream's leader, never from the cache or a direct get,
// with the revision the row is stored at: the row as the last write that landed left it, for a
// caller that decides what to remove from it and must not decide on a copy behind that write
// (cmd/listener's dropRefusedStored). A record the server wrote, and a record this build cannot
// decode, are ErrMalformedInterest; a session whose key holds no row, a delete or purge marker
// included, is nats.ErrKeyNotFound. The row read is cached as Get's own bucket read is.
func (r *Registry) FromLeader(ctx context.Context, sessionID string) (Interest, uint64, error) {
	return r.getWithRevision(ctx, sessionID, readLeader)
}

// ReadInterestFromLeader reads the current writer's row for an authorization decision.
func (r *Registry) ReadInterestFromLeader(ctx context.Context, sessionID string) (Interest, error) {
	item, _, err := r.getWithRevision(ctx, sessionID, readLeader)
	return item, err
}

type interestRead uint8

const (
	readCache interestRead = iota
	readBucket
	readLeader
)

func (r *Registry) getWithRevision(ctx context.Context, sessionID string, read interestRead) (Interest, uint64, error) {
	stored, revision, err := r.readRow(ctx, sessionID, read)
	return stored.Interest, revision, err
}

func (r *Registry) readRow(ctx context.Context, sessionID string, read interestRead) (storedRow, uint64, error) {
	return r.readInterest(ctx, sessionID, read, false)
}

func (r *Registry) getLatest(ctx context.Context, sessionID string, read interestRead) (storedRow, uint64, error) {
	return r.readInterest(ctx, sessionID, read, true)
}

func (r *Registry) readInterest(ctx context.Context, sessionID string, read interestRead, latest bool) (storedRow, uint64, error) {
	if kvchunk.IsChunkKey(sessionID) {
		return storedRow{}, 0, nats.ErrKeyNotFound
	}
	if read == readCache {
		r.mu.RLock()
		item, ok := r.cache.Get(sessionID)
		_, cached := r.watcher.Handle()
		revision := r.cache.FenceFor(cached, sessionID)
		r.mu.RUnlock()
		if ok {
			return item, revision, nil
		}
	}
	kv, epoch := r.watcher.Handle()
	var value []byte
	var revision uint64
	if read == readLeader {
		leader, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LeaderEntry, error) { return kv.ReadFromLeader(ctx, sessionID) })
		switch {
		case !answered:
			return storedRow{}, 0, fmt.Errorf("read %s's interest record from the stream's leader: %w", sessionID, err)
		case err != nil:
			return storedRow{}, 0, err
		case leader.Kind == bus.LeaderAbsent:
			return storedRow{}, 0, nats.ErrKeyNotFound
		case leader.Kind == bus.LeaderMarker:
			return storedRow{}, leader.Revision, nats.ErrKeyNotFound
		case leader.Kind == bus.LeaderServerWritten:
			return storedRow{}, leader.Revision, r.malformedRecordAs("registry read an interest record the server wrote", sessionID, leader.Revision,
				fmt.Errorf("%w: stored under %s, it is a message the server wrote", ErrInterestUnbound, sessionID))
		}
		value, revision = leader.Value, leader.Revision
	} else {
		var refused atomic.Bool
		stored, answered, err := bus.BoundedOn(ctx, kv, func() (bus.LatestEntry, error) {
			if latest {
				return latestStored(ctx, kv, sessionID)
			}
			row := rowOf(sessionID)
			entry, err := kv.ReadStored(ctx, sessionID, func(value []byte) bool {
				taken := row(value)
				refused.Store(!taken)
				return taken
			})
			return bus.LatestEntry{Entry: entry}, err
		})
		if (!answered || err != nil) && refused.Load() && !errors.Is(err, nats.ErrKeyNotFound) {
			err = fmt.Errorf("%w: %w", ErrInterestRefusedUnread, err)
		}
		if !answered {
			return storedRow{}, 0, fmt.Errorf("read %s's interest record: %w", sessionID, err)
		}
		if err != nil {
			return storedRow{}, stored.Revision, err
		}
		value, revision = stored.Entry.Value(), stored.Entry.Revision()
	}
	fresh, revision, err := r.decodeEntry(ctx, kv, sessionID, value, revision)
	if err != nil {
		if !errors.Is(err, ErrMalformedInterest) {
			return storedRow{}, 0, err
		}
		return fresh, revision, err
	}
	r.mu.Lock()
	r.cache.Put(r.watcher, epoch, sessionID, fresh, revision)
	r.mu.Unlock()
	return fresh, revision, nil
}

func latestStored(ctx context.Context, kv bus.KeyValue, sessionID string) (bus.LatestEntry, error) {
	read, err := kv.GetLatest(sessionID)
	if err != nil {
		return read, err
	}
	if _, unbound := boundInterest(sessionID, read.Entry.Value()); unbound == nil {
		return read, nil
	}
	entry, err := kv.GetFromLeader(ctx, sessionID)
	if err != nil {
		return bus.LatestEntry{}, err
	}
	return bus.LatestEntry{Entry: entry, Revision: entry.Revision()}, nil
}

// Cached returns sessionID's interest from the cache alone, with no bucket read on a miss, for a
// caller that must make no per-key read, such as one joining a whole list with its interests.
func (r *Registry) Cached(sessionID string) (Interest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, ok := r.cache.Get(sessionID)
	return item.Interest, ok
}

// CachedWithRevision is Cached with the revision the copy's fence holds for the row through the
// handle the registry writes with now (kvwatch.Copy.FenceFor): the revision a write of the row
// would be fenced on, and 0 where the fence belongs to another epoch, which names no row the
// bucket holds. It reads the cache alone, makes no bucket read and changes nothing, for a caller
// that must judge the row it holds against a revision it kept with no read of its own.
func (r *Registry) CachedWithRevision(sessionID string) (Interest, uint64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, ok := r.cache.Get(sessionID)
	if !ok {
		return Interest{}, 0, false
	}
	_, epoch := r.watcher.Handle()
	return item.Interest, r.cache.FenceFor(epoch, sessionID), true
}

// Match returns the cached interests registered on machineID whose topics match topic, looked up
// in the subject index: a listener delivers live only to the sessions of its own machine.
func (r *Registry) Match(machineID string, topic string) []Interest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.matchLocked(func(visit func(string)) { r.index.match(machineID, topic, visit) })
}

// MatchAllMachines returns the cached interests whose topics match topic on every machine, with
// stopped rows included. It returns each session once however many of its topics match: the
// sessions a publish to topic is for, wherever they registered, which a publish's recipient
// count reads (cmd/listener). Delivery reads Match, a machine's own sessions; nothing delivers
// by this walk.
func (r *Registry) MatchAllMachines(topic string) []Interest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.matchLocked(func(visit func(string)) { r.index.matchAllMachines(topic, visit) })
}

// MatchStopped returns the cached stopped rows (Interest.Stopped) whose topics match topic.
// A stopped row names no listener, so the subject index files it under the empty machine id,
// which no listener has (ENVOY_MACHINE_ID is required). The walk reads that tree alone and
// leaves out a row there that is not stopped.
func (r *Registry) MatchStopped(topic string) []Interest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.DeleteFunc(r.matchLocked(func(visit func(string)) { r.index.match("", topic, visit) }),
		func(item Interest) bool { return !item.Stopped })
}

// AnyStopped reports whether a cached stopped row follows topic and satisfies match.
// It collects no rows, and calls match under the registry's read lock, possibly more than
// once for a session with multiple matching patterns.
func (r *Registry) AnyStopped(topic string, match func(sessionID string) bool) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.index == nil {
		return false
	}
	found := false
	r.index.match("", topic, func(key string) {
		if !found {
			if row, ok := r.cache.Get(key); ok && row.Stopped {
				found = match(row.SessionID)
			}
		}
	})
	return found
}

func (r *Registry) matchLocked(walk func(visit func(key string))) []Interest {
	out := []Interest{}
	if r.index == nil {
		return out
	}
	walk(oncePerKey(func(key string) {
		if item, ok := r.cache.Get(key); ok {
			out = append(out, item.Interest)
		}
	}))
	return out
}

func (r *Registry) CaughtUpInterest(ctx context.Context, subjects ...string) (bool, error) {
	progress, err := r.watcher.WaitCaughtUp(ctx, time.Second)
	if err != nil {
		return false, err
	}
	if !progress.CaughtUp {
		return false, fmt.Errorf("interest view at revision %d has not caught up through revision %d", progress.Applied, progress.LastSeq)
	}
	if err := r.Servable(); err != nil {
		return false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, subject := range subjects {
		if subject == "" {
			continue
		}
		matched := false
		r.index.matchAllMachines(subject, func(string) { matched = true })
		if matched {
			return true, nil
		}
	}
	return false, nil
}

// List returns all cached interests sorted by SessionID for deterministic output, or
// kvwatch.ErrRefilling while the copy cannot be served (Servable): before its first complete read
// of the bucket, and once it has not followed the bucket for longer than the stale bound.
func (r *Registry) List() ([]Interest, error) {
	return r.ListMatching("")
}

// ListMatching returns cached interests whose topics match any form of subject on any machine,
// including stopped rows. An empty subject lists every row. Like List, it returns each session
// once, in SessionID order, or refuses while the copy cannot be served.
func (r *Registry) ListMatching(subject string) ([]Interest, error) {
	if err := r.Servable(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	var out []Interest
	if subject == "" {
		out = make([]Interest, 0, r.cache.Len())
		for _, item := range r.cache.All() {
			out = append(out, item.Interest)
		}
	} else {
		out = r.matchLocked(func(visit func(string)) {
			for _, form := range contracts.TopicForms(subject) {
				r.index.matchAllMachines(form, visit)
			}
		})
	}
	r.mu.RUnlock()
	slices.SortFunc(out, func(a, b Interest) int {
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return out, nil
}

// MatchingTopics returns the topics that match the subject as given, in their stored spelling
// and order. It leaves the input untouched and returns an empty slice when none match.
// This is the rule of live delivery: subjectIndex indexes each topic under each of its forms,
// and Registry.Match looks up only the published subject. Dispatch's matchingTopics in
// internal/dispatch/api/subscribers.go applies the same rule, so narrowing and then matching
// again in deployed Dispatch leaves the matching topics unchanged.
func MatchingTopics(topics []string, subject string) []string {
	matched := []string{}
	if len(topics) == 0 {
		return matched
	}
	tokens := strings.Split(subject, ".")
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.MatchTokens(form, tokens) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}

// CountInterests counts the cached rows whose stopped mark matches stopped. It answers
// kvwatch.ErrRefilling under the same conditions as List, without sorting or copying the rows.
func (r *Registry) CountInterests(stopped bool) (int, error) {
	if err := r.Servable(); err != nil {
		return 0, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	count := 0
	for _, row := range r.cache.All() {
		if row.Stopped == stopped {
			count++
		}
	}
	return count, nil
}
