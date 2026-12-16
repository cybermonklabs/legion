package docs

import (
	"context"
	"net"
	"sync"
	"time"

	gws "github.com/gorilla/websocket"
)

// A document socket ends in one of four ways, each of which ends a context: a re-check's revoke
// and a schema switch cancel the socket's own context (revokeUnless, CloseDocumentSockets), and
// the API's heartbeat cancels the request's context when the credential the socket was opened with
// expires (whileCallerResolves, errCredentialExpired, which closes with the admission-revoked code
// too) or no longer resolves (which closes with no frame). From that moment the page is owed no
// more of the document, and the room takes nothing more from it. ygo acts on the end from the
// socket's context watcher (the pinned fork's provider/websocket/server.go, ServeHTTP), a
// goroutine the cancel only wakes: from closeForCause on it queues the peer nothing more and drops
// what the peer sends, but until the watcher runs the room's broadcast goes on writing every
// update to the socket, and ygo's read loop goes on reading what the page sends. The room refuses
// an update it reads once the socket's own context has ended (refuseClosedSocket), but it applies
// and relays the page's awareness, and the request's end reaches the socket's own context in the
// request's cancel only where every context between them is one of the standard library's.
//
// ygo offers no hook on what it writes to a peer or reads from one, so the socket's end is kept
// on the connection the websocket upgrade hijacks, where the awareness filter already reads what
// the page sends (awareness_limit.go): socketEnd decides, under its own lock, each frame ygo
// writes and each message the page sends, and reads both contexts as it decides. A cancel sets
// its own context's error before it returns. Reading the request's context observes the API's
// cancel synchronously when that context delegates Err to the cancelled context, or cancellation
// reaches it entirely through contexts visible to the standard library. A child below a context
// that hides values can learn of cancellation only from a goroutine; reading the request's
// context directly avoids that delay between the request and the socket's own context.

// socketEnd is one document socket's end, as its writer keeps it: once own or request has ended,
// the connection lets out only a close frame, and ygo applies no message the page completes from
// then on, whenever it began.
//
// Writes: the socket's writer asks it for each whole frame as it writes that frame (storeHold,
// store_hold.go), not as ygo queues it. Before the end every frame goes out. After it, only a
// close frame does, and every other frame still queued - a room update, an awareness message, a
// sync answer, a ping - is dropped whole and never reaches the connection. The write that carried
// such a frame was answered as written when ygo made it, so gorilla and ygo go on to the close as
// they would have. The connection's first write is the upgrade's 101 answer, which the upgrader
// makes in one write before any frame (processHeaderConn reads the same), and goes out as it is.
//
// Reads: the awareness filter asks it twice for each message the page sends (refusesMessage).
// It asks as each data frame arrives that could begin a message of gorilla's, whatever message the
// filter holds open, and a message begun after the end reaches ygo as nothing at all
// (awareness_limit.go, readFrame). And it asks at each message's completion: the filter takes the
// last byte of the message's final frame off the page before it asks, and hands that byte to ygo
// only if the socket has not ended (awareness_limit.go, Read). So a message the page began before
// the end and completes after it - its first bytes passed to gorilla, or held by the filter - is
// never applied either: gorilla never holds it whole.
type socketEnd struct {
	// own is the socket's own context, which ygo serves it on and a revoke or a schema switch
	// cancels; request is the request's context as ServeHTTP received it, which the API cancels.
	own, request context.Context
	mu           sync.Mutex
	// ended is set by the first decision that finds either context ended.
	ended bool
	// frames counts the frames that went out, and framesBeforeEnd is that count when the end was
	// first seen: every frame counted before it was decided before the cancel, and every frame
	// after it is the end's to answer for, so a test reads that boundary here rather than off a
	// clock (framesWrittenBeforeEnd).
	frames          int
	framesBeforeEnd int
}

// newSocketEnd is the end of the socket served on own, a child of request.
func newSocketEnd(own, request context.Context) *socketEnd {
	return &socketEnd{own: own, request: request}
}

// noteEnd marks the socket ended once either context has, keeping the count of the frames let
// out before; e.mu is held. A decision that found both contexts live was taken before either
// cancel, so the frames counted when the end is first seen are exactly those.
func (e *socketEnd) noteEnd() {
	if !e.ended && (e.own.Err() != nil || e.request.Err() != nil) {
		e.ended = true
		e.framesBeforeEnd = e.frames
	}
}

// framesWrittenBeforeEnd is how many frames the connection had let out when the socket ended, and
// whether it has.
func (e *socketEnd) framesWrittenBeforeEnd() (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.framesBeforeEnd, e.ended
}

// refusesMessage answers whether a message the page begins, or completes, from now on is to reach
// ygo as nothing: it is once the socket has ended. The awareness filter asks it as each message
// begins (readFrame) and as each completes (Read).
func (e *socketEnd) refusesMessage() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.ended
}

// admitFrame decides the frame whose first byte is first, as the socket's writer writes it, and
// counts the frame it admits. A frame it refuses is dropped whole: it never reaches the
// connection.
func (e *socketEnd) admitFrame(first byte) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	if !e.admits(first) {
		return false
	}
	e.frames++
	return true
}

// admits decides the frame whose header begins with first: every frame before the end, and after
// it a close frame alone.
func (e *socketEnd) admits(first byte) bool {
	return !e.ended || first&0x0f == gws.CloseMessage
}

// socketEndConn is a document socket's connection under ygo's writes: every write but the
// upgrade's answer goes to the socket's outbox, which its one writer takes the frames from once
// the store holds what each can carry (store_hold.go). ygo writes from one goroutine at a time
// and gorilla serialises that writer against WriteControl, so the frames arrive here in the
// order they go out.
type socketEndConn struct {
	net.Conn
	end  *socketEnd
	hold *storeHold
}

func (c *socketEndConn) Write(p []byte) (int, error) {
	if c.hold == nil || c.hold.takeUpgrade() {
		return c.Conn.Write(p)
	}
	if err := c.hold.write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// SetWriteDeadline keeps the deadline ygo set and does not reach the connection: ygo arms it
// before a write this connection only queues, and the socket's writer arms each write of its own
// (storeHold.send).
func (c *socketEndConn) SetWriteDeadline(t time.Time) error {
	if c.hold == nil {
		return c.Conn.SetWriteDeadline(t)
	}
	c.hold.noteDeadline(t)
	return nil
}

// Close stops the socket's writer, drops what it held and closes the connection underneath; it
// returns once that writer has exited, so nothing of the document reaches the connection after
// it. This covers ygo's forced close, which closes the connection with no close frame
// (peer.closeConn): nothing queued before it is written after it.
func (c *socketEndConn) Close() error {
	if c.hold != nil {
		c.hold.stopWriting()
	}
	return c.Conn.Close()
}
