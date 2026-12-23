package docs

import (
	"log/slog"
	"strconv"
	"testing"

	gws "github.com/gorilla/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// previousRelease is the schema version and the creatable version a page of the release before
// this one presents: the version below this build's, which this build admits read-only, and the
// creatable version of the manifest at that version (pmdoc.ManifestAsOfForTest). It installs that
// manifest while it reads the number, so a test that calls it runs alone and calls it before it
// starts a service.
func previousRelease(t *testing.T) (version, creatable int) {
	t.Helper()
	version = pmdoc.BuiltSchemaVersion() - 1
	manifest, err := pmdoc.ManifestAsOfForTest(version)
	if err != nil {
		t.Fatalf("build the manifest at version %d: %v", version, err)
	}
	restore, err := pmdoc.UseManifestForTest(manifest)
	if err != nil {
		t.Fatalf("install the manifest at version %d: %v", version, err)
	}
	defer restore()
	return version, pmdoc.SchemaCreatable()
}

// An older client stays admitted while a writer of this build puts a list into a requirement of a
// document that held no widened content. The older client presents the previous release's schema
// version and creatable version, which the fleet admits read-only; it stays open and read-only
// through the commit that lands the list, and receives the list. Its reconnect, once the document
// holds the list, is admitted read-only again and syncs the list.
//
//nolint:paralleltest // the writer's list is one this process creates (stageCreation), and the previous release's numbers are read under its manifest (previousRelease), both the whole process's.
func TestAnOlderClientStaysAdmittedReadOnlyWhileAListLands(t *testing.T) {
	stageCreation(t)
	olderVersion, olderCreatable := previousRelease(t)
	_, room, serverURL, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
	older := dialPagePresenting(t, serverURL, room, olderVersion, olderCreatable, true)
	requireAdmitted(t, older, false)
	writer := dialPageAt(t, serverURL, room, pmdoc.SchemaVersion(), true)
	requireAdmitted(t, writer, true)

	writer.sendSync(ygsync.EncodeUpdate(listInto("requirement", "Listed by a writer of this build.")(t, writer.doc)))
	writer.readUntil("the room's answer to the writer's list", func() bool { return len(writer.statuses) == 3 })
	if writer.statuses[2] != 1 {
		t.Fatalf("the writer's list was answered %v", writer.statuses)
	}
	for findElement(older.doc.GetXmlFragment(fragmentName), "bullet_list") == nil && older.ended == nil {
		older.readOne("the writer's list on the older client")
	}
	if older.ended != nil {
		t.Errorf("the older client was closed (%v) before it received the list, want it kept open, read-only", older.ended)
	} else {
		requireAdmitted(t, older, false)
	}
	_ = older.connection.Close()

	again := dialStatusFramePage(t, serverURL, room, page(olderVersion, olderCreatable))
	// A write that fails because the room has closed the socket is that close, which the read
	// below records.
	_ = again.connection.WriteMessage(gws.BinaryMessage, hocuspocusTokenMessage(room, strconv.Itoa(olderVersion)))
	for again.tokenAnswers == 0 && again.ended == nil {
		again.readOne("the room's answer to the reconnect's token")
	}
	if again.ended != nil {
		t.Fatalf("the older client's reconnect was closed (%v), want it admitted read-only", again.ended)
	}
	again.handshake()
	requireAdmitted(t, again, false)
	if findElement(again.doc.GetXmlFragment(fragmentName), "bullet_list") == nil {
		t.Fatal("the older client's reconnect synced a document without the list")
	}
}
