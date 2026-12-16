package docs

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"time"
)

// A document socket receives no frame holding an edit the store does not hold yet. ygo relays a
// peer's update to the room's other peers as soon as the room applies it, and answers a SyncStep1
// from the room's own state, so without this hold a page could read an edit that a failed append
// then takes away again - and a page that saw it would drop its own saved copy of it.
//
// The hold is the socket's writer. ygo's writer goroutine and gorilla's WriteControl both write
// through socketEndConn (socket_end.go), the one place Dispatch sees every byte ygo writes to a
// peer, so that is where the frames are taken: Write parses them (outbound_frames.go), copies each
// whole frame into this outbox and returns at once, and holdWriter, one goroutine per socket, is
// the only writer of the connection underneath. Nothing ygo does waits for the store: the socket's
// read loop goes on taking the page's edits while its frames wait here.
//
// What waits is a frame carrying the document's text, a SyncStep2 or an Update
// (outboundHeld). Before it goes out, holdWriter takes the room's snapshot of the updates the
// room holds and the store does not (unstoredSnapshot) and waits for every one of them to be
// appended (awaitAppended). The frame was built before that snapshot, so the snapshot lists every
// unstored update the frame can hold; it may list more, which delays the frame and never lets it
// out early.
//
// One snapshot covers a batch. Just before it takes the snapshot, the writer notes the outbox's
// tail, the last frame queued at that moment: ygo built every frame up to that tail before the
// snapshot, so once the snapshot's updates are appended every one of those frames may go out. A
// burst of frames therefore waits for one store, not one each, and the number of snapshots a
// second follows the store's rate rather than ygo's frame rate.
//
// An awareness frame carries no document text (spec R4), and a websocket ping or pong carries
// none either, so each goes out at once even while an earlier frame waits. A websocket close frame
// goes out ahead of everything and the rest of the outbox is dropped: a socket being closed is
// owed no more of the document. Every other frame - a SyncStep1, an auth answer, a SyncStatus, a
// stateless message, a Hocuspocus close - keeps its place behind the frames held in front of it,
// so a page never reads them out of order.
//
// Lock order. ygo's writer goroutine, inside socketEndConn.Write, takes this outbox's mutex alone
// and waits for holdWriter at no point, so no Dispatch lock is ever held waiting on a socket's
// writer. holdWriter holds no lock while it snapshots or writes. Its unstoredSnapshot takes, in
// this order: the room rendering's deliver lock (roomRendering.drain), the update log's own mutex
// (crdt.UpdateLog.Drain), then, inside takeEntries, the room's state.mu through lockState - from
// classifyDrained's parked bytes and from scheduleSettle's arming, with observeAskBlocksForUpdate
// - and roomInstance.unstoredMu last. It never takes the room's crdt.Doc lock. Code that holds
// state.mu may call into ygo, which enqueues to a peer and at most reaches socketEndConn.Write,
// which takes the outbox mutex alone, so no cycle forms.

// storeHold is one document socket's outbox and its writer.
type storeHold struct {
	// service is the service serving the socket, nil for a connection built with no service
	// behind it, which only tests of the socket's connection build: such a connection has no room
	// whose store a frame could wait for, so every frame goes out as it comes.
	service *Service
	room    string
	end     *socketEnd
	// connection is the socket's state, which a close reaches the socket by
	// (cancelRoomSockets).
	connection *connectionState
	// conn is the connection underneath: the one the websocket upgrade hijacked.
	conn net.Conn

	mu sync.Mutex
	// upgraded is set by the first write, the upgrade's 101 answer, which goes straight to the
	// connection on the upgrade's own goroutine before any frame is queued.
	upgraded bool
	parser   outboundFrames
	queue    []heldFrame
	// bytes is what the queue holds, against the socket's bound (Service.heldFrameBound).
	bytes int
	// queued counts the frames ever queued, which numbers them: a snapshot covers every frame
	// queued up to the number it read here (clearedThrough).
	queued         uint64
	clearedThrough uint64
	// instance is the room instance the first snapshot resolved. ygo closes a room's peers when
	// it evicts the room, so a socket belongs to one instance, and another instance means the
	// room this socket joined has gone.
	instance *roomInstance
	// deadline is the deadline ygo set last (socketEndConn.SetWriteDeadline), which gorilla sets
	// for a close frame's write; a data frame's own deadline is armed from its write's start.
	deadline time.Time
	// failed is the error that ended the writer, which ygo's next write is answered with, so ygo
	// stops writing.
	failed error
	// wroteClose is set once the close frame has gone out: every frame after it is dropped.
	wroteClose bool
	// overflowed is set once a frame would have taken the outbox past its bound: the socket is
	// closing, and every frame ygo writes it from then on but the close is refused.
	overflowed bool
	closed     bool
	started    bool
	woken      chan struct{}
	stop       chan struct{}
	done       chan struct{}
	// release forgets this socket where the service holds it (holdRoomSocket).
	release func()
}

// heldFrame is one frame waiting in the outbox: its bytes, its class, the number that orders it
// against a snapshot's tail, and when it was queued, which its store's limit runs from.
type heldFrame struct {
	outboundFrame
	number   uint64
	queuedAt time.Time
}

func newStoreHold(service *Service, room string, connection *connectionState, end *socketEnd, conn net.Conn) *storeHold {
	return &storeHold{
		service:    service,
		room:       room,
		connection: connection,
		end:        end,
		conn:       conn,
		woken:      make(chan struct{}, 1),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
}

// write takes the bytes ygo wrote: it parses them into whole frames, queues each one and wakes
// the writer. It takes no lock but the outbox's and waits for the writer at no point. It answers
// the error the writer failed with, so ygo stops writing to a socket whose writer has gone, and
// net.ErrClosed once the connection has closed.
//
// A frame that would take the outbox past its bound (Service.heldFrameBound) drops what the
// outbox holds and closes the socket: a socket whose page reads more slowly than its room's store
// takes edits would otherwise make the server hold every frame of its room for it. A close frame
// is never refused, so the close this makes still goes out.
func (h *storeHold) write(p []byte) error {
	h.mu.Lock()
	switch {
	case h.closed:
		h.mu.Unlock()
		return net.ErrClosed
	case h.failed != nil:
		failed := h.failed
		h.mu.Unlock()
		return failed
	}
	queuedAt := time.Now()
	bound := h.heldFrameBound()
	over := false
	for _, frame := range h.parser.take(p) {
		if frame.class != outboundClose && (h.overflowed || h.bytes+len(frame.bytes) > bound) {
			over = over || !h.overflowed
			h.overflowed = true
			h.dropQueueLocked()
			continue
		}
		h.queued++
		h.bytes += len(frame.bytes)
		h.queue = append(h.queue, heldFrame{outboundFrame: frame, number: h.queued, queuedAt: queuedAt})
	}
	if !h.started && len(h.queue) > 0 {
		h.started = true
		go h.run()
	}
	h.mu.Unlock()
	if over {
		h.logTo().Warn("dispatch: a document socket's frames waiting for the store passed its bound; closing the socket",
			"room", h.room, "bound_bytes", bound)
		h.closeSocket("the frames this document socket holds for the store passed its bound")
	}
	h.wake()
	return nil
}

func (h *storeHold) heldFrameBound() int {
	if h.service == nil {
		return heldFrameBytes
	}
	return h.service.heldFrameBound()
}

// drop takes the frame numbered number out of the outbox unwritten.
func (h *storeHold) drop(number uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeLocked(number)
}

// takeUpgrade answers whether this write is the connection's first, the upgrade's 101 answer,
// which goes to the connection as it is: it is no frame, and it is written before the writer
// starts.
func (h *storeHold) takeUpgrade() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.upgraded {
		return false
	}
	h.upgraded = true
	return true
}

// noteDeadline keeps the deadline ygo set, which no longer reaches the connection: the writer
// arms each data frame's own deadline as it writes it, and uses this one for the close frame
// gorilla sets it for.
func (h *storeHold) noteDeadline(t time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.deadline = t
}

func (h *storeHold) wake() {
	select {
	case h.woken <- struct{}{}:
	default:
	}
}

// stopWriting ends the writer, drops the outbox and the parser's partial frame, and returns once
// the writer has exited. The connection is closed by its caller (socketEndConn.Close), which ends
// a write already under way.
func (h *storeHold) stopWriting() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		<-h.done
		return
	}
	h.closed = true
	h.dropQueueLocked()
	h.parser.reset()
	started := h.started
	// A write under way to a page that has stopped reading would otherwise end only at its own
	// deadline, minutes away: the writer is waited for below, and the connection is closed only
	// after that (socketEndConn.Close).
	_ = h.conn.SetWriteDeadline(time.Now())
	h.mu.Unlock()
	close(h.stop)
	if h.release != nil {
		h.release()
	}
	if started {
		<-h.done
	}
}

func (h *storeHold) dropQueueLocked() {
	h.queue, h.bytes = nil, 0
}

// run is holdWriter, the connection's one writer: it writes each frame once the store holds what
// that frame can carry, and ends with the connection.
func (h *storeHold) run() {
	defer close(h.done)
	for {
		frame, ok := h.next()
		if !ok {
			return
		}
		if frame.class == outboundHeld && frame.number > h.cleared() {
			// A socket that has ended is owed nothing but its close frame, so a held frame is
			// dropped rather than waited for.
			if h.end.refusesMessage() {
				h.drop(frame.number)
				continue
			}
			if !h.awaitStore(frame) {
				return
			}
			continue
		}
		if !h.send(frame) {
			return
		}
	}
}

// next waits for the frame the writer writes next and answers false once the connection has
// closed: a close frame wherever it stands, else the frame at the head, unless that frame waits
// for the store, in which case the first awareness frame, ping or pong behind it.
func (h *storeHold) next() (heldFrame, bool) {
	for {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return heldFrame{}, false
		}
		frame, ok := h.pickLocked()
		h.mu.Unlock()
		if ok {
			return frame, true
		}
		select {
		case <-h.stop:
			return heldFrame{}, false
		case <-h.woken:
		}
	}
}

func (h *storeHold) pickLocked() (heldFrame, bool) {
	for _, frame := range h.queue {
		if frame.class == outboundClose {
			return frame, true
		}
	}
	if len(h.queue) == 0 {
		return heldFrame{}, false
	}
	head := h.queue[0]
	if head.class != outboundHeld || head.number <= h.clearedThrough {
		return head, true
	}
	for _, frame := range h.queue[1:] {
		if frame.class == outboundOvertaking {
			return frame, true
		}
	}
	return head, true
}

func (h *storeHold) cleared() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clearedThrough
}

// send writes one frame and answers whether the writer goes on. A frame the socket's end no
// longer admits is dropped (socketEnd.admits): once the socket has ended it is owed nothing but
// its close frame. A write that fails or passes its deadline closes the socket.
func (h *storeHold) send(frame heldFrame) bool {
	h.mu.Lock()
	h.removeLocked(frame.number)
	wroteClose, deadline := h.wroteClose, h.deadline
	h.mu.Unlock()
	if wroteClose || !h.end.admitFrame(frame.bytes[0]) {
		return true
	}
	if frame.class != outboundClose {
		// The span ygo arms on each write of its own, from this write's start.
		deadline = time.Now().Add(h.writeTimeout())
	}
	// The deadline is armed under the outbox's mutex, where stopWriting marks the connection
	// closed and moves the deadline to now: a write armed before that ends at once, and none is
	// armed after it.
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	err := h.conn.SetWriteDeadline(deadline)
	h.mu.Unlock()
	if err != nil {
		h.fail(err, "arm the deadline on a document frame")
		return false
	}
	if _, err := h.conn.Write(frame.bytes); err != nil {
		if h.isClosed() {
			return false
		}
		h.fail(err, "write a document frame")
		return false
	}
	if frame.class == outboundClose {
		h.mu.Lock()
		h.wroteClose = true
		h.dropQueueLocked()
		h.mu.Unlock()
	}
	return true
}

func (h *storeHold) isClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}
func (h *storeHold) writeTimeout() time.Duration {
	if h.service == nil {
		return peerWriteTimeout
	}
	return h.service.srv.PeerWriteTimeout
}

func (h *storeHold) removeLocked(number uint64) {
	for i, queued := range h.queue {
		if queued.number != number {
			continue
		}
		h.bytes -= len(queued.bytes)
		h.queue = append(h.queue[:i], h.queue[i+1:]...)
		return
	}
}

// awaitStore waits until the store holds every update the room held unstored when frame reached
// the head, and then clears every frame queued by that moment to go out. While it waits it writes
// the awareness frames, the pings and the pongs that arrive, and the close frame if one does. It
// answers false once the writer is to stop.
//
// A room this process no longer holds, a store that does not append within the socket's delivery
// limit of the frame's queueing, and a room that failed before it appended each close the socket
// with the admission-revoked code and drop what it held: no page may read an edit that the store
// will never hold.
func (h *storeHold) awaitStore(frame heldFrame) bool {
	if h.service == nil {
		h.clear(h.tail())
		return true
	}
	live := h.service.srv.GetDoc(h.room)
	instance := h.service.instanceOf(live)
	if live == nil || instance == nil || !h.sameInstance(instance) {
		h.closeSocket("the room this document socket joined has gone")
		return true
	}
	// The tail is read before the snapshot: a commit is logged before ygo relays it, so every
	// frame queued by now holds only commits the snapshot's drain of the log will find, where a
	// frame queued after the drain could hold a commit it missed.
	tail := h.tail()
	classes := h.service.unstoredSnapshot(h.room, live)
	if len(classes) == 0 {
		h.clear(tail)
		return true
	}
	ctx, cancel := context.WithDeadline(context.Background(), frame.queuedAt.Add(h.deliveryLimit()))
	defer cancel()
	stored := make(chan storeVerdict, 1)
	go func() {
		appended, err := awaitAppended(ctx, instance, classes)
		stored <- storeVerdict{appended: appended, err: err}
	}()
	for {
		select {
		case verdict := <-stored:
			switch {
			case verdict.err != nil:
				h.cancelRoom("a document room's store did not take an edit in time")
			case !verdict.appended:
				h.cancelRoom("a document room failed before its store took an edit")
			default:
				h.clear(tail)
			}
			return true
		case <-h.stop:
			return false
		case <-h.woken:
			if !h.drainPassing() {
				return true
			}
		}
	}
}

// storeVerdict is what one wait for the store answered: whether it holds the room's updates, and
// the error of a wait that ended before it knew.
type storeVerdict struct {
	appended bool
	err      error
}

// drainPassing writes the frames that pass a held frame while the store is awaited: a close frame
// first, after which the batch is over, then every awareness frame, ping and pong queued. It
// answers whether the wait goes on.
func (h *storeHold) drainPassing() bool {
	for {
		h.mu.Lock()
		var next heldFrame
		var found bool
		for _, frame := range h.queue {
			if frame.class == outboundClose || frame.class == outboundOvertaking {
				next, found = frame, true
				break
			}
		}
		h.mu.Unlock()
		if !found {
			return true
		}
		if !h.send(next) || next.class == outboundClose {
			return false
		}
	}
}

// sameInstance reports whether instance is the one this socket's first snapshot resolved, and
// takes it where none is kept yet.
func (h *storeHold) sameInstance(instance *roomInstance) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.instance == nil {
		h.instance = instance
	}
	return h.instance == instance
}

// tail is the number of the last frame queued now: every frame up to it was built before the
// snapshot this call is part of.
func (h *storeHold) tail() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.queued
}

// clear lets every frame queued through number go out under one snapshot.
func (h *storeHold) clear(number uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if number > h.clearedThrough {
		h.clearedThrough = number
	}
}

func (h *storeHold) deliveryLimit() time.Duration {
	if h.service == nil {
		return documentStoreDeliveryLimit
	}
	return h.service.storeDeliveryBound()
}

// fail records the error ygo's next write is answered with, drops what the outbox holds and
// closes the socket.
func (h *storeHold) fail(err error, what string) {
	h.mu.Lock()
	if h.failed == nil {
		h.failed = err
	}
	h.dropQueueLocked()
	h.mu.Unlock()
	h.logTo().Warn("dispatch: a document socket's writer failed; closing the socket", "room", h.room, "doing", what, "error", LoggedError(err))
	h.closeSocket("a write to this document socket failed")
}

// closeSocket closes this socket alone with the admission-revoked code, on which the page's
// provider reconnects, and drops what it held.
func (h *storeHold) closeSocket(reason string) {
	h.mu.Lock()
	h.dropQueueLocked()
	h.mu.Unlock()
	if h.connection == nil || h.connection.admission == nil {
		return
	}
	h.connection.admission.cancel(holdRevoked{reason: reason})
}

// cancelRoom closes every admitted socket of the room, this one among them: an edit the store
// does not hold was on its way to each of them.
func (h *storeHold) cancelRoom(reason string) {
	h.mu.Lock()
	h.dropQueueLocked()
	h.mu.Unlock()
	h.logTo().Warn("dispatch: closing a document room's sockets before any of them receives an edit the store does not hold",
		"room", h.room, "reason", reason)
	if h.service == nil {
		h.closeSocket(reason)
		return
	}
	h.service.cancelRoomSockets(h.room, func(*connectionState) error { return holdRevoked{reason: reason} })
}

func (h *storeHold) logTo() *slog.Logger {
	if h.service == nil {
		return logTo(nil)
	}
	return h.service.log()
}
