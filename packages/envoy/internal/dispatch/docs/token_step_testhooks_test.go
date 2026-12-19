//go:build testhooks

package docs

import (
	"context"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rowStored is whether a stored update of artifactID holds an item of row's client.
func rowStored(t *testing.T, database *store.Store, artifactID string, row otherClientsRow) bool {
	t.Helper()
	for _, stored := range storedHistory(t, database, artifactID) {
		encoded, err := crdt.EncodeStateVectorFromUpdate(stored.update)
		if err != nil {
			t.Fatalf("read the state vector of stored version %d: %v", stored.version, err)
		}
		vector, err := crdt.DecodeStateVectorV1(encoded)
		if err != nil {
			t.Fatalf("decode the state vector of stored version %d: %v", stored.version, err)
		}
		if vector.Clock(row.client) > 0 {
			return true
		}
	}
	return false
}

// A socket's token is answered from its admission alone, as the release before the count of
// deletes answers it, for a page that carries a count and for one that carries none: the answer
// takes no lock and reads no row. A writer that holds the document's advisory lock - a settlement
// rendering the document, the transaction of a write - delays no page's authentication: a page the
// admission found writable is answered read-write while the lock is held, so it keeps the saved
// row of another client it holds (otherClientsRow) and sends it, its socket stays open while the
// writer holds the lock past five seconds, and the row is stored once the writer gives the lock
// back. The control, in the same run: a page the live fleet does not admit, which the release
// before admits read-only too, is answered read-only while the lock is held, the answer on which a
// page prunes that row.
func TestATokenIsAnsweredFromItsAdmissionWhileAWriterHoldsTheDocumentsLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		query func() url.Values
	}{
		{"count-free", countFreePage},
		{"counted", countedPage},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service, server := newHeldAppendsService(t, database)
			seedServiceText(t, service, artifactID, "before")
			waitForLandedAppends(t, service, artifactID)
			// A writer's socket keeps the room resident, so no socket below loads it.
			resident := mustDialPage(t, server.URL, artifactID, countFreePage())
			requireTokenWritable(t, resident, artifactID, "before the lock is taken")

			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the writer's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
				t.Fatalf("take the document's lock: %v", err)
			}

			seeded := seedOtherClientsRow(t)
			control := mustDialPage(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()+1))
			sendToken(t, control, artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
			if answer := readTokenAnswer(t, control); !answer.prunesTheRow() {
				t.Fatalf("the control: a page that creates more than the fleet creates was %s, want Authenticated readonly as its admission decided, the answer on which a page prunes the seeded row", answer)
			}

			socket := mustDialPage(t, server.URL, artifactID, row.query())
			sendToken(t, socket, artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
			requireAdmissionsAnswerKeepingTheRow(t, readTokenAnswer(t, socket), seeded, "while a writer holds the document's lock")
			if rowStored(t, database, artifactID, seeded) {
				t.Fatalf("the seeded row's client %d is stored before the page sent its row, so the check below tests nothing", seeded.client)
			}
			sendUpdate(t, socket, artifactID, seeded.update)
			// Not a bound the product races: the lock's hold, which the socket must outlast.
			time.Sleep(lockHeldPast)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("give the document's lock back: %v", err)
			}
			if flag, err := readUntil(t, socket, 8).ReadVarUint(); err != nil || flag != 1 { // Hocuspocus SyncStatus.
				t.Fatalf("the room answered the seeded row with SyncStatus %d (%v), want 1: stored once the lock was given back", flag, err)
			}
			if !rowStored(t, database, artifactID, seeded) {
				t.Fatalf("no stored update holds an item of the seeded row's client %d, which the room answered stored", seeded.client)
			}
		})
	}
}

// A room instance that has dropped an update the append gate refused - a browser's keystroke on an
// issue that closed before the room heard of it - holds that keystroke, which the store never
// will, until the close the refusal started ends it. A socket admitted writable before the
// refusal, whose token comes after it, is answered from its admission, as the release before the
// mark answers it: read-write, not read-only and closed, so the page keeps the saved row of another
// client it holds (otherClientsRow) rather than prune it and sends it. The gate refuses it, as it
// stores nothing of a marked instance, and the room's close ends the socket; the issue is closed,
// so what the page does with the row after that is outside the token step. The rows, each for a
// page that carries no count and one that carries a count: the page joins the room while it is
// resident, or its own join loaded the room before the writer's. The control, in the same run: a
// page that opens the document while the marked instance is resident is refused at its admission,
// before any of the room reaches it, with the code on which its provider reconnects.
func TestATokenIsAnsweredFromItsAdmissionInARoomThatDroppedARefusedUpdate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		query func() url.Values
		// loads is whether the socket's own join loads the room, before the writer joins it.
		loads bool
	}{
		{"count-free-joining-a-resident-room", countFreePage, false},
		{"counted-joining-a-resident-room", countedPage, false},
		{"count-free-loading-the-room", countFreePage, true},
		{"counted-loading-the-room", countedPage, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before")
			service, server := newHeldAppendsService(t, database)
			refusing, let := make(chan struct{}), make(chan struct{})
			var refused, released sync.Once
			release := func() { released.Do(func() { close(let) }) }
			testcleanup.Add(t, release)
			service.beforeRefusedAppendClose = func(room string) {
				if room == artifactID {
					refused.Do(func() { close(refusing) })
					<-let
				}
			}
			seedServiceText(t, service, artifactID, "before")
			waitForLandedAppends(t, service, artifactID)
			closeDocumentRoom(t, service, artifactID)

			var socket *gws.Conn
			if row.loads {
				socket = mustDialPage(t, server.URL, artifactID, row.query())
			}
			writer := mustDialPage(t, server.URL, artifactID, countFreePage())
			requireTokenWritable(t, writer, artifactID, "before the issue closed")
			if !probeWritable(t, writer, artifactID) {
				t.Fatal("the room answered the writer's probe 0: its socket is read-only, so a 0 for its edit would not be the gate's refusal")
			}
			waitForLandedAppends(t, service, artifactID)
			if !row.loads {
				socket = mustDialPage(t, server.URL, artifactID, row.query())
			}

			// The issue closed longer ago than closeMargin before the writer's edit, and no room
			// sync runs here, so nothing tells the room: the gate refuses the edit, the room's
			// persistence drops it and marks the instance, and the close that starts waits.
			writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
			sendUpdate(t, writer, artifactID, typedParagraph(t, "Typed after the issue closed."))
			if flag, err := readUntil(t, writer, 8).ReadVarUint(); err != nil || flag != 0 { // Hocuspocus SyncStatus.
				t.Fatalf("the room answered the writer's edit after the close with SyncStatus %d (%v), want 0: refused", flag, err)
			}
			testwait.Receive(t, "the close the refusal started to wait", refusing)
			if instance := service.instanceOf(service.srv.GetDoc(artifactID)); instance == nil || !instance.cursor.droppedRefusal() {
				t.Fatal("the resident room instance has dropped no refused update, so this row tests nothing")
			}

			seeded := seedOtherClientsRow(t)
			sendToken(t, socket, artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
			requireAdmissionsAnswerKeepingTheRow(t, readTokenAnswer(t, socket), seeded, "in a room that dropped a refused update")
			sendUpdate(t, socket, artifactID, seeded.update)
			if flag, err := readUntil(t, socket, 8).ReadVarUint(); err != nil || flag != 0 { // Hocuspocus SyncStatus.
				t.Fatalf("the room answered the seeded row in the marked instance with SyncStatus %d (%v), want 0: the gate stores nothing of it", flag, err)
			}
			if rowStored(t, database, artifactID, seeded) {
				t.Fatalf("a stored update holds an item of the seeded row's client %d, sent to an instance that dropped a refused update", seeded.client)
			}

			stale, response, err := dialPage(t, server.URL, artifactID, row.query())
			if err != nil {
				t.Fatalf("the control: open the document while the marked instance is resident: response=%#v err=%v, want an upgrade the server closes", response, err)
			}
			testcleanup.Add(t, func() { _ = stale.Close() })
			requireClosedBeforeAnySync(t, stale, documentAdmissionRevokedCloseCode)

			release()
			_ = awaitServerClose(t, socket, "the refusal's close of the room ending the socket")
		})
	}
}
