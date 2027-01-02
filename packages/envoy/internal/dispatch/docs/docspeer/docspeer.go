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
	"slices"
	"sync"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

const (
	messageSync      = 0
	messageAwareness = 1
	messageAuth      = 2
)

const (
	authToken            = 0
	authPermissionDenied = 1
	authAuthenticated    = 2
)

type Peer struct {
	Doc           *crdt.Doc
	Answers       <-chan [][]byte
	Awareness     <-chan []AwarenessEntry
	AuthReplies   <-chan AuthReply
	Ended         <-chan struct{}
	UpgradeHeader http.Header

	artifactID       string
	connection       *gws.Conn
	awaiting         atomic.Int64
	answer           [][]byte
	received         [][]byte
	recording        atomic.Bool
	writes           sync.Mutex
	mu               sync.Mutex
	awareness        map[uint64]AwarenessEntry
	awarenessChanged chan struct{}
	clocks           map[uint64]uint64
	scope            string
	endedAt          time.Time
	closeCode        int
	frameCode        int
	readErr          error
	gaveUp           bool
}

type AwarenessEntry struct {
	Client uint64
	Clock  uint64
	State  json.RawMessage
}

func (e AwarenessEntry) Removed() bool {
	return bytes.Equal(bytes.TrimSpace(e.State), []byte("null"))
}

type AuthReply struct {
	granted bool
	text    string
}

func (r AuthReply) Scope() (string, error) {
	if !r.granted {
		return "", fmt.Errorf("the room refused the auth token: %s", r.text)
	}
	return r.text, nil
}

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
		connection.Close()
		err = fmt.Errorf("the handshake's context ended: %w", context.Cause(ctx))
	}
	if err != nil {
		if response != nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			return nil, fmt.Errorf("connect a peer to document %s: %s %q: %w", artifactID, response.Status, bytes.TrimSpace(body), err)
		}
		return nil, fmt.Errorf("connect a peer to document %s: %w", artifactID, err)
	}
	doc.SetFormatCleanup(false)
	answers, awareness, auth, ended := make(chan [][]byte, 16), make(chan []AwarenessEntry, 64), make(chan AuthReply, 4), make(chan struct{})
	peer := &Peer{
		Doc: doc, Answers: answers, Awareness: awareness, AuthReplies: auth, Ended: ended, UpgradeHeader: response.Header,
		artifactID: artifactID, connection: connection,
		awareness: make(map[uint64]AwarenessEntry), awarenessChanged: make(chan struct{}), clocks: make(map[uint64]uint64),
	}
	answerClose := connection.CloseHandler()
	connection.SetCloseHandler(func(code int, text string) error {
		peer.frameCode = code
		return answerClose(code, text)
	})
	if err := peer.Write(ygsync.EncodeSyncStep1(doc)); err != nil {
		connection.Close()
		return nil, fmt.Errorf("ask document %s's room for the document: %w", artifactID, err)
	}
	go func() {
		peer.read(answers, awareness, auth)
		peer.endedAt = time.Now()
		close(ended)
	}()
	return peer, nil
}

func (p *Peer) Write(syncMessage []byte) error {
	if kind, _, err := ygsync.ReadSyncMessage(syncMessage); err == nil && kind == ygsync.MsgSyncStep1 {
		p.awaiting.Add(1)
	}
	return p.writeFrame(messageSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(syncMessage) })
}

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

func (p *Peer) Send(change func(*crdt.Transaction)) ([]byte, error) {
	update := Transact(p.Doc, change)
	if update == nil {
		return nil, errors.New("the peer's transaction made no update")
	}
	return update, p.Write(ygsync.EncodeUpdate(update))
}

func (p *Peer) AskForDocument() error {
	return p.Write(ygsync.EncodeSyncStep1(crdt.New()))
}

func AnswerDoc(answer [][]byte) (*crdt.Doc, error) {
	doc := crdt.New()
	for i, update := range answer {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("apply frame %d of the room's answer of %d: %w", i+1, len(answer), err)
		}
	}
	return doc, nil
}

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

func DescribeStates(states map[uint64]json.RawMessage) string {
	described := make(map[uint64]string, len(states))
	for client, state := range states {
		described[client] = string(state)
	}
	return fmt.Sprint(described)
}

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

func (p *Peer) SendAuthToken(token string) error {
	if err := p.writeFrame(messageAuth, func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(authToken)
		encoder.WriteVarString(token)
	}); err != nil {
		return fmt.Errorf("send the auth token: %w", err)
	}
	return nil
}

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

func (p *Peer) Ending() string {
	gaveUp, err := p.ReaderGaveUp()
	if gaveUp {
		return fmt.Sprintf("the peer's reader gave up with its socket still open (%v)", err)
	}
	return fmt.Sprintf("the peer's connection ended (close frame %d, close code %d, read error: %v)", p.CloseFrame(), p.CloseCode(), err)
}

// RecordUpdates enables retaining subsequent update frames.
// Peers retain no history unless recording is enabled.
func (p *Peer) RecordUpdates() {
	p.recording.Store(true)
}

// ReceivedUpdates returns an independent snapshot of the update frames read after RecordUpdates,
// in wire order, including duplicates but not sync step-2 replies.
func (p *Peer) ReceivedUpdates() [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	updates := slices.Clone(p.received)
	for index, update := range updates {
		updates[index] = bytes.Clone(update)
	}
	return updates
}

func (p *Peer) recordUpdate(content []byte) {
	if !p.recording.Load() {
		return
	}
	p.mu.Lock()
	p.received = append(p.received, bytes.Clone(content))
	p.mu.Unlock()
}

func (p *Peer) Scope() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.scope
}

func (p *Peer) Close() {
	_ = p.connection.Close()
	<-p.Ended
}

func (p *Peer) CloseLikeAPage(deadline time.Time) error {
	p.writes.Lock()
	err := p.connection.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseGoingAway, ""), deadline)
	p.writes.Unlock()
	p.Close()
	return err
}

func (p *Peer) EndedAt() time.Time {
	<-p.Ended
	return p.endedAt
}

func (p *Peer) CloseCode() int {
	<-p.Ended
	return p.closeCode
}

func (p *Peer) CloseFrame() int {
	<-p.Ended
	return p.frameCode
}

func (p *Peer) DroppedWithoutCloseFrame() (bool, error) {
	<-p.Ended
	return p.frameCode == 0 && ReadEndedOnTransport(p.readErr), p.readErr
}

func (p *Peer) ReaderGaveUp() (bool, error) {
	<-p.Ended
	return p.gaveUp, p.readErr
}

func (p *Peer) giveUp(err error) {
	p.readErr = err
	p.gaveUp = true
}

func ReadEndedOnTransport(err error) bool {
	var transport *net.OpError
	return gws.IsCloseError(err, gws.CloseAbnormalClosure) ||
		(errors.As(err, &transport) && transport.Op == "read" && !transport.Timeout() && !errors.Is(transport, net.ErrClosed))
}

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
			select {
			case awareness <- entries:
			default:
			}
			p.foldAwareness(entries)
		case messageAuth:
			p.readAuth(decoder, auth)
		}
	}
}

func (p *Peer) applySync(payload []byte, answers chan<- [][]byte) error {
	kind, content, err := ygsync.ReadSyncMessage(payload)
	if err != nil {
		return err
	}
	reply, err := ygsync.ApplySyncMessage(p.Doc, payload, nil)
	if err != nil {
		return err
	}
	if kind == ygsync.MsgUpdate {
		p.recordUpdate(content)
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

type transactOrigin struct{ _ byte }
