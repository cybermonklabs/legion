// Package docstest speaks the Hocuspocus websocket sync that docs.Service.ServeHTTP serves,
// writes the deep trees a crafted client sends, builds the load harness's spec, holds the
// whole-view backlink count refs.BacklinkCounts is held to (ViewBacklinkCountSQL) and shuts a
// document service down through the shared wait, for Dispatch tests in more than one package. It
// is an ordinary package rather than a _test.go file because api, docs, pmdoc and refs cannot
// import one another's test helpers, and it imports none of them.
package docstest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/crafted"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The Hocuspocus message kinds a Peer reads and writes: the outer type after the document's name.
const (
	messageSync      = 0
	messageAwareness = 1
	messageAuth      = 2
)

// The auth message's sub-kinds: the client's token, and the room's two answers to it.
const (
	authToken            = 0
	authPermissionDenied = 1
	authAuthenticated    = 2
)

// Peer is a writable connection to a document's room that behaves as a browser's provider does: it
// asks the room for the document with a sync step 1 of its own as it connects, applies every sync
// message the room sends to Doc, answers the room's sync step 1, and sends the updates its own
// transactions make. The room sends its document only in answer to a peer's sync step 1, as the
// Yjs and Hocuspocus servers do, so a peer that asked for nothing would hold none of it. It keeps
// the awareness states the room sends it, and can announce awareness states and authenticate as a
// provider does.
type Peer struct {
	// Doc is the peer's copy of the document. The peer's reader applies the room's updates to it.
	Doc *crdt.Doc
	// Answers carries the whole of each answer the room makes to a sync step 1, once Doc holds
	// it: the room answers with Update frames of up to 64 KiB each and then one sync step 2
	// carrying only what no Update could (cybermonklabs/ygo: stateFrameBytes,
	// provider/websocket/peer.go; EncodeSyncStep2Split, sync/sync.go), and what arrives here is
	// those frames merged, which is byte for byte what the one sync step 2 of before carried.
	// An answer that arrives while sixteen are waiting to be read is dropped.
	Answers <-chan []byte
	// Awareness carries the entries of each awareness update the room sends, in order, once
	// AwarenessStates holds them. One that arrives while sixty-four are waiting to be read is
	// dropped; AwarenessStates, WaitForAwareness and AwaitAwareness miss none.
	Awareness <-chan []AwarenessEntry
	// Ended is closed once the connection has ended and the reader has stopped.
	Ended <-chan struct{}
	// UpgradeHeader is the header of the room's answer to the websocket upgrade.
	UpgradeHeader http.Header

	artifactID string
	connection *gws.Conn
	// writes holds one write at a time: gorilla/websocket panics on two writes at once, and the
	// reader answers the room's sync step 1 while a test sends.
	writes sync.Mutex
	// auth carries the room's answers to Authenticate and AwaitAuthentication.
	auth chan authReply
	// asked is how many sync step 1 messages the peer has sent whose answer has not yet ended:
	// Write counts each, the dial's own ask and AskForDocument's among them, and the reader takes
	// one off at each sync step 2, never going below zero. Write runs on the test's goroutine and
	// on the reader's, so it is atomic.
	asked atomic.Int64
	// answering is the reader's own: the Update frames of the answer it is reading, merged into
	// the sync step 2 that ends that answer (applySync). The reader keeps an Update here only
	// while asked is above zero; one that arrives with no sync step 1 outstanding, such as an edit
	// the room relays from another peer, is applied to Doc and not kept, so a peer that lives long,
	// such as a load driver's typist (loadtest/browsertype), does not keep every relayed edit.
	// Nothing else touches it.
	answering [][]byte
	// mu guards the fields below it.
	mu sync.Mutex
	// awareness is every client the room has sent a state of, a client that left included, as
	// y-protocols folds the updates (foldAwareness).
	awareness map[uint64]AwarenessEntry
	// awarenessChanged is closed, and replaced, each time awareness changes. WaitForAwareness
	// waits on it.
	awarenessChanged chan struct{}
	// clocks is the clock of the last state SetAwareness sent for each client.
	clocks map[uint64]uint64
	scope  string
	// endedAt, closeCode, frameCode, readErr and gaveUp are written by the reader before Ended
	// closes, and read after: frameCode by the close handler DialContext sets, which gorilla calls
	// in the reader's read. gaveUp is whether the reader stopped on a frame it could not decode or
	// apply, the socket still open, rather than on a failed read; readErr then names that frame.
	endedAt   time.Time
	closeCode int
	frameCode int
	readErr   error
	gaveUp    bool
}

// AwarenessEntry is one client's state in an awareness update: its client id, its clock, and its
// state as JSON, which is null for a client that left.
type AwarenessEntry struct {
	Client uint64
	Clock  uint64
	State  json.RawMessage
}

// Removed reports whether the entry says its client left.
func (e AwarenessEntry) Removed() bool {
	return bytes.Equal(bytes.TrimSpace(e.State), []byte("null"))
}

// authReply is the room's answer to an auth token: the scope it granted, or the reason it refused.
type authReply struct {
	granted bool
	text    string
}

// Dial connects a peer to artifactID's room at url, the document websocket's full address with its
// schema_version, with header naming the caller, starts its reader, and asks the room for what doc
// lacks. doc is the peer's copy of the document: a new one, or the copy a reconnecting browser
// kept. The room's answer arrives on Answers. The connection closes when t ends. The handshake
// carries no span of its own: the dial runs on a goroutine of its own and the test waits for its
// answer through the shared wait (testwait.Receive), so a room a loaded machine answers late still
// opens the peer, and one that never answers fails the test at the give-up naming the room's answer
// to the upgrade it waited for. The dial runs on a context t's cleanup cancels, which ends the
// handshake (DialContext), and the cleanup waits for the dial to return and closes a peer it
// opened that the test no longer waited for, so no dial outlives the test.
func Dial(t testing.TB, url string, header http.Header, artifactID string, doc *crdt.Doc) *Peer {
	t.Helper()
	type dialed struct {
		peer *Peer
		err  error
	}
	ctx, stop := context.WithCancel(context.Background())
	answered := make(chan dialed, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		peer, err := DialContext(ctx, url, header, artifactID, doc)
		answered <- dialed{peer: peer, err: err}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-returned
		// An answer the test never took, its wait having given up first.
		select {
		case late := <-answered:
			if late.peer != nil {
				late.peer.Close()
			}
		default:
		}
	})
	got := testwait.Receive(t, fmt.Sprintf("document %s's room to answer the upgrade of %s", artifactID, url), answered)
	if got.err != nil {
		// Through Fatalf, which a caller that dials again overrides to take the refusal
		// (cmd/dispatch's lenientT).
		t.Fatalf("%v", got.err)
	}
	testcleanup.Add(t, got.peer.Close)
	return got.peer
}

// DialContext is Dial for a caller that is not a test, such as a load driver: ctx alone bounds the
// connection's opening (gorilla's own 45 s handshake bound is dropped), a failure is returned, and
// the caller closes the peer. Gorilla uses ctx only for the TCP connect and its deadline, not for
// its read of the upgrade's answer, so the raw connection is closed when ctx ends while the
// handshake is under way, and left alone once it is done.
func DialContext(ctx context.Context, url string, header http.Header, artifactID string, doc *crdt.Doc) (*Peer, error) {
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	var (
		mu   sync.Mutex
		stop func() bool
	)
	dialer.NetDialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		var plain net.Dialer
		raw, err := plain.DialContext(dialCtx, network, address)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		stop = context.AfterFunc(ctx, func() { raw.Close() })
		mu.Unlock()
		return raw, nil
	}
	connection, response, err := dialer.DialContext(ctx, url, header)
	mu.Lock()
	detach := stop
	mu.Unlock()
	if detach != nil && !detach() && err == nil {
		// ctx ended as the handshake finished: its close of the raw connection already ran.
		connection.Close()
		err = fmt.Errorf("the handshake's context ended: %w", context.Cause(ctx))
	}
	if err != nil {
		if response != nil {
			// A refused handshake's response carries the server's reason in its status and body.
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			return nil, fmt.Errorf("connect a peer to document %s: %s %q: %w", artifactID, response.Status, bytes.TrimSpace(body), err)
		}
		return nil, fmt.Errorf("connect a peer to document %s: %w", artifactID, err)
	}
	answers, awareness, ended := make(chan []byte, 16), make(chan []AwarenessEntry, 64), make(chan struct{})
	peer := &Peer{
		Doc: doc, Answers: answers, Awareness: awareness, Ended: ended, UpgradeHeader: response.Header,
		artifactID: artifactID, connection: connection, auth: make(chan authReply, 4),
		awareness: make(map[uint64]AwarenessEntry), awarenessChanged: make(chan struct{}), clocks: make(map[uint64]uint64),
	}
	// Gorilla calls the close handler with the room's close frame before its read returns that
	// frame's CloseError, and never for the CloseError it makes up for a connection that dropped
	// (CloseFrame). The handler then answers the frame as gorilla's own does.
	answerClose := connection.CloseHandler()
	connection.SetCloseHandler(func(code int, text string) error {
		peer.frameCode = code
		return answerClose(code, text)
	})
	go func() {
		peer.read(answers, awareness)
		peer.endedAt = time.Now()
		close(ended)
	}()
	if err := peer.Write(ygsync.EncodeSyncStep1(doc)); err != nil {
		peer.Close()
		return nil, fmt.Errorf("ask document %s's room for the document: %w", artifactID, err)
	}
	return peer, nil
}

// Write sends syncMessage to the room as Hocuspocus carries it: the document's name, then the sync
// kind. A sync step 1 is counted before it goes (asked), so the reader keeps the Update frames of
// the answer however soon the room sends them.
func (p *Peer) Write(syncMessage []byte) error {
	if kind, _, err := ygsync.ReadSyncMessage(syncMessage); err == nil && kind == ygsync.MsgSyncStep1 {
		p.asked.Add(1)
	}
	return p.writeFrame(messageSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(syncMessage) })
}

// writeFrame sends the room one Hocuspocus frame: the document's name, kind, then what body writes.
func (p *Peer) writeFrame(kind uint64, body func(*encoding.Encoder)) error {
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(p.artifactID)
		encoder.WriteVarUint(kind)
		body(encoder)
	})
	p.writes.Lock()
	defer p.writes.Unlock()
	return p.connection.WriteMessage(gws.BinaryMessage, frame)
}

// Send runs change in one transaction on Doc and sends the room the update it made, as a keystroke
// does, returning that update.
func (p *Peer) Send(change func(*crdt.Transaction)) ([]byte, error) {
	update := Transact(p.Doc, change)
	if update == nil {
		return nil, errors.New("the peer's transaction made no update")
	}
	return update, p.Write(ygsync.EncodeUpdate(update))
}

// AskForDocument asks the room for its whole document, a sync step 1 naming no state. The room
// answers in order on this connection, and the answer arrives on Answers once Doc holds it.
func (p *Peer) AskForDocument() error {
	return p.Write(ygsync.EncodeSyncStep1(crdt.New()))
}

// SetAwareness announces client's awareness state to the room, as y-protocols encodes an update of
// one client: state is marshalled to JSON, and nil announces that client gone. Each announcement
// carries a clock one past the last this peer sent or the room sent it for client, so the room
// takes it. The room relays it to its other peers, not back to this one.
func (p *Peer) SetAwareness(client uint64, state any) error {
	encoded, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode the awareness state of client %d: %w", client, err)
	}
	p.mu.Lock()
	clock := max(p.clocks[client], p.awareness[client].Clock) + 1
	p.clocks[client] = clock
	p.mu.Unlock()
	update := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(1)
		encoder.WriteVarUint(client)
		encoder.WriteVarUint(clock)
		encoder.WriteVarString(string(encoded))
	})
	return p.writeFrame(messageAwareness, func(encoder *encoding.Encoder) { encoder.WriteVarBytes(update) })
}

// AwarenessStates is every client the room has sent this peer a state of and has not since said
// left, each with its state's JSON.
func (p *Peer) AwarenessStates() map[uint64]json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.awarenessStatesLocked()
}

func (p *Peer) awarenessStatesLocked() map[uint64]json.RawMessage {
	states := make(map[uint64]json.RawMessage, len(p.awareness))
	for client, entry := range p.awareness {
		if !entry.Removed() {
			states[client] = entry.State
		}
	}
	return states
}

// WaitForAwareness waits up to within for the awareness states the room has sent this peer
// (AwarenessStates) to satisfy holds, which it calls each time they change. It fails naming the
// states it last saw when they do not, or when the connection ends first.
// A row moved onto the shared wait calls AwaitAwareness; this form goes with its last caller.
func (p *Peer) WaitForAwareness(within time.Duration, holds func(map[uint64]json.RawMessage) bool) error {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		p.mu.Lock()
		states, changed := p.awarenessStatesLocked(), p.awarenessChanged
		p.mu.Unlock()
		if holds(states) {
			return nil
		}
		select {
		case <-changed:
		case <-p.Ended:
			if final := p.AwarenessStates(); holds(final) {
				return nil
			}
			return fmt.Errorf("the peer's connection closed before its awareness states held what was awaited; they hold %s", describeStates(p.AwarenessStates()))
		case <-deadline.C:
			return fmt.Errorf("the peer's awareness states did not hold what was awaited within %v; they hold %s", within, describeStates(p.AwarenessStates()))
		}
	}
}

// AwaitAwareness waits, through the shared wait, for the awareness states the room has sent this
// peer (AwarenessStates) to satisfy holds, and fails t naming the states it last read when they
// never do. When the peer's reader stops first (Ended), it returns an error naming the states and
// how the reader stopped (ending).
func (p *Peer) AwaitAwareness(t testing.TB, holds func(map[uint64]json.RawMessage) bool) error {
	t.Helper()
	var ended error
	testwait.Until(t, "the awareness states the room sent the peer to hold what was awaited", func() (string, bool) {
		select {
		case <-p.Ended:
			// The reader has stopped, so these states are the last.
			final := p.AwarenessStates()
			if !holds(final) {
				ended = fmt.Errorf("%s before its awareness states held what was awaited; they hold %s", p.ending(), describeStates(final))
			}
			return describeStates(final), true
		default:
		}
		states := p.AwarenessStates()
		return describeStates(states), holds(states)
	})
	return ended
}

func describeStates(states map[uint64]json.RawMessage) string {
	described := make(map[uint64]string, len(states))
	for client, state := range states {
		described[client] = string(state)
	}
	return fmt.Sprint(described)
}

// WaitForText asks the room for its document until render, which renders the peer's copy, answers
// want, and fails when it does not within that time or the connection ends first. render is the
// caller's, since this package imports no document renderer (see the package comment).
// A row moved onto the shared wait calls AwaitText; this form goes with its last caller.
func (p *Peer) WaitForText(render func(*Peer) string, want string, within time.Duration) error {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for render(p) != want {
		if err := p.AskForDocument(); err != nil {
			return fmt.Errorf("ask the room for the document: %w", err)
		}
		select {
		case <-p.Answers:
		case <-p.Ended:
			return fmt.Errorf("the peer's connection closed before the room sent the document: its copy renders %q, want %q", render(p), want)
		case <-deadline.C:
			return fmt.Errorf("the peer's copy renders %q, want %q, after %v", render(p), want, within)
		}
	}
	return nil
}

// AwaitText asks the room for its document until render, which renders the peer's copy, answers
// want, asking again each time the room has answered. It waits through the shared wait, and fails
// t naming the copy's last render when the room never sends want. When the peer's reader stops
// first (Ended), it returns an error naming the copy's render and how the reader stopped
// (ending). render is the caller's, since this package imports no document renderer (see the
// package comment).
func (p *Peer) AwaitText(t testing.TB, render func(*Peer) string, want string) error {
	t.Helper()
	var failed error
	got, asked := render(p), false
	testwait.Until(t, fmt.Sprintf("the peer's copy of the document to render %q", want), func() (string, bool) {
		select {
		case <-p.Ended:
			// The reader has stopped, so this render is the last.
			if got = render(p); got != want {
				failed = fmt.Errorf("%s before the room sent the document: its copy renders %q, want %q", p.ending(), got, want)
			}
			return got, true
		default:
		}
		select {
		case <-p.Answers:
			got, asked = render(p), false
		default:
		}
		if got == want {
			return got, true
		}
		if asked {
			return got, false
		}
		if err := p.AskForDocument(); err != nil {
			failed = fmt.Errorf("ask the room for the document: %w", err)
			return got, true
		}
		asked = true
		return got, false
	})
	return failed
}

// Authenticate sends the room token, as a Hocuspocus provider authenticates (the document room
// reads it as the editor's schema version), and waits up to within for the answer: the scope the
// room granted, "read-write" or "readonly", or an error naming its refusal.
// A row moved onto the shared wait calls AwaitAuthentication; this form goes with its last caller.
func (p *Peer) Authenticate(token string, within time.Duration) (string, error) {
	if err := p.writeFrame(messageAuth, func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(authToken)
		encoder.WriteVarString(token)
	}); err != nil {
		return "", fmt.Errorf("send the auth token: %w", err)
	}
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	select {
	case reply := <-p.auth:
		if !reply.granted {
			return "", fmt.Errorf("the room refused the auth token: %s", reply.text)
		}
		return reply.text, nil
	case <-p.Ended:
		return "", errors.New("the peer's connection closed before the room answered the auth token")
	case <-deadline.C:
		return "", fmt.Errorf("the room did not answer the auth token within %v", within)
	}
}

// AwaitAuthentication sends the room token, as Authenticate does, and waits through the shared
// wait for the answer: the scope the room granted, "read-write" or "readonly", or an error naming
// its refusal. It fails t when the room never answers. When the peer's reader stops first (Ended)
// with no answer read, it returns an error naming how the reader stopped (ending).
func (p *Peer) AwaitAuthentication(t testing.TB, token string) (string, error) {
	t.Helper()
	if err := p.writeFrame(messageAuth, func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(authToken)
		encoder.WriteVarString(token)
	}); err != nil {
		return "", fmt.Errorf("send the auth token: %w", err)
	}
	var reply authReply
	ended := false
	testwait.Until(t, "the room's answer to the auth token", func() (string, bool) {
		select {
		case reply = <-p.auth:
			return "an answer", true
		case <-p.Ended:
			// The reader hands on every answer it read before it stops and Ended closes, so an
			// answer the room sent before its close is taken here, not reported as the close.
			select {
			case reply = <-p.auth:
			default:
				ended = true
			}
			return "the reader's stop", true
		default:
			return "no answer", false
		}
	})
	if ended {
		return "", fmt.Errorf("%s before the room answered the auth token", p.ending())
	}
	if !reply.granted {
		return "", fmt.Errorf("the room refused the auth token: %s", reply.text)
	}
	return reply.text, nil
}

// ending says how the peer's reader stopped, for a wait its stop ended: it gave up on a frame it
// could not decode or apply with the socket still open (ReaderGaveUp), or the connection ended,
// with the room's close frame (CloseFrame), gorilla's close code (CloseCode) and the read's
// error. It waits for Ended.
func (p *Peer) ending() string {
	gaveUp, err := p.ReaderGaveUp()
	if gaveUp {
		return fmt.Sprintf("the peer's reader gave up with its socket still open (%v)", err)
	}
	return fmt.Sprintf("the peer's connection ended (close frame %d, close code %d, read error: %v)", p.CloseFrame(), p.CloseCode(), err)
}

// Scope is the scope the room's last authenticated answer granted, "read-write" or "readonly", or
// "" before any.
func (p *Peer) Scope() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.scope
}

// Close closes the connection and waits for the reader to stop.
func (p *Peer) Close() {
	_ = p.connection.Close()
	<-p.Ended
}

// EndedAt is when the connection ended. It is read once Ended is closed.
func (p *Peer) EndedAt() time.Time {
	<-p.Ended
	return p.endedAt
}

// CloseCode is the websocket close code the connection ended with, as gorilla reports it: the
// room's close frame's, 1006 for a connection whose stream ended without one, or 0 for one this
// side closed (Close), one the transport reset, or a reader that stopped without a failed read.
// CloseFrame reports the code from a received frame. CloseCode waits for Ended.
func (p *Peer) CloseCode() int {
	<-p.Ended
	return p.closeCode
}

// CloseFrame is the code of the close frame the room sent, 1005 for one that carried no code, or 0
// when none arrived. Unlike CloseCode it takes no code from gorilla's own reading of a connection
// that dropped: the end of the stream, which gorilla reports as a 1006 no frame carried, and a
// reset, which it reports with no code. It waits for Ended.
func (p *Peer) CloseFrame() int {
	<-p.Ended
	return p.frameCode
}

// DroppedWithoutCloseFrame reports whether the peer received no valid close frame and its read
// ended on the transport (ReadEndedOnTransport). It returns the last read error for diagnostics.
// It waits for Ended.
func (p *Peer) DroppedWithoutCloseFrame() (bool, error) {
	<-p.Ended
	return p.frameCode == 0 && ReadEndedOnTransport(p.readErr), p.readErr
}

// ReaderGaveUp reports whether the reader stopped on a frame it could not decode or apply, with
// the socket still open, and what it could not do. It waits for Ended. A reader that gave up
// ended no connection: the peer can still write, and CloseCode and CloseFrame then read 0.
func (p *Peer) ReaderGaveUp() (bool, error) {
	<-p.Ended
	return p.gaveUp, p.readErr
}

// giveUp stops the reader on a frame it could not handle, the connection left as it is.
func (p *Peer) giveUp(err error) {
	p.readErr = err
	p.gaveUp = true
}

// ReadEndedOnTransport reports whether err, the error that ended a gorilla read of a websocket,
// says the connection under it ended: the end of the stream, which gorilla reports as a 1006 no
// frame carried, or a failed read of the connection, such as a reset. It excludes a timeout, a
// close this side made, and a protocol or parse error. It reads err alone, so a test of any
// websocket client can take it.
func ReadEndedOnTransport(err error) bool {
	var transport *net.OpError
	return gws.IsCloseError(err, gws.CloseAbnormalClosure) ||
		(errors.As(err, &transport) && transport.Op == "read" && !transport.Timeout() && !errors.Is(transport, net.ErrClosed))
}

// read applies every sync frame the room sends and answers its sync step 1, keeps every awareness
// update and hands on every auth answer, until the connection closes, handing answers the whole of
// each answer to a sync step 1 once it is applied (applySync) and awareness each awareness update
// once it is kept. A frame it cannot decode or apply stops it with the connection still open;
// readErr then says which, so a test that sees Ended can tell a reader that gave up from a
// connection that ended.
func (p *Peer) read(answers chan<- []byte, awareness chan<- []AwarenessEntry) {
	for {
		_, message, err := p.connection.ReadMessage()
		if err != nil {
			p.readErr = err
			if closed := (*gws.CloseError)(nil); errors.As(err, &closed) {
				p.closeCode = closed.Code
			}
			return
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			p.giveUp(fmt.Errorf("the reader stopped on a frame with no document name: %w", err))
			return
		}
		kind, err := decoder.ReadVarUint()
		if err != nil {
			continue
		}
		switch kind {
		case messageSync:
			if err := p.applySync(decoder.RemainingBytes(), answers); err != nil {
				if transport := (*net.OpError)(nil); errors.As(err, &transport) || errors.Is(err, gws.ErrCloseSent) {
					// Its answer to the room's sync step 1 could not be written: the connection
					// under it has ended, which is no frame the reader gave up on.
					p.readErr = fmt.Errorf("the reader's answer to the room failed: %w", err)
					return
				}
				p.giveUp(fmt.Errorf("the reader stopped on a sync frame it could not apply: %w", err))
				return
			}
		case messageAwareness:
			update, err := decoder.ReadVarBytes()
			if err != nil {
				p.giveUp(fmt.Errorf("the reader stopped on an awareness frame with no update: %w", err))
				return
			}
			entries, err := decodeAwareness(update)
			if err != nil {
				p.giveUp(fmt.Errorf("the reader stopped on an awareness update it could not decode: %w", err))
				return
			}
			p.foldAwareness(entries)
			select {
			case awareness <- entries:
			default:
			}
		case messageAuth:
			p.readAuth(decoder)
		}
	}
}

// applySync applies one sync message the room sent and answers its sync step 1, handing answers
// the whole of each answer to a sync step 1 once Doc holds it.
//
// The room's answer is a series (cybermonklabs/ygo: stateFrameBytes, provider/websocket/peer.go;
// EncodeSyncStep2Split, sync/sync.go): Update frames of up to 64 KiB each and then one sync step 2
// carrying only what no Update could. While a sync step 1 the peer sent is outstanding (asked),
// each Update is kept in answering and merged into the sync step 2 that ends the answer, so what
// reaches answers is byte for byte what the one sync step 2 of before carried; a reader that took
// the last message alone would read the remainder rather than the state. Only the reader touches
// answering.
func (p *Peer) applySync(payload []byte, answers chan<- []byte) error {
	kind, content, err := ygsync.ReadSyncMessage(payload)
	if err != nil {
		return err
	}
	reply, err := ygsync.ApplySyncMessage(p.Doc, payload, nil)
	if err != nil {
		return err
	}
	switch kind {
	case ygsync.MsgSyncStep1:
		if reply != nil {
			if err := p.Write(reply); err != nil {
				return err
			}
		}
	case ygsync.MsgUpdate:
		if p.asked.Load() > 0 {
			p.answering = append(p.answering, append([]byte(nil), content...))
		}
	case ygsync.MsgSyncStep2:
		// Only the reader takes one off, and Write only adds, so asked cannot reach zero between
		// the load and the take.
		if p.asked.Load() > 0 {
			p.asked.Add(-1)
		}
		answer := content
		if len(p.answering) > 0 {
			merged, err := crdt.MergeUpdatesV1(append(p.answering, content)...)
			if err != nil {
				return err
			}
			answer = merged
		}
		p.answering = nil
		select {
		case answers <- answer:
		default:
		}
	}
	return nil
}

// readAuth reads the room's answer to an auth token, records the scope it granted, and hands the
// answer to Authenticate or AwaitAuthentication. An answer that arrives while four are waiting is
// dropped.
func (p *Peer) readAuth(decoder *encoding.Decoder) {
	kind, err := decoder.ReadVarUint()
	if err != nil {
		return
	}
	text, err := decoder.ReadVarString()
	if err != nil {
		return
	}
	var reply authReply
	switch kind {
	case authAuthenticated:
		reply = authReply{granted: true, text: text}
		p.mu.Lock()
		p.scope = text
		p.mu.Unlock()
	case authPermissionDenied:
		reply = authReply{text: text}
	default:
		return
	}
	select {
	case p.auth <- reply:
	default:
	}
}

// decodeAwareness reads a y-protocols awareness update: a count, then each client's id, clock and
// state JSON.
func decodeAwareness(update []byte) ([]AwarenessEntry, error) {
	decoder := encoding.NewDecoder(update)
	count, err := decoder.ReadVarUint()
	if err != nil {
		return nil, err
	}
	var entries []AwarenessEntry
	for range count {
		client, err := decoder.ReadVarUint()
		if err != nil {
			return nil, err
		}
		clock, err := decoder.ReadVarUint()
		if err != nil {
			return nil, err
		}
		state, err := decoder.ReadVarString()
		if err != nil {
			return nil, err
		}
		entries = append(entries, AwarenessEntry{Client: client, Clock: clock, State: json.RawMessage(state)})
	}
	return entries, nil
}

// foldAwareness keeps each entry as y-protocols' applyAwarenessUpdate does: one with a later clock
// than the client's last, or a removal at the same clock of a client still present.
func (p *Peer) foldAwareness(entries []AwarenessEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := false
	for _, entry := range entries {
		current, known := p.awareness[entry.Client]
		present := known && !current.Removed()
		if current.Clock < entry.Clock || (current.Clock == entry.Clock && entry.Removed() && present) {
			p.awareness[entry.Client] = entry
			changed = true
		}
	}
	if changed {
		close(p.awarenessChanged)
		p.awarenessChanged = make(chan struct{})
	}
}

// Transact runs change in one transaction on document and returns the update it produced, as a
// browser's provider sends a keystroke's, or nil when it produced none.
func Transact(document *crdt.Doc, change func(*crdt.Transaction)) []byte {
	origin := &transactOrigin{}
	var update []byte
	unsubscribe := document.OnUpdate(func(encoded []byte, updateOrigin any) {
		if updateOrigin == origin {
			update = append([]byte(nil), encoded...)
		}
	})
	document.Transact(change, origin)
	unsubscribe()
	return update
}

// transactOrigin tags Transact's own transaction. Transact tells its update from others by
// comparing origins with ==, so it is not zero sized: two pointers to zero-sized values may be equal.
type transactOrigin struct{ _ byte }

// WriteDeepChain writes, as the fragment's first child, blockquotes nested one inside another
// around a paragraph whose text, text, stands textLevel levels below the document: the document is
// level 0, the blockquotes levels 1 through textLevel-2, and the paragraph level textLevel-1.
// textLevel is the unit pmdoc's tree-depth bound counts. It writes the elements itself, as a
// crafted client can, rather than through pmdoc.Update, which validates the tree first.
func WriteDeepChain(txn *crdt.Transaction, fragment *crdt.YXmlFragment, textLevel int, text string) {
	parent := crdt.NewYXmlElement("blockquote")
	fragment.InsertElement(txn, 0, parent)
	for range textLevel - 3 {
		child := crdt.NewYXmlElement("blockquote")
		parent.InsertElement(txn, 0, child)
		parent = child
	}
	paragraph := crdt.NewYXmlElement("paragraph")
	parent.InsertElement(txn, 0, paragraph)
	run := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, run)
	run.Insert(txn, 0, text, nil)
}

// NestedLinkUpdate is crafted.NestedLinkUpdate failing t on its error: the update a crafted client
// sends to mark the first text of doc with a link whose "nested" attribute is nested.
func NestedLinkUpdate(t testing.TB, doc *crdt.Doc, nested any) []byte {
	t.Helper()
	update, err := crafted.NestedLinkUpdate(doc, nested)
	if err != nil {
		t.Fatal(err)
	}
	return update
}

// Shutdown shuts service, a docs.Service, down on ctx, as a test's cleanup does once the test is
// over, and answers Shutdown's error. Shutdown joins the service's room workers, its settlements,
// its evictions, its compaction worker and its awareness relay's sends, and the last of these
// waits on no context, so the call runs through the shared wait: a join that never returns fails
// the test naming the shutdown rather than hanging the binary to its timeout. The service is taken
// by its method because this package imports no docs package (see the package comment).
func Shutdown(t testing.TB, ctx context.Context, service interface{ Shutdown(context.Context) error }) error {
	t.Helper()
	var err error
	testwait.Returns(t, "the document service's shutdown to return", func() { err = service.Shutdown(ctx) })
	return err
}
