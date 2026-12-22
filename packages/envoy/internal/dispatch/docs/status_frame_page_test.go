package docs

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fullCommitID checks the commit recorded in a saved editor-frame trace.
var fullCommitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Hocuspocus message types that follow the document name.
const (
	hocuspocusSyncType       = 0
	hocuspocusAuthType       = 2
	hocuspocusStatelessType  = 5
	hocuspocusSyncStatusType = 8
)

// writableStatusFramePage is the query of a page the room admits writable: one that reads and
// creates what this process does.
func writableStatusFramePage() url.Values {
	return page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
}

// statusFramePage records a page's WebSocket messages, applies room messages to the page's
// copy of the document and answers the room's SyncStep1. Tests check the replies by frame type
// and compare statuses in order. The test goroutine uses this socket.
type statusFramePage struct {
	t          *testing.T
	connection *gws.Conn
	artifactID string
	doc        *crdt.Doc
	// lines are the trace's message lines: "sent <hex>" and "read <hex>", and after the read line
	// of each stateless message its "stateless <payload>" line.
	lines []string
	// reads is the Hocuspocus type of each message the page read, in order.
	reads    []uint64
	statuses []uint64
	step2s   int
	updates  int
	answered int
	// tokenAnswers counts the room's answers to the page's token (dialWritableStatusFramePage).
	tokenAnswers int
	// stateless is the payload of each stateless message the page read, in order.
	stateless []string
	// refused is the client and clock a row whose room refuses a frame names, which the room's
	// refusal message must name alone (refusing); nil for a row whose room refuses nothing.
	refused *[2]uint64
	// ended is the error the read that found the socket's end returned, nil while it is open.
	ended error
}

// dialStatusFramePage opens a page's socket to artifactID's room presenting query (mustDialPage).
// It closes when the test ends.
func dialStatusFramePage(t *testing.T, serverURL, artifactID string, query url.Values) *statusFramePage {
	t.Helper()
	return &statusFramePage{
		t:          t,
		connection: mustDialPage(t, serverURL, artifactID, query),
		artifactID: artifactID,
		doc:        crdt.New(),
	}
}

// dialWritableStatusFramePage opens a page's socket as dialStatusFramePage does, presenting this
// build's schema versions, and makes it writable (answerToken).
func dialWritableStatusFramePage(t *testing.T, serverURL, artifactID string) *statusFramePage {
	t.Helper()
	page := dialStatusFramePage(t, serverURL, artifactID, writableStatusFramePage())
	page.answerToken()
	return page
}

// answerToken sends the page's token as the editor's provider does as its socket opens, and reads
// until the room answers it: a socket joins its room read-only, and that answer is what makes it
// writable (Service.authorizeSchemaVersion).
func (s *statusFramePage) answerToken() {
	s.t.Helper()
	s.send(hocuspocusTokenMessage(s.artifactID, strconv.Itoa(pmdoc.SchemaVersion())))
	s.readUntil("the room's answer to the page's token", func() bool { return s.tokenAnswers == 1 })
}

// send writes message to the room and records it.
func (s *statusFramePage) send(message []byte) {
	s.t.Helper()
	if err := s.connection.WriteMessage(gws.BinaryMessage, message); err != nil {
		s.t.Fatalf("send a message to the room: %v", err)
	}
	s.lines = append(s.lines, "sent "+hex.EncodeToString(message))
}

// sendSync sends syncMessage in a Hocuspocus sync message, as a provider does, and counts it when
// the room answers it with a SyncStatus: a SyncStep2 or an Update.
func (s *statusFramePage) sendSync(syncMessage []byte) {
	s.t.Helper()
	kind, _, err := ygsync.ReadSyncMessage(syncMessage)
	if err != nil {
		s.t.Fatalf("read the sync message the page sends: %v", err)
	}
	s.send(hocuspocusSyncMessage(s.artifactID, syncMessage))
	if kind == ygsync.MsgSyncStep2 || kind == ygsync.MsgUpdate {
		s.answered++
	}
}

// handshake is a provider's opening: the page asks for the document with its SyncStep1, answers
// the room's SyncStep1 with its SyncStep2, and reads until it holds the room's answer, which a
// SyncStep2 ends, and the SyncStatus of its own SyncStep2.
func (s *statusFramePage) handshake() {
	s.t.Helper()
	s.sendSync(ygsync.EncodeSyncStep1(s.doc))
	s.readUntil("the room's document and its SyncStatus for the page's SyncStep2", func() bool {
		return s.step2s == 1 && len(s.statuses) == 1
	})
}

// readUntil reads the room's messages until done holds, failing the test, naming what it waited
// for, when the socket ends first.
func (s *statusFramePage) readUntil(what string, done func() bool) {
	s.t.Helper()
	for !done() {
		if s.ended != nil {
			s.t.Fatalf("the socket ended (%v) before %s", s.ended, what)
		}
		s.readOne(what)
	}
}

// readToTheEnd reads the room's messages until the socket ends.
func (s *statusFramePage) readToTheEnd(what string) {
	s.t.Helper()
	for s.ended == nil {
		s.readOne(what)
	}
}

// readTheAnswers reads the room's messages until the page holds a SyncStatus for each frame it
// sent that the room answers with one, and then, where the last of them is a 0, on to the
// socket's end, the close that follows a refused frame's SyncStatus.
func (s *statusFramePage) readTheAnswers(what string) {
	s.t.Helper()
	s.readUntil(what, func() bool { return len(s.statuses) == s.answered })
	if last := len(s.statuses) - 1; last >= 0 && s.statuses[last] == 0 {
		s.readToTheEnd("the close after " + what)
	}
}

// refusing records the client and first inserted clock that the room must report for update.
func (s *statusFramePage) refusing(update []byte) {
	s.t.Helper()
	ranges, err := insertedRanges(update)
	if err != nil || len(ranges) == 0 {
		s.t.Fatalf("read what the refused edit inserts: %d ranges, %v", len(ranges), err)
	}
	first := ranges[0]
	for _, span := range ranges {
		if span.client != first.client {
			s.t.Fatalf("the refused edit inserts for the clients %d and %d, and the row names one", first.client, span.client)
		}
		first.clock = min(first.clock, span.clock)
	}
	s.refused = &[2]uint64{uint64(first.client), first.clock}
}

// readOne reads the room's next message, until rowDeadline, and records it. A read that fails on
// anything but that deadline is the socket's end: a close frame, or the connection closed under
// it. A read that reaches the deadline fails the test, naming what it waited for. A sync message
// is applied to the page's copy of the document, and the room's SyncStep1 answered with the page's
// SyncStep2. The test records stateless payloads and the status of each SyncStep2 and Update.
func (s *statusFramePage) readOne(what string) {
	s.t.Helper()
	_ = s.connection.SetReadDeadline(rowDeadline(s.t))
	_, message, err := s.connection.ReadMessage()
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			s.t.Fatalf("the socket was still open at the read deadline, waiting for %s: %v", what, err)
		}
		s.ended = err
		return
	}
	s.lines = append(s.lines, "read "+hex.EncodeToString(message))
	_, kind, read, named := documentMessageKind(message)
	if !named {
		s.t.Fatalf("read the document name and type of the room's message %x", message)
	}
	s.reads = append(s.reads, kind)
	switch kind {
	case hocuspocusSyncType:
		payload := message[read:]
		syncKind, _, err := ygsync.ReadSyncMessage(payload)
		if err != nil {
			s.t.Fatalf("read the room's sync message %x: %v", message, err)
		}
		reply, err := ygsync.ApplySyncMessage(s.doc, payload, nil)
		if err != nil {
			s.t.Fatalf("apply the room's sync message %x: %v", message, err)
		}
		switch syncKind {
		case ygsync.MsgSyncStep1:
			s.sendSync(reply)
		case ygsync.MsgSyncStep2:
			s.step2s++
		case ygsync.MsgUpdate:
			s.updates++
		}
	case hocuspocusAuthType:
		s.tokenAnswers++
	case hocuspocusStatelessType:
		frame, err := decodeRoomFrame(message)
		if err != nil {
			s.t.Fatalf("read the payload of the room's stateless message %x: %v", message, err)
		}
		payload := frame.stateless
		// The stateless line writes the payload as a JSON string, which holds any text on one
		// line and reads back the same in Go and in the browser's TypeScript, UTF-8 text alone.
		if !utf8.ValidString(payload) {
			s.t.Fatalf("the room's stateless message %x holds a payload that is not UTF-8, which a trace's stateless line cannot write", message)
		}
		quoted, err := json.Marshal(payload)
		if err != nil {
			s.t.Fatalf("write the payload of the room's stateless message %x as JSON: %v", message, err)
		}
		s.stateless = append(s.stateless, payload)
		s.lines = append(s.lines, "stateless "+string(quoted))
	case hocuspocusSyncStatusType:
		flag, err := encoding.NewDecoder(message[read:]).ReadVarUint()
		if err != nil {
			s.t.Fatalf("read the flag of the room's SyncStatus %x: %v", message, err)
		}
		s.statuses = append(s.statuses, flag)
	}
}

// refusals is each stateless payload the page read that is a refusal message
// (contracts.DocumentUpdateRefusedMessagePrefix), in order.
func (s *statusFramePage) refusals() []string {
	var refusals []string
	for _, payload := range s.stateless {
		if strings.HasPrefix(payload, contracts.DocumentUpdateRefusedMessagePrefix) {
			refusals = append(refusals, payload)
		}
	}
	return refusals
}

// requireRefusal fails the test unless the page read the room's refusal of the frame the row
// named (refusing): one refusal message, whose pairs are the client and clock the row named and
// no other; that message and then a SyncStatus as the last two messages the page read; and the
// socket's end with the close 4413 DOC_UPDATE_REFUSED.
func (s *statusFramePage) requireRefusal() {
	s.t.Helper()
	refusals := s.refusals()
	if len(refusals) != 1 {
		s.t.Fatalf("the page read the refusal messages %q, and the row expects one", refusals)
	}
	var pairs [][]uint64
	if json.Unmarshal([]byte(strings.TrimPrefix(refusals[0], contracts.DocumentUpdateRefusedMessagePrefix)), &pairs) != nil || len(pairs) != 1 || !slices.Equal(pairs[0], s.refused[:]) {
		s.t.Fatalf("the room's refusal message is %q, and the row expects %s[[%d,%d]], naming the refused edit's client and first clock alone",
			refusals[0], contracts.DocumentUpdateRefusedMessagePrefix, s.refused[0], s.refused[1])
	}
	if last := len(s.reads) - 1; last < 1 || s.reads[last-1] != hocuspocusStatelessType || s.stateless[len(s.stateless)-1] != refusals[0] || s.reads[last] != hocuspocusSyncStatusType {
		s.t.Fatalf("the page read messages of the types %v, and the row expects the refusal message and then a SyncStatus last", s.reads)
	}
	closed, framed := s.closeFrame()
	if !framed || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
		s.t.Fatalf("the socket ended with %v, and the row expects the close %d %s", s.ended, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
	}
}

// closeFrame is the close frame the room ended the socket with, and whether it sent one. gorilla
// reports a connection that ended with no close frame either as an error of the connection or as
// a CloseError of the code 1006 (CloseAbnormalClosure), which RFC 6455 keeps out of every close
// frame.
func (s *statusFramePage) closeFrame() (*gws.CloseError, bool) {
	var closed *gws.CloseError
	if !errors.As(s.ended, &closed) || closed.Code == gws.CloseAbnormalClosure {
		return nil, false
	}
	return closed, true
}

// A room can head each answer to a page's SyncStep1 with a stateless message of its own. The page
// reads past a payload it does not know: a handshake the room acknowledges reads as no refusal,
// and a refused edit passes requireRefusal with its one refusal message last before the
// SyncStatus of 0. The room is a script on a socket of the test's own (scriptedStatusRoom), which
// sends the message ahead of each answer.
func TestTheStatusFramePageReadsPastAStatelessMessageItDoesNotKnow(t *testing.T) {
	t.Parallel()
	const room = "scripted-room"
	for _, row := range []struct {
		name     string
		refuse   bool
		statuses []uint64
	}{
		{name: "a handshake the room acknowledges", statuses: []uint64{1}},
		{name: "a handshake, then an edit the room refuses", refuse: true, statuses: []uint64{1, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			page := &statusFramePage{t: t, connection: scriptedStatusRoom(t, room, "a payload this page does not know"), artifactID: room, doc: crdt.New()}
			page.handshake()
			if row.refuse {
				edit := typedParagraph(t, "An edit the room refuses.")
				page.refusing(edit)
				page.sendSync(ygsync.EncodeUpdate(edit))
				page.readTheAnswers("the room's SyncStatus for the edit")
			}
			if len(page.stateless) == 0 || page.stateless[0] != "a payload this page does not know" {
				t.Fatalf("the page read the stateless messages %q, and the room headed its answer with one", page.stateless)
			}
			if !slices.Equal(page.statuses, row.statuses) {
				t.Fatalf("the page read the SyncStatus flags %v, want %v", page.statuses, row.statuses)
			}
			if row.refuse {
				page.requireRefusal()
			} else if refusals := page.refusals(); len(refusals) > 0 {
				t.Fatalf("the page read the refusal messages %q, and the room refused nothing", refusals)
			}
		})
	}
}

// scriptedStatusRoom dials a socket to a room that answers a page as ygo's server does, with an
// empty document, and heads each answer to the page's SyncStep1 with a stateless message carrying
// payload: it sends its own SyncStep1 as the socket opens, answers the page's SyncStep1 with that
// message and its SyncStep2, the page's SyncStep2 with a SyncStatus of 1, and the page's Update
// with the refusal message naming the update's client and first clock, a SyncStatus of 0 and the
// close 4413 DOC_UPDATE_REFUSED. The socket and the room close when the test ends, and the cleanup
// waits for the room's handler to return, so it reports nothing after the test.
func scriptedStatusRoom(t *testing.T, room, payload string) *gws.Conn {
	t.Helper()
	served := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served)
		connection, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade the page's socket: %v", err)
			return
		}
		defer func() { _ = connection.Close() }()
		doc := crdt.New()
		write := func(kind uint64, body []byte) bool {
			if err := connection.WriteMessage(gws.BinaryMessage, documentMessage(room, kind, body)); err != nil {
				t.Errorf("write the room's message of type %d: %v", kind, err)
				return false
			}
			return true
		}
		stateless := func(text string) []byte {
			return encoding.EncodeBytes(func(encoder *encoding.Encoder) { encoder.WriteVarString(text) })
		}
		status := func(flag uint64) []byte {
			return encoding.EncodeBytes(func(encoder *encoding.Encoder) { encoder.WriteVarUint(flag) })
		}
		if !write(hocuspocusSyncType, ygsync.EncodeSyncStep1(doc)) {
			return
		}
		_ = connection.SetReadDeadline(rowDeadline(t))
		for {
			_, message, err := connection.ReadMessage()
			if err != nil {
				return
			}
			_, kind, read, named := documentMessageKind(message)
			if !named || kind != hocuspocusSyncType {
				continue
			}
			syncMessage := message[read:]
			syncKind, content, err := ygsync.ReadSyncMessage(syncMessage)
			if err != nil {
				t.Errorf("read the page's sync message %x: %v", message, err)
				return
			}
			switch syncKind {
			case ygsync.MsgSyncStep1:
				step2, err := ygsync.EncodeSyncStep2(doc, syncMessage)
				if err != nil {
					t.Errorf("answer the page's SyncStep1: %v", err)
					return
				}
				if !write(hocuspocusStatelessType, stateless(payload)) || !write(hocuspocusSyncType, step2) {
					return
				}
			case ygsync.MsgSyncStep2:
				if !write(hocuspocusSyncStatusType, status(1)) {
					return
				}
			case ygsync.MsgUpdate:
				ranges, err := insertedRanges(content)
				if err != nil || len(ranges) == 0 {
					t.Errorf("read what the page's update inserts: %d ranges, %v", len(ranges), err)
					return
				}
				first := ranges[0]
				for _, span := range ranges {
					first.clock = min(first.clock, span.clock)
				}
				refusal := fmt.Sprintf("%s[[%d,%d]]", contracts.DocumentUpdateRefusedMessagePrefix, first.client, first.clock)
				if !write(hocuspocusStatelessType, stateless(refusal)) || !write(hocuspocusSyncStatusType, status(0)) {
					return
				}
				closing := gws.FormatCloseMessage(contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
				if err := connection.WriteControl(gws.CloseMessage, closing, rowDeadline(t)); err != nil {
					t.Errorf("close the page's socket: %v", err)
					return
				}
			}
		}
	}))
	testcleanup.Add(t, server.Close)
	connection, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial the scripted room: response=%v err=%v", response, err)
	}
	testcleanup.Add(t, func() {
		_ = connection.Close()
		testwait.Receive(t, "the scripted room's handler to return", served)
	})
	return connection
}
