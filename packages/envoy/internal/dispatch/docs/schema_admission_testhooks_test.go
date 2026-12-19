//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newAdmissionServer is a document service on its own database, with a document on an open issue,
// served over HTTP. Its process stages one typed block, "future", read from one version above the
// shipped manifest and not creatable (UseStagedBlockForTest), so the process reads V one above
// the shipped version and creates up to R, the shipped version: the cases below need a process
// that creates less than it reads. With future, the document holds a "future" block too, so the
// highest since it holds is that V.
//
// The order the two manifests are staged in is what keeps those swaps off a running service.
// pmdoc's readers do not lock the manifest (pmdoc.UseManifestForTest), so none may be installed
// while a service's room, settlement or flush goroutines read it: each is a data race, and one of
// them took the race lane red (a settlement's renderTreeWithOffsets against a restore's install).
// So the document is seeded by a service of its own, under the creatable manifest, and that
// service is shut down - its settlement and flush goroutines with it - before the uncreatable
// manifest is staged; the serving service is built after that staging, and its shutdown is
// registered after both restores. Cleanups run last in first out, so they run the server's close,
// that shutdown, then the two restores, each with no service left to read the manifest.
func newAdmissionServer(t *testing.T, future bool) (*Service, string, *httptest.Server) {
	t.Helper()
	restoreCreatable, err := pmdoc.UseStagedBlockForTest("future", true)
	if err != nil {
		t.Fatalf("stage the future block as creatable: %v", err)
	}
	testcleanup.Add(t, restoreCreatable)
	markdown := "# First\n"
	if future {
		markdown += "\n:::future{#future-1}\nBody.\n:::\n"
	}
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	seeding := New(testServiceDeps(database))
	seedServiceText(t, seeding, artifactID, markdown)
	if err := seeding.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown the seeding document service: %v", err)
	}
	restoreUncreatable, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restoreUncreatable)
	service := newTestServiceOn(t, database)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return service, artifactID, server
}

// A page is writable on an open issue when every live server process reads what the page
// creates (its schema_creatable is at most each process's schema version), some live process
// creates what the page creates (its schema_creatable is at most the highest creatable version),
// and the page reads what every live process creates and what the document holds (its
// schema_version is at least each process's creatable version and the highest since in the
// document). This process counts as one of them, and so does a process of a build that predates
// the fleet columns: its row holds no schema numbers, so it counts as reading version 0, which
// no page's schema_creatable is at or under, and every page is read-only while it lives. A
// process whose heartbeat lapsed counts for nothing. So after a rollback, when no live process
// creates what a newer page creates, that page is read-only and an older page stays writable. A
// page that sends no schema_creatable is a page from before the manifest, every element of which
// has since 1, so it creates up to 1. The socket's acceptance and its token's answer agree,
// since the provider takes the second as the socket's scope; the token is the page's
// schema_version alone, as the provider sends it.
//
// The cases are written in the shipped manifest's numbers. The process they run against stages
// one element it reads and cannot create (newAdmissionServer), so it reads current, one version
// above the shipped version, and creates up to creates, the shipped creatable version. A page one
// version older is the shipped build's page, and a live process of the build after this one reads
// one version above current and creates up to current.
func TestSchemaAdmissionFollowsTheLiveFleet(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	v, r := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	if r < 1 || r > v {
		t.Fatalf("this build reads schema version %d and creates up to %d; the cases below need it to create at least 1, what a page from before the manifest creates, and at most what it reads, so a page one version older than the process they run against, which reads %d and creates up to %d (newAdmissionServer), represents everything that process creates",
			v, r, v+1, r)
	}
	type process struct {
		version, creatable, ownerLockProtocol int
		age                                   time.Duration
	}
	current, creates := v+1, r
	older, newer := current-1, current+1
	// The build after this one registers this build's owner lock protocol; the first version's
	// build, and one that predates the fleet columns, came before that protocol and register none
	// (fleetProcess).
	nextBuild := process{version: newer, creatable: current, ownerLockProtocol: store.OwnerLockProtocol}
	lapsedNextBuild := process{version: newer, creatable: current, ownerLockProtocol: store.OwnerLockProtocol, age: time.Hour}
	firstVersion := process{version: 1, creatable: 1}
	predatesFleetColumns := process{}
	for _, c := range []struct {
		name     string
		future   bool
		fleet    []process
		query    url.Values
		writable bool
	}{
		{name: "a page one version newer beside a live process of its build", fleet: []process{nextBuild}, query: page(newer, current), writable: true},
		{name: "after a rollback, a page one version newer creating what no live process creates", query: page(newer, current)},
		{name: "a page creating above every live process's schema version", query: page(newer, newer)},
		{name: "a page one version newer that creates only what every live process reads", query: page(newer, creates), writable: true},
		{name: "after a rollback, a page one version older that represents everything the fleet creates", query: page(older, creates), writable: true},
		{name: "a page that cannot represent an element the document holds", future: true, query: page(older, creates)},
		{name: "a page of this version beside the element it represents", future: true, query: page(current, creates), writable: true},
		{name: "a live process creating what an older page cannot represent", fleet: []process{nextBuild}, query: page(older, creates)},
		{name: "a live process that cannot read what a newer page creates", fleet: []process{firstVersion}, query: page(newer, current)},
		{name: "a process that predates the fleet columns reads version 0, which no page creates at or under", fleet: []process{predatesFleetColumns}, query: page(current, creates)},
		{name: "a page from before the manifest beside a process that predates the fleet columns", fleet: []process{predatesFleetColumns}, query: page(current, -1)},
		{name: "a page claiming to create nothing beside a process that predates the fleet columns", fleet: []process{predatesFleetColumns}, query: page(current, 0)},
		{name: "a page claiming a creatable version below zero", query: url.Values{"schema_version": {strconv.Itoa(current)}, "schema_creatable": {"-2"}}},
		{name: "a lapsed process is left out", fleet: []process{lapsedNextBuild}, query: page(older, creates), writable: true},
		{name: "a page that sends no schema_creatable on this version", query: page(current, -1), writable: true},
		{name: "a page that sends no schema_creatable one version newer creates what the first version reads", query: page(newer, -1), writable: true},
		{name: "a page that sends no schema_creatable beside a live process that reads only the first version", fleet: []process{firstVersion}, query: page(current, -1), writable: true},
		{name: "a page presenting no number", query: url.Values{"schema_version": {"two"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			service, artifactID, server := newAdmissionServer(t, c.future)
			for _, p := range c.fleet {
				fleetProcess(t, service, p.version, p.creatable, p.ownerLockProtocol, p.age)
			}
			token := c.query.Get("schema_version")
			socket, authenticated := admission(t, server.URL, artifactID, c.query, token)
			if socket || authenticated != c.writable {
				t.Errorf("a page presenting %v and token %q is admitted writable=%t by its socket, want false, and writable=%t by its token, want %t",
					c.query, token, socket, authenticated, c.writable)
			}
		})
	}
}

// A closed issue's document is read-only to every page, by the socket and by its token alike.
func TestSchemaAdmissionOfAClosedIssueIsReadOnly(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close the document's issue: %v", err)
	}
	if socket, authenticated := admission(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()), strconv.Itoa(pmdoc.SchemaVersion())); socket || authenticated {
		t.Errorf("a current page on a closed issue is admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
}

// The provider authenticates with its schema version alone, so a token names the page that
// presented it and never the socket that sent it: the answer is the admission that socket's own
// request context carries (authorizeSchemaVersion). A context carrying no admission is read-only;
// a socket's own token is answered with that socket's admission, as often as it asks; and a token
// its page never presented is read-only.
func TestATokenIsAnsweredFromTheAdmissionItsSocketCarries(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	if config, err := service.authorizeSchemaVersion(context.Background(), artifactID, version); err != nil || !config.ReadOnly {
		t.Errorf("a token on a context carrying no admission = %#v, %v; want read-only", config, err)
	}

	connection := mustDialPage(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
	if !tokenWritable(t, connection, artifactID, version) {
		t.Fatal("a current page's first token was answered read-only, want read-write")
	}
	if !tokenWritable(t, connection, artifactID, version) {
		t.Error("the same socket's token, sent again, was answered read-only; its admission has not changed")
	}
	other := mustDialPage(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
	if tokenWritable(t, other, artifactID, "1") {
		t.Error("a token naming a version the socket's page never presented was answered read-write, want read-only")
	}
}

// Every live window each process checks its writable document sockets against the fleet again.
// When a process that creates what an older page cannot represent joins, the older page's socket
// is closed with the admission-revoked code, on which the provider reconnects, and its reconnect
// is read-only; a current page's socket stays open and writable. This process reads version and
// creates up to creatable (newAdmissionServer), so the older page is one version below it, and
// the process that joins is of the build after this one: it reads one version above version and
// creates up to version.
func TestAdmissionRecheckClosesASocketTheFleetNoLongerAdmits(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	olderPage := page(version-1, creatable)
	older := mustDialPage(t, server.URL, artifactID, olderPage)
	if !tokenWritable(t, older, artifactID, olderPage.Get("schema_version")) {
		t.Fatal("an older page that represents everything the fleet creates was authenticated read-only")
	}
	current := mustDialPage(t, server.URL, artifactID, page(version, creatable))
	if !tokenWritable(t, current, artifactID, strconv.Itoa(version)) {
		t.Fatal("a current page was authenticated read-only")
	}

	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("re-check the sockets' admission: %v", err)
	}
	requireRecheckCounts(t, service, "after the pass that closed the older page's socket", 1, 1)

	requireRevokedClose(t, older, "the older page's socket")
	if socket, authenticated := admission(t, server.URL, artifactID, olderPage, olderPage.Get("schema_version")); socket || authenticated {
		t.Errorf("the older page's reconnect was admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the re-check")
	}
}

// After a rollback no live process creates what a newer page creates, so the next re-check closes
// that page's socket with the admission-revoked code, and its reconnect is read-only. A current
// page's socket stays open and writable. This process reads version and creates up to creatable
// (newAdmissionServer), and the newer page is of the build after this one, beside a live process
// of that build: both read one version above version and create up to version.
func TestAdmissionRecheckClosesANewerPageOnceNoLiveProcessCreatesWhatItCreates(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
	newerPage := page(version+1, version)
	newer := mustDialPage(t, server.URL, artifactID, newerPage)
	if !tokenWritable(t, newer, artifactID, newerPage.Get("schema_version")) {
		t.Fatal("a newer page beside a live process of its build was authenticated read-only")
	}
	current := mustDialPage(t, server.URL, artifactID, page(version, creatable))
	if !tokenWritable(t, current, artifactID, strconv.Itoa(version)) {
		t.Fatal("a current page was authenticated read-only")
	}

	// The rollback stops the newer build's process.
	if _, err := service.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
		t.Fatalf("stop the newer build's process: %v", err)
	}
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("re-check the sockets' admission: %v", err)
	}
	requireRecheckCounts(t, service, "after the pass that closed the newer page's socket", 1, 1)

	requireRevokedClose(t, newer, "the newer page's socket")
	if socket, authenticated := admission(t, server.URL, artifactID, newerPage, newerPage.Get("schema_version")); socket || authenticated {
		t.Errorf("the newer page's reconnect was admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the re-check")
	}
}

// A revoke ends the socket with a close frame of ygo's own, which gorilla's WriteControl puts on
// the connection between two of ygo's frames: it waits up to a second for the frame already going
// out and never cuts into one (docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once"). ygo sends a page the
// document in frames of at most 64 KiB, so here the document is sized past what the server's send
// buffer and the page's receive buffer hold together, and the page reads nothing until the
// re-check has revoked its socket: the server's writer stops inside a frame of the document, and
// the revoke arrives while that frame is going out. The page goes on reading nothing for a quarter
// of ygo's one-second wait, so the revoke has that frame stalled in front of it, and then reads:
// every frame whole, that one included, and the close with the admission-revoked code after them -
// never a protocol error from a frame cut in half, and never the bare 1006 of a connection closed
// without a frame. The socket's record shows the revoke did arrive while a frame was going out:
// a write began before the revoke and returned after it.
//
// A write seen stalled is not stalled for good: the page's kernel goes on taking bytes the page
// never reads, so that write can return a while later and the writer stall again on a later one.
// A CI run saw it: the write seen stalled returned while the fleet's new process was being written
// to the database, 618 ms before the revoke. So the database work is done before the stall is
// waited for, the revoke is taken the moment the stall is seen, and the write in flight at the
// revoke is read off the record afterwards rather than taken to be the one seen stalled.
func TestARevokeWaitsForTheMessageTheServerHasInFlight(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest).
	// Both buffers are read back before anything is seeded, and the document is sized from them.
	sendGrant := sendBufferGrant(t)
	receiveGrant := receiveBufferGrant(t, inFlightPageReceiveBuffer)
	size := inFlightDocumentSize(sendGrant, receiveGrant)
	t.Logf("the kernel grants the server a send buffer of %d bytes and the page a receive buffer of %d, so the page is owed a document of about %d bytes",
		sendGrant, receiveGrant, size)
	// The process stages one element it reads and cannot create, so it reads version, creates up
	// to creatable, less than it reads, and a page one version older is still writable
	// (newAdmissionServer).
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, sizedMarkdown(size))
	// The server gives every socket it accepts that send buffer and records what it writes to it
	// (recordingServer).
	server := newRecordingServer(t, service)

	// A page one version older represents everything this fleet creates, so its socket is
	// admitted writable; it reads nothing, so the server's writer stops inside the document.
	dialed := time.Now()
	reader, _, serverConn := server.dialUnreadPage(t, artifactID, page(version-1, creatable), inFlightPageReceiveBuffer)

	// A process of the build after this one, which creates up to version, what this page cannot
	// represent, joins, and the re-check's read of the live fleet sees it. Both are database work,
	// done while the server's writer runs into the page's buffers, so none of it stands between
	// the stall and the revoke.
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
	fleet, err := readSchemaFleet(context.Background(), service.store.Pool)
	if err != nil {
		t.Fatalf("read the live fleet: %v", err)
	}
	stall := waitForAStalledDocumentWrite(t, serverConn, dialed)

	// The re-check's own revoke (recheckSchemaAdmissions), taken here as the slow page's row below
	// takes it: the page's socket is the only one open, so it is the one this fleet closes.
	revokedAt := time.Now()
	revoked := service.schemaAdmissions.revokeUnless(fleet)
	if len(revoked) != 1 || revoked[0].key.room != artifactID {
		t.Fatalf("the re-check revoked %d sockets, want the page's alone", len(revoked))
	}
	// The page reads nothing a while longer, so the frame stays stalled with the revoke waiting on
	// it: a close that did not wait for it would cut it now.
	time.Sleep(revokedPageReadsAfter)

	// The page reads until the revoke's close, however long a loaded runner takes to deliver the
	// frames queued before it: until rowDeadline, the one hang guard. The end is the revoke's by its
	// code, not by how soon the revoke came: ygo ends a write that outlives its own deadline by
	// closing the connection with no close frame (sjawhar/ygo provider/websocket/peer.go,
	// writeToConn), which the page reads as 1006.
	documentFrames := 0
	_ = reader.SetReadDeadline(rowDeadline(t))
	for {
		_, message, err := reader.ReadMessage()
		if err != nil {
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Fatalf("the revoked page's socket ended with %v after %d whole frames of the document, want a close with %d once the frame in flight at the revoke is out, which ygo waits up to %v for and the page began taking %v after the revoke",
					err, documentFrames, contracts.DocumentAdmissionRevokedCloseCode, ygoCloseFrameTimeout, revokedPageReadsAfter)
			}
			break
		}
		if document, _ := documentFrame(message); document {
			documentFrames++
		}
	}
	writes, _ := serverConn.record()
	// The write in flight at the revoke, which began before it and returned after it. gorilla
	// serialises every write to the socket, so at most one write spans the revoke.
	inFlight := slices.IndexFunc(writes, func(write socketWrite) bool {
		return write.startedAt.Before(revokedAt) && write.returnedAt.After(revokedAt)
	})
	if inFlight < 0 {
		t.Fatalf("no write to the page's socket began before the revoke at %v and returned after it, though write %d of %d was seen stalled %v after the dial: the revoke came between two frames, and this test needs it to arrive while one is going out",
			revokedAt, stall.write+1, len(writes), stall.took)
	}
	before, err := readServerStream(streamOf(writes[:inFlight]))
	if err != nil {
		t.Fatalf("read the bytes the server wrote to the page before the write in flight at the revoke: %v", err)
	}
	if want := before.documentFrames + 1; documentFrames < want {
		t.Fatalf("the page read %d whole frames of the document before the close, want at least %d: the %d the server had written before the write in flight at the revoke and the one that write carries",
			documentFrames, want, before.documentFrames)
	}
	t.Logf("the server's writer stalled %v after the dial and the revoke came %v after the write seen stalled began; the write in flight at the revoke is write %d of %d (the one seen stalled: %t), begun %v before the revoke, with %d frames of the document written whole before it; the page read %d frames of the document whole, then the admission-revoked close",
		stall.took, revokedAt.Sub(stall.since), inFlight+1, len(writes), inFlight == stall.write, revokedAt.Sub(writes[inFlight].startedAt), before.documentFrames, documentFrames)
}

// A page on a slow link takes nothing from its socket for longer than the revoked close waits, so
// it reads the connection's end as 1006 rather than 4412 and loses nothing by it; the rule is in
// docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once". This pins what the revoke promises
// a page owed a document far bigger than its buffers, on real sockets, and nothing else. The
// server accepts every socket with the send buffer serverSendBufferRequest asks for, and the
// document is seeded at a size that grant holds whole (slowPageDocumentSize): past 64 KB, so ygo
// sends it in several of its frames of at most 64 KiB (stateFrameBytes), and hundreds of times
// what the slow page's 4096-byte receive buffer takes. That page connects and never reads a byte,
// so when the re-check revokes its socket the whole document is queued on the wire to a page that
// has taken none of it, and the server's writes of it have returned, so every byte of it is in the
// record this test reads. Of the revoke alone, this requires:
//
//   - the re-check returns that page's admission and no other;
//   - the server's side of that socket ends on the revoke's own close: a write of the
//     admission-revoked close frame begins after the revoke (ygo's context watcher sends it on
//     errSchemaRevoked), whether or not the page's buffers take its bytes, and its ServeHTTP
//     returns, once ygo's closing handshake, which the page never answers, has run out; a socket
//     that ends with no such write ended for another reason;
//   - no document byte reaches that socket after the revoke: one more edit goes into the room
//     straight after it, and of the frames the socket carries past those its connection had let
//     out when the revoke came (socketEnd), the only frame allowed is the admission-revoked close
//     frame; no write carries a byte once the socket is closed; and that edit's own mark is in no
//     byte the socket carries. That boundary is the connection's own count, taken under the lock
//     every frame is decided under, so the verdict is the order of the revoke and the frames and
//     no clock's;
//   - the bytes the server wrote to that socket are whole websocket frames throughout, and end
//     either on that close frame or at a cut the page reads as 1006 - never a frame cut in half
//     and resumed, never another close code, and never a byte after a close;
//   - that stream holds the whole document, past 64 KB in several frames up to the SyncStep2
//     that ends ygo's answer, so this is a page that really was owed more than its buffers could
//     take;
//   - nothing the revoked page sends once the close frame is out reaches the document: it types
//     an edit while the closing handshake holds its socket open, and that edit is in neither the
//     room, the stored history nor the document a reader is served;
//   - nor does a message the page began before the revoke and finishes once the close frame is
//     out: ygo's read loop takes its first frame before the revoke, and the socket's connection
//     hands ygo every byte of it but the last, which the page sends after the end, so ygo never
//     holds it whole (socketEnd), and that edit too is in neither the room, the stored history
//     nor the document a reader is served;
//   - the page's reconnect syncs the server's whole document, the edit made after the revoke
//     included.
//
// The end is read off the bytes the server wrote, never off the page's socket, and the page's own
// drain is never timed. The server closes the socket once ygo's closing handshake, which the page
// never answers, runs out (ygoCloseHandshakeTimeout), so its kernel holds what it had already
// queued as an orphaned FIN-WAIT-1 socket, draining into a receive window the page's
// 4096-byte SO_RCVBUF clamped when it connected and no later SetReadBuffer reopens: a few
// kilobytes per zero-window probe, some 200 ms apart on a loaded runner, so a page owed a
// hundred kilobytes still needs many seconds to reach the FIN, and timing that would measure the
// runner's TCP pacing and nothing of the revoke. TCP delivers the server's bytes in order and
// then that FIN, so the stream checked here is exactly what the page reads.
func TestARevokedSlowPageEndsOnACodeItReconnectsOnAndSyncsWhole(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest).
	// The document is cut to the send buffer this host's kernel grants, read back before anything
	// is seeded: the server's writes of it have to return with every byte queued, since a write
	// that blocked would have put nothing in the record below.
	grant := sendBufferGrant(t)
	size := slowPageDocumentSize(t, grant)
	markdown := sizedMarkdown(size)
	t.Logf("the kernel grants a send buffer of %d bytes, so the slow page is owed a document of about %d bytes", grant, size)
	// The process stages one element it reads and cannot create, so it reads version and creates
	// up to creatable, less than it reads, and the slow page, one version older, is admitted
	// writable (newAdmissionServer).
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	slowPage := schemaPage{version: version - 1, creatable: creatable, valid: true}
	slowQuery := page(slowPage.version, slowPage.creatable)
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, markdown)
	// The server records what it writes to each socket it accepts (recordingServer), so the slow
	// page's own stream can be read below.
	server := newRecordingServer(t, service)

	// The writer presents this build's numbers, which the fleet below still admits writable, so
	// the re-check leaves its socket open. It stays connected to make the edit after the revoke.
	writer := connectBrowser(t, server.URL, artifactID, "bob")

	// The slow page connects last and reads nothing, so the whole document the room holds is owed
	// to it. ygo queues that document to a new peer at once (the frames of its answer to the
	// page's sync step 1, the last a SyncStep2), and the revoke is taken once that document is on
	// the wire and unread, not after a fixed wait: a run that revoked before it would be revoking a
	// socket the page was owed nothing on.
	dialed := time.Now()
	reader, pageConn, serverConn := server.dialUnreadPage(t, artifactID, slowQuery, slowPageReceiveBuffer)
	onTheWire := waitForTheDocumentOnTheWire(t, serverConn, dialed)
	// The slow page begins one more message before the revoke and finishes it only once the
	// revoke's close frame is out, as a page on a slow link does with an edit it was part way
	// through sending. ygo's read loop checks for the close only as a message's first frame
	// arrives, so it is the socket's connection that keeps this message from the room: it holds
	// back the message's last byte, which the page sends after the end (socketEnd).
	spanning := hocuspocusSyncMessage(artifactID, ygsync.EncodeUpdate(typedParagraph(t, spanningParagraph())))
	if len(spanning) <= pageFrameBytes+1 {
		t.Fatalf("the spanning message is %d bytes, want more than the %d the page writes of it before the revoke", len(spanning), pageFrameBytes+1)
	}
	begun, rest := spanning[:pageFrameBytes+1], spanning[pageFrameBytes+1:]
	spanningWriter, err := reader.NextWriter(gws.BinaryMessage)
	if err != nil {
		t.Fatalf("begin the slow page's spanning message: %v", err)
	}
	before := pageConn.written.Load()
	if _, err := spanningWriter.Write(begun); err != nil {
		t.Fatalf("write the start of the slow page's spanning message: %v", err)
	}
	firstFrame := pageConn.written.Load() - before
	if firstFrame <= pageFrameBytes {
		t.Fatalf("the slow page put %d bytes of its spanning message on the wire before the revoke, want a whole frame of %d payload bytes and its header", firstFrame, pageFrameBytes)
	}
	waitForTheServerToReadThePage(t, serverConn, pageConn)
	// A process of the build after this one joins: it creates up to version, which the slow page
	// cannot represent, and reads one version above it.
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
	fleet, err := readSchemaFleet(context.Background(), service.store.Pool)
	if err != nil {
		t.Fatalf("read the live fleet: %v", err)
	}
	// The re-check's own revoke (recheckSchemaAdmissions), taken here so the admissions it closed
	// are read: this fleet still admits the writer's page, so the slow page's is the only socket
	// it closes, and the end below is that revoke's and no other's.
	revokedAt := time.Now()
	revoked := service.schemaAdmissions.revokeUnless(fleet)
	if len(revoked) != 1 {
		t.Fatalf("the re-check revoked %d sockets, want the slow page's alone", len(revoked))
	}
	if got := revoked[0]; got.key.room != artifactID || got.page != slowPage {
		t.Fatalf("the re-check revoked room %q presenting %+v, want room %q presenting %+v, the slow page's",
			got.key.room, got.page, artifactID, slowPage)
	}

	// One more edit, straight after the revoke. The room broadcasts each update to every socket it
	// still serves, so a revoke that has not ended this one sends this edit down it too.
	// This mark identifies the post-revoke edit in the socket's bytes and the reconnect's document.
	mark := "afterrevoke" + uuid.NewString()
	editAsBrowser(t, service, artifactID, writer, strings.ReplaceAll(markdown, "document ", mark+" "))

	// The revoked page types once the revoke's close frame is out, as a page with queued typing
	// does: ygo's closing handshake holds its socket open for ygoCloseHandshakeTimeout after that
	// frame, and nothing the page sends in that window may reach the document. It first finishes
	// the message it began before the revoke.
	waitForTheRevokedClose(t, serverConn, revokedAt)
	if _, err := spanningWriter.Write(rest); err != nil {
		t.Fatalf("write the rest of the slow page's spanning message: %v", err)
	}
	if err := spanningWriter.Close(); err != nil {
		t.Fatalf("end the slow page's spanning message: %v", err)
	}
	t.Logf("the slow page put %d bytes of a %d-byte message on the wire before the revoke, the server read them, and the page sent the rest once the revoke's close frame was out",
		firstFrame, len(spanning))
	sendUpdate(t, reader, artifactID, typedParagraph(t, revokedPageMarker))

	// The revoke's own work, and all of it: the server has closed that socket and its ServeHTTP
	// has returned, and the end is the revoke's own close (requireTheRevokesCloseFrame), however
	// long the runner took to get there.
	requireRevokedSocketEnded(t, &service.schemaAdmissions, revoked[0])
	writes, closedAt := serverConn.record()
	if closedAt.IsZero() {
		t.Fatal("the server never closed its side of the revoked page's socket, though its ServeHTTP returned")
	}
	requireTheRevokesCloseFrame(t, writes, revokedAt, closedAt)
	framesBefore, _ := revoked[0].end.framesWrittenBeforeEnd()
	stream := streamOf(writes)
	requireNothingAfterTheRevoke(t, writes, stream, framesBefore)
	if at := bytes.Index(stream, []byte(mark)); at >= 0 {
		t.Fatalf("the edit made after the revoke reached the revoked page's socket: its mark %q is %d bytes into what the server wrote there", mark, at)
	}

	// What the page reads, read off the bytes the server wrote to it: TCP delivers exactly these,
	// in this order, and then the connection's end.
	read, err := readServerStream(stream)
	if err != nil {
		t.Fatalf("the bytes the server wrote to the revoked page are not an end its provider reconnects on: %v", err)
	}
	if read.documentFrames < 2 || read.documentBytes <= 64*1024 {
		t.Fatalf("the server wrote the revoked page the document in %d frames carrying %d bytes; this test needs a page owed more than its buffers can take, past 64 KB and so in several of ygo's frames",
			read.documentFrames, read.documentBytes)
	}
	t.Logf("the server had the document on the wire %v after the dial; the revoked page's socket ends %s, after the document in %d frames carrying %d bytes in a send buffer of %d",
		onTheWire, read.end, read.documentFrames, read.documentBytes, grant)

	// Every room goes to the store, so the stored history holds every update any room took: the
	// edit made after the revoke, which is the proof this reading would see a taken edit, and the
	// revoked page's own, had the room taken it.
	if err := service.Quiesce(context.Background()); err != nil {
		t.Fatalf("flush the document's room to the store: %v", err)
	}
	history := storedHistory(t, service.store, artifactID)
	if !historyCarries(history, mark) {
		t.Fatalf("the stored history does not hold the edit made after the revoke (%q), so its silence about the revoked page's edit would prove nothing", mark)
	}
	if historyCarries(history, revokedPageMarker) {
		t.Fatalf("the stored history holds the edit the revoked page sent during the closing handshake (%q): a page whose write access was revoked wrote the document", revokedPageMarker)
	}
	if historyCarries(history, spanningRevokeMarker) {
		t.Fatalf("the stored history holds the edit the revoked page began before the revoke and finished during the closing handshake (%q): a page whose write access was revoked wrote the document", spanningRevokeMarker)
	}
	want, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the server's document: %v", err)
	}
	if !strings.Contains(want, mark) {
		t.Fatalf("the server's document does not hold the edit made after the revoke (%q), so neither the check of the revoked socket's bytes above nor the reconnect below proves anything about it", mark)
	}
	if strings.Contains(want, revokedPageMarker) {
		t.Fatalf("the document a reader is served holds the edit the revoked page sent during the closing handshake (%q)", revokedPageMarker)
	}
	if strings.Contains(want, spanningRevokeMarker) {
		t.Fatalf("the document a reader is served holds the edit the revoked page began before the revoke and finished during the closing handshake (%q)", spanningRevokeMarker)
	}
	// The reconnect is that page on a new socket of the same room, read-only now: the fleet that
	// revoked it admits it no other way. What it syncs must be the whole document, which holds
	// neither of the revoked page's edits.
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?" + slowQuery.Encode()
	reconnected := docstest.Dial(t, address, http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
	if err := reconnected.WaitForText(peerMarkdown, want, rowWait(t)); err != nil {
		t.Fatal(err)
	}
}

// historyCarries reports whether any update of history, a document's stored rows, carries text:
// ygo keeps a string an update inserts as its UTF-8 bytes, so an edit the room took and stored is
// found in the rows it was stored in, whatever later rows or a compaction made of them.
func historyCarries(history []historyRow, text string) bool {
	return slices.ContainsFunc(history, func(row historyRow) bool { return bytes.Contains(row.update, []byte(text)) })
}

// Each pass of the re-check is counted with the sockets that pass closed: none on a pass over a
// fleet that admits both pages; the older page's socket on the pass after a process of the next
// build joins; and none on a pass after that, which finds the older page's socket closing and the
// current page's still admitted. The fleet is the one
// TestAdmissionRecheckClosesASocketTheFleetNoLongerAdmits builds.
func TestAdmissionRecheckCountsEachPassAndTheSocketsItClosed(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	olderPage := page(version-1, creatable)
	older := mustDialPage(t, server.URL, artifactID, olderPage)
	if !tokenWritable(t, older, artifactID, olderPage.Get("schema_version")) {
		t.Fatal("an older page that represents everything the fleet creates was authenticated read-only")
	}
	current := mustDialPage(t, server.URL, artifactID, page(version, creatable))
	if !tokenWritable(t, current, artifactID, strconv.Itoa(version)) {
		t.Fatal("a current page was authenticated read-only")
	}
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("a pass over a fleet that admits both pages: %v", err)
	}
	requireRecheckCounts(t, service, "after a pass over a fleet that admits both pages", 1, 0)

	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("the pass after the next build joined: %v", err)
	}
	requireRecheckCounts(t, service, "after the pass that followed the next build's join", 2, 1)
	requireRevokedClose(t, older, "the older page's socket")
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("a second pass after the next build joined: %v", err)
	}
	requireRecheckCounts(t, service, "after a second pass, the older page's socket closed and the current page's admitted", 3, 1)
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the passes")
	}
}

// A pass runs on its caller's context: with that context already ended it cannot read the live
// processes, answers that error, closes nothing and is not counted, so a socket the fleet no
// longer admits stays writable; a pass on a live context then closes that socket alone, the one
// the failed pass left. The fleet is the one
// TestAdmissionRecheckClosesASocketTheFleetNoLongerAdmits builds.
func TestAdmissionRecheckOnAnEndedContextClosesNothingAndSaysSo(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	olderPage := page(version-1, creatable)
	older := mustDialPage(t, server.URL, artifactID, olderPage)
	if !tokenWritable(t, older, artifactID, olderPage.Get("schema_version")) {
		t.Fatal("an older page that represents everything the fleet creates was authenticated read-only")
	}
	current := mustDialPage(t, server.URL, artifactID, page(version, creatable))
	if !tokenWritable(t, current, artifactID, strconv.Itoa(version)) {
		t.Fatal("a current page was authenticated read-only")
	}
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, 0)

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.recheckSchemaAdmissions(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the pass on an ended context answered %v; want the context's cancellation", err)
	}
	requireRecheckCounts(t, service, "after the pass that could not read the fleet", 0, 0)
	if !probeWritable(t, older, artifactID) {
		t.Fatal("the older page's socket no longer applies its updates after the pass that could not read the fleet")
	}

	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("the pass on a live context: %v", err)
	}
	requireRecheckCounts(t, service, "after the pass on a live context", 1, 1)
	requireRevokedClose(t, older, "the older page's socket")
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the passes")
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
