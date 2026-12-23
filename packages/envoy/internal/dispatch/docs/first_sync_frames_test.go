package docs

import (
	"fmt"
	"maps"
	"net/http"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A test peer reads the whole of an answer, not its last frame. A room answers a SyncStep1 for a
// document past the frame cap in several frames, and no one frame holds the document: each Update
// carries a part of it and the closing SyncStep2 the rest. docspeer.Peer.Answers carries every
// frame of one answer, and docspeer.AnswerDoc applies them in the order the room sent them, as a
// browser's provider does, so the document it builds holds the room's whole state. The test peers
// of api and cmd/dispatch read the room's document this way (barrier's roomHolds, roomRendering);
// a peer that kept one frame would read a part of the document and take it for the room's.
func TestATestPeersAnswerDocHoldsTheRoomsWholeStateOfMoreThan64KiB(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, sizedMarkdown(4*stateFrameBytes))
	server := newTestServer(t, service)

	peer := connectPeer(t, server.URL, artifactID, "alice")
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	testwait.Receive(t, "the room's answer to the peer's dial", peer.Answers)
	answer := testwait.Receive(t, "the room's answer to the peer's ask", peer.Answers)

	room := service.srv.GetDoc(artifactID)
	if state := len(crdt.EncodeStateAsUpdateV1(room, nil)); state <= stateFrameBytes {
		t.Fatalf("the room's whole state is %d bytes, want more than the %d-byte frame cap so that the answer comes in several frames", state, stateFrameBytes)
	}
	if len(answer) < 2 {
		t.Fatalf("the peer's answer holds %d frame(s), want several: the room cuts a state past the frame cap into Updates and a closing SyncStep2", len(answer))
	}
	built, err := docspeer.AnswerDoc(answer)
	if err != nil {
		t.Fatalf("build the document from the peer's answer of %d frames: %v", len(answer), err)
	}
	if got, want := built.StateVector(), room.StateVector(); !maps.Equal(got, want) {
		t.Errorf("the document AnswerDoc built from the answer's %d frames holds %v, want the room's %v", len(answer), got, want)
	}
	if got, want := renderedBy(t, built), renderedBy(t, room); got != want {
		t.Errorf("the document AnswerDoc built from the answer's %d frames renders %d bytes, want the room's %d", len(answer), len(got), len(want))
	}
	t.Logf("the peer's answer is %d frames, and AnswerDoc built the room's whole state from them", len(answer))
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

const firstChainedClient = crdt.ClientID(100_000)

const chainedParagraph = "one line appended in turn."

const (
	chainedClientsSmall = 1_000
	chainedClientsLarge = 8_000
)

const chainedClientsSlack = 3

const chainedClientsSamples = 3

// Answering a browser's SyncStep1 costs no more than linearly in the clients whose structs chain,
// which is what a room where people append in turn looks like: the item of each client names the
// item of the client before it as its left origin, so the structs depend on one another in the
// order the clients arrived.
//
// The cut walked the clients in the order the encoder writes them, which is the reverse of the
// order such a chain runs in, and repeated whole passes until a pass placed nothing: each pass
// placed about one struct, so the walk made a pass per client and the work grew with the square of
// them (sjawhar/ygo v1.55.1-sami.7 release notes). A browser syncing such a room was sent nothing
// at all for the whole of that wait - no frame, no close and no error - and every later load paid
// the same cost, which a client can build on purpose. Measured on a pod of this shape, the cut
// alone took 56.5 ms at 1,000 chained clients, 227.5 ms at 2,000 and 1.015 s at 4,000 before the
// fix, against about 5 ms, 26 ms and, at 40,000 clients, 290 ms after it.
//
// What is asserted is the shape and not a millisecond count, which on a two-processor pod says
// nothing: the answer at chainedClientsLarge may cost no more than chainedClientsSlack times the
// growth of the clients over the answer at chainedClientsSmall. Each rung is timed in this
// process's CPU, which the room's cut spends on the goroutine of the socket this row reads
// (cputest.Measure), with the garbage collector stopped (cputest.TimedWithoutCollections), and
// both rungs are timed the same number of times, in turn, keeping the fastest of each: a cold start
// or a load spike reaches the rung it lands on rather than the ratio, and neither side of the ratio
// draws from more samples than the other.
//
//nolint:paralleltest // it stops the collector for the whole process (cputest.TimedWithoutCollections) and times its answers in the process's CPU, which the tests beside it would spend.
func TestAnsweringASyncStep1CostsNoMoreThanLinearlyInTheRoomsChainedClients(t *testing.T) {
	service, small := newTestService(t)
	service.settle = time.Hour
	large := createDocument(t, service.store, "# A room people append to")
	server := newTestServer(t, service)

	rungs := []struct {
		room    string
		clients int
	}{{small, chainedClientsSmall}, {large, chainedClientsLarge}}
	for _, rung := range rungs {
		seedServiceText(t, service, rung.room, "# A room people append to\n")
	}
	answers := make([]func() time.Duration, len(rungs))
	for i, rung := range rungs {
		injector := connectWriter(t, server.URL, rung.room, "alice")
		if err := injector.Write(ygsync.EncodeUpdate(chainedClientsUpdate(t, rung.clients))); err != nil {
			t.Fatalf("send the room its %d chained clients: %v", rung.clients, err)
		}
		waitFor(t, answerDeadline, fmt.Sprintf("the room to hold %d chained clients", rung.clients), func() bool {
			room := service.srv.GetDoc(rung.room)
			return room != nil && len(room.StateVector()) > rung.clients
		})
		service.observeRoomDoc(rung.room, service.srv.GetDoc(rung.room))
		waitFor(t, answerDeadline, "the room to have stored what the chain wrote", func() bool {
			return !service.hasPendingUpdates(rung.room) && !service.hasDurableAppend(rung.room)
		})
		connection, response, err := documentDialer(t).Dial(socketURL(server.URL, rung.room), http.Header{"X-Dispatch-User": []string{"alice"}})
		if err != nil {
			t.Fatalf("open a reader's socket on the room of %d chained clients: response=%v err=%v", rung.clients, response, err)
		}
		testcleanup.Add(t, func() { _ = connection.Close() })
		readToPong(t, connection, rung.room)
		answers[i] = func() time.Duration {
			took, err := cputest.Measure(func(runs int) (time.Duration, error) {
				return cputest.TimedWithoutCollections(heldMemory()+answerWindowGrowth, func() {
					for range runs {
						askForTheDocument(t, connection, rung.room)
					}
				})
			})
			if err != nil {
				t.Fatalf("time the answer at %d chained clients: %v", rung.clients, err)
			}
			return took
		}
	}

	var smallTook, largeTook time.Duration
	for sample := range chainedClientsSamples {
		atSmall, atLarge := answers[0](), answers[1]()
		if sample == 0 || atSmall < smallTook {
			smallTook = atSmall
		}
		if sample == 0 || atLarge < largeTook {
			largeTook = atLarge
		}
	}
	grew := float64(largeTook) / float64(smallTook)
	bound := float64(chainedClientsSlack * chainedClientsLarge / chainedClientsSmall)
	t.Logf("answering a SyncStep1: %s at %d chained clients, %s at %d, %.1f times for %d times the clients (at most %.0f)",
		smallTook.Round(100*time.Microsecond), chainedClientsSmall, largeTook.Round(100*time.Microsecond), chainedClientsLarge,
		grew, chainedClientsLarge/chainedClientsSmall, bound)
	if grew > bound {
		t.Fatalf("answering a SyncStep1 took %s at %d chained clients and %s at %d, %.1f times for %d times the clients: a cut whose walk is linear in them may grow %.0f times at most (chainedClientsSlack)",
			smallTook.Round(100*time.Microsecond), chainedClientsSmall, largeTook.Round(100*time.Microsecond), chainedClientsLarge,
			grew, chainedClientsLarge/chainedClientsSmall, bound)
	}
}

const answerWindowGrowth = 3 << 30

func heldMemory() int64 {
	samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(samples)
	return int64(samples[0].Value.Uint64() - samples[1].Value.Uint64())
}

func chainedClientsUpdate(t *testing.T, clients int) []byte {
	t.Helper()
	chain := newDocumentCopy()
	add := func(update []byte, what string) {
		if err := crdt.ApplyUpdateV1(chain, update, nil); err != nil {
			t.Fatalf("add %s to the chain: %v", what, err)
		}
	}
	var alone []byte
	for i := range clients {
		client := firstChainedClient + crdt.ClientID(i)
		standalone := crdt.New(crdt.WithClientID(client))
		standaloneUpdate := docspeer.Transact(standalone, paragraphAt(standalone, 0, chainedParagraph))
		if i == 0 {
			add(standaloneUpdate, "the chain's first paragraph")
		} else {
			writer := crdt.New(crdt.WithClientID(client))
			if err := crdt.ApplyUpdateV1(writer, alone, nil); err != nil {
				t.Fatalf("give client %d the paragraph it appends after: %v", i, err)
			}
			add(docspeer.Transact(writer, paragraphAt(writer, 1, chainedParagraph)), fmt.Sprintf("the paragraph of client %d", i))
		}
		alone = standaloneUpdate
	}
	if held := len(chain.StateVector()); held != clients {
		t.Fatalf("the chain holds the structs of %d clients, want %d", held, clients)
	}
	return crdt.EncodeStateAsUpdateV1(chain, nil)
}

func paragraphAt(document *crdt.Doc, index int, text string) func(*crdt.Transaction) {
	fragment := document.GetXmlFragment(fragmentName)
	return func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, index, paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	}
}
