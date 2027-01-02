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

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/routing"
	"github.com/nats-io/nats.go"
)

var ErrMalformedInterest = errors.New("malformed interest record")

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

// ReadInterestRow reads a session's whole row from the leader of kv's stream, for a reader that keeps no
// Registry and so opens no watch. It answers nats.ErrKeyNotFound for a session without a row, and
// ErrInterestUnbound or a decoding error for what is no row of the session.
func ReadInterestRow(ctx context.Context, kv bus.KeyValue, sessionID string) (Interest, error) {
	head, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		return Interest{}, err
	}
	switch head.Kind {
	case bus.LeaderAbsent, bus.LeaderMarker:
		return Interest{}, nats.ErrKeyNotFound
	case bus.LeaderServerWritten:
		return Interest{}, fmt.Errorf("%w: stored under %s, it is a message the server wrote", ErrInterestUnbound, sessionID)
	}
	whole, _, _, err := kvchunk.Read(ctx, kv, sessionID, head.Value, head.Revision)
	if err != nil {
		return Interest{}, err
	}
	return boundInterest(sessionID, whole)
}

func (r *Registry) Get(ctx context.Context, sessionID string) (Interest, error) {
	item, _, err := r.getWithRevision(ctx, sessionID, readCache)
	return item, err
}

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

func (r *Registry) FromLeader(ctx context.Context, sessionID string) (Interest, uint64, error) {
	return r.getWithRevision(ctx, sessionID, readLeader)
}

func (r *Registry) ReadInterestFromLeader(ctx context.Context, sessionID string) (Interest, error) {
	item, _, err := r.getWithRevision(ctx, sessionID, readLeader)
	return item, err
}

type interestRead uint8

const (
	readCache interestRead = iota
	readBucket
	readLeader
	readCompensation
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
	readKV := r.interestReadKV.Load()
	kv, epoch := r.watcher.Handle()
	if readKV != nil {
		kv = *readKV
	}
	var value []byte
	var revision uint64
	if read == readLeader || read == readCompensation {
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
	if read == readCompensation {
		kv = bus.NewKeyValue(compensationInterestReads{KeyValue: kv.Legacy(), base: kv, key: sessionID}, kv.WatchHandle(), kv.Streams())
	}
	fresh, revision, err := r.decodeEntry(ctx, kv, sessionID, value, revision)
	if err != nil {
		var unproved *compensationInterestHeadError
		if errors.As(err, &unproved) {
			return storedRow{}, unproved.revision, r.malformedRecordAs("registry read an interest record the server wrote", sessionID, unproved.revision,
				fmt.Errorf("%w: stored under %s, it is a message the server wrote", ErrInterestUnbound, sessionID))
		}
		if !errors.Is(err, ErrMalformedInterest) {
			return storedRow{}, 0, err
		}
		return fresh, revision, err
	}
	if readKV == nil {
		r.mu.Lock()
		r.cache.Put(r.watcher, epoch, sessionID, fresh, revision)
		r.mu.Unlock()
	}
	return fresh, revision, nil
}

type compensationInterestReads struct {
	nats.KeyValue
	base bus.KeyValue
	key  string
}

func (kv compensationInterestReads) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if key != kv.key {
		return kv.base.NewestFromLeader(ctx, key)
	}
	head, err := kv.base.ReadFromLeader(ctx, key)
	if err != nil {
		return nil, err
	}
	switch head.Kind {
	case bus.LeaderAbsent, bus.LeaderMarker:
		return nil, nats.ErrKeyNotFound
	case bus.LeaderServerWritten:
		return nil, &compensationInterestHeadError{revision: head.Revision}
	}
	return compensationInterestEntry{head: head, bucket: kv.Bucket(), key: key}, nil
}

type compensationInterestHeadError struct{ revision uint64 }

func (e *compensationInterestHeadError) Error() string {
	return "the replacement interest head is a message the server wrote"
}

type compensationInterestEntry struct {
	head        bus.LeaderEntry
	bucket, key string
}

func (e compensationInterestEntry) Bucket() string             { return e.bucket }
func (e compensationInterestEntry) Key() string                { return e.key }
func (e compensationInterestEntry) Value() []byte              { return e.head.Value }
func (e compensationInterestEntry) Revision() uint64           { return e.head.Revision }
func (e compensationInterestEntry) Created() time.Time         { return time.Time{} }
func (e compensationInterestEntry) Delta() uint64              { return 0 }
func (e compensationInterestEntry) Operation() nats.KeyValueOp { return nats.KeyValuePut }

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

// InterestUnreadable reports whether the stream's leader lists sessionID's interest record and cannot read it.
// A registration of such a session finds no row to plan on, and each of its writes is refused as an
// ErrInterestPlanConflict.
func (r *Registry) InterestUnreadable(ctx context.Context, sessionID string) bool {
	kv, _ := r.watcher.Handle()
	_, err := kv.GetListedFromLeader(ctx, sessionID)
	return errors.Is(err, bus.ErrUnreadableSubject)
}

func (r *Registry) Cached(sessionID string) (Interest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, ok := r.cache.Get(sessionID)
	return item.Interest, ok
}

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

func (r *Registry) Match(machineID string, topic string) []Interest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.matchLocked(func(visit func(string)) { r.index.match(machineID, topic, visit) })
}

func (r *Registry) MatchAllMachines(topic string) []Interest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.matchLocked(func(visit func(string)) { r.index.matchAllMachines(topic, visit) })
}

func (r *Registry) MatchStopped(topic string) []Interest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.DeleteFunc(r.matchLocked(func(visit func(string)) { r.index.match("", topic, visit) }),
		func(item Interest) bool { return !item.Stopped })
}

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

// CaughtUpInterest answers whether a row of a copy that has caught up follows one of subjects. A row whose
// record the stream's leader cannot read may follow any of them, so beside one the answer is true.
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
	if len(r.watcher.Unread()) > 0 {
		return true, nil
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

func (r *Registry) List() ([]Interest, error) {
	return r.ListMatching("")
}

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
