package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The limits of a document socket's hold (store_hold.go) that the rows of
// store_before_delivery_test.go do not reach: which goroutine writes the connection when ygo's
// writes cut frames anywhere, what a close does to the frames waiting for the store, what reaches
// the connection once it is closed, and what becomes of a frame whose room has gone. Each test
// drives a hold of its own, over a connection that records what it takes, for a room of the rig's.

// connWrite is one write a writerConn took: its bytes, the goroutine that made it, and whether
// the connection had been closed by then.
type connWrite struct {
	goroutine  string
	bytes      []byte
	afterClose bool
}

// writerConn is a hold's connection: a wireConn that also records each write and the goroutine
// that made it, can stop the next write at the connection until the test lets it go
// (stopNextWrite), and records its Close against the hold's writer.
type writerConn struct {
	wireConn
	// writerDone is the hold's done, closed once its writer has exited.
	writerDone <-chan struct{}
	// The fields below are guarded by wireConn's lock.
	writes []connWrite
	gate   chan struct{}
	gated  chan struct{}
	closed bool
	// closedWhileWriting is set by a Close that came before the hold's writer had exited.
	closedWhileWriting bool
}

func (c *writerConn) Write(p []byte) (int, error) {
	goroutine := currentGoroutine()
	c.mu.Lock()
	gate, gated := c.gate, c.gated
	c.gate, c.gated = nil, nil
	c.mu.Unlock()
	if gate != nil {
		close(gated)
		<-gate
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes = append(c.writes, connWrite{goroutine: goroutine, bytes: bytes.Clone(p), afterClose: c.closed})
	return c.wire.Write(p)
}

func (c *writerConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.writerDone:
	default:
		c.closedWhileWriting = true
	}
	c.closed = true
	return nil
}

// stopNextWrite holds the connection's next write until letGo is called; waiting is closed once
// that write has reached the connection. A test that fails first lets it go in its cleanup, which
// runs before the hold's stopWriting, so the writer is never left stopped there.
func (c *writerConn) stopNextWrite(t *testing.T) (waiting <-chan struct{}, letGo func()) {
	gate, gated := make(chan struct{}), make(chan struct{})
	c.mu.Lock()
	c.gate, c.gated = gate, gated
	c.mu.Unlock()
	letGo = sync.OnceFunc(func() { close(gate) })
	testcleanup.Add(t, letGo)
	return gated, letGo
}

func (c *writerConn) taken() []connWrite {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.writes)
}

// awaitWrites waits until the connection has taken n writes, the upgrade's answer among them.
func (c *writerConn) awaitWrites(t *testing.T, what string, n int) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		taken := len(c.taken())
		return fmt.Sprintf("%d writes", taken), taken >= n
	})
}

// currentGoroutine names the calling goroutine as the first line of its stack does: "goroutine 7".
func currentGoroutine() string {
	stack := make([]byte, 64)
	stack = stack[:runtime.Stack(stack, false)]
	name, _, _ := bytes.Cut(stack, []byte(" ["))
	return string(name)
}

// recordedHold is a handHold for the rig's room over a writerConn, with the frames the test wrote
// named, by which a failure names what the connection took.
type recordedHold struct {
	handHold
	wire  *writerConn
	names map[string][]byte
}

// newRecordedHold is a hold for rig's room whose connection has taken the upgrade's answer.
func newRecordedHold(t *testing.T, rig *storeHoldRig) *recordedHold {
	t.Helper()
	wire := &writerConn{wireConn: wireConn{mu: &sync.Mutex{}, wire: &bytes.Buffer{}}}
	socket := &recordedHold{
		handHold: newHandHold(t, rig.service, rig.artifactID, wire),
		wire:     wire,
		names:    map[string][]byte{"the upgrade's answer": upgradeAnswer},
	}
	wire.writerDone = socket.hold.done
	return socket
}

// frame names frame for the failures and returns it.
func (s *recordedHold) frame(name string, frame []byte) []byte {
	s.names[name] = frame
	return frame
}

// write writes p through the wrapper, as ygo does, which takes every byte.
func (s *recordedHold) write(t *testing.T, p []byte) {
	t.Helper()
	if n, err := s.conn.Write(p); n != len(p) || err != nil {
		t.Fatalf("a write of %d bytes answered %d, %v; want every byte taken", len(p), n, err)
	}
}

// requireWrites fails the test unless the connection has taken exactly want, one whole frame a
// write, in order, and returns what it took.
func (s *recordedHold) requireWrites(t *testing.T, where string, want ...[]byte) []connWrite {
	t.Helper()
	writes := s.wire.taken()
	if !slices.EqualFunc(writes, want, func(write connWrite, frame []byte) bool { return bytes.Equal(write.bytes, frame) }) {
		got := make([][]byte, len(writes))
		for i, write := range writes {
			got[i] = write.bytes
		}
		t.Fatalf("%s: the connection took %s, want %s", where, s.describe(got), s.describe(want))
	}
	return writes
}

func (s *recordedHold) describe(frames [][]byte) string {
	described := make([]string, 0, len(frames))
	for _, frame := range frames {
		name := fmt.Sprintf("%d bytes of no whole frame", len(frame))
		for candidate, named := range s.names {
			if bytes.Equal(frame, named) {
				name = candidate
				break
			}
		}
		described = append(described, name)
	}
	return "[" + strings.Join(described, ", ") + "]"
}

// queued is how many frames the hold's outbox holds, and whether it has written a close frame.
func (s *recordedHold) queued() (int, bool) {
	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()
	return len(s.hold.queue), s.hold.wroteClose
}

// heldSyncStep2 is the frame of ygo's answer to a page's SyncStep1, carrying text.
func heldSyncStep2(t *testing.T, room, text string) []byte {
	t.Helper()
	return serverFrame(gws.BinaryMessage, hocuspocusSyncMessage(room, syncMessageOf(ygsync.MsgSyncStep2, typedParagraph(t, text))))
}

// heldUpdate is the frame of a room update relayed to a page, carrying text.
func heldUpdate(t *testing.T, room, text string) []byte {
	t.Helper()
	return serverFrame(gws.BinaryMessage, hocuspocusSyncMessage(room, ygsync.EncodeUpdate(typedParagraph(t, text))))
}

// passingAwareness is the frame of an awareness update, long enough to take a header of four
// bytes, so a cut can fall inside its length.
func passingAwareness(room string) []byte {
	return serverFrame(gws.BinaryMessage, awarenessMessageOf(room, awarenessStates(7, 1, 1, `{"user":{"name":"`+strings.Repeat("a", 160)+`"}}`)))
}

// ygoCloseFrame is the close frame ygo writes for a cause whose close code is the
// admission-revoked one (causeClose in the pinned fork's provider/websocket/server.go).
func ygoCloseFrame() []byte {
	return serverFrame(gws.CloseMessage, gws.FormatCloseMessage(contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason))
}

// gorilla cuts a frame across writes wherever its buffer ends (outbound_frames.go), and the hold's
// writer is the one goroutine that writes the connection. So frames ygo wrote in pieces leave
// whole, once each, and from that goroutine alone: the awareness frame passes the SyncStep2 that
// waits for the store, and the SyncStep2 follows once the store holds its edit.
func TestTheHoldHasOneWriter(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	writer := rig.writerSocket(t)
	rig.holdTheStore(t)
	sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
	rig.roomHoldsUnstored(t, heldEdit)

	socket := newRecordedHold(t, rig)
	syncStep2 := socket.frame("the SyncStep2", heldSyncStep2(t, rig.artifactID, heldEdit))
	awareness := socket.frame("the awareness frame", passingAwareness(rig.artifactID))
	// Each frame is cut inside its header and inside its payload, and one write carries the
	// SyncStep2's last bytes with the awareness frame's first.
	syncHeader, awarenessHeader := frameHeaderLength(syncStep2), frameHeaderLength(awareness)
	syncMiddle := syncHeader + (len(syncStep2)-syncHeader)/2
	awarenessMiddle := awarenessHeader + (len(awareness)-awarenessHeader)/2
	for _, part := range [][]byte{
		syncStep2[:syncHeader-1],
		syncStep2[syncHeader-1 : syncMiddle],
		slices.Concat(syncStep2[syncMiddle:], awareness[:awarenessHeader-1]),
		awareness[awarenessHeader-1 : awarenessMiddle],
		awareness[awarenessMiddle:],
	} {
		socket.write(t, part)
	}
	socket.wire.awaitWrites(t, "the connection to take a frame after the upgrade's answer", 2)
	socket.requireWrites(t, "the store still held, the SyncStep2's edit unstored", upgradeAnswer, awareness)

	rig.releaseTheStore(t)
	socket.wire.awaitWrites(t, "the SyncStep2 once the store holds its edit", 3)
	if err := socket.conn.Close(); err != nil {
		t.Fatalf("close the socket's connection: %v", err)
	}
	writes := socket.requireWrites(t, "the store let go and the connection closed", upgradeAnswer, awareness, syncStep2)

	test := currentGoroutine()
	if writes[0].goroutine != test {
		t.Fatalf("the upgrade's answer was written by %s, want the test's %s, which wrote it", writes[0].goroutine, test)
	}
	holdWriter := writes[1].goroutine
	if holdWriter == test {
		t.Fatalf("the test's goroutine (%s) wrote a frame to the connection: a write through the wrapper reached it itself", test)
	}
	for i, write := range writes[1:] {
		if write.goroutine != holdWriter {
			t.Fatalf("frame %d was written by %s and frame 1 by %s: the connection has more than one writer", i+1, write.goroutine, holdWriter)
		}
	}
}

// A close frame leaves at once, ahead of the frames that wait for the store, and those frames are
// owed to no one: the socket is closing. After a close the writer lets nothing out that a later
// frame could mark, so what it could still write is read off its outbox.
func TestACloseWhileFramesAreHeld(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	writer := rig.writerSocket(t)
	rig.holdTheStore(t)
	sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
	rig.roomHoldsUnstored(t, heldEdit)

	socket := newRecordedHold(t, rig)
	socket.write(t, socket.frame("the first Update", heldUpdate(t, rig.artifactID, heldEdit)))
	socket.write(t, socket.frame("the second Update", heldUpdate(t, rig.artifactID, secondHeldEdit)))
	// The awareness frame leaves ahead of the two Updates only while both are held.
	awareness := socket.frame("the awareness frame", passingAwareness(rig.artifactID))
	socket.write(t, awareness)
	socket.wire.awaitWrites(t, "the awareness frame to pass the held Updates", 2)
	socket.requireWrites(t, "two Updates held", upgradeAnswer, awareness)

	closing := socket.frame("ygo's close frame", ygoCloseFrame())
	socket.write(t, closing)
	socket.wire.awaitWrites(t, "the close frame while the store is still held", 3)
	socket.requireWrites(t, "the close frame written while the Updates were held", upgradeAnswer, awareness, closing)
	if queued, wroteClose := socket.queued(); queued != 0 || !wroteClose {
		t.Fatalf("once the close frame went out the outbox holds %d frames and the close is recorded written = %t; want nothing held, so neither Update can follow the close", queued, wroteClose)
	}

	rig.releaseTheStore(t)
	if err := socket.conn.Close(); err != nil {
		t.Fatalf("close the socket's connection: %v", err)
	}
	socket.requireWrites(t, "the store let go and the connection closed", upgradeAnswer, awareness, closing)
}

// socketReadEnd is how a page's socket ended: the error its read ended with, and whether it read a
// frame carrying the held edit before that.
type socketReadEnd struct {
	err     error
	carried bool
}

// roomSocketHolds is every socket hold service has registered (holdRoomSocket).
func roomSocketHolds(service *Service) map[*storeHold]bool {
	holds := map[*storeHold]bool{}
	service.roomSockets.Range(func(key, _ any) bool {
		holds[key.(*storeHold)] = true
		return true
	})
	return holds
}

// Close returns once the hold's writer has exited, so a write already under way when it was
// called lands before it returns and nothing lands after; the frames still held are dropped, and
// a later write is refused. ygo's forced close (peer.closeConn) closes the connection with no close
// frame, on a cancel whose cause names no close code, as the API's whileCallerResolves makes when
// the caller no longer resolves.
func TestAClosedConnectionWritesNothing(t *testing.T) {
	t.Parallel()
	t.Run("the wrapper's Close", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)

		socket := newRecordedHold(t, rig)
		socket.write(t, socket.frame("the held Update", heldUpdate(t, rig.artifactID, heldEdit)))
		waiting, letGo := socket.wire.stopNextWrite(t)
		awareness := socket.frame("the awareness frame", passingAwareness(rig.artifactID))
		socket.write(t, awareness)
		testwait.Receive(t, "the writer to reach the connection with the awareness frame", waiting)

		closed := make(chan error, 1)
		go func() { closed <- socket.conn.Close() }()
		testwait.Until(t, "Close to stop the hold", func() (string, bool) {
			socket.hold.mu.Lock()
			defer socket.hold.mu.Unlock()
			return fmt.Sprintf("closed = %t", socket.hold.closed), socket.hold.closed
		})
		letGo()
		if err := testwait.Receive(t, "Close to return", closed); err != nil {
			t.Fatalf("close the socket's connection: %v", err)
		}
		select {
		case <-socket.hold.done:
		default:
			t.Fatal("Close returned while the hold's writer was still running")
		}
		writes := socket.requireWrites(t, "Close returned", upgradeAnswer, awareness)
		if late := slices.IndexFunc(writes, func(write connWrite) bool { return write.afterClose }); late >= 0 {
			t.Fatalf("write %d reached the connection after its Close", late)
		}
		socket.wire.mu.Lock()
		closedWhileWriting := socket.wire.closedWhileWriting
		socket.wire.mu.Unlock()
		if closedWhileWriting {
			t.Fatal("the connection was closed while the hold's writer was still running")
		}

		if n, err := socket.conn.Write(heldUpdate(t, rig.artifactID, secondHeldEdit)); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("a write after Close answered %d, %v; want 0, %v", n, err, net.ErrClosed)
		}
		socket.requireWrites(t, "a write came after Close", upgradeAnswer, awareness)
	})

	t.Run("ygo's forced close", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)

		// The rig's server serves a socket on a request context nothing cancels; this one cancels
		// it as whileCallerResolves does.
		cancels := make(chan context.CancelCauseFunc, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, closeConnection := context.WithCancelCause(r.Context())
			defer closeConnection(nil)
			cancels <- closeConnection
			rig.service.ServeHTTP(w, r.WithContext(ctx))
		}))
		testcleanup.Add(t, server.Close)
		before := roomSocketHolds(rig.service)
		reader := mustDialPage(t, server.URL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		closeConnection := testwait.Receive(t, "the socket's request to reach the service", cancels)
		var hold *storeHold
		for candidate := range roomSocketHolds(rig.service) {
			if before[candidate] {
				continue
			}
			if hold != nil {
				t.Fatal("the service registered two socket holds for the one socket the test opened")
			}
			hold = candidate
		}
		if hold == nil {
			t.Fatal("the service registered no socket hold for the socket the test opened")
		}

		ended := make(chan socketReadEnd, 1)
		go func() {
			var carried bool
			for {
				_, message, err := reader.ReadMessage()
				if err != nil {
					ended <- socketReadEnd{err: err, carried: carried}
					return
				}
				if update, ok := syncFrameUpdate(message); ok && bytes.Contains(update, []byte(heldEdit)) {
					carried = true
				}
			}
		}()
		sendSyncStep1(t, reader, rig.artifactID)
		testwait.Until(t, "the socket's writer to hold the answer to its SyncStep1", func() (string, bool) {
			hold.mu.Lock()
			defer hold.mu.Unlock()
			held := slices.ContainsFunc(hold.queue, func(frame heldFrame) bool { return frame.class == outboundHeld })
			return fmt.Sprintf("%d frames queued, held = %t", len(hold.queue), held), held
		})

		closeConnection(nil)
		end := testwait.Receive(t, "the page's socket to end", ended)
		// The connection is closed only by socketEndConn.Close, so a page that has read the end
		// finds the writer gone once Close waits for it.
		select {
		case <-hold.done:
		default:
			t.Fatal("the page read its socket's end while the hold's writer was still running")
		}
		var closeErr *gws.CloseError
		if errors.As(end.err, &closeErr) && closeErr.Code != gws.CloseAbnormalClosure {
			t.Fatalf("the page read a close frame (%v); ygo's forced close sends none", end.err)
		}
		if end.carried {
			t.Fatal("the page read the held answer to its SyncStep1 before its socket ended, the store still held")
		}
		// ygo's own wrapper is out of reach; one over the same hold makes the same Write.
		after := &socketEndConn{Conn: hold.conn, end: hold.end, hold: hold}
		if n, err := after.Write(heldUpdate(t, rig.artifactID, secondHeldEdit)); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("a write after ygo's forced close answered %d, %v; want 0, %v", n, err, net.ErrClosed)
		}
	})
}

// A frame whose room this process no longer holds may carry an edit the store will never hold, so
// the hold drops it and closes the socket with the admission-revoked code, on which the page
// reconnects. The frame waits behind a write stopped at the connection while the room is evicted,
// so the writer reaches it only once the room has gone.
func TestAnEvictedRoomDropsItsHeldFrames(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	writer := rig.writerSocket(t)
	socket := newRecordedHold(t, rig)
	// The hold keeps the room instance its first held frame waited on, so a room reloaded under
	// the name after the eviction is another instance, which the hold refuses as it refuses none.
	first := socket.frame("the SyncStep2 sent before the eviction", heldSyncStep2(t, rig.artifactID, "before the eviction"))
	socket.write(t, first)
	socket.wire.awaitWrites(t, "the first SyncStep2 while the store is free", 2)

	rig.holdTheStore(t)
	sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
	rig.roomHoldsUnstored(t, heldEdit)
	waiting, letGo := socket.wire.stopNextWrite(t)
	awareness := socket.frame("the awareness frame", passingAwareness(rig.artifactID))
	socket.write(t, awareness)
	testwait.Receive(t, "the writer to reach the connection with the awareness frame", waiting)
	held := socket.frame("the held Update", heldUpdate(t, rig.artifactID, heldEdit))
	socket.write(t, held)

	evicted := make(chan error, 1)
	go func() { evicted <- rig.service.srv.CloseRoom(rig.artifactID, true) }()
	// ygo's close flushes the room's persistence before it lets the room go, which the store's
	// hold stops.
	rig.releaseTheStore(t)
	if err := testwait.Receive(t, "the room's close to return", evicted); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	letGo()
	testwait.Until(t, "the hold to close the socket or let the held Update out", func() (string, bool) {
		if socket.own.Err() != nil {
			return "the socket is closed", true
		}
		if slices.ContainsFunc(socket.wire.taken(), func(write connWrite) bool { return bytes.Equal(write.bytes, held) }) {
			return "the held Update went out", true
		}
		return "neither yet", false
	})
	socket.requireWrites(t, "the room evicted", upgradeAnswer, first, awareness)
	var revoked holdRevoked
	if cause := context.Cause(socket.own); !errors.As(cause, &revoked) {
		t.Fatalf("the socket ended with cause %v, want the hold's revoke", cause)
	}
	if code, _ := revoked.CloseCode(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the hold's revoke closes with %d, want %d", code, contracts.DocumentAdmissionRevokedCloseCode)
	}
	if queued, _ := socket.queued(); queued != 0 {
		t.Fatalf("the hold closed the socket with %d frames still queued; want the held Update dropped", queued)
	}

	// ygo answers the cancel with its close frame, which the dropped Update does not follow.
	closing := socket.frame("ygo's close frame", ygoCloseFrame())
	socket.write(t, closing)
	socket.wire.awaitWrites(t, "ygo's close frame", 4)
	socket.requireWrites(t, "ygo closed the socket", upgradeAnswer, first, awareness, closing)
}
