package kvwatch

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const replayGapCause = "a resume whose stream history could not be confirmed"

func canReplay(previous, current bus.StreamState, through uint64) bool {
	return current.FromLeader && !previous.Created.IsZero() && current.Created.Equal(previous.Created) &&
		previous.MaxMsgsPerSubject == 1 && current.MaxMsgsPerSubject == 1 &&
		current.MaxAge == previous.MaxAge && current.LastSeq >= max(through, previous.LastSeq) &&
		(current.FirstSeq == 0 || current.FirstSeq-1 <= through) &&
		(current.Msgs != 0 || previous.Msgs == 0)
}

type replayPoint struct {
	key      string
	revision uint64
	created  time.Time
}

func (p replayPoint) matches(entry nats.KeyValueEntry) bool {
	return entry.Key() == p.key && entry.Revision() == p.revision && entry.Created().Equal(p.created)
}

type replayBoundary struct {
	last   replayPoint
	before replayPoint
}

func (b *replayBoundary) observe(entry Entry) {
	p := replayPoint{key: entry.Key, revision: entry.Revision, created: entry.Created}
	switch {
	case p.revision > b.last.revision:
		b.before, b.last = b.last, p
	case p.revision < b.last.revision && p.revision > b.before.revision:
		b.before = p
	}
}

type historyStatus uint8

const (
	historyUnknown historyStatus = iota
	historyConfirmed
	historyDiverged
)

func (b replayBoundary) check(ctx context.Context, kv bus.KeyValue, through uint64) historyStatus {
	if through == 0 {
		return historyConfirmed
	}
	if b.last.revision != through || b.last.created.IsZero() {
		return historyUnknown
	}
	entry, err := kv.StoredRevisionFromLeader(ctx, through)
	if err == nil {
		if b.last.matches(entry) {
			return historyConfirmed
		}
		return historyDiverged
	}
	if !errors.Is(err, nats.ErrKeyNotFound) || b.before.revision == 0 || b.before.revision+1 != through {
		return historyUnknown
	}
	before, err := kv.StoredRevisionFromLeader(ctx, b.before.revision)
	if err != nil {
		return historyUnknown
	}
	if !b.before.matches(before) {
		return historyDiverged
	}
	replacement, err := kv.NewestFromLeader(ctx, b.last.key)
	if err == nil && replacement.Revision() > through {
		return historyConfirmed
	}
	return historyUnknown
}

type replayStamp struct {
	revision     uint64
	createdNanos int64
}

const unknownReplayTime = -1 << 63

type replayKeys map[string]replayStamp

func (keys replayKeys) note(entry Entry) {
	if entry.Revision > keys[entry.Key].revision {
		created := entry.Created.UnixNano()
		if !time.Unix(0, created).Equal(entry.Created) {
			created = unknownReplayTime
		}
		keys[entry.Key] = replayStamp{revision: entry.Revision, createdNanos: created}
	}
}

type replayEvidence struct {
	state    bus.StreamState
	seen     replayKeys
	removed  []Entry
	boundary replayBoundary
	base     replayBoundary
	through  uint64
	gap      bool
}

func newReplayEvidence(enabled bool, read Read, state bus.StreamState, boundary replayBoundary, held replayKeys) *replayEvidence {
	if !enabled {
		return nil
	}
	if read.resumeFrom != 0 {
		return &replayEvidence{state: state, seen: held, boundary: boundary, base: boundary, through: read.resumeFrom - 1}
	}
	return &replayEvidence{state: state, through: read.LastSeq, seen: make(replayKeys)}
}

func (e *replayEvidence) observe(entry Entry) {
	e.boundary.observe(entry)
	e.seen.note(entry)
	if entry.Revision > e.through {
		e.gap = e.gap || entry.Revision-e.through != 1
		e.through = entry.Revision
	}
}

func (e *replayEvidence) certifies(kv bus.KeyValue, keys string, read Read, state bus.StreamState, now time.Time) bool {
	if e == nil || e.gap || !state.FromLeader || !state.Created.Equal(read.Stream) || state.MaxMsgsPerSubject != 1 {
		return false
	}
	if read.resumeFrom != 0 {
		return e.through >= read.LastSeq && state.LastSeq == e.through &&
			canReplay(e.state, state, read.resumeFrom-1) && e.accountsForStoredKeys(state, now)
	}
	if state.LastSeq != e.through {
		return false
	}
	if e.state.FromLeader && e.state.Unchanged(state) && uint64(len(e.seen)) == state.Msgs {
		return true
	}
	listed, err := kv.StoredKeys(context.Background(), keys, state.LastSeq)
	if err != nil || uint64(len(listed)) != state.Msgs {
		return false
	}
	held := make(replayKeys, len(listed))
	for _, key := range listed {
		stamp, delivered := e.seen[key]
		if !delivered {
			return false
		}
		held[key] = stamp
	}
	confirmed, err := kv.ReadStreamState(context.Background())
	if err != nil || !confirmed.FromLeader || !state.Unchanged(confirmed) || confirmed.MaxMsgsPerSubject != 1 {
		return false
	}
	if len(e.seen) > len(held) {
		for key, stamp := range e.seen {
			if _, stored := held[key]; !stored {
				e.removed = append(e.removed, Entry{Key: key, Revision: stamp.revision, Op: OpDelete})
			}
		}
	}
	e.seen = held
	return true
}

func (e *replayEvidence) accountsForStoredKeys(state bus.StreamState, now time.Time) bool {
	if state.MaxAge > 0 && uint64(len(e.seen)) > state.Msgs {
		cutoff := now.Add(-state.MaxAge)
		for key, stamp := range e.seen {
			if stamp.revision < state.FirstSeq && stamp.createdNanos != unknownReplayTime &&
				!time.Unix(0, stamp.createdNanos).After(cutoff) {
				delete(e.seen, key)
				e.removed = append(e.removed, Entry{Key: key, Revision: stamp.revision, Op: OpDelete})
			}
		}
	}
	return uint64(len(e.seen)) == state.Msgs
}
