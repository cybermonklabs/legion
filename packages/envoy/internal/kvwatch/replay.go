package kvwatch

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

const replayGapCause = "a resume whose stream history could not be confirmed"

func canReplay(previous, current bus.StreamState, through uint64) bool {
	return current.FromLeader && !previous.Created.IsZero() && current.Created.Equal(previous.Created) &&
		current.MaxAge == previous.MaxAge && current.LastSeq >= max(through, previous.LastSeq) &&
		(current.LastSeq != previous.LastSeq || current.Unchanged(previous)) &&
		(current.FirstSeq == 0 || current.FirstSeq-1 <= through) &&
		(current.Msgs != 0 || previous.Msgs == 0)
}

type replayEvidence struct {
	state   bus.StreamState
	seen    map[string]struct{}
	through uint64
	gap     bool
}

func newReplayEvidence(enabled bool, read Read, state bus.StreamState) *replayEvidence {
	if !enabled {
		return nil
	}
	if read.resumeFrom != 0 {
		return &replayEvidence{state: state, through: read.resumeFrom - 1}
	}
	return &replayEvidence{state: state, through: read.LastSeq, seen: make(map[string]struct{})}
}

func (e *replayEvidence) observe(entry Entry) {
	if e.seen != nil {
		e.seen[entry.Key] = struct{}{}
	}
	if entry.Revision > e.through {
		e.gap = e.gap || entry.Revision-e.through != 1
		e.through = entry.Revision
	}
}

func (e *replayEvidence) certifies(kv bus.KeyValue, keys string, read Read, state bus.StreamState) bool {
	if e == nil || e.gap || !state.FromLeader || !state.Created.Equal(read.Stream) {
		return false
	}
	if read.resumeFrom != 0 {
		return e.through >= read.LastSeq && state.LastSeq >= e.through &&
			canReplay(e.state, state, read.resumeFrom-1)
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
	for _, key := range listed {
		if _, delivered := e.seen[key]; !delivered {
			return false
		}
	}
	confirmed, err := kv.ReadStreamState(context.Background())
	return err == nil && confirmed.FromLeader && state.Unchanged(confirmed)
}
