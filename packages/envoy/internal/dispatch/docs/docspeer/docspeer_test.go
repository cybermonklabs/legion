package docspeer

import (
	"bytes"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

func TestPeersRecordUpdatesOnlyOnRequest(t *testing.T) {
	t.Parallel()
	source := crdt.New()
	text := source.GetText("text")
	update := func(value string) []byte {
		return Transact(source, func(txn *crdt.Transaction) {
			text.Insert(txn, text.Len(), value, nil)
		})
	}
	peer := &Peer{Doc: crdt.New()}
	if err := peer.applySync(ygsync.EncodeUpdate(update("before")), nil); err != nil {
		t.Fatal(err)
	}
	if got := peer.Doc.GetText("text").ToString(); got != "before" {
		t.Fatalf("the ordinary peer applied %q, want before", got)
	}
	if got := peer.ReceivedUpdates(); len(got) != 0 {
		t.Fatalf("the ordinary peer retained %d update frames, want none", len(got))
	}

	peer.RecordUpdates()
	content := update(" recorded")
	payload := ygsync.EncodeUpdate(content)
	want := bytes.Clone(content)
	for range 2 {
		if err := peer.applySync(payload, nil); err != nil {
			t.Fatal(err)
		}
		peer.RecordUpdates()
	}
	clear(payload)
	step2 := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(ygsync.MsgSyncStep2)
		encoder.WriteVarBytes(content)
	})
	if err := peer.applySync(step2, nil); err != nil {
		t.Fatal(err)
	}
	if err := peer.applySync([]byte{ygsync.MsgUpdate}, nil); err == nil {
		t.Fatal("the peer accepted an update with no content")
	}
	got := peer.ReceivedUpdates()
	if len(got) != 2 {
		t.Fatalf("the recording peer retained %d update frames, want two, including the duplicate but no sync reply or malformed frame", len(got))
	}
	for index, frame := range got {
		if !bytes.Equal(frame, want) {
			t.Fatalf("recorded frame %d = %x, want %x after the input buffer was reused", index, frame, want)
		}
	}
	clear(got[0])
	got[1] = nil
	again := peer.ReceivedUpdates()
	if len(again) != 2 || !bytes.Equal(again[0], want) || !bytes.Equal(again[1], want) {
		t.Fatalf("changing a returned snapshot changed the peer's retained frames: %x", again)
	}
	if got := peer.Doc.GetText("text").ToString(); got != "before recorded" {
		t.Fatalf("the recording peer applied %q, want before recorded despite the duplicate", got)
	}
}

//nolint:paralleltest // testing.AllocsPerRun counts every allocation of the process.
func TestOrdinaryPeersAllocateNothingForUpdateRecording(t *testing.T) {
	peer := &Peer{}
	content := []byte("an update frame")
	if allocations := testing.AllocsPerRun(100, func() { peer.recordUpdate(content) }); allocations != 0 {
		t.Fatalf("recording allocated %g times per ordinary-peer frame, want none", allocations)
	}
	if peer.received != nil {
		t.Fatal("the ordinary peer retained update history")
	}
}
