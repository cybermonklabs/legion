package docs

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	hocuspocusSync       = 0
	hocuspocusSyncStatus = 8
	hocuspocusPing       = 9
	hocuspocusPong       = 10
)

const stateFrameBytes = 64 << 10

const answerDeadline = 2 * time.Minute

type roomFrame struct {
	tag     uint64
	sync    int
	message []byte
	bytes   int
}

func decodeRoomFrame(message []byte) (roomFrame, error) {
	frame := roomFrame{sync: -1, bytes: len(message)}
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return roomFrame{}, fmt.Errorf("read the document name: %w", err)
	}
	tag, err := decoder.ReadVarUint()
	if err != nil {
		return roomFrame{}, fmt.Errorf("read the tag: %w", err)
	}
	frame.tag = tag
	if tag == hocuspocusSync {
		frame.message = decoder.RemainingBytes()
		if frame.sync, _, err = ygsync.ReadSyncMessage(frame.message); err != nil {
			return roomFrame{}, fmt.Errorf("read the sync message: %w", err)
		}
	}
	return frame, nil
}

func writeHocuspocusFrame(t *testing.T, connection *gws.Conn, artifactID string, tag uint64, body []byte) {
	t.Helper()
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(tag)
		encoder.WriteRaw(body)
	})
	if err := connection.WriteMessage(gws.BinaryMessage, frame); err != nil {
		t.Fatalf("send a frame to document %s's room: %v", artifactID, err)
	}
}

func readToPong(t *testing.T, connection *gws.Conn, artifactID string) []roomFrame {
	t.Helper()
	writeHocuspocusFrame(t, connection, artifactID, hocuspocusPing, nil)

	var frames []roomFrame
	for {
		if err := connection.SetReadDeadline(time.Now().Add(answerDeadline)); err != nil {
			t.Fatalf("set the read deadline on document %s's socket: %v", artifactID, err)
		}
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("read frame %d from document %s's room: %v", len(frames)+1, artifactID, err)
		}
		frame, err := decodeRoomFrame(message)
		if err != nil {
			t.Fatalf("read frame %d from document %s's room: %v", len(frames)+1, artifactID, err)
		}
		if frame.tag == hocuspocusPong {
			return frames
		}
		frames = append(frames, frame)
	}
}

func askForTheDocument(t *testing.T, connection *gws.Conn, artifactID string) []roomFrame {
	t.Helper()
	sendSyncStep1(t, connection, artifactID)
	return readToPong(t, connection, artifactID)
}

func answerFrames(t *testing.T, frames []roomFrame) []roomFrame {
	t.Helper()
	var answer []roomFrame
	for i, frame := range frames {
		switch {
		case frame.tag == hocuspocusSyncStatus:
			t.Fatalf("frame %d of the answer is a SyncStatus, want none: this browser sent the room no update to acknowledge", i+1)
		case frame.tag != hocuspocusSync, frame.sync == ygsync.MsgSyncStep1:
			continue
		}
		answer = append(answer, frame)
	}
	return answer
}

var pastedItem = strings.Repeat("prose a browser pasted as one item of text. ", 2*stateFrameBytes/44+1)

// A browser's first sync is answered in frames it can apply one at a time. Every frame of the
// answer is within the cap, each but the last is an Update that integrates on its own - a receiver
// that applies one parks nothing and waits for nothing - and the last is one SyncStep2, which a
// client reads as the end of its sync. What the frames leave the receiver holding is what the room
// holds.
//
// A room that answered in one message answered a large document in one message of megabytes,
// which a browser applies in one task of seconds: the tab is still until it ends. The document
// here is what a room of people leaves - several browsers writing in turn, each against what the
// others have already written - and holds one pasted item longer than the cap, which no V1 update
// can carry whole and the cut has to cut inside (crdt.SplitUpdateV1, cuttableContent).
// If this test fails because it is brittle, delete it.
func TestEveryFrameOfTheAnswerToABrowsersSyncStep1FitsTheFrameCap(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# The room\n")
	server := newTestServer(t, service)

	peers := make([]*docstest.Peer, 4)
	for number := range peers {
		peers[number] = connectWriter(t, server.URL, artifactID, "alice")
	}
	waitForTheRoomAndItsPeersToAgree(t, service, artifactID, peers)
	for round := range 3 {
		for number, peer := range peers {
			line := fmt.Sprintf("peer %d in round %d: %s", number, round, strings.Repeat("a line this browser typed. ", 3))
			if _, err := peer.Send(typeParagraph(peer.Doc, line)); err != nil {
				t.Fatalf("peer %d's keystroke in round %d: %v", number, round, err)
			}
			waitForTheRoomAndItsPeersToAgree(t, service, artifactID, peers)
		}
	}
	if _, err := peers[0].Send(typeParagraph(peers[0].Doc, pastedItem)); err != nil {
		t.Fatalf("the pasted item of %d bytes: %v", len(pastedItem), err)
	}
	waitForTheRoomAndItsPeersToAgree(t, service, artifactID, peers)
	waitFor(t, 30*time.Second, "the room to have stored what its browsers wrote", func() bool {
		return !service.hasPendingUpdates(artifactID) && !service.hasDurableAppend(artifactID)
	})

	connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open a reader's document socket: response=%v err=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	readToPong(t, connection, artifactID)
	answer := answerFrames(t, askForTheDocument(t, connection, artifactID))

	sizes := make([]int, len(answer))
	for i, frame := range answer {
		sizes[i] = frame.bytes
	}
	if len(answer) < 2 {
		t.Fatalf("the room answered in %d frame(s) of %v bytes, want a document of this size cut into several", len(answer), sizes)
	}
	for i, frame := range answer {
		want := ygsync.MsgUpdate
		if i == len(answer)-1 {
			want = ygsync.MsgSyncStep2
		}
		if frame.sync != want {
			t.Errorf("frame %d of %d is sync message type %d, want %d: the answer is Updates and then one SyncStep2, last", i+1, len(answer), frame.sync, want)
		}
		if frame.bytes > stateFrameBytes {
			t.Errorf("frame %d of %d is %d bytes, want at most %d: a browser applies one frame in one task (frames %v)", i+1, len(answer), frame.bytes, stateFrameBytes, sizes)
		}
	}

	rebuilt := newDocumentCopy()
	for i, frame := range answer {
		if _, err := ygsync.ApplySyncMessage(rebuilt, frame.message, nil); err != nil {
			t.Fatalf("apply frame %d of %d: %v", i+1, len(answer), err)
		}
		if pending := rebuilt.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
			t.Fatalf("frame %d of %d left %d struct(s) and %d delete range(s) parked, want none: a frame of the answer integrates on its own",
				i+1, len(answer), pending.Items, pending.DeleteRanges)
		}
	}

	room := service.srv.GetDoc(artifactID)
	if got, want := rebuilt.StateVector(), room.StateVector(); !maps.Equal(got, want) {
		t.Errorf("the document rebuilt from the answer holds %v, want the room's %v", got, want)
	}
	if got, want := renderedBy(t, rebuilt), renderedBy(t, room); got != want {
		t.Errorf("the document rebuilt from the answer renders %d bytes, want the room's %d", len(got), len(want))
	}
	t.Logf("the answer is %d frames of %v bytes, the last a SyncStep2", len(answer), sizes)
}

func waitForTheRoomAndItsPeersToAgree(t *testing.T, service *Service, artifactID string, peers []*docstest.Peer) {
	t.Helper()
	waitFor(t, 30*time.Second, "the room to hold what its peers wrote", func() bool {
		room := service.srv.GetDoc(artifactID).StateVector()
		for _, peer := range peers {
			client := peer.Doc.ClientID()
			if room.Clock(client) < peer.Doc.StateVector().Clock(client) {
				return false
			}
		}
		return true
	})
	waitFor(t, 30*time.Second, "every peer to hold the room's document", func() bool {
		room := service.srv.GetDoc(artifactID).StateVector()
		for _, peer := range peers {
			held := peer.Doc.StateVector()
			for client, clock := range room {
				if held.Clock(client) < clock {
					return false
				}
			}
		}
		return true
	})
}
