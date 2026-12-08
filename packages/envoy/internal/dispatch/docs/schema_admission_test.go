package docs

import (
	"bytes"
	"context"
	"encoding/binary"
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

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// liveProcessAge is the heartbeat age of a live process's row (fleetProcess): an hour ahead of
// the database's now(), so the process counts as live (processes.Live) at every read the test
// makes, however long the machine takes before it, and no verdict leans on
// processes.LiveWindow not having passed.
const liveProcessAge = -time.Hour

// fleetProcess writes the server_processes row of another server process straight into the
// registry: one that reads schema version, creates up to creatable and registers owner lock
// protocol ownerLockProtocol, whose last heartbeat is age before the database's now(); a negative
// age puts it that far ahead. A live process's row takes liveProcessAge. A version of 0 is the row
// of a build that predates the fleet columns.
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
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, liveProcessAge)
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
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(2) // Hocuspocus authentication message.
		encoder.WriteVarUint(0) // Token authentication payload.
		encoder.WriteVarString(token)
	})
	if err := connection.WriteMessage(gws.BinaryMessage, frame); err != nil {
		t.Fatalf("send the token: %v", err)
	}
}

// readUntil reads the room's messages until it sends one of kind (Hocuspocus's message type), and
// returns the rest of that message.
func readUntil(t *testing.T, connection *gws.Conn, kind uint64) *encoding.Decoder {
	t.Helper()
	_ = connection.SetReadDeadline(readGiveUp(t))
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
// the socket's acceptance, which the room's answer to an update sent before the token shows, and
// by the token's answer.
func admission(t *testing.T, serverURL, artifactID string, query url.Values, token string) (socket, authenticated bool) {
	t.Helper()
	connection := mustDialPage(t, serverURL, artifactID, query)
	socket = probeWritable(t, connection, artifactID)
	authenticated = tokenWritable(t, connection, artifactID, token)
	_ = connection.Close()
	return socket, authenticated
}

// newAdmissionService builds a document service on database as newTestServiceOn does, with the
// test's give-up for ygo's two deadlines on a document socket's writes (Deps.PeerWriteDeadline,
// Deps.CloseFrameDeadline), in place of production's ten seconds from a write's start and one
// second for a revoked socket's close frame. A row that reads a revoke's close, or that leaves a
// page unread while the server writes it a message, depends on both: on production's spans a
// machine slow to write the close frame, or the message that frame waits behind, drops the frame,
// and the page reads 1006 for a revoke that went as it should. On the give-up such a machine
// delays the close and fails nothing. Its shutdown is a cleanup of the test's that runs through
// the shared wait (docstest.Shutdown), so a test that stages pmdoc's manifest registers its
// restore before it calls this, as newTestServiceOn says.
func newAdmissionService(t *testing.T, database *store.Store) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	giveUp := clock.DeadlineAt(testwait.GiveUpAt(t))
	deps.PeerWriteDeadline, deps.CloseFrameDeadline = giveUp, giveUp
	deps.ShutdownDrainDeadline = giveUp
	// The service's sends run on a fake nothing moves; its shutdown drain ends at the give-up
	// on the wall clock instead of spending a product timer.
	deps.Clock = clocktest.New(time.Now())
	service := New(deps)
	service.SetFormGate(formKept)
	shutDownAtTheEnd(t, service)
	return service
}

// newAdmissionServer is a document service on its own database, with a document on an open issue,
// served over HTTP. Its process stages one typed block, "future", read from one version above the
// shipped manifest and not creatable (UseStagedBlockForTest), so the process reads V one above
// the shipped version and creates up to R, the shipped version: the cases below need a process
// that creates less than it reads. With future, the document holds a "future" block too, so the
// highest since it holds is that V. The serving service is newAdmissionService's, since the rows
// that re-check the fleet read the revoke's close (requireRevokedClose).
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
	// The seeding service runs on a fake clock that nothing moves too, so the drain budget of the
	// shutdown below never ends a run a loaded machine runs slowly.
	seedingDeps := testServiceDeps(database)
	seedingDeps.Clock = clocktest.New(time.Now())
	seeding := New(seedingDeps)
	seedServiceText(t, seeding, artifactID, markdown)
	if err := docstest.Shutdown(t, testwait.Context(t), seeding); err != nil {
		t.Fatalf("shutdown the seeding document service: %v", err)
	}
	restoreUncreatable, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restoreUncreatable)
	service := newAdmissionService(t, database)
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
	// (fleetProcess). A live process's row is dated ahead and a lapsed one's an hour back, so
	// processes.LiveWindow decides neither.
	nextBuild := process{version: newer, creatable: current, ownerLockProtocol: store.OwnerLockProtocol, age: liveProcessAge}
	lapsedNextBuild := process{version: newer, creatable: current, ownerLockProtocol: store.OwnerLockProtocol, age: time.Hour}
	firstVersion := process{version: 1, creatable: 1, age: liveProcessAge}
	predatesFleetColumns := process{age: liveProcessAge}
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
			if socket != c.writable || authenticated != c.writable {
				t.Errorf("a page presenting %v and token %q is admitted writable=%t by its socket and writable=%t by its token, want %t for both",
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
// creates up to version. The page reads the close's code through requireRevokedClose, so the row
// depends on ygo's deadline on that close frame (Server.CloseFrameTimeout), which the serving
// service sets to the test's give-up (newAdmissionService).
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

	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, liveProcessAge)
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("re-check the sockets' admission: %v", err)
	}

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
// of that build: both read one version above version and create up to version. The page reads
// the close's code through requireRevokedClose, so the row depends on ygo's deadline on that close
// frame (Server.CloseFrameTimeout), which the serving service sets to the test's give-up
// (newAdmissionService).
func TestAdmissionRecheckClosesANewerPageOnceNoLiveProcessCreatesWhatItCreates(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest in newAdmissionServer).
	service, artifactID, server := newAdmissionServer(t, false)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, liveProcessAge)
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

	requireRevokedClose(t, newer, "the newer page's socket")
	if socket, authenticated := admission(t, server.URL, artifactID, newerPage, newerPage.Get("schema_version")); socket || authenticated {
		t.Errorf("the newer page's reconnect was admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the re-check")
	}
}

// requireRevokedClose reads connection until it ends, and fails the test unless the server closed
// it with the admission-revoked code. Its reads wait for that end until the shared wait gives up
// (testwait.GiveUpAt): what it judges is the code, not how soon the close came. ygo writes that
// close within its deadline on a close frame (Server.CloseFrameTimeout), a second from the moment
// its context watcher reads the clock in production, past which it drops the frame and the page
// reads 1006; the services these rows run set that deadline to the test's give-up
// (newAdmissionService), so a loaded machine slow to write the frame delays the close and fails
// nothing.
func requireRevokedClose(t *testing.T, connection *gws.Conn, what string) {
	t.Helper()
	_ = connection.SetReadDeadline(readGiveUp(t))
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

// waitForAStalledDocumentWrite waits until the server's writer to socket has stopped inside the
// room's answer to the page's sync step 1: at least one frame of the document out whole, not the
// SyncStep2 that ends the answer, and a write that has run writeStalledAfter without returning.
// Loading the room and writing the document to the page is the room's own work, which takes as
// long as the loaded runner takes; no deadline of ygo's runs from the dial, since the page's sync
// step 1 is the first read ygo's handshake deadline waits for.
func waitForAStalledDocumentWrite(t *testing.T, socket *serverSocket, dialed time.Time) documentStall {
	t.Helper()
	var stall documentStall
	testwait.Until(t, "the server's writer to stall inside the document it owes the page: this test needs a frame of the document in flight when the revoke arrives", func() (string, bool) {
		writes, _, _ := socket.record()
		last := len(writes) - 1
		pending := last >= 0 && writes[last].returnedAt.IsZero() && time.Since(writes[last].startedAt) >= writeStalledAfter
		read, err := readServerStream(streamOf(writes))
		if pending && err == nil && read.documentFrames > 0 && !read.answered {
			stall = documentStall{write: last, since: writes[last].startedAt, took: time.Since(dialed)}
			return "", true
		}
		return fmt.Sprintf("%v after the dial, %d writes, the last of them returned=%t, %d whole frames of the document, its SyncStep2 among them=%t, reading the stream gave %v",
			time.Since(dialed), len(writes), last >= 0 && !writes[last].returnedAt.IsZero(), read.documentFrames, read.answered, err), false
	})
	return stall
}

// A revoke ends the socket with a close frame of ygo's own, which gorilla's WriteControl puts on
// the connection between two of ygo's frames: it waits for the frame already going out and never
// cuts into one (cmd/dispatch/README.md, "Two builds at once"). ygo sends a page the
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
//
// The row depends on both of ygo's deadlines on a socket, each of which ends that socket with no
// close frame: the close's wait for the frame in flight, a second in production
// (Server.CloseFrameTimeout), and that frame's write, ten seconds from its start in production
// (Server.PeerWriteTimeout). Its service sets both to the test's give-up (newAdmissionService), so
// a loaded machine that slows the server's write of that frame or of the close delays the close
// and fails nothing.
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
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newAdmissionService(t, database)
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
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, liveProcessAge)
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
	// frames queued before it: until the shared wait gives up (testwait.GiveUpAt), the one hang
	// guard. The end is the revoke's by its code, not by how soon the revoke came: ygo ends a write
	// that outlives its own deadline by closing the connection with no close frame
	// (sjawhar/ygo provider/websocket/peer.go, writeToConn), which the page reads as 1006.
	documentFrames := 0
	_ = reader.SetReadDeadline(readGiveUp(t))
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
	writes, _, _ := serverConn.record()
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

// ygoCloseFrameTimeout is how long ygo waits for a revoked socket's close frame to go out before
// it closes the connection without it (cybermonklabs/ygo provider/websocket/server.go,
// closeFrameTimeout, the deadline on the WriteControl of closeForCause, provider/websocket/peer.go,
// which ServeHTTP's context watcher calls). The slow page below does not reach it: the server's
// send buffer holds the whole document with as much again free (slowPageDocumentSize), so the
// close frame goes out at once.
const ygoCloseFrameTimeout = time.Second

// ygoCloseHandshakeTimeout is how long ygo waits after a revoked socket's close WriteControl
// returns for the page's own close frame in reply before it closes the connection anyway (the
// pinned fork, cybermonklabs/ygo, provider/websocket/peer.go, closeHandshakeTimeout, which
// closeForCause waits out). The wait is the closing handshake of RFC 6455: a connection closed
// right after its close frame, with the page's input unread, is reset, and the reset discards the
// close frame with whatever else the page had not yet received, so the page reads 1006 and not the
// code (sendCloseFrame, peer.go). The slow page below reads nothing, so it never replies and the
// wait runs out in full. The test holds the close write's return until the server has read all
// the page's input, then releases it to start that timer. The read loop drops each message the
// page begins after the close (inputClosed), and the room refuses one it began before
// (onPeerUpdate).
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

// postRevokeMarker is the word the edit made straight after the revoke writes into every
// paragraph, so that edit is told apart from the seeded text in both places it matters: the bytes
// the server writes to the revoked socket, where it must never appear, and the document the
// page's reconnect syncs, where it must.
const postRevokeMarker = "afterrevoke"

// A page on a slow link takes nothing from its socket for longer than the revoked close waits, so
// it reads the connection's end as 1006 rather than 4412 and loses nothing by it; the rule is in
// packages/envoy/cmd/dispatch/README.md, "Two builds at once". This pins what the revoke promises
// a page owed a document far bigger than its buffers, on real sockets, and nothing else. The
// server accepts every socket with the send buffer serverSendBufferRequest asks for, and the
// document is seeded at a size that grant holds whole (slowPageDocumentSize): past 64 KB, so ygo
// sends it in several of its frames of at most 64 KiB (stateFrameBytes), and many times what the
// slow page's 4096-byte receive buffer takes. That page connects and never reads a byte, so when
// the re-check revokes its socket the whole document is queued on the wire to a page that has
// taken none of it, and the server's writes of it have returned, so every byte of it is in the
// record this test reads. Of the revoke alone, this requires:
//
//   - the re-check returns that page's admission and no other;
//   - the server's side of that socket ends on the revoke's own close: a write of the
//     admission-revoked close frame begins after the revoke (ygo's context watcher sends it on
//     errSchemaRevoked) and before the server closes the socket (requireTheRevokesCloseFrame),
//     whether or not the page's buffers take its bytes, and its ServeHTTP returns, once ygo's
//     closing handshake, which the page never answers, has run out; a socket that ends with no
//     such write ended for another reason;
//   - no document byte reaches that socket after the revoke: one more edit goes into the room
//     straight after it, and no write that began after the revoke carries a byte that is not the
//     admission-revoked close frame, nor does any write carry a byte once the socket is closed. A
//     write that began before the revoke and returned after it is the message already in flight,
//     which the close waits for;
//   - the bytes the server wrote to that socket are whole websocket frames throughout, and end on
//     that close frame, which only the revoke writes - never a frame cut in half and resumed,
//     never another close code, and never a byte after a close;
//   - that stream holds the whole document, past 64 KB in several frames up to the SyncStep2
//     that ends ygo's answer, so this is a page that really was owed more than its buffers could
//     take;
//   - nothing the revoked page sends once the close frame is out reaches the document: the test
//     holds the close write's return until the server has read the page's edit, so ygo's handshake
//     timer cannot end that read first; the edit is in neither the room, the stored history nor
//     the document a reader is served;
//   - nor does a message the page began before the revoke and finishes once the close frame is
//     out: ygo's read loop takes its first frame before the revoke, and the test waits for the
//     server to read the rest before releasing the close write to start the handshake timer, so
//     the room refuses it on the revoked socket's ended context; that edit too is in neither the
//     room, the stored history nor the document a reader is served;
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
//
// The row depends on ygo's deadline on the close frame (Server.CloseFrameTimeout): the handshake
// is all on the wire before the revoke (waitForTheDocumentOnTheWire), so the close waits behind
// no message of it, but on production's second a machine slow between the moment ygo's context
// watcher reads the clock and gorilla's write of the frame drops the frame, and the stream ends at
// a cut the page reads as 1006. Its service sets that deadline to the test's give-up
// (newAdmissionService), so such a machine delays the close and fails nothing, and the send
// buffer, which holds the document with as much again free (slowPageDocumentSize), takes the frame
// whole behind it: the stream ends on the revoke's close frame.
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
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newAdmissionService(t, database)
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
	reader, pageConn, serverConn := server.dialUnreadPage(t, artifactID, slowQuery, slowPageReceiveBuffer)
	waitForTheDocumentOnTheWire(t, serverConn)
	// The slow page begins one more message before the revoke and finishes it only once the
	// revoke's close frame is out, as a page on a slow link does with an edit it was part way
	// through sending. ygo's read loop checks for the close only as a message's first frame
	// arrives, so the room must refuse this message itself.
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
	fleetProcess(t, service, version+1, version, store.OwnerLockProtocol, liveProcessAge)
	fleet, err := readSchemaFleet(context.Background(), service.store.Pool)
	if err != nil {
		t.Fatalf("read the live fleet: %v", err)
	}
	// The re-check's own revoke (recheckSchemaAdmissions), taken here so the admissions it closed
	// are read: this fleet still admits the writer's page, so the slow page's is the only socket
	// it closes, and the end below is that revoke's and no other's. The revoke's moment is a place
	// in the slow page's own record, on no clock: the writes the server had begun to it by then,
	// which every later write follows (serverSocket.Write).
	begunWrites, _, closedBefore := serverConn.record()
	if closedBefore {
		t.Fatal("the server closed its side of the revoked page's socket before the revoke")
	}
	revokedAfter := len(begunWrites)
	// Registered after the server's and service's cleanups, so the held close is released
	// before either shutdown runs, even when an assertion below fails.
	letRevokedCloseReturn := serverConn.holdTheRevokedClose(t)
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
	editAsBrowser(t, service, artifactID, writer,
		strings.ReplaceAll(markdown, "document ", postRevokeMarker+" "))

	// The revoked page types once the revoke's close frame is out, as a page with queued typing
	// does. The close write's return stays held until the server has read all this input, so
	// ygo's handshake timer cannot end its read first. It first finishes the message it began
	// before the revoke; nothing it sends may reach the document.
	waitForTheRevokedClose(t, serverConn, revokedAfter)
	if _, err := spanningWriter.Write(rest); err != nil {
		t.Fatalf("write the rest of the slow page's spanning message: %v", err)
	}
	if err := spanningWriter.Close(); err != nil {
		t.Fatalf("end the slow page's spanning message: %v", err)
	}
	t.Logf("the slow page put %d bytes of a %d-byte message on the wire before the revoke, the server read them, and the page sent the rest once the revoke's close frame was out",
		firstFrame, len(spanning))
	sendUpdate(t, reader, artifactID, typedParagraph(t, revokedPageMarker))
	waitForTheServerToReadThePage(t, serverConn, pageConn)
	letRevokedCloseReturn()

	// The revoke's own work, and all of it: the server has closed that socket and its ServeHTTP
	// has returned, and the end is the revoke's own close (requireTheRevokesCloseFrame).
	requireRevokedSocketEnded(t, &service.schemaAdmissions, revoked[0])
	writes, closedAfter, closed := serverConn.record()
	if !closed {
		t.Fatal("the server never closed its side of the revoked page's socket, though its ServeHTTP returned")
	}
	requireTheRevokesCloseFrame(t, writes, revokedAfter, closedAfter)
	requireNothingWrittenAfterTheRevoke(t, writes, revokedAfter, closedAfter)

	// What the page reads, read off the bytes the server wrote to it: TCP delivers exactly these,
	// in this order, and then the connection's end.
	read, err := readServerStream(streamOf(writes))
	if err != nil {
		t.Fatalf("the bytes the server wrote to the revoked page are not an end its provider reconnects on: %v", err)
	}
	if read.documentFrames < 2 || read.documentBytes <= 64*1024 {
		t.Fatalf("the server wrote the revoked page the document in %d frames carrying %d bytes; this test needs a page owed more than its buffers can take, past 64 KB and so in several of ygo's frames",
			read.documentFrames, read.documentBytes)
	}
	// The close's cause: the admission-revoked frame, which only the revoke writes, so the end is
	// the revoke's and neither of ygo's own deadlines', which end a socket with no close frame.
	if read.end != endsOnTheRevokedClose {
		t.Fatalf("the revoked page's socket ends %s, want %s: ygo's own deadlines end a socket with no close frame, so this end is not the revoke's", read.end, endsOnTheRevokedClose)
	}
	t.Logf("the revoked page's socket ends %s, after the document in %d frames carrying %d bytes in a send buffer of %d",
		read.end, read.documentFrames, read.documentBytes, grant)

	// Every room goes to the store, so the stored history holds every update any room took: the
	// edit made after the revoke, which is the proof this reading would see a taken edit, and the
	// revoked page's own, had the room taken it.
	if err := service.Quiesce(context.Background()); err != nil {
		t.Fatalf("flush the document's room to the store: %v", err)
	}
	history := storedHistory(t, service.store, artifactID)
	if !historyCarries(history, postRevokeMarker) {
		t.Fatalf("the stored history does not hold the edit made after the revoke (%q), so its silence about the revoked page's edit would prove nothing", postRevokeMarker)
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
	if !strings.Contains(want, postRevokeMarker) {
		t.Fatalf("the server's document does not hold the edit made after the revoke (%q), so the reconnect below would prove nothing about it", postRevokeMarker)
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
	if err := reconnected.AwaitText(t, peerMarkdown, want); err != nil {
		t.Fatal(err)
	}
}

// waitForTheDocumentOnTheWire waits until ygo's handshake to a slow page is out: the document is
// on the wire whole, in the frames of ygo's answer to the page's sync step 1 up to the SyncStep2
// that ends it, with the frame ygo queues behind that answer (its answer to the page's token)
// written too, and the page has read none of it. Revoking before this point would revoke a socket
// the page was owed nothing on; revoking before the handshake's last frame is out would leave the
// server a frame still to write that is not the close.
func waitForTheDocumentOnTheWire(t *testing.T, socket *serverSocket) {
	t.Helper()
	testwait.Until(t, "the server to finish writing the slow page the document", func() (string, bool) {
		writes, _, _ := socket.record()
		read, err := readServerStream(streamOf(writes))
		return fmt.Sprintf("%d writes, the last of them returned=%t, %d whole frames of the document carrying %d bytes, its closing SyncStep2 among them=%t, %d whole frames after that SyncStep2, reading the stream gave %v",
				len(writes), len(writes) > 0 && !writes[len(writes)-1].returnedAt.IsZero(), read.documentFrames, read.documentBytes, read.answered, read.framesAfter, err),
			err == nil && read.answered && read.framesAfter > 0
	})
}

// waitForTheRevokedClose waits until the server has written the admission-revoked close frame to
// socket, in a write begun after the revoke, which came once revokedAfter writes had begun.
func waitForTheRevokedClose(t *testing.T, socket *serverSocket, revokedAfter int) {
	t.Helper()
	testwait.Until(t, "the server to write the admission-revoked close frame to the revoked page, in a write begun after the revoke", func() (string, bool) {
		writes, _, _ := socket.record()
		// A write still going out has no bytes yet: serverSocket.Write records them once the
		// underlying write returns, before its optional hold. closeFrameCode needs nonempty bytes.
		return fmt.Sprintf("%d writes", len(writes)), slices.ContainsFunc(writes[revokedAfter:], func(write socketWrite) bool {
			if len(write.bytes) == 0 {
				return false
			}
			code, ok := closeFrameCode(write.bytes)
			return ok && code == contracts.DocumentAdmissionRevokedCloseCode
		})
	})
}

// waitForTheServerToReadThePage waits until the server has read every byte the page has written
// to its connection. Before the revoke this proves ygo has begun the spanning message; after the
// page finishes that message and sends its next edit, it lets the test release the held close
// write so ygo's handshake timer starts only once the server has read all that input. The server
// reads the socket through the document filter's 4096-byte bufio.Reader (newAwarenessLimitConn),
// which net/http's reader and gorilla read through in turn. The filter hands on the rest of a
// frame only as ygo reads it. One of the page's frames with its header is larger than that buffer.
// So the server reads the last bytes of a frame only within ygo's read of that message, after its
// read loop has taken the message's first frame and checked for a close.
func waitForTheServerToReadThePage(t *testing.T, server *serverSocket, page *pageSocket) {
	t.Helper()
	testwait.Until(t, "the server to read every byte the slow page wrote to its socket", func() (string, bool) {
		read, written := server.read.Load(), page.written.Load()
		return fmt.Sprintf("the server had read %d of the %d bytes", read, written), read >= written
	})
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
func requireTheRevokesCloseFrame(t *testing.T, writes []socketWrite, revokedAfter, closedAfter int) {
	t.Helper()
	if !revokesCloseBeganBeforeTheEnd(writes, revokedAfter, closedAfter) {
		t.Fatalf("the revoked page's socket ended with no write of the admission-revoked close frame begun after the revoke and before the server closed the socket, among the server's %d writes to it: it ended for another reason than the revoke", len(writes))
	}
}

// revokesCloseBeganBeforeTheEnd is whether writes hold a write of the admission-revoked close
// frame that began after the revoke, which came once revokedAfter of them had begun, and before
// the server closed the socket, once closedAfter had: the revoke's own close, which ygo's context
// watcher writes on errSchemaRevoked whether or not the page's buffers then take its bytes,
// attempted while the socket was still open. A socket whose end carries no such write ended for
// another reason - ygo's own deadline on a write, or the page going away - which the slow-page row
// must not take for the revoke's end; and a close frame attempted once the socket had already
// ended cannot explain that end. When a write began is its place in the record (serverSocket).
func revokesCloseBeganBeforeTheEnd(writes []socketWrite, revokedAfter, closedAfter int) bool {
	for i, write := range writes {
		code, isClose := closeFrameCode(write.asked)
		if isClose && code == contracts.DocumentAdmissionRevokedCloseCode && i >= revokedAfter && i < closedAfter {
			return true
		}
	}
	return false
}

// The slow-page row's attribution of a socket's end to the revoke, on records of the server's
// writes: only an admission-revoked close frame attempted after the revoke and while the socket
// was still open explains its end. Each moment is a place in the record: the revoke and the close
// each come once some number of writes had begun, and the write attempt(i) makes is the record's
// write i, behind i writes of a document frame, which is no close.
func TestOnlyARevokedCloseAttemptedBeforeTheEndIsTheRevokesEnd(t *testing.T) {
	t.Parallel()
	revokedClose := serverFrame(opcodeClose, binary.BigEndian.AppendUint16(nil, uint16(contracts.DocumentAdmissionRevokedCloseCode)))
	otherClose := serverFrame(opcodeClose, binary.BigEndian.AppendUint16(nil, 1001))
	document := serverFrame(opcodeBinary, []byte("document"))
	attempt := func(at int, frame []byte) []socketWrite {
		writes := make([]socketWrite, at+1)
		for i := range at {
			writes[i] = socketWrite{asked: document, returnedAt: time.Unix(0, 0), bytes: document}
		}
		writes[at] = socketWrite{asked: frame, returnedAt: time.Unix(0, 0)}
		return writes
	}
	for _, c := range []struct {
		name                      string
		writes                    []socketWrite
		revokedAfter, closedAfter int
		want                      bool
	}{
		{"the revoked close attempted after the revoke, before the end", attempt(2, revokedClose), 1, 3, true},
		{"the revoked close attempted after an end that came before the revoke", attempt(3, revokedClose), 2, 1, false},
		{"the revoked close attempted after the revoke and after the end", attempt(3, revokedClose), 1, 2, false},
		{"the revoked close attempted before the revoke", attempt(1, revokedClose), 2, 3, false},
		{"another close code attempted between the revoke and the end", attempt(2, otherClose), 1, 3, false},
		{"no write at all", nil, 1, 3, false},
	} {
		if got := revokesCloseBeganBeforeTheEnd(c.writes, c.revokedAfter, c.closedAfter); got != c.want {
			t.Errorf("%s: read as the revoke's end = %t, want %t", c.name, got, c.want)
		}
	}
}

// requireRevokedSocketEnded waits for the server's side of admission's socket to end. The socket
// has ended once its ServeHTTP has returned, which is when websocket.go removes the admission, so
// this reads the admissions under their own lock, as every other reader of them does. Why it
// ended is the caller's to judge (requireTheRevokesCloseFrame).
func requireRevokedSocketEnded(t *testing.T, admissions *schemaAdmissions, admission *schemaAdmission) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the revoked page's socket to end on the server: the revoke cancels its request context, on which ygo sends the close frame, waits at most %v for the page's close in reply, closes the connection and returns from ServeHTTP", ygoCloseHandshakeTimeout), func() (string, bool) {
		admissions.mu.Lock()
		_, open := admissions.sockets[admission]
		admissions.mu.Unlock()
		return "the server still holds the socket's admission, so its ServeHTTP has not returned", !open
	})
}

// requireNothingWrittenAfterTheRevoke fails unless every write to a revoked socket that began
// after the first revokedAfter of them carried nothing but, at most, one admission-revoked close
// frame, and no write at all carried a byte once the server had closed the socket, when it had
// begun closedAfter. A write that began before the revoke and returned after it is the message the
// close waits for, and is left alone. A write with no bytes recorded was still running when the
// record was taken, which cannot happen here: the caller reads the record once ServeHTTP has
// returned and the connection is closed.
func requireNothingWrittenAfterTheRevoke(t *testing.T, writes []socketWrite, revokedAfter, closedAfter int) {
	t.Helper()
	closes := 0
	for i, write := range writes {
		if len(write.bytes) == 0 {
			continue
		}
		if i >= closedAfter {
			t.Fatalf("write %d of %d to the revoked page's socket carried %d bytes, having begun after the server closed that socket, once it had begun %d",
				i+1, len(writes), len(write.bytes), closedAfter)
		}
		if i < revokedAfter {
			continue
		}
		code, isClose := closeFrameCode(write.bytes)
		if !isClose {
			t.Fatalf("write %d of %d to the revoked page's socket began after the revoke, which came once %d had begun, and carried %d bytes that are not a close frame (first bytes %x): the revoke must end that socket before the room's next update reaches it",
				i+1, len(writes), revokedAfter, len(write.bytes), write.bytes[:min(len(write.bytes), 16)])
		}
		if code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("write %d of %d to the revoked page's socket began after the revoke, which came once %d had begun, and carried a close frame with code %d, want the admission-revoked %d, which the provider reconnects on",
				i+1, len(writes), revokedAfter, code, contracts.DocumentAdmissionRevokedCloseCode)
		}
		if closes++; closes > 1 {
			t.Fatalf("the server wrote %d close frames to the revoked page's socket after the revoke, want at most one", closes)
		}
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
