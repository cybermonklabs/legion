package docspeer

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stubRoom is a websocket server that reads the peer's first frame, its sync step 1, and then
// does what act says with the connection.
func stubRoom(t *testing.T, act func(*gws.Conn)) string {
	t.Helper()
	upgrader := gws.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer connection.Close()
		if _, _, err := connection.ReadMessage(); err != nil {
			t.Errorf("read the peer's sync step 1: %v", err)
			return
		}
		act(connection)
	}))
	testcleanup.Add(t, server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

// dial connects a peer to the room at url on document "doc" with a new copy of it, and closes the
// peer when t ends. The dial's context is the shared wait's (testwait.Context), so a room that never
// answers the upgrade fails the test at the give-up, naming the handshake's end.
func dial(t *testing.T, url string) *Peer {
	t.Helper()
	peer, err := DialContext(testwait.Context(t), url, nil, "doc", crdt.New())
	if err != nil {
		t.Fatalf("dial the stub room: %v", err)
	}
	testcleanup.Add(t, peer.Close)
	return peer
}

// readUntilEnd reads connection until a read fails: on the peer's close, or on the room's own.
func readUntilEnd(connection *gws.Conn) {
	for {
		if _, _, err := connection.ReadMessage(); err != nil {
			return
		}
	}
}

// docFrame is a Hocuspocus frame on document "doc", as the peer or the room sends it: the
// document's name, kind, then what body writes.
func docFrame(kind uint64, body func(*encoding.Encoder)) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString("doc")
		encoder.WriteVarUint(kind)
		body(encoder)
	})
}

// syncMessage is the sync message a frame on document "doc" carries.
func syncMessage(frame []byte) ([]byte, error) {
	decoder := encoding.NewDecoder(frame)
	if name, err := decoder.ReadVarString(); err != nil || name != "doc" {
		return nil, errors.New("the frame names no document doc")
	}
	if kind, err := decoder.ReadVarUint(); err != nil || kind != messageSync {
		return nil, errors.New("the frame is no sync frame")
	}
	return decoder.RemainingBytes(), nil
}

// A frame the reader cannot apply stops it with the socket still open, and the peer says so: a
// caller that sees Ended must not read that as a connection that ended.
func TestAReaderThatCannotApplyAFrameGivesUpWithItsSocketOpen(t *testing.T) {
	t.Parallel()
	// The stub room's read of the peer's next frame, whatever it ends in: a read that fails sends
	// its error, so the wait below ends either way and the failure is named.
	type read struct {
		message []byte
		err     error
	}
	received := make(chan read, 1)
	url := stubRoom(t, func(connection *gws.Conn) {
		frame := docFrame(messageSync, func(encoder *encoding.Encoder) {
			encoder.WriteRaw([]byte{0xff, 0xff, 0xff}) // no sync message decodes from this
		})
		if err := connection.WriteMessage(gws.BinaryMessage, frame); err != nil {
			t.Errorf("send the frame: %v", err)
			return
		}
		// No deadline of its own: the read ends on the peer's write, or on the peer's close at
		// the test's end.
		_, message, err := connection.ReadMessage()
		received <- read{message: message, err: err}
	})
	peer := dial(t, url)
	testwait.Receive(t, "the peer's reader to stop on the frame it cannot apply", peer.Ended)
	gaveUp, err := peer.ReaderGaveUp()
	if !gaveUp || err == nil || !strings.Contains(err.Error(), "sync frame it could not apply") {
		t.Fatalf("ReaderGaveUp() = %t, %v; want true and the sync frame it could not apply", gaveUp, err)
	}
	if code := peer.CloseCode(); code != 0 {
		t.Errorf("CloseCode() = %d, want 0: no connection ended", code)
	}
	if dropped, _ := peer.DroppedWithoutCloseFrame(); dropped {
		t.Error("DroppedWithoutCloseFrame() = true for a socket that is still open")
	}
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("write on the socket the reader gave up on: %v", err)
	}
	got := testwait.Receive(t, "the room's read of the peer's write on the socket the reader gave up on", received)
	if got.err != nil {
		t.Fatalf("the room's read of the peer's write returned an error: %v", got.err)
	}
	// AskForDocument sends a sync step 1 naming no state, in the peer's Hocuspocus frame.
	want := docFrame(messageSync, func(encoder *encoding.Encoder) {
		encoder.WriteRaw(ygsync.EncodeSyncStep1(crdt.New()))
	})
	if !bytes.Equal(got.message, want) {
		t.Fatalf("the room read %x, want the peer's sync step 1 frame %x", got.message, want)
	}
}

// A room that drops the connection ends it: the reader did not give up, and the drop is named.
func TestAConnectionTheRoomDropsIsNoReaderThatGaveUp(t *testing.T) {
	t.Parallel()
	url := stubRoom(t, func(connection *gws.Conn) {
		connection.UnderlyingConn().Close() // no close frame
	})
	peer := dial(t, url)
	testwait.Receive(t, "the peer's reader to end on the dropped connection", peer.Ended)
	if gaveUp, err := peer.ReaderGaveUp(); gaveUp {
		t.Fatalf("ReaderGaveUp() = true (%v) for a connection the room dropped", err)
	}
	if dropped, err := peer.DroppedWithoutCloseFrame(); !dropped {
		t.Fatalf("DroppedWithoutCloseFrame() = false (%v), want true", err)
	}
}

// A peer does over a room what the load driver (loadtest/browsertype) does with it: it dials, asks
// for the document and holds the room's answer once it arrives on Answers, sends one keystroke's
// update (Transact, then Write) that the room receives as sent and applies to its own copy, and
// closes, its reader stopped (Ended) with no frame it gave up on.
func TestAPeerDialsAsksWritesAndCloses(t *testing.T) {
	t.Parallel()
	// The stub room's read of the peer's update: the frame, and the room's text once it applied it.
	type read struct {
		frame []byte
		text  string
		err   error
	}
	received := make(chan read, 1)
	url := stubRoom(t, func(connection *gws.Conn) {
		document := crdt.New()
		// The handle is resolved outside the transaction: GetText takes the lock Transact holds.
		body := document.GetText("body")
		document.Transact(func(txn *crdt.Transaction) { body.Insert(txn, 0, "hello", nil) })
		_, ask, err := connection.ReadMessage()
		if err != nil {
			received <- read{err: err}
			return
		}
		step1, err := syncMessage(ask)
		if err != nil {
			received <- read{err: err}
			return
		}
		if kind, _, err := ygsync.ReadSyncMessage(step1); err != nil || kind != ygsync.MsgSyncStep1 {
			received <- read{err: errors.New("the peer's ask is no sync step 1")}
			return
		}
		step2, err := ygsync.EncodeSyncStep2(document, step1)
		if err != nil {
			received <- read{err: err}
			return
		}
		answer := docFrame(messageSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(step2) })
		if err := connection.WriteMessage(gws.BinaryMessage, answer); err != nil {
			received <- read{err: err}
			return
		}
		_, frame, err := connection.ReadMessage()
		if err != nil {
			received <- read{err: err}
			return
		}
		update, err := syncMessage(frame)
		if err == nil {
			_, err = ygsync.ApplySyncMessage(document, update, nil)
		}
		received <- read{frame: frame, text: body.ToString(), err: err}
		readUntilEnd(connection)
	})
	peer := dial(t, url)
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for the document: %v", err)
	}
	testwait.Receive(t, "the room's answer to the peer's ask", peer.Answers)
	body := peer.Doc.GetText("body")
	if got := body.ToString(); got != "hello" {
		t.Fatalf("the peer's copy holds %q once the room answered, want %q", got, "hello")
	}
	update := Transact(peer.Doc, func(txn *crdt.Transaction) { body.Insert(txn, 5, " world", nil) })
	if update == nil {
		t.Fatal("Transact answered no update for an insert")
	}
	if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("write the update: %v", err)
	}
	got := testwait.Receive(t, "the room's read of the peer's update", received)
	if got.err != nil {
		t.Fatalf("the room's read of the peer's update: %v", got.err)
	}
	want := docFrame(messageSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(ygsync.EncodeUpdate(update)) })
	if !bytes.Equal(got.frame, want) {
		t.Fatalf("the room read %x, want the peer's update frame %x", got.frame, want)
	}
	if got.text != "hello world" {
		t.Fatalf("the room's copy holds %q once it applied the peer's update, want %q", got.text, "hello world")
	}
	peer.Close()
	select {
	case <-peer.Ended:
	default:
		t.Fatal("Close returned with Ended still open")
	}
	if gaveUp, err := peer.ReaderGaveUp(); gaveUp {
		t.Fatalf("ReaderGaveUp() = true (%v) for a peer that closed its own connection", err)
	}
}

// A peer whose page closes (SendClose) has the room read every frame it sent before the close, and
// its reader reads on until the room's close in answer: a sync step 1 the room sends meanwhile,
// which the reader can no longer answer, and an update after it, which the reader applies, leave it
// reading, and it ends on the room's close frame. A reader that stopped at the answer it could not
// write would end before the room's close, and a caller that closed the connection then (Close)
// could leave the room frames it had not read.
func TestAPeerThatSendsItsCloseReadsOnToTheRoomsClose(t *testing.T) {
	t.Parallel()
	// What the stub room read: the peer's frame after its ask, and the error the room's next read
	// ended on, which is the peer's close.
	type read struct {
		frame []byte
		err   error
	}
	// closing closes once the peer has sent its close; a row that fails first still lets the room go.
	closing := make(chan struct{})
	closed := sync.OnceFunc(func() { close(closing) })
	testcleanup.Add(t, closed)
	received := make(chan read, 1)
	url := stubRoom(t, func(connection *gws.Conn) {
		_, frame, err := connection.ReadMessage()
		if err != nil {
			received <- read{err: err}
			return
		}
		<-closing
		// The room writes once the peer has sent its close: a sync step 1 naming no state, which
		// the peer would answer with its document, and then an update of the room's own.
		document := crdt.New()
		// The handle is resolved outside the transaction: GetText takes the lock Transact holds.
		body := document.GetText("body")
		update := Transact(document, func(txn *crdt.Transaction) { body.Insert(txn, 0, "after", nil) })
		for _, message := range [][]byte{ygsync.EncodeSyncStep1(crdt.New()), ygsync.EncodeUpdate(update)} {
			if err := connection.WriteMessage(gws.BinaryMessage, docFrame(messageSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(message) })); err != nil {
				received <- read{frame: frame, err: err}
				return
			}
		}
		// The room's next read is the peer's close, which gorilla answers with the room's own.
		_, _, err = connection.ReadMessage()
		received <- read{frame: frame, err: err}
	})
	peer := dial(t, url)
	body := peer.Doc.GetText("body")
	update, err := peer.Send(func(txn *crdt.Transaction) { body.Insert(txn, 0, "before", nil) })
	if err != nil {
		t.Fatalf("send the update: %v", err)
	}
	deadline, _ := testwait.GiveUpAt(t)
	if err := peer.SendClose(deadline); err != nil {
		t.Fatalf("send the close: %v", err)
	}
	closed()
	testwait.Receive(t, "the peer's reader to end on the room's close", peer.Ended)
	got := testwait.Receive(t, "the room's reads of the peer's update and close", received)
	want := docFrame(messageSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(ygsync.EncodeUpdate(update)) })
	if !bytes.Equal(got.frame, want) {
		t.Errorf("the room read %x before the peer's close, want the peer's update frame %x", got.frame, want)
	}
	if !gws.IsCloseError(got.err, gws.CloseNormalClosure) {
		t.Errorf("the room's read after the peer's update ended on %v, want the peer's close (normal closure)", got.err)
	}
	if code := peer.CloseFrame(); code != gws.CloseNormalClosure {
		t.Errorf("CloseFrame() = %d, want %d: the reader did not read on to the room's close (%s)", code, gws.CloseNormalClosure, peer.Ending())
	}
	if text := body.ToString(); !strings.Contains(text, "after") {
		t.Errorf("the peer's copy holds %q, without the update the room sent after the peer's close", text)
	}
}
