package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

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

// boundInterest decodes value, the record stored under key, as key's interest row, keeping the
// keys this build does not name (decodeInterestValue): a value that does not decode is the decode
// error. A row naming another session, no machine without the stopped mark, a machine with the
// stopped mark, or no update time is ErrInterestUnbound.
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

// interestRead is where readRow and getLatest read a session's row from.
type interestRead uint8

const (
	// readCache answers from the cache, and reads the bucket as readBucket does on a miss.
	readCache interestRead = iota
	// readBucket reads the bucket by a direct get, whatever the cache holds.
	readBucket
	// readLeader reads the key's newest message from the stream's leader, markers and the headers
	// the stream stored with it included (bus.KeyValue.NewestFromLeader): the read a write makes
	// again after the bucket refused it at the revision a direct get reported (mergeStoredRow,
	// PlanInterestAfterConflict, removeInterestTopics).
	readLeader
)

// getWithRevision is readRow with the row alone, for a caller that writes nothing over it.
func (r *Registry) getWithRevision(ctx context.Context, sessionID string, read interestRead) (Interest, uint64, error) {
	stored, revision, err := r.readRow(ctx, sessionID, read)
	return stored.Interest, revision, err
}

// readRow is Get with the bucket revision the record it answers was read at, the revision a write
// of the record is fenced on (putInterestAt), and the layout it is stored in, which a write over
// it or a delete of it reads to remove the chunks it leaves unnamed: the revision the copy's fence
// holds on a cache hit, and the record's own on a bucket read. A record this build cannot decode,
// a record naming another session among them (ErrInterestUnbound), carries its revision too, since
// the write that replaces it is conditional on it; which reads carry a layout is decodeEntry's to
// say. A session the bucket holds no record for answers nats.ErrKeyNotFound at revision 0 from a
// direct get, a session whose record a delete or purge marker ended included: this is the read of
// a caller that writes only over a record it found, or writes nothing, and a caller that plans a
// write over a record it found missing reads getLatest. A cache hit whose fence belongs to another
// epoch answers 0 as well (kvwatch.Copy.FenceFor): the write that names it is refused over any
// record the bucket holds (ErrInterestPlanConflict), and the plan made again over the bucket's own
// row carries the revision that write needs. No record is stored under a chunk's key
// (kvchunk.Prefix), so a session id under it is answered nats.ErrKeyNotFound with no read.
//
// read says where the row is read from (interestRead). readBucket reads the bucket even when the
// cache holds the record, for a caller whose cache may be behind a write its answer must hold: one
// reading the topics a registration on another listener has just stored (RefreshAt). The planned
// write's own read of the row it is fenced on (UpsertPlanned) reads the bucket so too, through
// getLatest.
//
// A record the direct get answers that is no row of the session's is read again from the stream's
// leader (bus.KeyValue.GetFromLeader), and that read is what this answers, its revision included.
// The direct get reports the first Nats-Sequence header of the message it answers, and a record
// the server stored as its answer to a direct get of another key carries that key's header ahead
// of its own: the read reports the source record's revision, not the one the copy is stored at.
// A write replacing the copy at the revision the direct get reported is refused with wrong last
// sequence on every attempt, and the session's every registration answers 503 for as long as the
// copy stands; the leader's stream message get reports the sequence the message is stored at.
// Only such a record costs the second read, so a session's own row is read once, as before. A
// manifest is such a row when the view it carries for an earlier build names the session
// (ChunkedRecordView), as every manifest this build writes does.
//
// A record that does read as the session's row can still be one the server wrote: a RePublish of
// another stream naming the key's subject stores whatever body that stream was given, with that
// stream's Nats-Sequence header, so a direct get reports it at that stream's sequence and a write
// fenced there is refused at every attempt. readLeader, the read a write makes after such a
// refusal, reads it from the leader with the headers it is stored with, and answers a record the
// server wrote (bus.LeaderServerWritten) as no row of the session's (ErrInterestUnbound, wrapped in
// ErrMalformedInterest) at the sequence it is stored at, with no layout, which the write then
// replaces with the session's own row; and a delete or purge marker as no row (nats.ErrKeyNotFound)
// at its own sequence, which the write replaces the same way. A writer's put the leader answers is
// decoded as a bucket read's entry is (decodeEntry), its chunks joined.
func (r *Registry) readRow(ctx context.Context, sessionID string, read interestRead) (storedRow, uint64, error) {
	return r.readInterest(ctx, sessionID, read, false)
}

// getLatest is readRow for a caller that plans a write over what it read, a record it found
// missing included (mergeStoredRow, PlanInterest, UpsertPlanned): a bucket read that finds no record
// answers a revision beside nats.ErrKeyNotFound. GetLatest's (bus.KeyValue.GetLatest) is a delete
// or purge marker's for a record one ended, and 0 for a session whose key holds no entry at all;
// latestStored's leader read, made where GetLatest found a value that is no row of the session's,
// answers 0 over a marker; and readLeader's is a marker's own sequence, and 0 for a key the stream
// holds no message for. A write planned on a deleted record therefore lands only over that very
// delete, and one planned on no entry only where none was stored since: a write at revision 0 is
// refused over any entry, a marker included (putInterestAt), so a plan that read a marker as
// revision 0 would be refused until it read the leader. The marker costs a second read of the
// bucket on every miss, and a failure of that read fails the whole read, which is why a caller
// that writes nothing over a missing record reads readRow instead. A direct get's marker read
// reports a marker the server copied from another key's at that key's sequence, as it reports a
// copied row; the write fenced there is refused, and the plan made again reads the leader
// (readLeader), which reports the sequence the marker is stored at.
func (r *Registry) getLatest(ctx context.Context, sessionID string, read interestRead) (storedRow, uint64, error) {
	return r.readInterest(ctx, sessionID, read, true)
}

// readInterest is readRow, and getLatest where latest is set. Every bucket read waits no longer
// than ctx and ends at the loss of the connection it went out on (bus.BoundedOn): the read of the
// session's key here, and the leader reads of a chunked record's chunks (decodeEntry, kvchunk.Read).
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
		// refused records that the direct get answered a value rowOf refused, which the leader read
		// after it is to confirm: a failure of that read alone is ErrInterestRefusedUnread. The call
		// may run on a goroutine of its own beside the bound (bus.BoundedOn).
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

// latestStored is bus.KeyValue.GetLatest with bus.KeyValue.ReadStored's second read: a value that
// is no row of sessionID (boundInterest) is read again from the stream's leader
// (bus.KeyValue.GetFromLeader), and that read is what it answers, at the sequence the value is
// stored at. A leader read that finds the key holding no value since is nats.ErrKeyNotFound at
// revision 0, as ReadStored answers it; a write planned on it is refused over any marker the key
// holds, and the plan made again reads the leader (readLeader).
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

// matchLocked collects the cached interests walk visits, once each (oncePerKey): a session's
// interest can hold several patterns that match one subject, and the index visits its key once
// per matching pattern. A registry with no index yet, which a test can build as a literal,
// matches nothing. Callers hold r.mu.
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
