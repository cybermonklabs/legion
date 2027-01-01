//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
// The process that the cases run against is one of the release after this one: it stages one
// element that it reads and cannot create (newAdmissionServer), so it reads current, one version
// above the shipped version, and it creates what this build stages for that version, up to creates.
// A page one version older that creates as much is written in those numbers too, and a live process
// of the build after that one reads one version above current and creates up to current.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestSchemaAdmissionFollowsTheLiveFleet(t *testing.T) {
	v, r := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block: %v", err)
	}
	creates := pmdoc.SchemaCreatable()
	restore()
	if creates < 1 || creates > v {
		t.Fatalf("the process that the cases run against reads schema version %d and creates up to %d; they need it to create at least 1, what a page from before the manifest creates, and at most %d, so a page one version older represents everything it creates",
			v+1, creates, v)
	}
	link := pmdoc.Element{Kind: pmdoc.NodeAttributeElement, Block: "image", Name: "link"}
	if versions, declared := link.Versions(); !declared || versions.Since <= pmdoctest.BeforeLinkedImagesSchemaVersion || versions.CreatableSince > v {
		t.Fatalf("this build of schema version %d has %s at %+v (declared %t), want it created, and unknown to the %d the release before linked images reads, or the rows about that release prove nothing",
			v, link, versions, declared, pmdoctest.BeforeLinkedImagesSchemaVersion)
	}
	type process struct {
		version, creatable int
		age                time.Duration
	}
	current := v + 1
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
		{name: "the shipped page, which knows the image's link, on a fleet that creates it", query: shipped, writable: true},
		{name: "a page built before linked images on a fleet that creates the image's link, in a document that holds none", query: page(pmdoctest.BeforeLinkedImagesSchemaVersion, pmdoctest.BeforeLinkedImagesSchemaCreatable), writable: true},
		{name: "a page from before the manifest presenting the shipped version", query: page(v, -1)},
		{name: "the shipped page, whose number leaves out the image's link that it creates, beside a live process of the release before linked images", fleet: []process{beforeLinkedImages}, query: shipped, writable: true},
		{name: "the shipped page once the release before linked images has lapsed", fleet: []process{lapsedBeforeLinkedImages}, query: shipped, writable: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			service, artifactID, server := newAdmissionServer(t, c.future)
			for _, p := range c.fleet {
				fleetProcess(t, service, p.version, p.creatable, p.age)
			}
			token := c.query.Get("schema_version")
			socket, authenticated := admission(t, service, server.URL, artifactID, c.query, token)
			if socket || authenticated != c.writable {
				t.Errorf("a page presenting %v and token %q is admitted writable=%t by its socket, want false, and writable=%t by its token, want %t",
					c.query, token, socket, authenticated, c.writable)
			}
		})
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
	if socket, authenticated := admission(t, service, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()), strconv.Itoa(pmdoc.SchemaVersion())); socket || authenticated {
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
// is read-only; a current page's socket stays open and writable. This process reads version and
// creates up to creatable (newAdmissionServer), so the older page is one version below it, and the
// process that joins is of the build after this one: it reads one version above version and creates
// up to version.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestAdmissionRecheckClosesASocketTheFleetNoLongerAdmits(t *testing.T) {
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
	if socket, authenticated := admission(t, service, server.URL, artifactID, olderPage, olderPage.Get("schema_version")); socket || authenticated {
		t.Errorf("the older page's reconnect was admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the re-check")
	}
}

// An open page of the release before the image's link goes on writing once a process of this build
// joins, and so does one that connects then: this build creates nothing that the page does not know
// but the link around a picture, which no creatable version counts. A page in a document that holds
// a linked picture when it connects is read-only on this build
// (TestAnEditorBuiltBeforeLinkedImagesWritesOnlyWhereItCanRemoveNoLink).
//
//nolint:paralleltest // it installs the process-wide manifest of the release before linked images (newBeforeLinkedImagesServer).
func TestAdmissionRecheckKeepsAPageBuiltBeforeLinkedImagesOnceThisBuildJoins(t *testing.T) {
	shippedVersion, shippedCreatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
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
	requireRecheckCounts(t, service, "after the pass that followed this build's join", 1, 0)
	if !probeWritable(t, base, artifactID) {
		t.Error("the page built before linked images no longer applies its updates after the re-check")
	}
	if socket, authenticated := admission(t, service, server.URL, artifactID, basePage, basePage.Get("schema_version")); socket || !authenticated {
		t.Errorf("a page built before linked images that connects beside this build is admitted writable=%t by its socket, want false, and writable=%t by its token, want true", socket, authenticated)
	}

	fleetProcess(t, service, shippedVersion, shippedVersion, 0)
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("re-check the sockets' admission: %v", err)
	}
	requireRecheckCounts(t, service, "control: after a build joined that creates what the page does not know", 2, 1)
	requireRevokedClose(t, base, "control: the socket of the page built before linked images")
}

// A page built before linked images goes on writing where the first linked picture arrives after it
// connected, and through the next pass of the re-check, and the picture keeps its link beside what
// the page types. The page's next connection is read-only.
func TestAPageBuiltBeforeLinkedImagesWritesOnWhereALinkedPictureArrivesUntilItConnectsAgain(t *testing.T) {
	t.Parallel()
	const linked = `[![x](i.png "t")](https://u.com "lt")`
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# First\n")
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	olderPage := page(pmdoctest.BeforeLinkedImagesSchemaVersion, pmdoc.SchemaCreatable())
	older := mustDialPage(t, server.URL, artifactID, olderPage)
	if !tokenWritable(t, older, artifactID, olderPage.Get("schema_version")) {
		t.Fatal("a page built before linked images was authenticated read-only in a document that holds none")
	}

	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: linked}}, model.Actor{Kind: "user", ID: "alice"}, nil)
		return err
	}); err != nil {
		t.Fatalf("insert a linked picture: %v", err)
	}
	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("re-check the sockets' admission: %v", err)
	}
	requireRecheckCounts(t, service, "after the pass that followed the picture", 1, 0)
	if !probeWritable(t, older, artifactID) {
		t.Error("the open page no longer applies its updates once the document holds a linked picture")
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, linked) {
		t.Errorf("after the open page's update the document reads %q (%v), want the picture with its link", text, err)
	}
	if socket, authenticated := admission(t, service, server.URL, artifactID, olderPage, olderPage.Get("schema_version")); socket || authenticated {
		t.Errorf("the page's next connection is admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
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

// useManifestBeforeLinkedImages installs the manifest of the release before linked images: what this
// build reads as of that version, with the five task fields that that release created and this one
// stages.
func useManifestBeforeLinkedImages(t *testing.T) {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(pmdoctest.BeforeLinkedImagesSchemaVersion)
	if err != nil {
		t.Fatalf("build the manifest of the release before linked images: %v", err)
	}
	var release pmdoc.BlockSchema
	if err := json.Unmarshal(manifest, &release); err != nil {
		t.Fatalf("decode the manifest of the release before linked images: %v", err)
	}
	for _, typ := range release.Types {
		for i := range typ.Attributes {
			if typ.Name == "plan_task" && slices.Contains([]string{"attests", "fixes_defect", "role", "agent", "model"}, typ.Attributes[i].Name) {
				typ.Attributes[i].CreatableSince = pmdoctest.BeforeLinkedImagesSchemaCreatable
			}
		}
	}
	if manifest, err = json.Marshal(release); err != nil {
		t.Fatalf("encode the manifest of the release before linked images: %v", err)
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
	if socket, authenticated := admission(t, service, server.URL, artifactID, newerPage, newerPage.Get("schema_version")); socket || authenticated {
		t.Errorf("the newer page's reconnect was admitted writable=%t by its socket and %t by its token, want read-only", socket, authenticated)
	}
	if !probeWritable(t, current, artifactID) {
		t.Error("the current page's socket no longer applies its updates after the re-check")
	}
}

// A page that connects while a process that cannot read what it creates is live is held read-only,
// and nothing on its connection says when that process has gone. So the pass that finds the page
// admitted closes the socket, and the page connects again and writes. It closes no socket that is
// read-only for another reason: its reconnect would be answered the same, and every pass after it
// would close it again.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest in newAdmissionServer).
func TestAdmissionRecheckClosesASocketThatOnlyTheFleetHeldReadOnly(t *testing.T) {
	person := PersonCaller("alice")
	for _, row := range []struct {
		name        string
		caller      SocketCaller
		closedIssue bool
		above       int
		closed      int64
	}{
		{name: "a page that the fleet admits by now", caller: person, closed: 1},
		{name: "a page that the fleet still does not admit", caller: person, above: 1},
		{name: "a person who may only read", caller: SocketCaller{Actor: person.Actor, ReadOnly: true}},
		{name: "an agent", caller: SocketCaller{Actor: model.Actor{Kind: "session", ID: "reader", Proven: true}}},
		{name: "a person on a closed issue", caller: person, closedIssue: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID, _ := newAdmissionServer(t, false)
			server := handedCallerServer(t, service, row.caller)
			if row.closedIssue {
				if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
					t.Fatalf("close the document's issue: %v", err)
				}
			}
			belowThePage := pmdoc.SchemaCreatable() - 1
			fleetProcess(t, service, belowThePage, belowThePage, 0)
			query := page(pmdoc.SchemaVersion()+row.above, pmdoc.SchemaCreatable()+row.above)
			token := query.Get("schema_version")
			connection := mustDialPage(t, server.URL, artifactID, query)
			if tokenWritable(t, connection, artifactID, token) {
				t.Fatal("the page is writable beside a live process that cannot read what it creates")
			}
			recheck := func(when string, passes, closed int64) {
				t.Helper()
				if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
					t.Fatalf("%s: re-check the sockets' admission: %v", when, err)
				}
				requireRecheckCounts(t, service, when, passes, closed)
			}
			recheck("while the older process is live", 1, 0)

			if _, err := service.store.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
				t.Fatalf("stop the older build's process: %v", err)
			}
			recheck("once the older process has gone", 2, row.closed)
			if row.closed > 0 {
				requireRevokedClose(t, connection, "the socket that only the fleet held read-only")
				connection = mustDialPage(t, server.URL, artifactID, query)
			}
			if writable := tokenWritable(t, connection, artifactID, token); writable != (row.closed > 0) {
				t.Errorf("after the older process has gone the page is writable=%t, want %t", writable, row.closed > 0)
			}
			recheck("on the pass after that", 3, row.closed)
		})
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
	closeFrameTimeout := socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
	service.srv.CloseFrameTimeout = closeFrameTimeout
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
	waitForTheRevokedCloseToQueue(t, serverConn, stall.write)
	serverConn.releaseReturn()

	documentFrames := 0
	_ = reader.SetReadDeadline(rowDeadline(t))
	for {
		_, message, err := reader.ReadMessage()
		if err != nil {
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Fatalf("the revoked page's socket ended with %v after %d whole frames of the document, want a close with %d once the frame in flight at the revoke is out, which ygo waits for until the test's give-up",
					err, documentFrames, contracts.DocumentAdmissionRevokedCloseCode)
			}
			break
		}
		if document, _ := documentFrame(message); document {
			documentFrames++
		}
	}
	writes, _ := serverConn.record()
	requireTheRevokedCloseWaitedUntil(t, writes, revokedAt.Add(closeFrameTimeout))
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
