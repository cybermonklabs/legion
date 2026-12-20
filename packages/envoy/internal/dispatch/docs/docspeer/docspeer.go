// Package docspeer speaks the Hocuspocus websocket sync that docs.Service.ServeHTTP serves, as a
// browser's provider does: a Peer asks the room for the document, applies the sync messages the
// room sends, sends the updates its own transactions make (Transact), and keeps the awareness
// states and auth answers the room sends. The load driver loadtest/browsertype types through it,
// and Dispatch's tests through docstest, which dials it and waits on it through the shared wait.
// It is not test support: it imports neither package testing nor any test-support package, so a
// program can link it, and it imports no Dispatch package, so the tests of docs, api and
// cmd/dispatch can all import it.
package docspeer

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
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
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
	// Answers carries the content of the frames of each answer the room sends to a sync step 1
	// this peer sent, in order and once Doc holds them all: the updates the room cut its state
	// into, each integrating on its own, and last the sync step 2 that ends the run
	// (sjawhar/ygo sync.EncodeSyncStep2Split). No one frame holds the whole state, so a reader
	// that wants the state the room answered with builds it from the run (AnswerDoc). An update
	// the room relays while an answer is outstanding - another peer's keystroke - is carried with
	// that answer, which the room holds too. An answer that arrives while sixteen are waiting to
	// be read is dropped.
	Answers <-chan [][]byte
	// Awareness carries the entries of each awareness update the room sends, in order, once
	// AwarenessStates holds them. One that arrives while sixty-four are waiting to be read is
	// dropped; AwarenessStates, and the waits that read it, miss none.
	Awareness <-chan []AwarenessEntry
	// AuthReplies carries the room's answers to the auth tokens the peer sends (SendAuthToken), in
	// order; Scope holds a scope the room granted before its answer arrives here. One that arrives
	// while four are waiting to be read is dropped.
	AuthReplies <-chan AuthReply
	// Ended is closed once the connection has ended and the reader has stopped.
	Ended <-chan struct{}
	// UpgradeHeader is the header of the room's answer to the websocket upgrade.
	UpgradeHeader http.Header

	artifactID string
	connection *gws.Conn
	// awaiting counts the sync step 1s this peer has sent that the room has not yet ended an
	// answer to. The reader keeps an answer's frames only while one is outstanding, so an update
	// relayed between answers is applied to Doc and nothing piles up for an answer never asked
	// for.
	awaiting atomic.Int64
	// answer is the frames of the answer the reader is reading, which only the reader touches:
	// the content of each update of the run, waiting for the sync step 2 that ends it.
	answer [][]byte
	// writes holds one write at a time, and a change of the write deadline apart from every write:
	// gorilla/websocket panics on two writes at once and reads the deadline as it writes, and the
	// reader answers the room's sync step 1 while the caller sends.
	writes sync.Mutex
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

// AuthReply is the room's answer to an auth token: the scope it granted, or the reason it refused.
type AuthReply struct {
	granted bool
	text    string
}

// Scope is the scope the reply granted, "read-write" or "readonly", or an error naming the room's
// refusal.
func (r AuthReply) Scope() (string, error) {
	if !r.granted {
		return "", fmt.Errorf("the room refused the auth token: %s", r.text)
	}
	return r.text, nil
}

// DialContext connects a peer to artifactID's room at url, the document websocket's full address
// with its schema_version, with header naming the caller, starts its reader, and asks the room for
// what doc lacks. doc is the peer's copy of the document: a new one, or the copy a reconnecting
// browser kept. The room's answer arrives on Answers. ctx alone bounds the connection's opening
// (gorilla's own 45 s handshake bound is dropped), a failure is returned, and the caller closes the
// peer; a test dials through docstest.Dial, which waits through the shared wait and closes the
// peer with the test. Gorilla uses ctx only for the TCP connect and its deadline, not for its read
// of the upgrade's answer, so the raw connection is closed when ctx ends while the handshake is
// under way, and left alone once it is done.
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
	answers, awareness, auth, ended := make(chan [][]byte, 16), make(chan []AwarenessEntry, 64), make(chan AuthReply, 4), make(chan struct{})
	peer := &Peer{
		Doc: doc, Answers: answers, Awareness: awareness, AuthReplies: auth, Ended: ended, UpgradeHeader: response.Header,
		artifactID: artifactID, connection: connection,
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
		peer.read(answers, awareness, auth)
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
// kind. A sync step 1 counts an answer asked for, which is what tells the reader the frames that
// follow are an answer's (Answers).
func (p *Peer) Write(syncMessage []byte) error {
	if kind, _, err := ygsync.ReadSyncMessage(syncMessage); err == nil && kind == ygsync.MsgSyncStep1 {
		p.awaiting.Add(1)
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

// SetWriteDeadline sets the deadline of the peer's later writes, as net.Conn's does. A write the
// deadline ends leaves the connection unwritable: gorilla keeps that error and returns it from
// every later write.
func (p *Peer) SetWriteDeadline(deadline time.Time) error {
	p.writes.Lock()
	defer p.writes.Unlock()
	return p.connection.SetWriteDeadline(deadline)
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
// answers in order on this connection, and the frames of the answer arrive on Answers once Doc
// holds them all.
func (p *Peer) AskForDocument() error {
	return p.Write(ygsync.EncodeSyncStep1(crdt.New()))
}

// AnswerDoc is the document one answer (Answers) leaves a client holding: the answer's frames
// applied to a new document in the order the room sent them, which is how a browser's provider
// applies them. The room cuts its state into frames that each integrate on their own and ends the
// run with a sync step 2 carrying what no such frame could, so no one frame holds the whole state
// and a reader of one holds a part of it.
func AnswerDoc(answer [][]byte) (*crdt.Doc, error) {
	doc := crdt.New()
	for i, update := range answer {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("apply frame %d of the room's answer of %d: %w", i+1, len(answer), err)
		}
	}
	return doc, nil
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
// A row moved onto the shared wait calls docstest's AwaitAwareness; this form goes with its last
// caller.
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
			return fmt.Errorf("the peer's connection closed before its awareness states held what was awaited; they hold %s", DescribeStates(p.AwarenessStates()))
		case <-deadline.C:
			return fmt.Errorf("the peer's awareness states did not hold what was awaited within %v; they hold %s", within, DescribeStates(p.AwarenessStates()))
		}
	}
}

// DescribeStates spells awareness states, as AwarenessStates answers them, for a wait's message:
// each client with its state's JSON as text.
func DescribeStates(states map[uint64]json.RawMessage) string {
	described := make(map[uint64]string, len(states))
	for client, state := range states {
		described[client] = string(state)
	}
	return fmt.Sprint(described)
}

// WaitForText asks the room for its document until render, which renders the peer's copy, answers
// want, and fails when it does not within that time or the connection ends first. render is the
// caller's, since this package imports no document renderer (see the package comment).
// A row moved onto the shared wait calls docstest's AwaitText; this form goes with its last caller.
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

// SendAuthToken sends the room token, as a Hocuspocus provider authenticates (the document room
// reads it as the editor's schema version). The room's answer arrives on AuthReplies.
func (p *Peer) SendAuthToken(token string) error {
	if err := p.writeFrame(messageAuth, func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(authToken)
		encoder.WriteVarString(token)
	}); err != nil {
		return fmt.Errorf("send the auth token: %w", err)
	}
	return nil
}

// Authenticate sends the room token (SendAuthToken) and waits up to within for the answer: the
// scope the room granted, "read-write" or "readonly", or an error naming its refusal.
// A row moved onto the shared wait calls docstest's AwaitAuthentication; this form goes with its
// last caller.
func (p *Peer) Authenticate(token string, within time.Duration) (string, error) {
	if err := p.SendAuthToken(token); err != nil {
		return "", err
	}
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	select {
	case reply := <-p.AuthReplies:
		return reply.Scope()
	case <-p.Ended:
		return "", errors.New("the peer's connection closed before the room answered the auth token")
	case <-deadline.C:
		return "", fmt.Errorf("the room did not answer the auth token within %v", within)
	}
}

// Ending says how the peer's reader stopped, for a wait its stop ended: it gave up on a frame it
// could not decode or apply with the socket still open (ReaderGaveUp), or the connection ended,
// with the room's close frame (CloseFrame), gorilla's close code (CloseCode) and the read's
// error. It waits for Ended.
func (p *Peer) Ending() string {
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

// CloseLikeAPage ends the connection as a Chromium page does when it closes: it sends the room a
// close frame going away (1001, with no reason) behind every frame the peer has sent, then drops
// the connection at once, without waiting for the room's close in answer, and waits for the reader
// to stop. The room may not yet have read what the peer sent before the close; the close frame and
// the dropped connection then stand behind it. Close drops the connection the same way but sends
// no close frame first. The frame is written under the lock every write of this peer takes
// (writeFrame), so it goes out after the whole of a message that another write, or the reader's
// answer to the room, has begun, never between that message's frames, and gorilla writes nothing
// after it. deadline bounds the frame's write, as gorilla's WriteControl's does; the zero time sets
// none. The connection is dropped whether or not the frame was written, and the write's error is
// returned.
func (p *Peer) CloseLikeAPage(deadline time.Time) error {
	p.writes.Lock()
	err := p.connection.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseGoingAway, ""), deadline)
	p.writes.Unlock()
	p.Close()
	return err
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
// update and hands on every auth answer, until the connection closes, handing answers the frames
// of each answer once Doc holds them all, awareness each awareness update once it is kept, and auth
// each auth answer once its scope is recorded. A frame it cannot decode or apply stops it with the
// connection still open; readErr then says which, so a caller that sees Ended can tell a reader
// that gave up from a connection that ended.
func (p *Peer) read(answers chan<- [][]byte, awareness chan<- []AwarenessEntry, auth chan<- AuthReply) {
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
			p.readAuth(decoder, auth)
		}
	}
}

// applySync applies one sync message the room sent and answers its sync step 1. It keeps the
// content of each update of an answer this peer asked for, and hands answers the whole run once
// Doc holds the sync step 2 that ends it.
func (p *Peer) applySync(payload []byte, answers chan<- [][]byte) error {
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
			return p.Write(reply)
		}
	case ygsync.MsgUpdate:
		if p.awaiting.Load() > 0 {
			p.answer = append(p.answer, content)
		}
	case ygsync.MsgSyncStep2:
		// The reader is the only goroutine that takes an ask back, so a load and an add under
		// no lock cannot drop the count below zero.
		if p.awaiting.Load() > 0 {
			p.awaiting.Add(-1)
		}
		answer := append(p.answer, content)
		p.answer = nil
		select {
		case answers <- answer:
		default:
		}
	}
	return nil
}

// readAuth reads the room's answer to an auth token, records the scope it granted, and hands the
// answer on to auth (AuthReplies). An answer that arrives while four are waiting is dropped.
func (p *Peer) readAuth(decoder *encoding.Decoder, auth chan<- AuthReply) {
	kind, err := decoder.ReadVarUint()
	if err != nil {
		return
	}
	text, err := decoder.ReadVarString()
	if err != nil {
		return
	}
	var reply AuthReply
	switch kind {
	case authAuthenticated:
		reply = AuthReply{granted: true, text: text}
		p.mu.Lock()
		p.scope = text
		p.mu.Unlock()
	case authPermissionDenied:
		reply = AuthReply{text: text}
	default:
		return
	}
	select {
	case auth <- reply:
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
