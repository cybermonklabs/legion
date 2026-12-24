//go:build natslive

package store_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// The rule that picks the source of ENVOY_NOTIFICATIONS whose stored time the partition lag gauge
// reads decides each case from a checkpoint, the stream's STREAM.INFO answer and a lookup of single
// sequences, here an in-memory table: the older of the lowest held source the checkpoint names and
// the first source above the committed checkpoint, the stream's first sequence standing in for a
// candidate below it, under another identity or proven gone; undecided where the stream's answer
// is stale, where an empty stream meets a held pair and where a lookup decides nothing; and nothing
// owed only where no pair is held and the stream holds nothing past the checkpoint. The stream is
// src-2, sequences 100 to 200 unless a row says otherwise; src-1 is an earlier identity of it.
func TestTheOldestOwedSourceRuleDecidesEachCase(t *testing.T) {
	t.Parallel()
	const current, earlier = "src-2", "src-1"
	stream := bus.StreamStatus{ID: current, FirstSequence: 100, LastSequence: 200}
	empty := bus.StreamStatus{ID: current, FirstSequence: 201, LastSequence: 200}
	held, gone, undecided := store.SeqHolds, store.SeqGone, store.SeqUndecided
	for _, row := range []struct {
		name       string
		checkpoint listenerwire.FanoutCheckpoint
		stream     bus.StreamStatus
		lookup     map[uint64]store.SeqState
		want       uint64
		owed       bool
		undecided  bool
	}{
		{
			name:       "a held pair older than the first source above the committed checkpoint",
			checkpoint: checkpointAt(current, 150, current, 120),
			stream:     stream, lookup: map[uint64]store.SeqState{120: held, 151: held},
			want: 120, owed: true,
		},
		{
			name:       "a held pair younger than the first source above the committed checkpoint",
			checkpoint: checkpointAt(current, 150, current, 170),
			stream:     stream, lookup: map[uint64]store.SeqState{170: held, 151: held},
			want: 151, owed: true,
		},
		{
			name:       "a held pair with the committed checkpoint at the stream's last sequence",
			checkpoint: checkpointAt(current, 200, current, 130),
			stream:     stream, lookup: map[uint64]store.SeqState{130: held},
			want: 130, owed: true,
		},
		{
			name:       "no held pair",
			checkpoint: checkpointAt(current, 150, "", 0),
			stream:     stream, lookup: map[uint64]store.SeqState{151: held},
			want: 151, owed: true,
		},
		{
			name:       "retention past the first source above the committed checkpoint",
			checkpoint: checkpointAt(current, 150, "", 0),
			stream:     bus.StreamStatus{ID: current, FirstSequence: 160, LastSequence: 200},
			want:       160, owed: true,
		},
		{
			name:       "retention past the held source",
			checkpoint: checkpointAt(current, 170, current, 130),
			stream:     bus.StreamStatus{ID: current, FirstSequence: 160, LastSequence: 200},
			lookup:     map[uint64]store.SeqState{171: held},
			want:       160, owed: true,
		},
		{
			name:       "a candidate the lookup proves gone",
			checkpoint: checkpointAt(current, 150, "", 0),
			stream:     stream, lookup: map[uint64]store.SeqState{151: gone},
			want: 100, owed: true,
		},
		{
			name:       "a lookup that decides nothing",
			checkpoint: checkpointAt(current, 150, "", 0),
			stream:     stream, lookup: map[uint64]store.SeqState{151: undecided},
			undecided: true,
		},
		{
			name:       "an empty stream with no held pair, its last sequence above the committed checkpoint",
			checkpoint: checkpointAt(current, 150, "", 0),
			stream:     empty,
		},
		{
			name:       "an empty stream with a held pair, its last sequence past the committed checkpoint",
			checkpoint: checkpointAt(current, 150, current, 120),
			stream:     empty, undecided: true,
		},
		{
			name:       "an empty stream with a held pair, its last sequence at the committed checkpoint",
			checkpoint: checkpointAt(current, 200, current, 120),
			stream:     empty, undecided: true,
		},
		{
			name:       "a last sequence below the committed checkpoint under the stream's identity",
			checkpoint: checkpointAt(current, 210, "", 0),
			stream:     stream, undecided: true,
		},
		{
			name:       "a checkpoint of another identity at or past the stream's last sequence",
			checkpoint: checkpointAt(earlier, 250, "", 0),
			stream:     stream,
			want:       100, owed: true,
		},
		{
			name:       "a checkpoint of another identity past the stream's last sequence, its held source of the stream's identity holding a message",
			checkpoint: checkpointAt(earlier, 250, current, 130),
			stream:     stream, lookup: map[uint64]store.SeqState{130: held},
			want: 100, owed: true,
		},
		{
			name:       "a held source of another identity above the first source above the committed checkpoint",
			checkpoint: checkpointAt(current, 150, earlier, 170),
			stream:     stream, lookup: map[uint64]store.SeqState{151: held},
			want: 100, owed: true,
		},
		{
			name:       "nothing owed: no held pair and the committed checkpoint at the stream's last sequence",
			checkpoint: checkpointAt(current, 200, "", 0),
			stream:     stream,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			seq, owed, err := store.OldestOwedSeq(row.checkpoint, row.stream, func(seq uint64) store.SeqState {
				state, ok := row.lookup[seq]
				if !ok {
					t.Fatalf("the rule looked up sequence %d, which the row gives no answer for", seq)
				}
				return state
			})
			switch {
			case row.undecided:
				if !errors.Is(err, store.ErrUndecided) {
					t.Fatalf("OldestOwedSeq = %d, owed %t, %v; want undecided (store.ErrUndecided)", seq, owed, err)
				}
			case err != nil:
				t.Fatalf("OldestOwedSeq: %v; want %d, owed %t", err, row.want, row.owed)
			case seq != row.want || owed != row.owed:
				t.Fatalf("OldestOwedSeq = %d, owed %t; want %d, owed %t", seq, owed, row.want, row.owed)
			}
		})
	}
}

// checkpointAt is a committed checkpoint at sourceSeq under sourceID, naming the held source
// heldSeq under heldID, or no held pair where heldID is empty.
func checkpointAt(sourceID string, sourceSeq uint64, heldID string, heldSeq uint64) listenerwire.FanoutCheckpoint {
	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: sourceID, SourceSeq: sourceSeq, MailboxStreamID: "mbx-1"}
	if heldID != "" {
		checkpoint.LowestHeldStreamID, checkpoint.LowestHeldSeq = heldID, &heldSeq
	}
	return checkpoint
}
