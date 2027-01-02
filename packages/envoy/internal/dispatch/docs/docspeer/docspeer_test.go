package docspeer

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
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

func TestAPeerKeepsTheMarkOfDeletedTextAsARoomDoes(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := new(gws.Upgrader).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade the peer: %v", err)
			return
		}
		defer connection.Close()
		for err == nil {
			_, _, err = connection.ReadMessage()
		}
	}))
	t.Cleanup(server.Close)
	peer, err := DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil, "document", crdt.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)

	bolds, deletes, room := crdt.New(), crdt.New(), crdt.New(crdt.WithFormatCleanup(false))
	bolded, deleted := bolds.GetText("text"), deletes.GetText("text")
	room.GetText("text")
	peer.Doc.GetText("text")
	written := Transact(bolds, func(txn *crdt.Transaction) { bolded.Insert(txn, 0, "abcd", nil) })
	if err := crdt.ApplyUpdateV1(deletes, written, nil); err != nil {
		t.Fatal(err)
	}
	for _, update := range [][]byte{
		written,
		Transact(bolds, func(txn *crdt.Transaction) { bolded.Format(txn, 2, 1, crdt.Attributes{"bold": true}) }),
		Transact(deletes, func(txn *crdt.Transaction) { deleted.Delete(txn, 0, 3) }),
	} {
		if err := crdt.ApplyUpdateV1(room, update, nil); err != nil {
			t.Fatal(err)
		}
		if err := peer.applySync(ygsync.EncodeUpdate(update), nil); err != nil {
			t.Fatal(err)
		}
	}
	got, want := crdt.EncodeStateAsUpdateV1(peer.Doc, nil), crdt.EncodeStateAsUpdateV1(room, nil)
	if !bytes.Equal(got, want) {
		t.Fatalf("the peer holds %x after the edits, want what the room holds, %x", got, want)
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
