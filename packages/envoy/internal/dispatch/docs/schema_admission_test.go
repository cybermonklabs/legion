package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// rowDeadline is the deadline every wait of these rows takes: the test binary's, less
// roomWaitMargin for the failed row's cleanups (settlement_credit_test.go). A binary run with no
// deadline (-timeout 0) gives the zero time, which puts no deadline on a socket's reads.
func rowDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		return time.Time{}
	}
	return deadline.Add(-roomWaitMargin)
}

// rowWait is rowDeadline for a wait that takes a duration: the time left until it, or no bound
// when the binary has none.
func rowWait(t *testing.T) time.Duration {
	t.Helper()
	deadline := rowDeadline(t)
	if deadline.IsZero() {
		return math.MaxInt64
	}
	return time.Until(deadline)
}

// fleetProcess writes the server_processes row of another server process straight into the
// registry: one that reads schema version, creates up to creatable and registers owner lock
// protocol ownerLockProtocol, whose last heartbeat is age before the database's now(). A version
// of 0 is the row of a build that predates the fleet columns.
//
// The owner lock protocol is the row's build's, as it registers it: store.OwnerLockProtocol for
// this build and every build after it (processes.admit), and 0, the column's default, for a build
// before that protocol. A row at 0 is an earlier build's arrival, whose insert takes the owner lock
// gate exclusively and so waits for every transaction of this build that holds it - a settlement of
// the document a test seeded among them - for at most 5 seconds, and then fails with 55P03
// (migration 20261115200014_owner_lock_legacy_gate). A row of a later build at 0 would make that
// wait in a test where no such build waits.
func fleetProcess(t *testing.T, service *Service, version, creatable, ownerLockProtocol int, age time.Duration) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', $1, $2, $3, now() - make_interval(secs => $4))`,
		version, creatable, ownerLockProtocol, age.Seconds()); err != nil {
		t.Fatalf("add a server process reading schema version %d: %v", version, err)
	}
}

// The row of the build after this one goes in while a transaction of this build holds an owner
// lock, and with it the owner lock gate, as a settlement of the document a test seeded does while
// that test's page joins (TestARevokeWaitsForTheMessageTheServerHasInFlight): that build's
// registration takes no gate. The gate is read held first, so a row that took it would wait here
// for the registration's 5 seconds and fail.
func TestTheNextBuildsFleetProcessWaitsForNoOwnerLock(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("lock the document's issue: %v", err)
	}
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (
			select from pg_locks
			where locktype = 'advisory' and classid::bigint = $1 and objid::bigint = $2 and objsubid = 2
				and pid = pg_backend_pid() and mode = 'ShareLock' and granted)`,
		store.OwnerLockGateNamespace, store.OwnerLockGateKey).Scan(&held); err != nil {
		t.Fatalf("read the owner lock gate: %v", err)
	}
	if !held {
		t.Fatal("the owner lock's transaction holds no owner lock gate, so this cannot tell a row that waits for it from one that does not")
	}
	version := pmdoc.SchemaVersion()
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
}

// page is the query a page presents on its document socket: schema_version, and schema_creatable
// unless creatable is negative, as a page that sends no schema_creatable does.
func page(version, creatable int) url.Values {
	query := url.Values{"schema_version": {strconv.Itoa(version)}}
	if creatable >= 0 {
		query.Set("schema_creatable", strconv.Itoa(creatable))
	}
	return query
}

// dialPage opens a document socket to artifactID's room as alice's page presenting query, through
// documentDialer.
func dialPage(t *testing.T, serverURL, artifactID string, query url.Values) (*gws.Conn, *http.Response, error) {
	t.Helper()
	address := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID + "?" + query.Encode()
	return documentDialer(t).Dial(address, http.Header{"X-Dispatch-User": []string{"alice"}})
}

// mustDialPage is dialPage for a socket that must be accepted. It closes when the test ends.
func mustDialPage(t *testing.T, serverURL, artifactID string, query url.Values) *gws.Conn {
	t.Helper()
	connection, response, err := dialPage(t, serverURL, artifactID, query)
	if err != nil {
		t.Fatalf("connect a page presenting %v: response=%#v err=%v", query, response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	return connection
}

// sendProbe sends an update the room does not hold: a key of its own in a map no document uses.
// The room answers it with a SyncStatus, 1 when it applied it and 0 when the socket is read-only.
func sendProbe(t *testing.T, connection *gws.Conn, artifactID string) {
	t.Helper()
	doc := crdt.New()
	var update []byte
	doc.OnUpdate(func(u []byte, _ any) { update = append([]byte(nil), u...) })
	probe := doc.GetMap("admission-probe")
	doc.Transact(func(txn *crdt.Transaction) { probe.Set(txn, "probe", "value") })
	sendUpdate(t, connection, artifactID, update)
}

// hocuspocusSyncMessage is the Hocuspocus sync message carrying syncMessage for artifactID's
// document: the document's name, the Hocuspocus sync type, then syncMessage, as a page's provider
// sends it.
func hocuspocusSyncMessage(artifactID string, syncMessage []byte) []byte {
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(hocuspocusSync)
	})
	return append(frame, syncMessage...)
}

// sendUpdate sends update to the room in a Hocuspocus sync Update message, as a page's provider
// sends an edit.
func sendUpdate(t *testing.T, connection *gws.Conn, artifactID string, update []byte) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeUpdate(update))); err != nil {
		t.Fatalf("send the update: %v", err)
	}
}

// sendToken sends token in a Hocuspocus authentication message, as the provider does once its
// socket opens.
func sendToken(t *testing.T, connection *gws.Conn, artifactID, token string) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusTokenMessage(artifactID, token)); err != nil {
		t.Fatalf("send the token: %v", err)
	}
}

// hocuspocusTokenMessage is the Hocuspocus authentication message carrying token for artifactID's
// document, as the provider sends it once its socket opens.
func hocuspocusTokenMessage(artifactID, token string) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(2) // Hocuspocus authentication message.
		encoder.WriteVarUint(0) // Token authentication payload.
		encoder.WriteVarString(token)
	})
}

// readUntil reads the room's messages, until rowDeadline, until it sends one of kind
// (Hocuspocus's message type), and returns the rest of that message.
func readUntil(t *testing.T, connection *gws.Conn, kind uint64) *encoding.Decoder {
	t.Helper()
	_ = connection.SetReadDeadline(rowDeadline(t))
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("read the room's messages for one of type %d: %v", kind, err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			t.Fatalf("read the Hocuspocus document name: %v", err)
		}
		got, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("read the Hocuspocus message type: %v", err)
		}
		if got == kind {
			return decoder
		}
	}
}

// sendSyncStep1 asks the room for its whole document, the sync step 1 a provider sends as its
// socket opens.
func sendSyncStep1(t *testing.T, connection *gws.Conn, artifactID string) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeSyncStep1(crdt.New()))); err != nil {
		t.Fatalf("ask the room for the document: %v", err)
	}
}

// probeWritable sends a probe update and reports whether the room applied it.
func probeWritable(t *testing.T, connection *gws.Conn, artifactID string) bool {
	t.Helper()
	sendProbe(t, connection, artifactID)
	flag, err := readUntil(t, connection, 8).ReadVarUint() // Hocuspocus SyncStatus.
	if err != nil {
		t.Fatalf("read the SyncStatus: %v", err)
	}
	return flag == 1
}

// tokenWritable sends token and reports whether the room authenticated the socket read-write.
func tokenWritable(t *testing.T, connection *gws.Conn, artifactID, token string) bool {
	t.Helper()
	sendToken(t, connection, artifactID, token)
	decoder := readUntil(t, connection, 2) // Hocuspocus authentication.
	subtype, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatalf("read the authentication subtype: %v", err)
	}
	scope, err := decoder.ReadVarString()
	if err != nil || subtype != 2 {
		t.Fatalf("authentication = subtype %d scope %q (%v), want Authenticated", subtype, scope, err)
	}
	return scope == "read-write"
}

// admission is what a page presenting query, and token once its socket opens, is admitted as: by
// the socket's join, which the room's answer to an update sent before the token shows, and by the
// token's answer. A socket joins read-only whatever its page presents (Service.authorize), so the
// first is false in every case and the token's answer is what makes it writable.
func admission(t *testing.T, serverURL, artifactID string, query url.Values, token string) (socket, authenticated bool) {
	t.Helper()
	connection := mustDialPage(t, serverURL, artifactID, query)
	socket = probeWritable(t, connection, artifactID)
	authenticated = tokenWritable(t, connection, artifactID, token)
	_ = connection.Close()
	return socket, authenticated
}

// A pass counts the sockets it closed on that pass, and no socket a pass before it closed, whose
// admission stays registered until its own ServeHTTP removes it. Here the admissions are made
// as authorize makes them (admitSchemaSocket) and no ServeHTTP removes any, so every one stays
// registered through both passes: two pages reading this build's version, which a process that
// creates one version above it stops admitting, and a page reading that version, which it keeps
// admitting. The first pass once that process joins closes the two and counts 2; the second
// finds the two revoked and the third admitted, closes nothing and counts 0; and the third's
// socket is writable throughout.
func TestAdmissionRecheckCountsOnlyTheSocketsThatPassClosed(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	token := strconv.Itoa(version)
	losing := schemaPage{version: version, creatable: creatable, valid: true}
	staying := schemaPage{version: version + 1, creatable: creatable, valid: true}
	for name, presented := range map[string]schemaPage{"this build's": losing, "the next build's": staying} {
		if !(schemaFleet{minVersion: version, maxCreatable: creatable}).admits(presented, 0) {
			t.Fatalf("%s page is not admitted writable by this process alone", name)
		}
	}
	firstCtx, first := admitSchemaSocket(t, service, artifactID, token, losing, true)
	secondCtx, second := admitSchemaSocket(t, service, artifactID, token, losing, true)
	controlCtx, control := admitSchemaSocket(t, service, artifactID, strconv.Itoa(version+1), staying, true)

	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("a pass under this process alone: %v", err)
	}
	requireRecheckCounts(t, service, "after a pass under this process alone", 1, 0)
	fleetProcess(t, service, version+2, version+1, store.OwnerLockProtocol, 0)
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("the pass after a process creating version %d joined: %v", version+1, err)
	}
	requireRecheckCounts(t, service, fmt.Sprintf("after the pass that closed the two pages reading version %d", version), 2, 2)
	for what, ctx := range map[string]context.Context{"the first": firstCtx, "the second": secondCtx} {
		if cause := context.Cause(ctx); !errors.Is(cause, errSchemaRevoked) {
			t.Errorf("%s socket reading version %d ended with %v, want the revoke's cause", what, version, cause)
		}
	}
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("a second pass over the same registered admissions: %v", err)
	}
	requireRecheckCounts(t, service, "after a second pass over the same registered admissions, the two closing already and the third admitted", 3, 2)
	service.schemaAdmissions.mu.Lock()
	registered := len(service.schemaAdmissions.sockets)
	_, firstHeld := service.schemaAdmissions.sockets[first]
	_, secondHeld := service.schemaAdmissions.sockets[second]
	service.schemaAdmissions.mu.Unlock()
	if registered != 3 || !firstHeld || !secondHeld {
		t.Fatalf("%d admissions are registered after the passes, the revoked two among them = %t, %t; want all 3 registered: no ServeHTTP removed any, so the second pass walked the revoked two",
			registered, firstHeld, secondHeld)
	}
	if controlCtx.Err() != nil || !service.schemaAdmissions.writable(control, artifactID, strconv.Itoa(version+1)) {
		t.Errorf("the page reading version %d, which the fleet admits throughout, was closed (%v) or is no longer writable", version+1, controlCtx.Err())
	}
}

// requireRecheckCounts fails the test unless service's re-check has counted passes passes and
// closed closed sockets since it started; when names the moment the counts are read.
func requireRecheckCounts(t *testing.T, service *Service, when string, passes, closed int64) {
	t.Helper()
	if gotPasses, gotClosed := service.schemaRechecks.passes.Load(), service.schemaRechecks.closed.Load(); gotPasses != passes || gotClosed != closed {
		t.Fatalf("%s the re-check counted %d passes and %d closed sockets, want %d and %d", when, gotPasses, gotClosed, passes, closed)
	}
}

// requireRevokedClose reads connection until it ends, and fails the test unless the server closed
// it with the admission-revoked code. It reads until rowDeadline: what it judges is the code, not
// how soon the close came.
func requireRevokedClose(t *testing.T, connection *gws.Conn, what string) {
	t.Helper()
	_ = connection.SetReadDeadline(rowDeadline(t))
	for {
		_, _, err := connection.ReadMessage()
		if err == nil {
			continue
		}
		var closed *gws.CloseError
		if !errors.As(err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("%s ended with %v, want a close with %d", what, err, contracts.DocumentAdmissionRevokedCloseCode)
		}
		return
	}
}

// paragraphMarkdown is a document of paragraphs paragraphs, each of 161 characters whose every
// word is "document ", the word an edit replaces to tell its own text from the seed's.
func paragraphMarkdown(paragraphs int) string {
	var markdown strings.Builder
	markdown.WriteString("# First\n")
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "\nParagraph %d: %s\n", paragraph, strings.Repeat("document ", 16))
	}
	return markdown.String()
}

// syncMessageBytesPerParagraph is how many bytes one of paragraphMarkdown's paragraphs adds to
// what a room sends a page that asks for the whole document: its 161 characters and the block the
// document's tree holds them in. Measured at 257 on documents of 200 to 1,600 paragraphs, whose
// sync messages ran from 51 KB to 407 KB, before ygo cut that answer into frames of at most 64 KiB
// (stateFrameBytes), which adds a few bytes of header a frame. It is used only to size a
// document to a socket's buffers; the tests below log what the server really wrote, so a build
// that encodes a paragraph differently shows it there.
const syncMessageBytesPerParagraph = 257

// sizedMarkdown is a document the room's answer to a page's sync step 1 carries in about size
// bytes.
func sizedMarkdown(size int) string {
	return paragraphMarkdown(max(size/syncMessageBytesPerParagraph, 1))
}

// inFlightPageReceiveBuffer is the SO_RCVBUF the page of the test below asks for before it
// connects. Its grant bounds what that page's kernel takes while the page reads nothing, so the
// document can be sized past it and the server's send buffer together (inFlightDocumentSize). It
// is also far past the slow page's 4096 bytes on purpose: once the page reads, the frame in flight
// has to go out within ygo's one-second wait for it, and a 4096-byte buffer drained a revoked
// socket at about 41 KB/s on a Linux runner
// (docs/solutions/testing/never-time-a-clients-read-of-a-socket-the-server-closed-assert-on-the-bytes-the-server-wrote-pr2461.md),
// while a grant of four of loopback's 64 KiB segments leaves the window room for whole segments.
const inFlightPageReceiveBuffer = 128 << 10

// inFlightDocumentSize is how big the test below makes the document, given the send buffer the
// kernel grants the server's socket and the receive buffer it grants the page's: past what the two
// hold together by four of ygo's frames, so that whatever the kernel's accounting the server's
// writer stops inside the room's answer with frames of the document still to write.
func inFlightDocumentSize(sendGrant, receiveGrant int) int {
	return sendGrant + receiveGrant + 4*stateFrameBytes
}

// writeStalledAfter is how long a write to a page that reads nothing has to have run, without
// returning, for the test to call the server's writer stalled on it: on loopback the kernel copies
// a frame in microseconds while it has room, so a write this old is one it has no room for.
const writeStalledAfter = 100 * time.Millisecond

// documentStall is the server's writer stopped inside the document it owes a page that reads
// nothing: write is the index, in the socket's record, of the write that has not returned, since
// when it began, and took is how long after the dial the stall was seen.
type documentStall struct {
	write int
	since time.Time
	took  time.Duration
}

// revokedPageReadsAfter is how long the page of the test below goes on reading nothing once the
// revoke is taken: a quarter of ygoCloseFrameTimeout, so a close that does not wait for the frame
// in flight finds it stalled and cuts it, while three quarters of ygo's wait remain for the page to
// take that frame once it reads.
const revokedPageReadsAfter = ygoCloseFrameTimeout / 4

// waitForAStalledDocumentWrite waits, until rowDeadline, until the server's writer to socket has
// stopped inside the room's answer to the page's sync step 1: at least one frame of the document
// out whole, not the SyncStep2 that ends the answer, and a write that has run writeStalledAfter
// without returning. Loading the room and writing the document to the page is the room's own
// work, which takes as long as the loaded runner takes; no deadline of ygo's runs from the dial,
// since the page's sync step 1 is the first read ygo's handshake deadline waits for.
func waitForAStalledDocumentWrite(t *testing.T, socket *serverSocket, dialed time.Time) documentStall {
	t.Helper()
	deadline := rowDeadline(t)
	for {
		writes, _ := socket.record()
		last := len(writes) - 1
		pending := last >= 0 && writes[last].returnedAt.IsZero() && time.Since(writes[last].startedAt) >= writeStalledAfter
		expired := !deadline.IsZero() && time.Now().After(deadline)
		if !pending && !expired {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		read, err := readServerStream(streamOf(writes))
		if pending && err == nil && read.documentFrames > 0 && !read.answered {
			return documentStall{write: last, since: writes[last].startedAt, took: time.Since(dialed)}
		}
		if expired {
			t.Fatalf("by the row's deadline, %v after the dial, the server's writer had not stalled inside the document it owes the page: %d writes, the last of them returned=%t, %d whole frames of the document, its SyncStep2 among them=%t, reading the stream gave %v. This test needs a frame of the document in flight when the revoke arrives",
				time.Since(dialed), len(writes), last >= 0 && !writes[last].returnedAt.IsZero(), read.documentFrames, read.answered, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ygoCloseFrameTimeout is how long ygo waits for a revoked socket's close frame to go out before
// it closes the connection without it (cybermonklabs/ygo provider/websocket/server.go,
// closeFrameTimeout, the deadline on the WriteControl of closeForCause, provider/websocket/peer.go,
// which ServeHTTP's context watcher calls). The slow page below does not reach it: the server's
// send buffer holds the whole document with as much again free (slowPageDocumentSize), so the
// close frame goes out at once.
const ygoCloseFrameTimeout = time.Second

// ygoCloseHandshakeTimeout is how long ygo waits, once a revoked socket's close frame is out, for
// the page's own close frame in reply before it closes the connection anyway (the pinned fork,
// cybermonklabs/ygo, provider/websocket/peer.go, closeHandshakeTimeout, which closeForCause waits
// out). The wait is the closing handshake of RFC 6455: a connection closed right after its close
// frame, with the page's input unread, is reset, and the reset discards the close frame with
// whatever else the page had not yet received, so the page reads 1006 and not the code
// (sendCloseFrame, peer.go). The slow page below reads nothing, so it never replies and the wait
// runs out in full. The read loop drops each message the page begins meanwhile (inputClosed), and
// the room refuses one the page began before the close (onPeerUpdate).
const ygoCloseHandshakeTimeout = 5 * time.Second

// revokedPageMarker is the word the revoked page itself types once the revoke's close frame is
// out, while ygo's closing handshake keeps its socket open: it must reach neither the room, the
// stored history nor any reader's document.
const revokedPageMarker = "revokedpagetyped"

// spanningRevokeMarker is the word that opens the paragraph the revoked page begins sending before
// the revoke and finishes once the revoke's close frame is out: it must reach neither the room,
// the stored history nor any reader's document.
const spanningRevokeMarker = "spanningrevoke"

// pageFrameBytes is the most payload one frame of the slow page's carries: gorilla's default
// write buffer, which a Dialer that sets no WriteBufferSize takes. gorilla's message writer
// flushes a frame, not the final one, each time that buffer is full and more is written. So a page
// that writes one byte past it has put one frame of the message on the wire and holds the rest.
const pageFrameBytes = 4096

// spanningParagraph is the text of the paragraph the revoked page begins before the revoke: its
// marker, then enough words that the message carrying it runs past two of the page's frames.
func spanningParagraph() string {
	return spanningRevokeMarker + strings.Repeat(" spanning", 2*pageFrameBytes/len(" spanning"))
}

// waitForTheDocumentOnTheWire waits, until rowDeadline, until ygo's handshake to a slow page is
// out: the document is on the wire whole, in the frames of ygo's answer to the page's sync step 1
// up to the SyncStep2 that ends it, with the frame ygo queues behind that answer (its answer to
// the page's token) written too, and the page has read none of it. It returns how long after the
// dial that took. Revoking before this point would revoke a socket the page was owed nothing on;
// revoking before the handshake's last frame is out would leave the server a frame still to write
// that is not the close.
func waitForTheDocumentOnTheWire(t *testing.T, socket *serverSocket, dialed time.Time) time.Duration {
	t.Helper()
	deadline := rowDeadline(t)
	for {
		writes, _ := socket.record()
		read, err := readServerStream(streamOf(writes))
		if err == nil && read.answered && read.framesAfter > 0 {
			return time.Since(dialed)
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("by the row's deadline the server had not finished writing the slow page the document: %d writes, the last of them returned=%t, %d whole frames of the document carrying %d bytes, its closing SyncStep2 among them=%t, %d whole frames after that SyncStep2, reading the stream gave %v",
				len(writes), len(writes) > 0 && !writes[len(writes)-1].returnedAt.IsZero(), read.documentFrames, read.documentBytes, read.answered, read.framesAfter, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitForTheRevokedClose waits, until rowDeadline, until the server has written the
// admission-revoked close frame to socket, in a write begun after revokedAt.
func waitForTheRevokedClose(t *testing.T, socket *serverSocket, revokedAt time.Time) {
	t.Helper()
	deadline := rowDeadline(t)
	for {
		writes, _ := socket.record()
		// A write still going out has no bytes yet (serverSocket.Write records them once it
		// returns), and closeFrameCode reads a frame that must not be empty.
		if slices.ContainsFunc(writes, func(write socketWrite) bool {
			if len(write.bytes) == 0 {
				return false
			}
			code, ok := closeFrameCode(write.bytes)
			return ok && !write.startedAt.Before(revokedAt) && code == contracts.DocumentAdmissionRevokedCloseCode
		}) {
			return
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("by the row's deadline the server had written no admission-revoked close frame to the revoked page (%d writes)", len(writes))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitForTheServerToReadThePage waits, until rowDeadline, until the server has read every byte
// the page has written to its connection. The server reads the socket through the document
// filter's 4096-byte bufio.Reader (newAwarenessLimitConn), which net/http's reader and gorilla
// read through in turn. The filter hands on the rest of a frame only as ygo reads it. One of the
// page's frames with its header is larger than that buffer. So the server reads the last bytes of
// a frame only within ygo's read of that message, after its read loop has taken the message's
// first frame and checked for a close.
func waitForTheServerToReadThePage(t *testing.T, server *serverSocket, page *pageSocket) {
	t.Helper()
	deadline := rowDeadline(t)
	for {
		read, written := server.read.Load(), page.written.Load()
		if read >= written {
			return
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("by the row's deadline the server had read %d of the %d bytes the slow page wrote to its socket", read, written)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// typedParagraph is the update a page holding none of the room's state makes when it types text
// as a paragraph of its own: an insert into the document's fragment, which a room that took it
// would hold beside the document's own blocks.
func typedParagraph(t *testing.T, text string) []byte {
	t.Helper()
	tree, err := pmdoc.Parse(text + "\n")
	if err != nil {
		t.Fatalf("parse the typed paragraph: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	var update []byte
	doc.OnUpdate(func(u []byte, _ any) { update = append([]byte(nil), u...) })
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, tree)
	}); err != nil {
		t.Fatalf("type the paragraph: %v", err)
	}
	return update
}

// historyCarries reports whether any update of history, a document's stored rows, carries text:
// ygo keeps a string an update inserts as its UTF-8 bytes, so an edit the room took and stored is
// found in the rows it was stored in, whatever later rows or a compaction made of them.
func historyCarries(history []historyRow, text string) bool {
	return slices.ContainsFunc(history, func(row historyRow) bool { return bytes.Contains(row.update, []byte(text)) })
}

// requireTheRevokesCloseFrame fails unless the socket's end is the revoke's own close
// (revokesCloseBeganBeforeTheEnd).
func requireTheRevokesCloseFrame(t *testing.T, writes []socketWrite, revokedAt, closedAt time.Time) {
	t.Helper()
	if !revokesCloseBeganBeforeTheEnd(writes, revokedAt, closedAt) {
		t.Fatalf("the revoked page's socket ended with no write of the admission-revoked close frame begun after the revoke and before the server closed the socket, among the server's %d writes to it: it ended for another reason than the revoke", len(writes))
	}
}

// revokesCloseBeganBeforeTheEnd is whether writes hold a write of the admission-revoked close
// frame that began after revokedAt and before closedAt, when the server closed the socket: the
// revoke's own close, which ygo's context watcher writes on errSchemaRevoked whether or not the
// page's buffers then take its bytes, attempted while the socket was still open. A socket whose
// end carries no such write ended for another reason - ygo's own deadline on a write, or the
// page going away - which the slow-page row must not take for the revoke's end; and a close
// frame attempted once the socket had already ended cannot explain that end.
func revokesCloseBeganBeforeTheEnd(writes []socketWrite, revokedAt, closedAt time.Time) bool {
	for _, write := range writes {
		code, isClose := closeFrameCode(write.asked)
		if isClose && code == contracts.DocumentAdmissionRevokedCloseCode &&
			write.startedAt.After(revokedAt) && write.startedAt.Before(closedAt) {
			return true
		}
	}
	return false
}

// The slow-page row's attribution of a socket's end to the revoke, on traces of the server's
// writes: only an admission-revoked close frame attempted after the revoke and while the socket
// was still open explains its end. The times are a trace's own instants, a millisecond apart.
func TestOnlyARevokedCloseAttemptedBeforeTheEndIsTheRevokesEnd(t *testing.T) {
	t.Parallel()
	at := func(ms int) time.Time { return time.Unix(0, 0).Add(time.Duration(ms) * time.Millisecond) }
	revokedClose := serverFrame(opcodeClose, binary.BigEndian.AppendUint16(nil, uint16(contracts.DocumentAdmissionRevokedCloseCode)))
	otherClose := serverFrame(opcodeClose, binary.BigEndian.AppendUint16(nil, 1001))
	attempt := func(ms int, frame []byte) []socketWrite {
		return []socketWrite{{startedAt: at(ms), asked: frame, returnedAt: at(ms)}}
	}
	for _, c := range []struct {
		name                string
		writes              []socketWrite
		revokedAt, closedAt int
		want                bool
	}{
		{"the revoked close attempted after the revoke, before the end", attempt(2, revokedClose), 1, 3, true},
		{"the revoked close attempted after an end that came before the revoke", attempt(3, revokedClose), 2, 1, false},
		{"the revoked close attempted after the revoke and after the end", attempt(3, revokedClose), 1, 2, false},
		{"the revoked close attempted before the revoke", attempt(1, revokedClose), 2, 3, false},
		{"another close code attempted between the revoke and the end", attempt(2, otherClose), 1, 3, false},
		{"no write at all", nil, 1, 3, false},
	} {
		if got := revokesCloseBeganBeforeTheEnd(c.writes, at(c.revokedAt), at(c.closedAt)); got != c.want {
			t.Errorf("%s: read as the revoke's end = %t, want %t", c.name, got, c.want)
		}
	}
}

// requireRevokedSocketEnded waits, until rowDeadline, for the server's side of admission's socket
// to end. The socket has ended once its ServeHTTP has returned, which is when websocket.go
// removes the admission, so this reads the admissions under their own lock, as every other reader
// of them does. Why it ended is the caller's to judge (requireTheRevokesCloseFrame).
func requireRevokedSocketEnded(t *testing.T, admissions *schemaAdmissions, admission *schemaAdmission) {
	t.Helper()
	deadline := rowDeadline(t)
	for {
		admissions.mu.Lock()
		_, open := admissions.sockets[admission]
		admissions.mu.Unlock()
		if !open {
			return
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			t.Fatalf("the revoked page's socket was still open on the server at the row's deadline: the revoke cancels that socket's request context, on which ygo waits at most %v for the close frame to go out and then at most %v for the page's close in reply, closes the connection and returns from ServeHTTP",
				ygoCloseFrameTimeout, ygoCloseHandshakeTimeout)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// requireNothingAfterTheRevoke fails unless, of the frames a revoked socket's writes carried,
// every one past the first framesBefore - those its connection had let out when the revoke came -
// is the one admission-revoked close frame, and no write carried a byte once the server had closed
// the socket.
func requireNothingAfterTheRevoke(t *testing.T, writes []socketWrite, stream []byte, framesBefore int) {
	t.Helper()
	for i, write := range writes {
		if write.afterClose && len(write.bytes) > 0 {
			t.Fatalf("write %d of %d to the revoked page's socket carried %d bytes, having begun once the server had closed that socket",
				i+1, len(writes), len(write.bytes))
		}
	}
	head := bytes.Index(stream, []byte("\r\n\r\n"))
	if head < 0 {
		t.Fatalf("the %d bytes the server wrote to the revoked page hold no whole HTTP response head", len(stream))
	}
	closes := 0
	for i, rest := 0, stream[head+4:]; len(rest) > 0; i++ {
		frame, after, err := nextServerFrame(rest)
		if err != nil {
			t.Fatalf("frame %d of the revoked page's stream: %v", i+1, err)
		}
		if i >= framesBefore {
			switch {
			case frame.opcode == opcodeClose && len(frame.payload) >= 2:
				if code := int(binary.BigEndian.Uint16(frame.payload)); code != contracts.DocumentAdmissionRevokedCloseCode {
					t.Fatalf("frame %d of the revoked page's stream, after the revoke, closes with code %d, want the admission-revoked %d, which the provider reconnects on",
						i+1, code, contracts.DocumentAdmissionRevokedCloseCode)
				}
				if closes++; closes > 1 {
					t.Fatalf("the server wrote %d close frames to the revoked page's socket after the revoke, want at most one", closes)
				}
			default:
				t.Fatalf("frame %d of the revoked page's stream came after the revoke (its connection had let out %d frames when the revoke came) and is a frame of opcode %#x carrying %d bytes, not the admission-revoked close: the revoke must end that socket before the room's next update reaches it",
					i+1, framesBefore, frame.opcode, frame.length)
			}
		}
		rest = after
	}
}

// admitSchemaSocket is one document socket of room, admitted as presented and writable, on a
// request context of its own, as Service.ServeHTTP and authorize make it: the admission holds
// that context's cancel, and the context carries the admission.
func admitSchemaSocket(t *testing.T, service *Service, room, token string, presented schemaPage, writable bool) (context.Context, *schemaAdmission) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	testcleanup.Add(t, func() { cancel(nil) })
	admission := &schemaAdmission{
		key:      schemaAdmissionKey{room: room, token: token},
		page:     presented,
		writable: writable,
		cancel:   cancel,
	}
	service.schemaAdmissions.admit(admission)
	return context.WithValue(ctx, connectionContextKey{}, &connectionState{admission: admission}), admission
}

// Two sockets of one room can present one token - the page's token is its schema_version alone -
// so a token's answer is the admission of the socket that sent it, which that socket's own request
// context carries, and never the admission of another socket of the same room and token. Here a
// page creating up to 1 and a page creating up to 2 are both admitted writable while the fleet
// reads version 2 and creates up to 2; the re-check under a fleet that creates up to 1 revokes the
// page creating up to 2, and the one creating up to 1 is still admitted. Each socket's token is
// then answered from its own admission - the live socket read-write and the revoked one read-only
// - whichever of the two asks first. Matching a token to a socket by its key, or by the order the
// two arrive in, answers one of these orders wrongly, since neither says which socket sent it.
func TestATokenIsAnsweredFromItsOwnSocketInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name         string
		revokedFirst bool
	}{
		{name: "the revoked socket's token first", revokedFirst: true},
		{name: "the live socket's token first"},
	} {
		t.Run(order.name, func(t *testing.T) {
			const room, token = "room", "2"
			admitting := schemaFleet{minVersion: 2, maxCreatable: 2}
			live := schemaPage{version: 2, creatable: 1, valid: true}
			losing := schemaPage{version: 2, creatable: 2, valid: true}
			for name, presented := range map[string]schemaPage{"creating up to 1": live, "creating up to 2": losing} {
				if !admitting.admits(presented, 0) {
					t.Fatalf("the page %s is not admitted writable by the fleet both sockets opened under", name)
				}
			}
			service := &Service{}
			liveCtx, liveAdmission := admitSchemaSocket(t, service, room, token, live, true)
			revokedCtx, revokedAdmission := admitSchemaSocket(t, service, room, token, losing, true)

			closed := service.schemaAdmissions.revokeUnless(schemaFleet{minVersion: 2, maxCreatable: 1})
			if len(closed) != 1 || closed[0] != revokedAdmission {
				t.Fatalf("the rollback revoked %d sockets, want the page creating up to 2 alone", len(closed))
			}
			if cause := context.Cause(revokedCtx); !errors.Is(cause, errSchemaRevoked) {
				t.Errorf("the revoked socket's context ended with %v, want the revoke's cause", cause)
			}
			if liveCtx.Err() != nil {
				t.Error("the socket the fleet still admits was closed with the revoked one")
			}

			answers := []struct {
				what string
				ctx  context.Context
				want bool
			}{
				{what: "the revoked socket's token", ctx: revokedCtx},
				{what: "the live socket's token", ctx: liveCtx, want: true},
			}
			if !order.revokedFirst {
				answers[0], answers[1] = answers[1], answers[0]
			}
			for _, answer := range answers {
				config, err := service.authorizeSchemaVersion(answer.ctx, room, token)
				if err != nil || config.ReadOnly == answer.want {
					t.Errorf("%s = %#v, %v; want read-write=%t", answer.what, config, err, answer.want)
				}
			}
			if liveAdmission.revoked {
				t.Error("answering the tokens revoked the socket the fleet still admits")
			}
		})
	}
}

// A revoked socket's page reconnects on the close, and that reconnect is admitted: nothing of the
// revoked socket stands in its way, however late the revoked socket's own token arrives. Here the
// revoked socket is still open and its token still unanswered, and the reconnect - read-only now,
// since the fleet no longer admits the page - is admitted and answered read-only, while the
// revoked socket's late token is answered read-only too.
func TestARevokedPagesReconnectIsAdmittedBesideItsLateToken(t *testing.T) {
	t.Parallel()
	const room, token = "room", "2"
	service := &Service{}
	revokedCtx, revoked := admitSchemaSocket(t, service, room, token, schemaPage{version: 2, creatable: 2, valid: true}, true)
	if closed := service.schemaAdmissions.revokeUnless(schemaFleet{minVersion: 2, maxCreatable: 1}); len(closed) != 1 || closed[0] != revoked {
		t.Fatalf("the rollback revoked %d sockets, want the newer page's alone", len(closed))
	}

	reconnectCtx, _ := admitSchemaSocket(t, service, room, token, schemaPage{version: 2, creatable: 2, valid: true}, false)
	for _, answer := range []struct {
		what string
		ctx  context.Context
	}{
		{what: "the revoked socket's late token", ctx: revokedCtx},
		{what: "the read-only reconnect's token", ctx: reconnectCtx},
	} {
		if config, err := service.authorizeSchemaVersion(answer.ctx, room, token); err != nil || !config.ReadOnly {
			t.Errorf("%s = %#v, %v; want read-only", answer.what, config, err)
		}
	}
}

// credentialExpiredStandIn stands for api.errCredentialExpired (internal/dispatch/api/server.go),
// the cause the API's whileCallerResolves cancels a document socket's request context with once
// the credential the socket was admitted with expires. Package api imports this package, so a test
// here cannot take the real cause without an import cycle; this type has the real one's shape
// instead: an error whose CloseCode is the admission-revoked code and reason.
type credentialExpiredStandIn struct{}

func (credentialExpiredStandIn) Error() string {
	return "the credential this socket was opened with has expired"
}

func (credentialExpiredStandIn) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// An update that reaches the room once its socket's request context has ended is refused
// (refuseClosedSocket), and the refusal is a *websocket.PeerClose with the code and reason of the
// cause's CloseCode, which is found through a wrapper too. ygo closes a peer it refuses with that
// PeerClose's code, and with 4205 for a refusal that is no PeerClose, so this pins that a page
// refused on a revoke, a schema switch or an expired credential reads its cause's own code, the
// one that cause's close frame carries and the page reconnects on, and never 4205. A cause with no
// CloseCode, the plain cancel whileCallerResolves makes once a credential stops resolving, is the
// refusal itself, and an update on a live socket is not refused.
func TestSchemaAdmissionRefusesAClosedSocketsUpdateWithItsCausesCloseCode(t *testing.T) {
	t.Parallel()
	revoked := &websocket.PeerClose{Code: contracts.DocumentAdmissionRevokedCloseCode, Reason: contracts.DocumentAdmissionRevokedCloseReason}
	for _, row := range []struct {
		name string
		// live leaves the socket's context live; otherwise the context is cancelled with cause,
		// and a nil cause cancels it with none, so its cause reads context.Canceled.
		live  bool
		cause error
		// want is the PeerClose the refusal must be, or nil where the refusal is the raw cause.
		want *websocket.PeerClose
	}{
		{name: "errSchemaRevoked", cause: errSchemaRevoked, want: revoked},
		{
			name:  "schemaSwitchClose",
			cause: schemaSwitchClose{reason: "the schema this process serves moved"},
			want:  &websocket.PeerClose{Code: documentSchemaCloseCode, Reason: contracts.DocumentSchemaCloseReason},
		},
		{
			name:  "api.errCredentialExpired wrapped once",
			cause: fmt.Errorf("close the document socket: %w", credentialExpiredStandIn{}),
			want:  revoked,
		},
		{name: "a cancel with no cause"},
		{name: "a live context", live: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if !row.live {
				cancel(row.cause)
			}
			got := refuseClosedSocket(ctx)
			switch {
			case row.live:
				if got != nil {
					t.Fatalf("an update on a live socket was refused with %T %v, want no refusal", got, got)
				}
			case row.want != nil:
				refusal, ok := got.(*websocket.PeerClose)
				if !ok || refusal == nil || refusal.Code != row.want.Code || refusal.Reason != row.want.Reason {
					t.Fatalf("an update on a socket cancelled with %q was refused with %T %v, want a *websocket.PeerClose with %d %q",
						row.cause, got, got, row.want.Code, row.want.Reason)
				}
			default:
				var refusal *websocket.PeerClose
				if !errors.Is(got, context.Canceled) || errors.As(got, &refusal) {
					t.Fatalf("an update on a socket cancelled with no cause was refused with %T %v, want the raw cause %v and no *websocket.PeerClose",
						got, got, context.Canceled)
				}
			}
		})
	}
}

// slowPageReceiveBuffer is the SO_RCVBUF the slow page asks for before it connects: far less than
// any document the test sends it, so what it is owed stays queued on the server's side.
const slowPageReceiveBuffer = 4096

// slowPageLeastDocument is the smallest document the slow-page test works with: past the 64 KB it
// requires of the document it watches go out, so ygo sends it in more than one frame, and far past
// the slow page's 4096-byte receive buffer.
const slowPageLeastDocument = 96 << 10

// slowPageDocumentSize is how big that test makes the document on a socket whose send buffer the
// kernel granted grant bytes: a quarter of the buffer, and never under slowPageLeastDocument. The
// server's writes of the document's frames then return with every byte of them queued while the
// page reads none, and the buffer still has room for the edit the test makes after the revoke,
// which a revoke that has not ended the socket sends down it. A grant too small to hold such a
// document with as much again free is reported rather than worked around.
func slowPageDocumentSize(t *testing.T, grant int) int {
	t.Helper()
	size := max(grant/4, slowPageLeastDocument)
	if 2*size > grant {
		t.Fatalf("the kernel granted a send buffer of %d bytes, too small for a document of %d bytes - the least this test needs, past the 64 KB a page's buffers cannot take - with as much again free for the edit after the revoke",
			grant, size)
	}
	return size
}
