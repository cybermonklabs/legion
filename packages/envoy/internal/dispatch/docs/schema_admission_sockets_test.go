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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func rowDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		return time.Time{}
	}
	return deadline.Add(-roomWaitMargin)
}

func rowWait(t *testing.T) time.Duration {
	t.Helper()
	deadline := rowDeadline(t)
	if deadline.IsZero() {
		return math.MaxInt64
	}
	return time.Until(deadline)
}

func fleetProcess(t *testing.T, service *Service, version, creatable int, age time.Duration) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', $1, $2, $3, now() - make_interval(secs => $4))`,
		version, creatable, store.OwnerLockProtocol, age.Seconds()); err != nil {
		t.Fatalf("add a server process reading schema version %d: %v", version, err)
	}
}

func page(version, creatable int) url.Values {
	query := url.Values{"schema_version": {strconv.Itoa(version)}}
	if creatable >= 0 {
		query.Set("schema_creatable", strconv.Itoa(creatable))
	}
	return query
}

func dialPage(t *testing.T, serverURL, artifactID string, query url.Values) (*gws.Conn, *http.Response, error) {
	t.Helper()
	address := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID + "?" + query.Encode()
	return documentDialer(t).Dial(address, http.Header{"X-Dispatch-User": []string{"alice"}})
}

func mustDialPage(t *testing.T, serverURL, artifactID string, query url.Values) *gws.Conn {
	t.Helper()
	connection, response, err := dialPage(t, serverURL, artifactID, query)
	if err != nil {
		t.Fatalf("connect a page presenting %v: response=%#v err=%v", query, response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	return connection
}

func sendProbe(t *testing.T, connection *gws.Conn, artifactID string) {
	t.Helper()
	doc := crdt.New()
	var update []byte
	doc.OnUpdate(func(u []byte, _ any) { update = append([]byte(nil), u...) })
	probe := doc.GetMap("admission-probe")
	doc.Transact(func(txn *crdt.Transaction) { probe.Set(txn, "probe", "value") })
	sendUpdate(t, connection, artifactID, update)
}

func hocuspocusSyncMessage(artifactID string, syncMessage []byte) []byte {
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(hocuspocusSync)
	})
	return append(frame, syncMessage...)
}

func sendUpdate(t *testing.T, connection *gws.Conn, artifactID string, update []byte) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeUpdate(update))); err != nil {
		t.Fatalf("send the update: %v", err)
	}
}

func sendToken(t *testing.T, connection *gws.Conn, artifactID, token string) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusTokenMessage(artifactID, token)); err != nil {
		t.Fatalf("send the token: %v", err)
	}
}

func hocuspocusTokenMessage(artifactID, token string) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(2)
		encoder.WriteVarUint(0)
		encoder.WriteVarString(token)
	})
}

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

func sendSyncStep1(t *testing.T, connection *gws.Conn, artifactID string) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeSyncStep1(crdt.New()))); err != nil {
		t.Fatalf("ask the room for the document: %v", err)
	}
}

func probeWritable(t *testing.T, connection *gws.Conn, artifactID string) bool {
	t.Helper()
	sendProbe(t, connection, artifactID)
	flag, err := readUntil(t, connection, 8).ReadVarUint()
	if err != nil {
		t.Fatalf("read the SyncStatus: %v", err)
	}
	return flag == 1
}

func tokenWritable(t *testing.T, connection *gws.Conn, artifactID, token string) bool {
	t.Helper()
	sendToken(t, connection, artifactID, token)
	decoder := readUntil(t, connection, 2)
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

func admission(t *testing.T, serverURL, artifactID string, query url.Values, token string) (socket, authenticated bool) {
	t.Helper()
	connection := mustDialPage(t, serverURL, artifactID, query)
	socket = probeWritable(t, connection, artifactID)
	authenticated = tokenWritable(t, connection, artifactID, token)
	_ = connection.Close()
	return socket, authenticated
}

// A close of a room waits for a socket that has joined no instance only once that socket is past
// the room's recovery (joining): until then it holds no room and joins none, so a close that
// waited for it would wait out its whole bound for a socket that cannot reach the instance, and a
// failed room's recovery and its pages' reconnections would wait with it.
func TestACloseWaitsForAnUnjoinedSocketOnlyOnceItIsPastTheRoomsRecovery(t *testing.T) {
	t.Parallel()
	instance := &roomInstance{}
	admissions := &schemaAdmissions{}
	admitted := func(room string, joining bool, joined *roomInstance) *schemaAdmission {
		admission := &schemaAdmission{key: schemaAdmissionKey{room: room}, end: newSocketEnd(context.Background(), context.Background())}
		admission.joining.Store(joining)
		if joined != nil {
			admission.instance.Store(joined)
		}
		admissions.admit(admission)
		return admission
	}
	beforeRecovery := admitted("doc-1", false, nil)
	pastRecovery := admitted("doc-1", true, nil)
	joined := admitted("doc-1", true, instance)
	admitted("doc-2", true, nil)
	admitted("doc-1", true, &roomInstance{})

	waited := admissions.closing("doc-1", instance, true)

	if len(waited) != 2 || !slices.Contains(waited, pastRecovery.end) || !slices.Contains(waited, joined.end) {
		t.Fatalf("a close of doc-1 waits for %d socket(s), want the one past the room's recovery and the one that joined the instance", len(waited))
	}
	if slices.Contains(waited, beforeRecovery.end) {
		t.Error("a close of doc-1 waits for a socket before the room's recovery, which joins no instance of it")
	}
	if waited := admissions.closing("doc-1", instance, false); len(waited) != 1 || waited[0] != joined.end {
		t.Fatalf("a close of an instance the room has replaced waits for %d socket(s), want the one that joined it", len(waited))
	}
}

// A pass counts the sockets it closed on that pass, and no socket a pass before it closed, whose
// admission stays registered until its own ServeHTTP removes it. Here the admissions are made
// as authorize makes them (admitSchemaSocket) and no ServeHTTP removes any, so every one stays
// registered through both passes: two pages reading this build's version, which a process that
// creates one version above it stops admitting, and a page reading that version, which it keeps
// admitting. The first pass once that process joins closes the two and counts 2; the second
// finds the two revoked and the third admitted, closes nothing and counts 0; and the third's
// socket is writable throughout.
// If this test fails because it is brittle, delete it.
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
	fleetProcess(t, service, version+2, version+1, 0)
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

func requireRecheckCounts(t *testing.T, service *Service, when string, passes, closed int64) {
	t.Helper()
	if gotPasses, gotClosed := service.schemaRechecks.passes.Load(), service.schemaRechecks.closed.Load(); gotPasses != passes || gotClosed != closed {
		t.Fatalf("%s the re-check counted %d passes and %d closed sockets, want %d and %d", when, gotPasses, gotClosed, passes, closed)
	}
}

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

func paragraphMarkdown(paragraphs int) string {
	var markdown strings.Builder
	markdown.WriteString("# First\n")
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "\nParagraph %d: %s\n", paragraph, strings.Repeat("document ", 16))
	}
	return markdown.String()
}

const syncMessageBytesPerParagraph = 257

func sizedMarkdown(size int) string {
	return paragraphMarkdown(max(size/syncMessageBytesPerParagraph, 1))
}

const inFlightPageReceiveBuffer = 128 << 10

func inFlightDocumentSize(sendGrant, receiveGrant int) int {
	return sendGrant + receiveGrant + 4*stateFrameBytes
}

const writeStalledAfter = 100 * time.Millisecond

type documentStall struct {
	write int
	since time.Time
	took  time.Duration
}

const revokedPageReadsAfter = 250 * time.Millisecond

func waitForAStalledDocumentWrite(t *testing.T, socket *serverSocket, dialed time.Time) documentStall {
	t.Helper()
	var stall documentStall
	testwait.Until(t, "the server's writer to stall inside the document it owes the page, which this test needs in flight when the revoke arrives", func() (string, bool) {
		writes, _ := socket.record()
		last := len(writes) - 1
		if last < 0 || !writes[last].returnedAt.IsZero() || time.Since(writes[last].startedAt) < writeStalledAfter {
			return fmt.Sprintf("%d writes, the last of them not stalled", len(writes)), false
		}
		read, err := readServerStream(streamOf(writes))
		stall = documentStall{write: last, since: writes[last].startedAt, took: time.Since(dialed)}
		reading := fmt.Sprintf("%d writes, %d whole frames of the document, its SyncStep2 among them=%t, reading the stream gave %v", len(writes), read.documentFrames, read.answered, err)
		if err != nil || read.documentFrames == 0 || read.answered {
			return reading, false
		}
		return reading, socket.holdReturn(t, last)
	})
	return stall
}

const ygoCloseFrameTimeout = time.Second

const ygoCloseHandshakeTimeout = 5 * time.Second

const revokedPageMarker = "revokedpagetyped"

const spanningRevokeMarker = "spanningrevoke"

const pageFrameBytes = 4096

func spanningParagraph() string {
	return spanningRevokeMarker + strings.Repeat(" spanning", 2*pageFrameBytes/len(" spanning"))
}

func waitForTheDocumentOnTheWire(t *testing.T, socket *serverSocket, dialed time.Time) time.Duration {
	t.Helper()
	var took time.Duration
	testwait.Until(t, "the server to finish writing the slow page the document", func() (string, bool) {
		writes, _ := socket.record()
		read, err := readServerStream(streamOf(writes))
		took = time.Since(dialed)
		return fmt.Sprintf("%d writes, %d whole frames of the document carrying %d bytes, its closing SyncStep2 among them=%t, %d whole frames after it, reading the stream gave %v",
			len(writes), read.documentFrames, read.documentBytes, read.answered, read.framesAfter, err), err == nil && read.answered && read.framesAfter > 0
	})
	return took
}

func waitForTheRevokedClose(t *testing.T, socket *serverSocket, revokedAt time.Time) {
	t.Helper()
	testwait.Until(t, "the server to write the admission-revoked close frame to the revoked page (its writes)", func() (int, bool) {
		writes, _ := socket.record()
		return len(writes), slices.ContainsFunc(writes, func(write socketWrite) bool {
			if len(write.bytes) == 0 {
				return false
			}
			code, ok := closeFrameCode(write.bytes)
			return ok && !write.startedAt.Before(revokedAt) && code == contracts.DocumentAdmissionRevokedCloseCode
		})
	})
}

func waitForTheServerToReadThePage(t *testing.T, server *serverSocket, page *pageSocket) {
	t.Helper()
	testwait.Until(t, "the server to read every byte the slow page wrote to its socket", func() (string, bool) {
		read, written := server.read.Load(), page.written.Load()
		return fmt.Sprintf("read %d of %d bytes", read, written), read >= written
	})
}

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

func historyCarries(history []historyRow, text string) bool {
	return slices.ContainsFunc(history, func(row historyRow) bool { return bytes.Contains(row.update, []byte(text)) })
}

func requireTheRevokesCloseFrame(t *testing.T, writes []socketWrite, revokedAt, closedAt time.Time) {
	t.Helper()
	if !revokesCloseBeganBeforeTheEnd(writes, revokedAt, closedAt) {
		t.Fatalf("the revoked page's socket ended with no write of the admission-revoked close frame begun after the revoke and before the server closed the socket, among the server's %d writes to it: it ended for another reason than the revoke", len(writes))
	}
}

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

func requireRevokedSocketEnded(t *testing.T, admissions *schemaAdmissions, admission *schemaAdmission) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the revoked page's socket to end on the server: the revoke cancels its request context, on which ygo waits at most %v for the close frame to go out and then at most %v for the page's close in reply", ygoCloseFrameTimeout, ygoCloseHandshakeTimeout), func() (bool, bool) {
		admissions.mu.Lock()
		defer admissions.mu.Unlock()
		_, open := admissions.sockets[admission]
		return open, !open
	})
}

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
			const token = "2"
			admitting := schemaFleet{minVersion: 2, maxCreatable: 2}
			live := schemaPage{version: 2, creatable: 1, valid: true}
			losing := schemaPage{version: 2, creatable: 2, valid: true}
			for name, presented := range map[string]schemaPage{"creating up to 1": live, "creating up to 2": losing} {
				if !admitting.admits(presented, 0) {
					t.Fatalf("the page %s is not admitted writable by the fleet both sockets opened under", name)
				}
			}
			service, room := tokenAnswerService(t)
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
// If this test fails because it is brittle, delete it.
func TestARevokedPagesReconnectIsAdmittedBesideItsLateToken(t *testing.T) {
	t.Parallel()
	const token = "2"
	service, room := tokenAnswerService(t)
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

func tokenAnswerService(t *testing.T) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	return newTestServiceOn(t, database), createDocument(t, database, "# Token")
}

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
		name  string
		live  bool
		cause error
		want  *websocket.PeerClose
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

const slowPageReceiveBuffer = 4096

const slowPageLeastDocument = 96 << 10

func slowPageDocumentSize(t *testing.T, grant int) int {
	t.Helper()
	size := max(grant/4, slowPageLeastDocument)
	if 2*size > grant {
		t.Fatalf("the kernel granted a send buffer of %d bytes, too small for a document of %d bytes - the least this test needs, past the 64 KB a page's buffers cannot take - with as much again free for the edit after the revoke",
			grant, size)
	}
	return size
}
