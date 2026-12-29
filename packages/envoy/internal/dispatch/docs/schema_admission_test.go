package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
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
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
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
	drainToGiveUp(t, seeding)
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
// page that sends no schema_creatable is a page from before the manifest, which presents a version
// it fetched and says nothing of what it can represent, so it is read-only whatever the fleet. The
// socket's acceptance and its token's answer agree, since the provider takes the second as the
// socket's scope; the token is the page's schema_version alone, as the provider sends it.
//
// The cases are written in the shipped manifest's numbers. The process they run against stages
// one element it reads and cannot create (newAdmissionServer), so it reads current, one version
// above the shipped version, and creates up to creates, the shipped creatable version. A page one
// version older is the shipped build's page, and a live process of the build after this one reads
// one version above current and creates up to current.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestSchemaAdmissionFollowsTheLiveFleet(t *testing.T) {
	v, r := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	if r < 1 || r > v {
		t.Fatalf("this build reads schema version %d and creates up to %d; the cases below need it to create at least 1, what a page from before the manifest creates, and at most what it reads, so a page one version older than the process they run against, which reads %d and creates up to %d (newAdmissionServer), represents everything that process creates",
			v, r, v+1, r)
	}
	if base := pmdoctest.BeforeLinkedImagesSchemaVersion; v <= base || r <= base {
		t.Fatalf("this build reads schema version %d and creates up to %d, not above the %d the release before linked images reads, so the rows about that release prove nothing", v, r, base)
	}
	type process struct {
		version, creatable int
		age                time.Duration
	}
	current, creates := v+1, r
	older, newer := current-1, current+1
	nextBuild := process{version: newer, creatable: current}
	lapsedNextBuild := process{version: newer, creatable: current, age: time.Hour}
	firstVersion := process{version: 1, creatable: 1}
	predatesFleetColumns := process{}
	beforeLinkedImages := process{version: pmdoctest.BeforeLinkedImagesSchemaVersion, creatable: pmdoctest.BeforeLinkedImagesSchemaCreatable}
	lapsedBeforeLinkedImages := beforeLinkedImages
	lapsedBeforeLinkedImages.age = time.Hour
	shipped := page(v, r)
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
		{name: "a page that sends no schema_creatable on this version is read-only", query: page(current, -1)},
		{name: "a page that sends no schema_creatable one version newer is read-only", query: page(newer, -1)},
		{name: "a page that sends no schema_creatable beside a live process that reads only the first version is read-only", fleet: []process{firstVersion}, query: page(current, -1)},
		{name: "a page presenting no number", query: url.Values{"schema_version": {"two"}}},
		{name: "the shipped page, which creates the image's link, on a fleet that creates it", query: shipped, writable: true},
		{name: "a page built before linked images", query: page(pmdoctest.BeforeLinkedImagesSchemaVersion, pmdoctest.BeforeLinkedImagesSchemaCreatable)},
		{name: "a page from before the manifest presenting the shipped version", query: page(v, -1)},
		{name: "the shipped page beside a live process of the release before linked images", fleet: []process{beforeLinkedImages}, query: shipped},
		{name: "the shipped page once the release before linked images has lapsed", fleet: []process{lapsedBeforeLinkedImages}, query: shipped, writable: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			service, artifactID, server := newAdmissionServer(t, c.future)
			for _, p := range c.fleet {
				fleetProcess(t, service, p.version, p.creatable, p.age)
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

// A closed issue's document is read-only to every page, by the socket and by its token alike.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestSchemaAdmissionOfAClosedIssueIsReadOnly(t *testing.T) {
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
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestATokenIsAnsweredFromTheAdmissionItsSocketCarries(t *testing.T) {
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
// is read-only; a current page's socket stays open and writable. In the first case this process
// reads version and creates up to creatable (newAdmissionServer), so the older page is one version
// below it, and the process that joins is of the build after this one: it reads one version above
// version and creates up to version. In the second this process is one of the release before the
// image's link and link title (newBeforeLinkedImagesServer), whose page is writable on it, and the
// process that joins is one of the shipped build, which creates the link: the page built before
// linked images is closed, as a roll to the shipped build closes every such editor's socket within
// a live window of its first process registering.
//
//nolint:paralleltest // it installs pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer, pmdoc.UseManifestForTest in newBeforeLinkedImagesServer).
func TestAdmissionRecheckClosesASocketTheFleetNoLongerAdmits(t *testing.T) {
	shippedVersion, shippedCreatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	t.Run("an older page once a process of the build after this one joins", func(t *testing.T) {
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

		fleetProcess(t, service, version+1, version, 0)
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
	})
	t.Run("a page built before linked images once a process of the shipped build joins", func(t *testing.T) {
		service, artifactID, server := newBeforeLinkedImagesServer(t)
		basePage := page(pmdoctest.BeforeLinkedImagesSchemaVersion, pmdoctest.BeforeLinkedImagesSchemaCreatable)
		base := mustDialPage(t, server.URL, artifactID, basePage)
		if !tokenWritable(t, base, artifactID, basePage.Get("schema_version")) {
			t.Fatal("a page built before linked images, on a process of its own release alone, was authenticated read-only")
		}

		fleetProcess(t, service, shippedVersion, shippedCreatable, 0)
		if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
			t.Fatalf("re-check the sockets' admission: %v", err)
		}
		requireRecheckCounts(t, service, "after the pass that closed the socket of the page built before linked images", 1, 1)

		requireRevokedClose(t, base, "the socket of the page built before linked images")
		if socket, authenticated := admission(t, server.URL, artifactID, basePage, basePage.Get("schema_version")); socket || authenticated {
			t.Errorf("the reconnect of the page built before linked images was admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
		}
	})
}

//nolint:paralleltest // it installs the process-wide manifest of the release before linked images.
func TestTheReleaseBeforeLinkedImagesEditsAnApprovedDocumentThatHoldsOne(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedSettledDocument(t, service, artifactID, "[![x](i.png)](https://u.com)\n\n:::decision{#d1 replaced=\"false\"}\nThe census runs before the view.\n:::\n\nA line.\n")
	var approved int
	if err := service.store.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	approveStoredVersion(t, service.store, artifactID, approved, "alice")

	useManifestBeforeLinkedImages(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	var written VersionResult
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "A line.", With: "Another line."}}, alice, nil); err != nil {
			return err
		}
		var err error
		written, err = service.SnapshotVersion(ctx, artifactID, alice)
		return err
	}); err != nil {
		t.Fatalf("an edit beside a linked image of an approved document = %v, want it taken", err)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); !written.Wrote || !strings.HasSuffix(stored, "\nAnother line.\n") {
		t.Errorf("the edit wrote a version = %t, and the latest reads %q", written.Wrote, stored)
	}
}

func newBeforeLinkedImagesServer(t *testing.T) (*Service, string, *httptest.Server) {
	t.Helper()
	useManifestBeforeLinkedImages(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	seeding := New(testServiceDeps(database))
	seedServiceText(t, seeding, artifactID, "# First\n")
	if err := seeding.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown the seeding document service: %v", err)
	}
	service := newTestServiceOn(t, database)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return service, artifactID, server
}

func useManifestBeforeLinkedImages(t *testing.T) {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(pmdoctest.BeforeLinkedImagesSchemaVersion)
	if err != nil {
		t.Fatalf("build the manifest of the release before linked images: %v", err)
	}
	restore, err := pmdoc.UseManifestForTest(manifest)
	if err != nil {
		t.Fatalf("install the manifest of the release before linked images: %v", err)
	}
	testcleanup.Add(t, restore)
	if version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(); version != pmdoctest.BeforeLinkedImagesSchemaVersion || creatable != pmdoctest.BeforeLinkedImagesSchemaCreatable {
		t.Fatalf("the manifest as of the release before linked images reads %d and creates up to %d, want %d and %d",
			version, creatable, pmdoctest.BeforeLinkedImagesSchemaVersion, pmdoctest.BeforeLinkedImagesSchemaCreatable)
	}
}

// After a rollback no live process creates what a newer page creates, so the next re-check closes
// that page's socket with the admission-revoked code, and its reconnect is read-only. A current
// page's socket stays open and writable. This process reads version and creates up to creatable
// (newAdmissionServer), and the newer page is of the build after this one, beside a live process
// of that build: both read one version above version and create up to version.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestAdmissionRecheckClosesANewerPageOnceNoLiveProcessCreatesWhatItCreates(t *testing.T) {
	service, artifactID, server := newAdmissionServer(t, false)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	fleetProcess(t, service, version+1, version, 0)
	newerPage := page(version+1, version)
	newer := mustDialPage(t, server.URL, artifactID, newerPage)
	if !tokenWritable(t, newer, artifactID, newerPage.Get("schema_version")) {
		t.Fatal("a newer page beside a live process of its build was authenticated read-only")
	}
	current := mustDialPage(t, server.URL, artifactID, page(version, creatable))
	if !tokenWritable(t, current, artifactID, strconv.Itoa(version)) {
		t.Fatal("a current page was authenticated read-only")
	}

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

// Each pass of the re-check is counted with the sockets that pass closed: none on a pass over a
// fleet that admits both pages; the older page's socket on the pass after a process of the next
// build joins; and none on a pass after that, which finds the older page's socket closing and the
// current page's still admitted. The fleet is the one
// TestAdmissionRecheckClosesASocketTheFleetNoLongerAdmits builds.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestAdmissionRecheckCountsEachPassAndTheSocketsItClosed(t *testing.T) {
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

	fleetProcess(t, service, version+1, version, 0)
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
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestAdmissionRecheckOnAnEndedContextClosesNothingAndSaysSo(t *testing.T) {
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
	fleetProcess(t, service, version+1, version, 0)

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

// A revoke ends the socket with a close frame of ygo's own, which gorilla's WriteControl puts on
// the connection between two of ygo's frames: it waits for the frame already going out and never
// cuts into one (docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once"). ygo sends a page the document in
// frames of at most 64 KiB, so here the document is sized past what the server's send buffer and
// the page's receive buffer hold together, and the page reads nothing until the re-check has
// revoked its socket: the server's writer stops inside a frame of the document, and the revoke
// arrives while that frame is going out. The page goes on reading nothing for
// revokedPageReadsAfter, so the revoke has that frame stalled in front of it, and then reads:
// every frame whole, that one included, and the close with the admission-revoked code after them -
// never a protocol error from a frame cut in half, and never the bare 1006 of a connection closed
// without a frame.
//
// A write seen stalled is not stalled for good: the page's kernel goes on taking bytes the page
// never reads, so that write can return before the revoke, and the revoke then comes between two
// of the writer's writes with no frame going out. So the database work is done before the stall
// is waited for, and the write seen stalled is held from returning (serverSocket.holdReturn) from
// that moment until the page reads: it is the write in flight at the revoke, by the order of the
// test's own steps.
//
// How long the close waits for that frame is how long the page takes to drain it once it reads,
// which a loaded runner can stretch past the fork's one second, after which ygo closes the
// connection with no close frame. That second is production's bound on a page too slow to take
// its frames, and the page then reads 1006 (docs/site/src/content/docs/dispatch/server/processes.md,
// "Two builds at once"). This row is about the order of the frames and the close, so it hands the
// close frame the test's give-up instead, as Deps.CloseFrameDeadline does.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest). Both buffers are read back before anything is seeded, and the document is sized from them.
func TestARevokeWaitsForTheMessageTheServerHasInFlight(t *testing.T) {
	sendGrant := sendBufferGrant(t)
	receiveGrant := receiveBufferGrant(t, inFlightPageReceiveBuffer)
	size := inFlightDocumentSize(sendGrant, receiveGrant)
	t.Logf("the kernel grants the server a send buffer of %d bytes and the page a receive buffer of %d, so the page is owed a document of about %d bytes",
		sendGrant, receiveGrant, size)
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	service, artifactID := newTestService(t)
	service.srv.CloseFrameTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
	seedServiceText(t, service, artifactID, sizedMarkdown(size))
	server := newRecordingServer(t, service)

	dialed := time.Now()
	reader, _, serverConn := server.dialUnreadPage(t, artifactID, page(version-1, creatable), inFlightPageReceiveBuffer)

	fleetProcess(t, service, version+1, version, 0)
	fleet, err := readSchemaFleet(context.Background(), service.store.Pool)
	if err != nil {
		t.Fatalf("read the live fleet: %v", err)
	}
	stall := waitForAStalledDocumentWrite(t, serverConn, dialed)

	revokedAt := time.Now()
	revoked := service.schemaAdmissions.revokeUnless(fleet)
	if len(revoked) != 1 || revoked[0].key.room != artifactID {
		t.Fatalf("the re-check revoked %d sockets, want the page's alone", len(revoked))
	}
	testwait.Span(t, revokedPageReadsAfter,
		"a close that does not wait for the frame in flight cuts it at a moment of ygo's own: no state the test reads shows that close coming, synctest.Wait cannot hold the real sockets and ygo goroutines it would run on, and no later step of the test's brings it on, so the frame is held this long for such a close to come")
	serverConn.releaseReturn()

	documentFrames := 0
	_ = reader.SetReadDeadline(rowDeadline(t))
	for {
		_, message, err := reader.ReadMessage()
		if err != nil {
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Fatalf("the revoked page's socket ended with %v after %d whole frames of the document, want a close with %d once the frame in flight at the revoke is out, which ygo waits for until the test's give-up, and the page began taking %v after the revoke",
					err, documentFrames, contracts.DocumentAdmissionRevokedCloseCode, revokedPageReadsAfter)
			}
			break
		}
		if document, _ := documentFrame(message); document {
			documentFrames++
		}
	}
	writes, _ := serverConn.record()
	inFlight := stall.write
	before, err := readServerStream(streamOf(writes[:inFlight]))
	if err != nil {
		t.Fatalf("read the bytes the server wrote to the page before the write in flight at the revoke: %v", err)
	}
	if want := before.documentFrames + 1; documentFrames < want {
		t.Fatalf("the page read %d whole frames of the document before the close, want at least %d: the %d the server had written before the write in flight at the revoke and the one that write carries",
			documentFrames, want, before.documentFrames)
	}
	t.Logf("the server's writer stalled %v after the dial and the revoke came %v after the write seen stalled began; that write, write %d of %d, was held until the page read, with %d frames of the document written whole before it; the page read %d frames of the document whole, then the admission-revoked close",
		stall.took, revokedAt.Sub(stall.since), inFlight+1, len(writes), before.documentFrames, documentFrames)
}

const ygoCloseFrameTimeout = time.Second

const ygoCloseHandshakeTimeout = 5 * time.Second

const revokedPageMarker = "revokedpagetyped"

const spanningRevokeMarker = "spanningrevoke"

const pageFrameBytes = 4096

func spanningParagraph() string {
	return spanningRevokeMarker + strings.Repeat(" spanning", 2*pageFrameBytes/len(" spanning"))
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
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest). The document is cut to the send buffer this host's kernel grants, read back before anything is seeded: the server's writes of it have to return with every byte queued, since a write that blocked would have put nothing in the record below.
func TestARevokedSlowPageEndsOnACodeItReconnectsOnAndSyncsWhole(t *testing.T) {
	grant := sendBufferGrant(t)
	size := slowPageDocumentSize(t, grant)
	markdown := sizedMarkdown(size)
	t.Logf("the kernel grants a send buffer of %d bytes, so the slow page is owed a document of about %d bytes", grant, size)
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
	deps := testServiceDeps(database)
	deps.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, markdown)
	server := newRecordingServer(t, service)

	writer := connectBrowser(t, server.URL, artifactID, "bob")

	dialed := time.Now()
	reader, pageConn, serverConn := server.dialUnreadPage(t, artifactID, slowQuery, slowPageReceiveBuffer)
	onTheWire := waitForTheDocumentOnTheWire(t, serverConn, dialed)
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
	fleetProcess(t, service, version+1, version, 0)
	fleet, err := readSchemaFleet(context.Background(), service.store.Pool)
	if err != nil {
		t.Fatalf("read the live fleet: %v", err)
	}
	revokedAt := time.Now()
	revoked := service.schemaAdmissions.revokeUnless(fleet)
	if len(revoked) != 1 {
		t.Fatalf("the re-check revoked %d sockets, want the slow page's alone", len(revoked))
	}
	if got := revoked[0]; got.key.room != artifactID || got.page != slowPage {
		t.Fatalf("the re-check revoked room %q presenting %+v, want room %q presenting %+v, the slow page's",
			got.key.room, got.page, artifactID, slowPage)
	}

	mark := "afterrevoke" + uuid.NewString()
	editAsBrowser(t, service, artifactID, writer, strings.ReplaceAll(markdown, "document ", mark+" "))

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
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?" + slowQuery.Encode()
	reconnected := docstest.Dial(t, address, http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
	if err := reconnected.WaitForText(peerMarkdown, want, rowWait(t)); err != nil {
		t.Fatal(err)
	}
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
