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
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The variables TestCaptureTheStatusFrameFixtures reads. It writes nothing unless the first names
// a directory, so a run of the package's tests leaves the fixtures alone.
const (
	// statusFramesDirectoryEnv names the directory the traces are written to, the
	// cmd/dispatch/testdata/status-frames of the checkout they are for.
	statusFramesDirectoryEnv = "DISPATCH_CAPTURE_STATUS_FRAMES"
	// statusFramesCommitEnv names the commit the service under capture is built from, in 40
	// lowercase hex digits. Each trace names it, and the test cannot read it off the code it runs.
	statusFramesCommitEnv = "DISPATCH_CAPTURE_STATUS_FRAMES_COMMIT"
	// statusFramesOwedEnv, set to 1, adds the row owed-status-at-the-end, whose trace holds only on
	// a service whose room answers an edit once what the room integrated of it is stored.
	statusFramesOwedEnv = "DISPATCH_CAPTURE_STATUS_FRAMES_OWED"
)

// fullCommitID is the form statusFramesCommitEnv takes: a whole commit ID, never an abbreviation,
// which a later commit can make ambiguous, or a branch name, which moves.
var fullCommitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// The Hocuspocus message types the capture's page reads and writes beside the awareness update
// (hocuspocusAwareness): the type that follows the document's name in each message (ygo
// provider/websocket/server.go).
const (
	hocuspocusSyncType           = 0
	hocuspocusAuthType           = 2
	hocuspocusQueryAwarenessType = 3
	hocuspocusStatelessType      = 5
	hocuspocusSyncStatusType     = 8
)

// The expect lines of a trace: the state of one frame the page sent that the room answers with a
// SyncStatus (a sync SyncStep2 or Update), in the order the frames were sent.
const (
	// frameAcknowledged: the room answered the frame with a SyncStatus of 1.
	frameAcknowledged = "acknowledged"
	// frameNotStored: the room answered the frame with a SyncStatus of 0.
	frameNotStored = "not-stored"
	// frameNoAnswer: the server ended the socket before it answered the frame.
	frameNoAnswer = "no-answer"
	// framePending: the capture stopped reading with the frame unanswered and the socket open.
	framePending = "pending"
)

// owedEditHold is how long the row owed-status-at-the-end holds the store of its edit. It covers
// the steps from the hold to the room's close of the socket, which take milliseconds; a hold that
// ran out first would let the edit's answer go out before the close, and the row then fails on
// that answer rather than write a trace that says the edit was unanswered. The room's close waits
// for the held store, so the row takes this long.
const owedEditHold = 10 * time.Second

// statusFrameShape is one trace the capture writes: its name, which is its file's; what it
// arranges, in a sentence the trace carries as a comment; whether it is the row statusFramesOwedEnv
// adds; the expect line of each frame its page sends that the room answers with a SyncStatus, in
// the order sent, written as the row arranged them and never read off the trace; and the steps
// that arrange it, on a page's socket to a room of the row's own, returning that socket once the
// trace is whole.
type statusFrameShape struct {
	name    string
	about   string
	owed    bool
	expect  []string
	arrange func(t *testing.T) *statusFramePage
}

var statusFrameShapes = []statusFrameShape{
	{
		name:   "edit-answered-1",
		about:  "A writable page's handshake, then one edit: the room answers the page's SyncStep2 and the edit with a SyncStatus of 1 each.",
		expect: []string{frameAcknowledged, frameAcknowledged},
		arrange: func(t *testing.T) *statusFramePage {
			_, artifactID, serverURL := statusFrameRoom(t)
			socket := dialWritableStatusFramePage(t, serverURL, artifactID)
			socket.handshake()
			socket.sendSync(ygsync.EncodeUpdate(typedParagraph(t, "An edit the room answers.")))
			socket.readUntil("the room's SyncStatus for the edit", func() bool { return len(socket.statuses) == 2 })
			return socket
		},
	},
	{
		name:   "edit-answered-0",
		about:  "A page the room admits read-only, since it creates above the schema version the server reads: the room answers its handshake's SyncStep2, which carries nothing the room lacks, with 1, and its edit with 0.",
		expect: []string{frameAcknowledged, frameNotStored},
		arrange: func(t *testing.T) *statusFramePage {
			_, artifactID, serverURL := statusFrameRoom(t)
			socket := dialStatusFramePage(t, serverURL, artifactID, page(pmdoc.SchemaVersion()+1, pmdoc.SchemaVersion()+1))
			socket.handshake()
			socket.sendSync(ygsync.EncodeUpdate(typedParagraph(t, "An edit of a read-only page.")))
			socket.readUntil("the room's SyncStatus for the edit", func() bool { return len(socket.statuses) == 2 })
			return socket
		},
	},
	{
		name:   "query-awareness",
		about:  "A writable page's handshake, then a QueryAwareness, which the room answers with its awareness.",
		expect: []string{frameAcknowledged},
		arrange: func(t *testing.T) *statusFramePage {
			_, artifactID, serverURL := statusFrameRoom(t)
			socket := dialWritableStatusFramePage(t, serverURL, artifactID)
			socket.handshake()
			before := socket.awareness
			socket.send(documentMessage(artifactID, hocuspocusQueryAwarenessType, nil))
			socket.readUntil("the room's answer to the QueryAwareness", func() bool { return socket.awareness > before })
			return socket
		},
	},
	{
		name:   "room-sync",
		about:  "A writable page's handshake, in which the room sends its SyncStep1 and its SyncStep2, then an edit of another page of the room, which the room relays to this page as an Update.",
		expect: []string{frameAcknowledged},
		arrange: func(t *testing.T) *statusFramePage {
			_, artifactID, serverURL := statusFrameRoom(t)
			socket := dialWritableStatusFramePage(t, serverURL, artifactID)
			socket.handshake()
			before := socket.updates
			other := dialWritableStatusFramePage(t, serverURL, artifactID)
			other.sendSync(ygsync.EncodeUpdate(typedParagraph(t, "An edit another page of the room makes.")))
			socket.readUntil("the other page's edit, relayed by the room", func() bool { return socket.updates > before })
			return socket
		},
	},
	{
		name:   "owed-status-at-the-end",
		about:  "A writable page's handshake, then an edit whose store a persistence hold keeps, then the room's close, which ends the socket with the edit unanswered.",
		owed:   true,
		expect: []string{frameAcknowledged, frameNoAnswer},
		arrange: func(t *testing.T) *statusFramePage {
			service, artifactID, serverURL := statusFrameRoom(t)
			socket := dialWritableStatusFramePage(t, serverURL, artifactID)
			socket.handshake()
			// Every store before the edit's has landed, so the room's next durable append is the
			// edit's own.
			waitForLandedAppends(t, service, artifactID)
			if err := service.HoldRoomPersistence(artifactID, owedEditHold); err != nil {
				t.Fatalf("hold the room's appends: %v", err)
			}
			socket.sendSync(ygsync.EncodeUpdate(typedParagraph(t, "An edit whose store the hold keeps.")))
			waitFor(t, roomWait(t), "the room to take the edit and wait on its store", func() bool {
				return service.hasDurableAppend(artifactID)
			})
			closed := make(chan error, 1)
			go func() { closed <- service.srv.CloseRoom(artifactID, true) }()
			socket.readToTheEnd("the room's close of the socket")
			if err := testwait.Receive(t, "the room's close to return once the held store ends", closed); err != nil {
				t.Fatalf("close the room: %v", err)
			}
			return socket
		},
	},
	{
		name:   "edit-refused",
		about:  "A writable page's handshake, then an edit the room answers with 1, then an edit by the same client that puts a list in a requirement: the room sends the refusal message naming the list's client and clock, answers the list with a SyncStatus of 0, and closes the socket with 4413 DOC_UPDATE_REFUSED.",
		expect: []string{frameAcknowledged, frameAcknowledged, frameNotStored},
		arrange: func(t *testing.T) *statusFramePage {
			_, artifactID, serverURL := statusFrameRoom(t)
			socket := dialWritableStatusFramePage(t, serverURL, artifactID)
			socket.handshake()
			// The page's client types a paragraph before the list, so the refusal names a clock past
			// that edit's, and packages/proof-editor/tests/refusal-trace.test.ts plays both edits to
			// the pending sync, which keeps the earlier one. The room takes the earlier edit first:
			// the list continues its client's clock, and without that edit it would park unjudged.
			socket.sendSync(ygsync.EncodeUpdate(docspeer.Transact(socket.doc, typeParagraph(socket.doc, "An edit before the refused one."))))
			socket.readUntil("the room's SyncStatus for the first edit", func() bool { return len(socket.statuses) == 2 })
			list := pageChild("requirement", "bullet_list")(t, socket.doc)
			socket.refusing(list)
			socket.sendSync(ygsync.EncodeUpdate(list))
			socket.readTheAnswers("the room's SyncStatus for the list")
			return socket
		},
	},
	{
		name:   "edit-parks",
		about:  "A writable page's handshake, then an edit whose structs build on edits the room lacks: the room parks it and answers it with a SyncStatus of 1, as an earlier build does, with no refusal message and no close.",
		expect: []string{frameAcknowledged, frameAcknowledged},
		arrange: func(t *testing.T) *statusFramePage {
			service, artifactID, serverURL := statusFrameRoom(t)
			socket := dialWritableStatusFramePage(t, serverURL, artifactID)
			socket.handshake()
			// The history's update types into a requirement its predecessor creates, on a base this
			// room never held.
			socket.sendSync(ygsync.EncodeUpdate(makeGuardedHistory(t, false).update))
			socket.readTheAnswers("the room's SyncStatus for the parked edit")
			if service.srv.GetDoc(artifactID).PendingStats().Guarded == 0 {
				t.Fatal("the room answered the edit and parks none of it")
			}
			return socket
		},
	},
	{
		name:   "step2-refused",
		about:  "A writable page asks for the document and, holding it, makes an edit and then, by the same client at later clocks, puts a list in a requirement before it answers the room's SyncStep1, so its SyncStep2 holds both, as a reconnect's holds the edits the page has not sent: the room sends the refusal message naming the list's client and clock alone, answers the SyncStep2 with a SyncStatus of 0, and closes the socket with 4413 DOC_UPDATE_REFUSED.",
		expect: []string{frameNotStored},
		arrange: func(t *testing.T) *statusFramePage {
			_, artifactID, serverURL := statusFrameRoom(t)
			socket := dialStatusFramePage(t, serverURL, artifactID, writableStatusFramePage())
			// The page answers the room's SyncStep1 once it holds the room's document and has made
			// both edits, so the trace carries the document the edits build on, which
			// packages/proof-editor/tests/refusal-trace.test.ts builds its page on, and the SyncStep2
			// still holds both. A page that held the document before it dialed is sent none of it.
			// It holds that SyncStep1 from before its token, since the room can send it with its
			// answer to the token.
			socket.holdStep1 = true
			socket.answerToken()
			socket.sendSync(ygsync.EncodeSyncStep1(socket.doc))
			socket.readUntil("the room's SyncStep1 and its document", func() bool { return socket.heldStep1 != nil && socket.step2s == 1 })
			docspeer.Transact(socket.doc, typeParagraph(socket.doc, "An edit the SyncStep2 holds beside the list."))
			list := pageChild("requirement", "bullet_list")(t, socket.doc)
			socket.refusing(list)
			socket.answerHeldStep1()
			socket.readTheAnswers("the room's SyncStatus for the page's SyncStep2")
			return socket
		},
	},
}

// TestCaptureTheStatusFrameFixtures writes the traces cmd/dispatch's
// TestTheStatusPeerReadsEachCapturedTrace reads, and packages/proof-editor's
// tests/refusal-trace.test.ts reads two of: for each shape, every message one page's document
// socket wrote and read, from the dial to the end of the capture, with the payload of each
// stateless message the room sent, how the socket ended, and the state of each frame the page
// sent that the room answers with a SyncStatus. It runs only when statusFramesDirectoryEnv names
// a directory, and then needs statusFramesCommitEnv. The row owed-status-at-the-end runs only with
// statusFramesOwedEnv=1 too: it holds only where the room answers an edit once what the room
// integrated of it is stored, which a room that answers when it applies the edit does not.
//
// Each row checks that its run bore out its expect lines before it writes them: the SyncStatus
// flags the page read are, in order, the 1 of each acknowledged frame and the 0 of each frame not
// stored; the socket ended where a frame has no answer and is open where one is pending; and the
// page sent one frame the room answers for each expect line. A row whose room refuses a frame
// checks the refusal too: the one refusal message the page read names the client and clock the
// row's refused edit starts at and no other, it and then the refused frame's SyncStatus of 0 are
// the last messages the page read, and the room closed the socket with 4413 DOC_UPDATE_REFUSED;
// every other row's page read no refusal message. A row whose run did otherwise fails and writes
// no trace. A stateless message that is no refusal message goes into the trace and is checked no
// further: the room sends others, and a page that does not know a payload ignores it.
func TestCaptureTheStatusFrameFixtures(t *testing.T) {
	t.Parallel()
	directory := os.Getenv(statusFramesDirectoryEnv)
	if directory == "" {
		t.Skipf("%s is unset; set it to the directory the traces are written to, cmd/dispatch/testdata/status-frames, with %s naming the commit they are captured at",
			statusFramesDirectoryEnv, statusFramesCommitEnv)
	}
	commit := os.Getenv(statusFramesCommitEnv)
	if !fullCommitID.MatchString(commit) {
		t.Fatalf("%s=%q; set it to the whole commit ID, in lowercase hex, of the tree under capture", statusFramesCommitEnv, commit)
	}
	ygo, err := ygoBuild()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("make the traces' directory: %v", err)
	}
	owed := os.Getenv(statusFramesOwedEnv) == "1"
	for _, shape := range statusFrameShapes {
		if shape.owed && !owed {
			t.Logf("%s is not captured: it runs only with %s=1, on a tree whose room answers an edit once what it integrated is stored", shape.name, statusFramesOwedEnv)
			continue
		}
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			socket := shape.arrange(t)
			socket.requireArranged(shape.expect)
			path := filepath.Join(directory, shape.name+".trace")
			if err := os.WriteFile(path, socket.trace(shape, commit, ygo), 0o644); err != nil {
				t.Fatalf("write the trace: %v", err)
			}
			t.Logf("wrote %s: %d message and stateless lines, end %s, expect %v", path, len(socket.lines), socket.end(), shape.expect)
		})
	}
}

// ygoBuild is the module and version of ygo the test binary was built with, as a trace names it:
// the replacement go.mod puts in place of github.com/reearth/ygo, or that module itself.
func ygoBuild() (string, error) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", errors.New("the test binary carries no build information to name the ygo it was built with")
	}
	for _, module := range info.Deps {
		if module.Path != "github.com/reearth/ygo" {
			continue
		}
		if module.Replace != nil {
			module = module.Replace
		}
		if module.Version == "" {
			return "", fmt.Errorf("the test binary was built with ygo from %s, which has no version for a trace to name", module.Path)
		}
		return module.Path + " " + module.Version, nil
	}
	return "", errors.New("the test binary's build information names no module for github.com/reearth/ygo")
}

// statusFrameSeed is the text of every row's room: a paragraph, and a requirement, which the
// refusal rows put a list in.
const statusFrameSeed = "before\n\n:::requirement{#requirement}\nRequired.\n:::\n"

// statusFrameRoom is a document on an open issue with its seeded text (statusFrameSeed) stored,
// served over HTTP by a service of its own on a database of its own whose room appends a test can
// hold (newHeldAppendsService). Its settlement waits an hour, so no repair of the room's sends a
// page a frame the row did not arrange.
func statusFrameRoom(t *testing.T) (service *Service, artifactID, serverURL string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID = createDocument(t, database, statusFrameSeed)
	service, server := newHeldAppendsService(t, database)
	seedServiceText(t, service, artifactID, statusFrameSeed)
	waitForLandedAppends(t, service, artifactID)
	return service, artifactID, server.URL
}

// writableStatusFramePage is the query of a page the room admits writable: one that reads and
// creates what this process does.
func writableStatusFramePage() url.Values {
	return page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
}

// statusFramePage is one page's document socket that records every whole websocket message it
// writes and reads, in the order it wrote or read them, and behaves as a browser's provider does:
// it applies each sync message of the room's to its own copy of the document and answers the
// room's SyncStep1 with a SyncStep2, at once unless a row holds that answer back (holdStep1). It
// counts what a row waits for: the flag of each SyncStatus, in order, the SyncStep2, Update and
// awareness messages it read, and the frames it sent that the room answers with a SyncStatus. One
// goroutine, the row's, writes and reads it.
type statusFramePage struct {
	t          *testing.T
	connection *gws.Conn
	artifactID string
	doc        *crdt.Doc
	// lines are the trace's message lines: "sent <hex>" and "read <hex>", and after the read line
	// of each stateless message its "stateless <payload>" line.
	lines []string
	// reads is the Hocuspocus type of each message the page read, in order.
	reads     []uint64
	statuses  []uint64
	step2s    int
	updates   int
	awareness int
	answered  int
	// tokenAnswers counts the room's answers to the page's token (dialWritableStatusFramePage).
	tokenAnswers int
	// stateless is the payload of each stateless message the page read, in order.
	stateless []string
	// holdStep1, set before the page asks for the document, has it keep the room's SyncStep1 in
	// heldStep1 rather than answer it, until the row answers it (answerHeldStep1).
	holdStep1 bool
	heldStep1 []byte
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
// socket's end, the close that follows a refused frame's SyncStatus. A room that took the frame
// answers it 1, which requireArranged then fails on, rather than wait for an end that never comes.
func (s *statusFramePage) readTheAnswers(what string) {
	s.t.Helper()
	s.readUntil(what, func() bool { return len(s.statuses) == s.answered })
	if last := len(s.statuses) - 1; last >= 0 && s.statuses[last] == 0 {
		s.readToTheEnd("the close after " + what)
	}
}

// refusing names, for update, an edit of the page's that the row sends and the room refuses, the
// client and clock the room's refusal message must name alone: the update's client, and the first
// clock it inserts at. The update inserts for one client, as one edit of a page does.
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

// answerHeldStep1 answers the room's SyncStep1 the page held (holdStep1) as a provider answers
// it: with the SyncStep2 of what the page's copy of the document holds now that the room's state
// vector lacks.
func (s *statusFramePage) answerHeldStep1() {
	s.t.Helper()
	if s.heldStep1 == nil {
		s.t.Fatal("the page holds no SyncStep1 of the room's to answer")
	}
	reply, err := ygsync.EncodeSyncStep2(s.doc, s.heldStep1)
	if err != nil {
		s.t.Fatalf("answer the room's SyncStep1: %v", err)
	}
	s.sendSync(reply)
}

// readOne reads the room's next message, until rowDeadline, and records it. A read that fails on
// anything but that deadline is the socket's end: a close frame, or the connection closed under
// it. A read that reaches the deadline fails the test, naming what it waited for. A sync message
// is applied to the page's copy of the document, and the room's SyncStep1 answered with the page's
// SyncStep2 or held (holdStep1); a stateless message's payload is recorded after its read line;
// the flag of a SyncStatus and each SyncStep2, Update and awareness message are counted.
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
			if s.holdStep1 {
				s.heldStep1 = payload
			} else {
				s.sendSync(reply)
			}
		case ygsync.MsgSyncStep2:
			s.step2s++
		case ygsync.MsgUpdate:
			s.updates++
		}
	case hocuspocusAwareness:
		s.awareness++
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

// requireArranged fails the test unless the run bore out expect: the page sent one frame the room
// answers with a SyncStatus for each expect line, the flags it read are, in order, 1 for each
// acknowledged frame and 0 for each frame not stored, and the socket ended where a frame has no
// answer and is open where one is pending. A close frame's reason must be one an end line can
// write, and the page must have read the room's refusal (requireRefusal) where the row's room
// refuses a frame (refusing), and no refusal message where it does not.
func (s *statusFramePage) requireArranged(expect []string) {
	s.t.Helper()
	if len(expect) != s.answered {
		s.t.Fatalf("the row expects %d frames the room answers with a SyncStatus, and the page sent %d", len(expect), s.answered)
	}
	var flags []uint64
	for _, state := range expect {
		switch state {
		case frameAcknowledged:
			flags = append(flags, 1)
		case frameNotStored:
			flags = append(flags, 0)
		case frameNoAnswer:
			if s.ended == nil {
				s.t.Fatal("the row expects a frame with no answer, and the socket is still open")
			}
		case framePending:
			if s.ended != nil {
				s.t.Fatalf("the row expects a frame still pending, and the socket ended (%v)", s.ended)
			}
		default:
			s.t.Fatalf("the row expects %q, which is no state a trace names", state)
		}
	}
	if !slices.Equal(s.statuses, flags) {
		s.t.Fatalf("the page read the SyncStatus flags %v, and the row's expect lines %v call for %v", s.statuses, expect, flags)
	}
	if closed, framed := s.closeFrame(); framed && (closed.Text == "" || strings.ContainsFunc(closed.Text, func(r rune) bool { return r < '!' || r > '~' })) {
		s.t.Fatalf("the room closed the socket with %d and the reason %q, which a trace's end line cannot write: it takes one word of printable ASCII", closed.Code, closed.Text)
	}
	if s.refused != nil {
		s.requireRefusal()
	} else if refusals := s.refusals(); len(refusals) > 0 {
		s.t.Fatalf("the page read the refusal messages %q, and the row arranges none", refusals)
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

// end is the trace's end line after its word "end": "open" while the socket is open; "closed",
// the close's code and its reason once the room ended the socket with a close frame; and "closed"
// alone once the connection ended under the socket with no close frame (closeFrame).
func (s *statusFramePage) end() string {
	closed, framed := s.closeFrame()
	switch {
	case s.ended == nil:
		return "open"
	case !framed:
		return "closed"
	}
	return fmt.Sprintf("closed %d %s", closed.Code, closed.Text)
}

// trace is the file of the row's trace: its two header comments, the shape's sentence as a
// comment, each message line with the stateless line after each stateless message's, the end line,
// and the shape's expect lines.
func (s *statusFramePage) trace(shape statusFrameShape, commit, ygo string) []byte {
	var trace strings.Builder
	fmt.Fprintf(&trace, "# status-frames trace %s\n", shape.name)
	fmt.Fprintf(&trace, "# captured at %s with %s by TestCaptureTheStatusFrameFixtures\n", commit, ygo)
	fmt.Fprintf(&trace, "# %s\n", shape.about)
	for _, line := range s.lines {
		trace.WriteString(line + "\n")
	}
	fmt.Fprintf(&trace, "end %s\n", s.end())
	for _, state := range shape.expect {
		fmt.Fprintf(&trace, "expect %s\n", state)
	}
	return []byte(trace.String())
}

// A room can head each answer to a page's SyncStep1 with a stateless message of its own. The
// capture's page reads past a payload it does not know, and its row bears out its expect lines as
// it would without that message: a handshake acknowledged with no refusal, and a refused edit with
// its one refusal message last before the SyncStatus of 0. The room is a script on a socket of the
// test's own (scriptedStatusRoom), which sends the message ahead of each answer.
func TestTheCapturesPageReadsPastAStatelessMessageItDoesNotKnow(t *testing.T) {
	t.Parallel()
	const room = "scripted-room"
	for _, row := range []struct {
		name   string
		refuse bool
		expect []string
	}{
		{name: "a handshake the room acknowledges", expect: []string{frameAcknowledged}},
		{name: "a handshake, then an edit the room refuses", refuse: true, expect: []string{frameAcknowledged, frameNotStored}},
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
			page.requireArranged(row.expect)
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
