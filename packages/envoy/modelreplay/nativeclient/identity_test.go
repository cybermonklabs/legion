package nativeclient

import (
	"strings"
	"testing"
)

// The replay maps the model's change of mailbox_stream_id, which its client takes at a read's next
// step, to the machine's, which comes at the tail answer that names the new identity, at the one
// step where the model's client takes it (takeIdentity). These are the controls of that mapping's
// bounds: a machine that never showed the stream_replaced gap of that identity, one that showed it
// under another restored_through, a model step that gives another session store_loss there, and a
// machine that still buffers a frame of the old identity each fail the step. The traces never put
// a frame in the machine's buffer at a restore, so no library mutant reaches the last one through a
// trace; this test does.
func TestTheReplayBoundsItsMappingOfTheModelsIdentityChange(t *testing.T) {
	t.Parallel()
	lost, other := fateKey{sessionOf("O"), 4}, fateKey{sessionOf("R"), 5}
	shown := replacedGap{stream: streamName(2), through: 1, restored: true}
	for _, tc := range []struct {
		name    string
		shown   map[string]replacedGap
		fate    map[fateKey]string
		buffers map[uint64]string
		wantErr string
	}{
		{name: "the gap of that identity under the model's restored_through, frames of the new identity", shown: map[string]replacedGap{"O": shown},
			fate: map[fateKey]string{lost: "store_loss"}, buffers: map[uint64]string{3: streamName(2)}},
		{name: "no stream_replaced gap shown", shown: map[string]replacedGap{},
			fate: map[fateKey]string{lost: "store_loss"}, wantErr: "the machine showed the stream_replaced gap"},
		{name: "the gap under another restored_through", shown: map[string]replacedGap{"O": {stream: streamName(2), through: 0, restored: true}},
			fate: map[fateKey]string{lost: "store_loss"}, wantErr: "the machine showed the stream_replaced gap"},
		{name: "the gap of another identity", shown: map[string]replacedGap{"O": {stream: streamName(3), through: 1, restored: true}},
			fate: map[fateKey]string{lost: "store_loss"}, wantErr: "the machine showed the stream_replaced gap"},
		{name: "store_loss of another session at that step", shown: map[string]replacedGap{"O": shown},
			fate: map[fateKey]string{lost: "store_loss", other: "store_loss"}, wantErr: "store_loss at O's new mailbox identity"},
		{name: "a buffered frame of the old identity", shown: map[string]replacedGap{"O": shown},
			fate: map[fateKey]string{lost: "store_loss"}, buffers: map[uint64]string{3: streamName(1)}, wantErr: "still buffers frame 3 of mbx-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &replay{
				pre:  &modelState{sid: 2, clients: map[string]clientState{"O": {sid: 1, restoredThrough: noRestore}}, fate: map[fateKey]string{}},
				post: &modelState{action: "readNext", sid: 2, clients: map[string]clientState{"O": {sid: 2, restoredThrough: 1}}, fate: tc.fate},
				fate: map[fateKey]string{}, replacedShown: tc.shown, extra: map[string][]uint64{}, liveStream: map[string]map[uint64]string{"O": tc.buffers},
			}
			for seq := range tc.buffers {
				r.extra["O"] = append(r.extra["O"], seq)
			}
			err := r.takeIdentity("O", sortedKeys(tc.fate, nil))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("takeIdentity: %v", err)
			case tc.wantErr == "" && r.fate[lost] != "store_loss":
				t.Fatalf("the machine's fate gives source %d %q, want the model's store_loss", lost.src, r.fate[lost])
			case tc.wantErr == "" && len(r.replacedShown) != 0:
				t.Fatalf("the remembered gap %+v outlives the step that took it", r.replacedShown)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("takeIdentity = %v, want an error naming %q", err, tc.wantErr)
			}
		})
	}
}
