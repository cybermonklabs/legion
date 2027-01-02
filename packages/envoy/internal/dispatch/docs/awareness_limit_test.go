package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

const limitRoom = "0c4b4f2e-9b1f-4f9a-9c3a-1f6a2b5d7e80"

type scriptedSocket struct{ frames io.Reader }

func (s *scriptedSocket) Read(p []byte) (int, error)       { return s.frames.Read(p) }
func (s *scriptedSocket) Write(p []byte) (int, error)      { return len(p), nil }
func (s *scriptedSocket) Close() error                     { return nil }
func (s *scriptedSocket) LocalAddr() net.Addr              { return nil }
func (s *scriptedSocket) RemoteAddr() net.Addr             { return nil }
func (s *scriptedSocket) SetDeadline(time.Time) error      { return nil }
func (s *scriptedSocket) SetReadDeadline(time.Time) error  { return nil }
func (s *scriptedSocket) SetWriteDeadline(time.Time) error { return nil }

func socketSending(frames ...[]byte) *awarenessLimitConn {
	return newAwarenessLimitConn(&scriptedSocket{frames: bytes.NewReader(bytes.Join(frames, nil))}, limitRoom, nil, nil, newSocketEnd(context.Background(), context.Background()))
}

func clientFrame(opcode byte, final bool, payload []byte) []byte {
	key := []byte{0x11, 0x22, 0x33, 0x44}
	first := opcode
	if final {
		first |= 0x80
	}
	frame := []byte{first}
	switch length := len(payload); {
	case length < 126:
		frame = append(frame, 0x80|byte(length))
	case length <= 0xffff:
		frame = binary.BigEndian.AppendUint16(append(frame, 0x80|126), uint16(length))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, 0x80|127), uint64(length))
	}
	frame = append(frame, key...)
	for i, b := range payload {
		frame = append(frame, b^key[i%4])
	}
	return frame
}

type readMessage struct {
	opcode  byte
	payload []byte
}

func filtered(t *testing.T, conn *awarenessLimitConn) []readMessage {
	t.Helper()
	stream, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read the filtered stream: %v", err)
	}
	var messages []readMessage
	for rest := stream; len(rest) > 0; {
		frame, after, cut := nextClientFrame(t, rest)
		if cut != "" {
			t.Fatalf("the filtered stream ends inside a frame's %s", cut)
		}
		opcode, payload := frame.opcode, make([]byte, len(frame.payload))
		for i, b := range frame.payload {
			payload[i] = b ^ frame.key[i%4]
		}
		rest = after
		if opcode == continuationFrame && len(messages) > 0 {
			last := &messages[len(messages)-1]
			last.payload = append(last.payload, payload...)
			continue
		}
		messages = append(messages, readMessage{opcode: opcode, payload: payload})
	}
	return messages
}

type clientWireFrame struct {
	opcode  byte
	final   bool
	key     []byte
	payload []byte
}

func nextClientFrame(t *testing.T, stream []byte) (clientWireFrame, []byte, string) {
	t.Helper()
	if len(stream) < 2 {
		return clientWireFrame{}, nil, "header"
	}
	length, header := uint64(stream[1]&0x7f), 2
	switch length {
	case 126:
		if len(stream) < 4 {
			return clientWireFrame{}, nil, "header"
		}
		length, header = uint64(binary.BigEndian.Uint16(stream[2:4])), 4
	case 127:
		if len(stream) < 10 {
			return clientWireFrame{}, nil, "header"
		}
		length, header = binary.BigEndian.Uint64(stream[2:10]), 10
	}
	if stream[1]&0x80 == 0 {
		t.Fatalf("the filtered stream holds an unmasked frame, which a websocket server refuses: % x", stream[:header])
	}
	if len(stream) < header+4 {
		return clientWireFrame{}, nil, "header"
	}
	if length > uint64(len(stream)-header-4) {
		return clientWireFrame{}, nil, "payload"
	}
	end := header + 4 + int(length)
	return clientWireFrame{
		opcode: stream[0] & 0x0f, final: stream[0]&0x80 != 0,
		key: stream[header : header+4], payload: stream[header+4 : end],
	}, stream[end:], ""
}

func documentMessage(room string, kind uint64, body []byte) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(room)
		encoder.WriteVarUint(kind)
		encoder.WriteRaw(body)
	})
}

func awarenessMessageOf(room string, update []byte) []byte {
	return documentMessage(room, hocuspocusAwareness, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarBytes(update)
	}))
}

func awarenessClients(t *testing.T, message readMessage) (string, []uint64) {
	t.Helper()
	if message.opcode != gws.BinaryMessage {
		t.Fatalf("the filter wrote opcode %d, want a binary message", message.opcode)
	}
	decoder := encoding.NewDecoder(message.payload)
	room, err := decoder.ReadVarString()
	if err != nil {
		t.Fatalf("read the message's document name: %v", err)
	}
	kind, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatalf("read the message's type: %v", err)
	}
	if kind != hocuspocusAwareness {
		t.Fatalf("the filter wrote a message of type %d, want an awareness message", kind)
	}
	update, err := decoder.ReadVarBytes()
	if err != nil {
		t.Fatalf("read the message's awareness update: %v", err)
	}
	entries, err := decodeAwarenessEntries(update)
	if err != nil {
		t.Fatalf("read the awareness update's clients: %v", err)
	}
	clients := make([]uint64, 0, len(entries))
	for _, entry := range entries {
		clients = append(clients, entry.client)
	}
	return room, clients
}

// If this test fails because it is brittle, delete it.
func TestADocumentSocketAnnouncesNoMoreAwarenessClientsThanItsBound(t *testing.T) {
	t.Parallel()
	const invented = 2_048
	messages := filtered(t, socketSending(clientFrame(gws.BinaryMessage, true,
		awarenessMessageOf(limitRoom, awarenessStates(500_000, invented, 1, `{"user":{"name":"invented"}}`)))))

	if len(messages) != 1 {
		t.Fatalf("a frame of %d awareness clients reached ygo as %d messages, want one", invented, len(messages))
	}
	room, clients := awarenessClients(t, messages[0])
	if room != limitRoom {
		t.Errorf("the filtered awareness message names document %q, want %q", room, limitRoom)
	}
	want := []uint64{500_000, 500_001, 500_002, 500_003}
	if len(want) != maxAwarenessClientsPerSocket || !slices.Equal(clients, want) {
		t.Errorf("a frame of %d awareness clients reached ygo as clients %v, want the socket's first %d: %v",
			invented, clients, maxAwarenessClientsPerSocket, want)
	}
}

func TestADocumentSocketTakingAnAwarenessClientAwayMayAnnounceAnother(t *testing.T) {
	t.Parallel()
	removal := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(2)
		encoder.WriteVarUint(11)
		encoder.WriteVarUint(2)
		encoder.WriteVarString("null")
		encoder.WriteVarUint(99)
		encoder.WriteVarUint(2)
		encoder.WriteVarString("null")
	})
	messages := filtered(t, socketSending(
		clientFrame(gws.BinaryMessage, true, awarenessMessageOf(limitRoom, awarenessStates(11, 4, 1, `{"user":{"name":"tab"}}`))),
		clientFrame(gws.BinaryMessage, true, awarenessMessageOf(limitRoom, removal)),
		clientFrame(gws.BinaryMessage, true, awarenessMessageOf(limitRoom, awarenessStates(21, 1, 1, `{"user":{"name":"tab"}}`))),
	))

	if len(messages) != 3 {
		t.Fatalf("three awareness frames reached ygo as %d messages, want three", len(messages))
	}
	if _, clients := awarenessClients(t, messages[0]); !slices.Equal(clients, []uint64{11, 12, 13, 14}) {
		t.Fatalf("the socket's first frame reached ygo as clients %v, want 11 to 14", clients)
	}
	if _, clients := awarenessClients(t, messages[1]); !slices.Equal(clients, []uint64{11}) {
		t.Errorf("the removal reached ygo as clients %v, want client 11 alone: a null state for a client the socket never held says nothing", clients)
	}
	if _, clients := awarenessClients(t, messages[2]); !slices.Equal(clients, []uint64{21}) {
		t.Errorf("the client announced after one left reached ygo as %v, want client 21: a client that leaves gives its place back", clients)
	}
}

type oneRoomRelayHost struct {
	closingRelayHost
	aw *awareness.Awareness
}

func (h *oneRoomRelayHost) roomAwareness(string) (*awareness.Awareness, bool) { return h.aw, true }

func (h *oneRoomRelayHost) injectAwareness(_ context.Context, _ string, update []byte) error {
	return h.aw.ApplyUpdate(update, "the relay")
}

func TestADocumentSocketAnswersOnlyForItsPagesOwnClient(t *testing.T) {
	t.Parallel()
	const own, other uint64 = 41, 42
	const state = `{"user":{"name":"someone"}}`
	var (
		greeting    = documentMessage(limitRoom, hocuspocusSync, ygsync.EncodeSyncStep1(crdt.New()))
		answer      = documentMessage(limitRoom, hocuspocusSync, []byte{ygsync.MsgSyncStep2, 0})
		announced   = awarenessMessageOf(limitRoom, awarenessStates(own, 1, 1, state))
		withAnEcho  = awarenessMessageOf(limitRoom, awarenessStates(own, 2, 2, state))
		echo        = awarenessMessageOf(limitRoom, awarenessStates(other, 1, 2, state))
		echoOfLeave = awarenessMessageOf(limitRoom, awarenessStates(other, 1, 2, "null"))
	)
	for _, test := range []struct {
		name    string
		shares  bool
		sent    [][]byte
		reach   [][]uint64
		answers map[uint64]uint64
	}{
		{
			name:    "a page that announces itself after its SyncStep1",
			shares:  true,
			sent:    [][]byte{greeting, announced, withAnEcho, echo, echoOfLeave},
			reach:   [][]uint64{{own}, {own}},
			answers: map[uint64]uint64{own: 2},
		},
		{
			name:   "a page that has no state of its own and echoes another's",
			shares: true,
			sent:   [][]byte{greeting, answer, echo, echoOfLeave},
			reach:  [][]uint64{{other}, {other}},
		},
		{
			name:  "a page whose awareness ygo refuses",
			sent:  [][]byte{greeting, announced},
			reach: [][]uint64{{own}},
		},
		{
			name:   "a page cannot claim the room's own client",
			shares: true,
			sent: [][]byte{
				greeting,
				awarenessMessageOf(limitRoom, awarenessStates(0, 1, 1, state)),
				awarenessMessageOf(limitRoom, awarenessStates(0, 1, 2, "null")),
			},
			reach: [][]uint64{{}, {}},
		},
		{
			name:   "a refused room client does not become the page's client",
			shares: true,
			sent: [][]byte{
				greeting,
				awarenessMessageOf(limitRoom, awarenessStates(0, 1, 1, state)),
				greeting,
				announced,
			},
			reach:   [][]uint64{{}, {own}},
			answers: map[uint64]uint64{own: 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			host := &oneRoomRelayHost{closingRelayHost: closingRelayHost{flushes: make(chan func(), 4)}, aw: awareness.New(0)}
			relay := newAwarenessRelay(host)
			relay.watchRoomAwareness(limitRoom, host.aw)
			frames := make([][]byte, len(test.sent))
			for i, message := range test.sent {
				frames[i] = clientFrame(gws.BinaryMessage, true, message)
			}
			socket := socketSending(frames...)
			socket.page = &pageAwareness{relay: relay, room: limitRoom, shares: test.shares}

			var reached [][]uint64
			for _, message := range filtered(t, socket) {
				if _, kind, _, _ := documentMessageKind(message.payload); kind != hocuspocusAwareness {
					continue
				}
				_, clients := awarenessClients(t, message)
				reached = append(reached, clients)
			}
			if !slices.EqualFunc(reached, test.reach, slices.Equal[[]uint64]) {
				t.Errorf("the socket's awareness messages reached ygo with clients %v, want %v", reached, test.reach)
			}
			if answers := relay.roomIn(limitRoom).local; !maps.Equal(answers, test.answers) {
				t.Errorf("the relay answers for clients %v by clock, want %v", answers, test.answers)
			}
			if _, held := host.aw.GetStates()[0]; held {
				t.Fatal("the page installed awareness for the room's own client")
			}
			socket.page.leave()
			host.aw.RemoveExpired(0)
			if states := host.aw.GetStates(); len(states) != 0 {
				t.Fatalf("after the page left and silent clients expired, the room still holds %v", states)
			}
		})
	}
}

func TestADocumentSocketsOtherMessagesReachYgoUnchanged(t *testing.T) {
	t.Parallel()
	update := documentMessage(limitRoom, 0, bytes.Repeat([]byte{0xa5, 0x5a, 0x3c}, 20_000))
	auth := documentMessage(limitRoom, 2, []byte(`{"token":"x"}`))
	ping := []byte("ping")
	messages := filtered(t, socketSending(
		clientFrame(gws.BinaryMessage, true, update),
		clientFrame(gws.PingMessage, true, ping),
		clientFrame(gws.BinaryMessage, true, auth),
	))

	if len(messages) != 3 {
		t.Fatalf("three messages reached ygo as %d, want three", len(messages))
	}
	if !bytes.Equal(messages[0].payload, update) {
		t.Errorf("a %d-byte sync message reached ygo as %d bytes, want it unchanged", len(update), len(messages[0].payload))
	}
	if messages[1].opcode != gws.PingMessage || !bytes.Equal(messages[1].payload, ping) {
		t.Errorf("a ping reached ygo as opcode %d carrying %q, want a ping carrying %q", messages[1].opcode, messages[1].payload, ping)
	}
	if !bytes.Equal(messages[2].payload, auth) {
		t.Errorf("an auth message reached ygo as %q, want it unchanged", messages[2].payload)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFragmentedAwarenessFrameIsHeldToTheSameBound(t *testing.T) {
	t.Parallel()
	message := awarenessMessageOf(limitRoom, awarenessStates(700_000, 64, 1, `{"user":{"name":"invented"}}`))
	messages := filtered(t, socketSending(
		clientFrame(gws.BinaryMessage, false, message[:3]),
		clientFrame(continuationFrame, false, message[3:40]),
		clientFrame(continuationFrame, true, message[40:]),
	))

	if len(messages) != 1 {
		t.Fatalf("a fragmented awareness frame reached ygo as %d messages, want one", len(messages))
	}
	room, clients := awarenessClients(t, messages[0])
	if room != limitRoom {
		t.Errorf("the filtered awareness message names document %q, want %q", room, limitRoom)
	}
	if want := []uint64{700_000, 700_001, 700_002, 700_003}; !slices.Equal(clients, want) {
		t.Errorf("a fragmented frame of 64 awareness clients reached ygo as %v, want the socket's first %d: %v",
			clients, maxAwarenessClientsPerSocket, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAwarenessMessagePastTheSizeOneCarriesNamesNoClient(t *testing.T) {
	t.Parallel()
	huge := awarenessMessageOf(limitRoom, awarenessStates(1, 1, 1, `{"user":{"name":"`+strings.Repeat("x", maxAwarenessMessageBytes)+`"}}`))
	messages := filtered(t, socketSending(clientFrame(gws.BinaryMessage, true, huge)))

	if len(messages) != 1 {
		t.Fatalf("a %d-byte awareness message reached ygo as %d messages, want one", len(huge), len(messages))
	}
	if _, clients := awarenessClients(t, messages[0]); len(clients) != 0 {
		t.Errorf("a %d-byte awareness message reached ygo naming %d clients, want none", len(huge), len(clients))
	}
}

func TestADocumentSocketWhoseMessageNeverNamesItselfEnds(t *testing.T) {
	t.Parallel()
	message := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(100_000)
		encoder.WriteRaw(bytes.Repeat([]byte{'x'}, 4*maxDocumentMessageHeader))
	})
	if _, err := io.ReadAll(socketSending(clientFrame(gws.BinaryMessage, true, message))); err == nil {
		t.Fatal("a message naming no document or type was read through, want the connection to end")
	}
}

// If this test fails because it is brittle, delete it.
func TestAFrameHeaderIsBuiltAndReadBackInEveryLengthForm(t *testing.T) {
	t.Parallel()
	key := []byte{0x11, 0x22, 0x33, 0x44}
	for _, length := range []int{0, 5, 125, 126, 0xffff, 0x10000, 70_000} {
		masked := frameHeader(gws.BinaryMessage, true, int64(length), key)
		want := clientFrame(gws.BinaryMessage, true, make([]byte, length))[:len(masked)]
		if !bytes.Equal(masked, want) {
			t.Errorf("the header of a masked %d-byte frame is % x, want % x", length, masked, want)
		}
		if read := frameHeaderLength(masked[:2]); read != len(masked) {
			t.Errorf("the header of a masked %d-byte frame reads as %d bytes, want its own %d", length, read, len(masked))
		}
		if read := framePayloadLength(masked); read != int64(length) {
			t.Errorf("the header of a masked %d-byte frame names %d payload bytes", length, read)
		}
		unmasked := frameHeader(continuationFrame, false, int64(length), nil)
		if len(unmasked) != len(masked)-len(key) || unmasked[0] != continuationFrame || unmasked[1]&maskedFrame != 0 {
			t.Errorf("the unmasked header of a %d-byte continuation is % x, want %d bytes with neither the FIN nor the MASK bit", length, unmasked, len(masked)-len(key))
		}
		if read := framePayloadLength(unmasked); read != int64(length) {
			t.Errorf("the unmasked header of a %d-byte frame names %d payload bytes", length, read)
		}
	}
	if read := frameHeaderLength(nil); read != 2 {
		t.Errorf("a header read so far as nothing is %d bytes long, want the two it takes to tell", read)
	}
	past := binary.BigEndian.AppendUint64([]byte{finalFrame | gws.BinaryMessage, maskedFrame | 127}, 1<<63)
	if read := framePayloadLength(past); read != -1 {
		t.Errorf("a header naming 2^63 payload bytes reads as %d, want -1: no int64 holds it", read)
	}
}

func moveWireMessage(record string) []byte {
	return documentMessage(limitRoom, hocuspocusStateless, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(documentMovePrefix + record)
	}))
}

func TestADocumentSocketPairsFragmentedMoveRecordsByContent(t *testing.T) {
	t.Parallel()
	const first = `{"item":{"client":41,"clock":0},"move":{"name":"first"}}`
	const second = `{"item":{"client":42,"clock":0},"move":{"name":"second"}}`
	move := moveWireMessage(first)
	firstDoc, secondDoc := crdt.New(crdt.WithClientID(41)), crdt.New(crdt.WithClientID(42))
	defer firstDoc.Destroy()
	defer secondDoc.Destroy()
	for _, doc := range []*crdt.Doc{firstDoc, secondDoc} {
		text := doc.GetText("text")
		doc.Transact(func(tx *crdt.Transaction) { text.Insert(tx, 0, "Oak", nil) }, nil)
	}
	firstUpdate, secondUpdate := crdt.EncodeStateAsUpdateV1(firstDoc, nil), crdt.EncodeStateAsUpdateV1(secondDoc, nil)
	updateFrame := func(update []byte) []byte {
		return clientFrame(gws.BinaryMessage, true, documentMessage(limitRoom, hocuspocusSync, ygsync.EncodeUpdate(update)))
	}
	a, b := &moveRecordQueue{}, &moveRecordQueue{}
	a.enabled.Store(true)
	b.enabled.Store(true)
	socket := socketSending(
		clientFrame(gws.BinaryMessage, false, move[:12]),
		clientFrame(continuationFrame, false, move[12:70]),
		clientFrame(gws.PingMessage, true, []byte("check")),
		clientFrame(continuationFrame, true, move[70:]),
		clientFrame(gws.BinaryMessage, true, moveWireMessage(second)),
		updateFrame(secondUpdate),
		updateFrame(firstUpdate),
	)
	socket.moves = a
	messages := filtered(t, socket)
	if len(messages) != 3 || messages[0].opcode != gws.PingMessage {
		t.Fatalf("the reader forwarded %#v, want an interleaved Ping and two Updates", messages)
	}
	withoutMetadata := socketSending(updateFrame(secondUpdate))
	withoutMetadata.moves = b
	if messages := filtered(t, withoutMetadata); len(messages) != 1 {
		t.Fatalf("the second connection forwarded %d messages, want its one Update", len(messages))
	}
	if got, err := b.take(secondUpdate); err != nil || len(got) != 0 {
		t.Fatalf("a second connection took records %s, err %v", got, err)
	}
	for _, want := range []struct {
		update []byte
		move   string
	}{{secondUpdate, `{"name":"second"}`}, {firstUpdate, `{"name":"first"}`}} {
		got, err := a.take(want.update)
		if err != nil || len(got) != 1 || string(got[0]) != want.move {
			t.Fatalf("the connection took %s, err %v, want %s", got, err, want.move)
		}
	}
	if got, err := a.take(firstUpdate); err != nil || len(got) != 0 || a.bytes != 0 {
		t.Fatalf("the connection retained %s, %d bytes, err %v after taking both records", got, a.bytes, err)
	}
}

func TestADocumentSocketNegotiatesAndBoundsMoveRecords(t *testing.T) {
	t.Parallel()
	move := moveWireMessage(`{"item":{"client":42,"clock":0},"move":{}}`)
	legacy := socketSending(clientFrame(gws.BinaryMessage, true, move))
	legacy.moves = &moveRecordQueue{}
	if messages := filtered(t, legacy); len(messages) != 1 || !bytes.Equal(messages[0].payload, move) {
		t.Fatalf("the legacy socket forwarded %#v, want the original Stateless frame", messages)
	}

	oversize := moveWireMessage(strings.Repeat("x", maxMoveRecordBytes))
	socket := socketSending(
		clientFrame(gws.BinaryMessage, false, oversize[:512]),
		clientFrame(continuationFrame, true, oversize[512:]),
	)
	socket.moves = &moveRecordQueue{}
	socket.moves.enabled.Store(true)
	got, err := io.ReadAll(socket)
	if !errors.Is(err, errMoveRecord) || len(got) != 0 || len(socket.moves.waiting) != 0 {
		t.Fatalf("the oversized record forwarded %d bytes and queued %d records, err %v", len(got), len(socket.moves.waiting), err)
	}
}

func TestADocumentSocketMarksAStateTransferAtItsLastByte(t *testing.T) {
	t.Parallel()
	for _, tag := range []uint64{hocuspocusSync, hocuspocusSyncReply} {
		body := encoding.EncodeBytes(func(enc *encoding.Encoder) {
			enc.WriteVarUint(ygsync.MsgSyncStep2)
			enc.WriteVarBytes([]byte{0, 0})
		})
		folded := documentMessage(limitRoom, tag, body)
		split := len(folded) - len(body)
		update := documentMessage(limitRoom, hocuspocusSync, ygsync.EncodeUpdate([]byte{0, 0}))
		socket := socketSending(
			clientFrame(gws.BinaryMessage, false, folded[:split]),
			clientFrame(continuationFrame, true, folded[split:]),
			clientFrame(gws.BinaryMessage, true, update),
		)
		socket.moves = &moveRecordQueue{}
		read := func(n int) {
			t.Helper()
			if read, err := io.ReadFull(socket, make([]byte, n)); err != nil {
				t.Fatalf("tag %d: read %d of %d bytes: %v", tag, read, n, err)
			}
		}
		read(len(clientFrame(gws.BinaryMessage, true, folded)) - 1)
		if socket.moves.isStateTransfer() {
			t.Fatalf("tag %d: the filter marked a state transfer before its last byte", tag)
		}
		read(1)
		if !socket.moves.isStateTransfer() {
			t.Fatalf("tag %d: the filter did not mark a complete state transfer", tag)
		}
		read(len(clientFrame(gws.BinaryMessage, true, update)))
		if socket.moves.isStateTransfer() {
			t.Fatalf("tag %d: an independent Update inherited the preceding state transfer", tag)
		}
	}
}
