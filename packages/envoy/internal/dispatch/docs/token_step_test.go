package docs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const typedEarlyText = "typed before the token"

// tokenStepDocument is a document whose first paragraph is "before", seeded through service and
// left with no room resident, and the service that serves it.
func tokenStepDocument(t *testing.T) (*store.Store, *Service, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	return database, service, server.URL, artifactID
}

// A socket joins its room read-only, and what it sends before the answer to its token is not
// applied to the room: the answer, which is the socket's admission (authorizeSchemaVersion), is
// what makes it writable, and a page that never sends a token stays read-only.
func TestASocketsUpdateBeforeItsTokenIsNotAppliedToTheRoom(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	alice := connectPeer(t, serverURL, artifactID, "alice")
	if err := alice.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}

	typeOver(t, alice, "before", typedEarlyText)
	requireRoomAnswers(t, alice, "the room dealt with the update sent before the token")

	if got := residentRoomMarkdown(t, service, artifactID); strings.Contains(got, typedEarlyText) {
		t.Fatalf("the room holds %q: it applied an update its socket sent before its token", got)
	}
	waitForLandedAppends(t, service, artifactID)
	if rows := storedRowsOf(t, database, artifactID, alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates hold what a socket sent before its token", rows)
	}
}

// The control of the row above: the same socket answered its token for a room at the document's
// count is writable from then on, and what it types is stored.
func TestASocketAtTheRowsCountBecomesWritableAtItsTokenAndItsEditIsStored(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	alice := connectWithScope(t, serverURL, artifactID, "alice", "read-write", "before\n")

	typeOver(t, alice, "before", typedEarlyText)

	testwait.Until(t, "the edit of a socket that became writable at its token to be stored", func() (string, bool) {
		stored := storedMarkdown(t, database, artifactID)
		return stored, strings.Contains(stored, typedEarlyText)
	})
	if got := residentRoomMarkdown(t, service, artifactID); !strings.Contains(got, typedEarlyText) {
		t.Fatalf("the room holds %q, want the edit its writable socket made", got)
	}
}

// A page admitted before a delete joins a room that was published after the restore: the room's
// load read the count before the delete and was held there, and the page's admission found no room
// resident, so it passed at the count it carries. Its socket joins the stale room read-only. What it
// sends before its token is not applied to that room, so a page that is admitted after the restore,
// whose reconnect loads a room from the store, is handed none of it.
func TestAnUpdateOfASocketAdmittedBeforeADeleteIsNotAppliedToARoomPublishedAfterTheRestore(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	reached, resume := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && held.CompareAndSwap(false, true) {
			close(reached)
			<-resume
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to read the count of deletes and be held there", reached)

	answered := dialWhileLoading(t, service, serverURL, artifactID, "0")
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := testwait.Receive(t, "the held load to return", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	got := testwait.Receive(t, "the socket's upgrade", answered)
	if got.err != nil {
		t.Fatalf("connect the page that read the document before its delete: %v", got.err)
	}
	alice := got.peer
	testcleanup.Add(t, alice.Close)
	if err := alice.AwaitText(t, peerMarkdown, "before\n"); err != nil {
		t.Fatal(err)
	}

	typeOver(t, alice, "before", typedEarlyText)
	requireRoomAnswers(t, alice, "the room dealt with the update sent before the token")
	if room := residentRoomMarkdown(t, service, artifactID); strings.Contains(room, typedEarlyText) {
		t.Fatalf("the room that was published after the restore holds %q: it applied an update its socket sent before its token", room)
	}

	// The page admitted after the restore is refused the stale room and closes it; its reconnect
	// loads a room from the store, which holds none of what the first page sent.
	bob, response, err := dialCounted(t, serverURL, artifactID, "1")
	if err != nil {
		t.Fatalf("connect a page that read the restored document: response=%#v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = bob.Close() })
	requireClosedBeforeAnySync(t, bob, documentAdmissionRevokedCloseCode)
	requireEnds(t, alice, "the stale room's close")
	testwait.Until(t, "the stale room to close", func() (int, bool) {
		return 0, service.srv.GetDoc(artifactID) == nil
	})
	waitForRefusedAppendClose(t, service)

	again := docstest.Dial(t, countedSocketURL(serverURL, artifactID, "1"),
		http.Header{"X-Dispatch-User": []string{"bob"}}, artifactID, crdt.New())
	requireScopeAndText(t, again, "bob", "read-write", "before\n")
	if rows := storedRowsOf(t, database, artifactID, alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates hold what the page admitted before the delete sent", rows)
	}
}

// countFreePage is the query of a page that sends no count of the document's deletes: a page of
// the release before the count, or a page of this build whose read of the document's text reached
// a server of that release. countedPage is a page of this build that read the document's text at
// count 0, the count of every document of a server that writes no delete mark and serves no
// restore.
func countFreePage() url.Values { return page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()) }

func countedPage() url.Values {
	query := countFreePage()
	query.Set(deleteCountParameter, "0")
	return query
}

// requireTokenWritable sends the page's token on connection and fails the test unless the room
// answers it read-write, which is what the admission decided for every socket this file opens
// with requireTokenWritable: a read-only answer, or a close before the answer, fails it.
func requireTokenWritable(t *testing.T, connection *gws.Conn, artifactID, when string) {
	t.Helper()
	sendToken(t, connection, artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
	requireAnsweredWritable(t, connection, artifactID, when)
}

// requireAnsweredWritable reads the room's answer to the token the page has sent on connection,
// and fails the test unless it is Authenticated read-write.
func requireAnsweredWritable(t *testing.T, connection *gws.Conn, artifactID, when string) {
	t.Helper()
	decoder := readUntil(t, connection, 2) // Hocuspocus authentication.
	subtype, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatalf("read the authentication subtype: %v", err)
	}
	scope, err := decoder.ReadVarString()
	if err != nil || subtype != 2 || scope != "read-write" {
		t.Fatalf("the token of a socket its admission found writable was answered subtype %d scope %q (%v) %s, want Authenticated read-write, the admission's answer", subtype, scope, err, when)
	}
}

// otherClientsRow is a saved row another client left in a page's browser store, as the page holds
// it before its socket's token is answered: one update that inserts a paragraph into the
// document's fragment and deletes it in the same transaction, so it adds that client's items to the
// document and changes nothing a reader sees. Each case below seeds one.
//
// A page of legion-envoy-v36.7.0 decides such a row's fate from the answer to its token alone
// (packages/proof-editor/src/pending-sync.ts at that tag, admit, :550-604):
//   - answered read-only, it prunes every row of another client that changes nothing visible
//     (dropRedundantRows, :391-432; changesNothing, :226-234), so this row is deleted;
//   - answered read-write, it applies the row through the live document, which records it again
//     and sends it to the room (:566-599);
//   - closed before any answer, it neither applies nor prunes, and keeps the row for the next
//     socket it opens.
type otherClientsRow struct {
	update []byte
	client crdt.ClientID
}

func seedOtherClientsRow(t *testing.T) otherClientsRow {
	t.Helper()
	tree, err := pmdoc.Parse("Typed in another tab, then deleted there.\n")
	if err != nil {
		t.Fatalf("parse the other client's paragraph: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	var update []byte
	doc.OnUpdate(func(u []byte, _ any) { update = append([]byte(nil), u...) })
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			return err
		}
		fragment.Delete(txn, 0, fragment.Len())
		return nil
	}); err != nil {
		t.Fatalf("make the other client's row: %v", err)
	}
	if len(update) == 0 {
		t.Fatal("the other client's row is empty, so it adds no item for a store to hold")
	}
	return otherClientsRow{update: update, client: doc.ClientID()}
}

// tokenAnswer is the answer to a socket's token as the page reads it: Authenticated with its scope
// ("read-write" or "readonly"), or a close before any answer, with the close's code.
type tokenAnswer struct {
	scope     string
	closeCode int
}

func (a tokenAnswer) String() string {
	if a.scope == "" {
		return fmt.Sprintf("closed %d before any answer", a.closeCode)
	}
	return "Authenticated " + a.scope
}

// prunesTheRow is whether a page of legion-envoy-v36.7.0 deletes an otherClientsRow on this
// answer: only a read-only answer does.
func (a tokenAnswer) prunesTheRow() bool { return a.scope == "readonly" }

// readTokenAnswer reads the room's frames on connection, until rowDeadline, until the answer to
// the token the page has sent, or the socket's close before it.
func readTokenAnswer(t *testing.T, connection *gws.Conn) tokenAnswer {
	t.Helper()
	_ = connection.SetReadDeadline(rowDeadline(t))
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		var closed *gws.CloseError
		if errors.As(err, &closed) {
			return tokenAnswer{closeCode: closed.Code}
		}
		if err != nil {
			t.Fatalf("read the room's frames for the answer to the token: %v", err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			t.Fatalf("read the Hocuspocus document name: %v", err)
		}
		if kind, err := decoder.ReadVarUint(); err != nil {
			t.Fatalf("read the Hocuspocus message type: %v", err)
		} else if kind != 2 { // Hocuspocus authentication.
			continue
		}
		subtype, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("read the authentication subtype: %v", err)
		}
		scope, err := decoder.ReadVarString()
		if err != nil || subtype != 2 {
			t.Fatalf("the token was answered subtype %d %q (%v), want Authenticated", subtype, scope, err)
		}
		return tokenAnswer{scope: scope}
	}
}

// requireAdmissionsAnswerKeepingTheRow fails the test unless the socket its admission found
// writable was answered read-write: the admission's answer, on which a page of
// legion-envoy-v36.7.0 keeps row and sends it (otherClientsRow). A read-only answer is reported
// as the prune of row it makes; a close before any answer, as what it is.
func requireAdmissionsAnswerKeepingTheRow(t *testing.T, answer tokenAnswer, row otherClientsRow, when string) {
	t.Helper()
	if answer.prunesTheRow() {
		t.Fatalf("the token of a socket its admission found writable was answered %s %s: a page of legion-envoy-v36.7.0 prunes the seeded row of client %d, which changes nothing a reader sees, from its browser store", answer, when, row.client)
	}
	if answer.scope != "read-write" {
		t.Fatalf("the token of a socket its admission found writable was %s %s, want Authenticated read-write, the admission's answer, on which the page sends the seeded row of client %d", answer, when, row.client)
	}
}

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

// lockHeldPast is how long the row below holds the document's lock once the socket's token is
// answered: a token answer that waited for the lock with a bound of a few seconds, and closed the
// socket when it gave up, would have closed it by then.
const lockHeldPast = 6 * time.Second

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

// removingDocument begins the removal of artifactID's row, as a delete of an untouched document
// removes it on both builds of a rollout: under the document's lock, with no delete mark, the rows
// that hold the document's text first, then its own. It returns the removal's transaction, which
// holds the lock and has not committed, for the caller to commit, and announces nothing: the close
// of the room that the removal's announcement makes on every process (documentRemoved) is the
// caller's to run.
func removingDocument(t *testing.T, database *store.Store, artifactID string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("take the document's lock for the removal: %v", err)
	}
	for _, statement := range []string{
		`delete from artifact_versions where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from artifacts where id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, artifactID); err != nil {
			t.Fatalf("remove the document (%s): %v", statement, err)
		}
	}
	return tx
}

// A delete of an untouched document removes its row, and the removal can race a socket's token.
// The token step reads the document's count of deletes again, with no lock (D7). A removal that
// committed before that read closes the socket before any answer to its token: 4410 for a page
// with the document-delete capability, 4412 for an earlier page, a close on which the page neither
// applies nor prunes the saved row of another client it holds (otherClientsRow). A removal that
// holds the document's lock while the step reads, and commits after, is not seen by that read: the
// token is answered from the admission, read-write, and the socket ends with its room when the
// removal's announcement closes it (documentRemoved). The control, in the same run: a page that
// opens the document after the removal is refused at its admission, 404.
func TestATokenIsAnsweredFromItsAdmissionAfterTheDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	for _, side := range []struct {
		name  string
		query url.Values
		code  int
	}{
		{"count-free-earlier-page", earlierPage(""), contracts.DocumentAdmissionRevokedCloseCode},
		{"counted-earlier-page", earlierPage("0"), contracts.DocumentAdmissionRevokedCloseCode},
		{"page-with-the-capability", capablePage("0"), contracts.DocumentDeletedCloseCode},
	} {
		for _, race := range []struct {
			name string
			// committed is whether the removal commits before the token is sent, rather than
			// holding the document's lock while the token step reads and committing after.
			committed bool
		}{
			{"removal-committed-before-the-token", true},
			{"removal-holding-the-lock-as-the-token-step-reads", false},
		} {
			t.Run(side.name+"/"+race.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database, service, serverURL, artifactID := tokenStepDocumentWithHooks(t)
				socket := mustDialPage(t, serverURL, artifactID, side.query)
				seeded := seedOtherClientsRow(t)
				token := strconv.Itoa(pmdoc.SchemaVersion())

				removal := removingDocument(t, database, artifactID)
				if race.committed {
					if err := removal.Commit(ctx); err != nil {
						t.Fatalf("commit the removal: %v", err)
					}
					sendToken(t, socket, artifactID, token)
					if answer := readTokenAnswer(t, socket); answer.scope != "" || answer.closeCode != side.code {
						t.Fatalf("the token of a socket whose document was removed before its token step read it was %s, want closed %d before any answer, on which the page keeps the seeded row of client %d", answer, side.code, seeded.client)
					}
				} else {
					if err := service.ArmSocketPause(artifactID, SocketPauseAfterTokenRead); err != nil {
						t.Fatalf("arm the after-token-read pause: %v", err)
					}
					sendToken(t, socket, artifactID, token)
					if err := service.AwaitSocketParked(testwait.Context(t), artifactID, SocketPauseAfterTokenRead); err != nil {
						t.Fatalf("wait for the token step to read the count while the removal holds the document's lock: %v", err)
					}
					if err := removal.Commit(ctx); err != nil {
						t.Fatalf("commit the removal: %v", err)
					}
					if _, err := service.ReleaseSocketPause(artifactID, SocketPauseAfterTokenRead); err != nil {
						t.Fatalf("release the after-token-read pause: %v", err)
					}
					requireAdmissionsAnswerKeepingTheRow(t, readTokenAnswer(t, socket), seeded, "beside the document's removal")
				}

				refused, response, err := dialPage(t, serverURL, artifactID, side.query)
				if err == nil {
					_ = refused.Close()
				}
				if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
					t.Fatalf("the control: a page that opens the removed document = response %#v, err %v; want its admission refused 404", response, err)
				}
				if !race.committed {
					service.documentRemoved(ctx, artifactID)
					_ = awaitServerClose(t, socket, "the removal's close of the room ending the socket")
				}
			})
		}
	}
}

// tokenStepDocument's document, served by a service with its test hooks on, so a row can park a
// socket's token step (ArmSocketPause).
func tokenStepDocumentWithHooks(t *testing.T) (*store.Store, *Service, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks = time.Hour, true
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := newTestServer(t, service)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	return database, service, server.URL, artifactID
}

// A token step that closes its socket for a delete cancels the socket's context and answers the
// token read-only; ygo writes that answer at once and the close frame later, from the socket's
// context watcher. The socket's end (socket_end.go) lets nothing but the close frame out once the
// context has ended, so no answer reaches the page before the close: an answer a page of
// legion-envoy-v36.7.0 prunes another tab's saved row on, and after which its socket is a peer the
// room sends edits to. Each run commits a delete and its restore between a fresh document's
// admission and its token, for a page with the capability (4410) and an earlier page (4412).
func TestNoEarlierPageReceivesAnUnstoredEditAtTheTokenStep(t *testing.T) {
	t.Parallel()
	const runs = 200
	for _, row := range []struct {
		name  string
		query url.Values
		code  int
	}{
		{"a page with the capability is closed with 4410", capablePage("0"), contracts.DocumentDeletedCloseCode},
		{"an earlier page is closed with 4412", earlierPage(""), contracts.DocumentAdmissionRevokedCloseCode},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			token := strconv.Itoa(pmdoc.SchemaVersion())
			for run := range runs {
				artifactID := createIssueDocument(t, database, 1, "# Token step\n")
				socket := mustDialPage(t, server.URL, artifactID, row.query)
				markDocumentDeleted(t, database, "DOC-1", artifactID)
				if err := restoreDocument(ctx, database, "DOC-1", artifactID); err != nil {
					t.Fatal(err)
				}
				sendToken(t, socket, artifactID, token)
				log := readSocketLog(t, socket)
				for _, frame := range log.frames {
					if frame.kind == "Authenticated" {
						t.Fatalf("run %d: no token answer before the close: the socket read %v before its close %d", run, log.kinds(), log.closeCode)
					}
				}
				if log.closeCode != row.code {
					t.Fatalf("run %d: the socket ended with close %d after reading %v, want %d", run, log.closeCode, log.kinds(), row.code)
				}
				_ = socket.Close()
				closeDocumentRoom(t, service, artifactID)
			}
		})
	}
}

// A socket whose room has left this process's room table by the time its token comes - a close
// takes the room out of ygo's table before it closes the sockets that joined it late - is answered
// from its admission all the same, as the release before the count of deletes answers it: the
// answer looks for no room instance, so the page keeps the saved row of another client it holds
// (otherClientsRow) rather than prune it, and the room's close ends the socket. ygo gives no seam
// between the two steps of its close, so the hook is asked directly, as ygo asks it, for a socket
// registered with the service whose room no table holds. A direct call carries no page count: the
// count reaches a socket only through its admission over HTTP, so this case runs for one page. The
// control, in the same run: a socket admitted read-only is answered read-only, the answer on which
// a page prunes that row.
func TestATokenIsAnsweredFromItsAdmissionWhenItsRoomHasLeftTheRoomTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, _ := newTestServiceInstance(t, database)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("a room of the document is resident, so this row tests nothing")
	}
	token := strconv.Itoa(pmdoc.SchemaVersion())
	for _, row := range []struct {
		name     string
		writable bool
	}{
		{"count-free-admitted-writable", true},
		{"control-count-free-admitted-read-only", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			seeded := seedOtherClientsRow(t)
			ctx, _ := admitSchemaSocket(t, service, artifactID, token, schemaPageOf(countFreePage()), row.writable)
			connection := ctx.Value(connectionContextKey{}).(*connectionState)
			connection.room, connection.added = artifactID, true
			config, err := service.authorizeSchemaVersion(ctx, artifactID, token)
			if err != nil {
				t.Fatalf("the token of a socket whose room has left the room table was refused: %v", err)
			}
			answer := tokenAnswer{scope: "read-write"}
			if config.ReadOnly {
				answer.scope = "readonly"
			}
			if !row.writable {
				if !answer.prunesTheRow() {
					t.Fatalf("the control: a socket admitted read-only was %s, want Authenticated readonly as its admission decided, the answer on which a page prunes the seeded row", answer)
				}
				return
			}
			requireAdmissionsAnswerKeepingTheRow(t, answer, seeded, "whose room has left the room table")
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
			writerAnswers := watchAnswers(writer)
			if !row.loads {
				socket = mustDialPage(t, server.URL, artifactID, row.query())
			}

			// The issue closed longer ago than closeMargin before the writer's edit, and no room
			// sync runs here, so nothing tells the room: the gate refuses the edit, the room's
			// persistence drops it and marks the instance, and the close that starts waits. The
			// store hold keeps the edit's SyncStatus back for good and the close drops it (R6), so
			// the writer's Ping is answered with no SyncStatus 1 before it.
			writeIssueClosedAgo(t, database, "DOC-1", closeMargin+30*time.Second)
			sendUpdate(t, writer, artifactID, typedParagraph(t, "Typed after the issue closed."))
			writerAnswers.pingAnsweredFirst(t, writer, artifactID, "the writer's Ping is answered after its refused edit",
				"no SyncStatus 1: the room answered the writer's edit after the close 1")
			testwait.Receive(t, "the close the refusal started to wait", refusing)
			if instance := service.instanceOf(service.srv.GetDoc(artifactID)); instance == nil || !instance.cursor.droppedRefusal() {
				t.Fatal("the resident room instance has dropped no refused update, so this row tests nothing")
			}

			seeded := seedOtherClientsRow(t)
			sendToken(t, socket, artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
			requireAdmissionsAnswerKeepingTheRow(t, readTokenAnswer(t, socket), seeded, "in a room that dropped a refused update")
			// The gate refuses the seeded row too. The socket reads no 0 for it before the close:
			// the room still holds the relay of the writer's refused keystroke for this socket,
			// which never goes, and ygo keeps every message but awareness, Pongs and Auth answers
			// behind it (the store hold, send_hold.go). So the row is waited for in the room's own
			// document, and whether the store took any of it is read once the close has flushed
			// the room's persistence, below.
			sendUpdate(t, socket, artifactID, seeded.update)
			testwait.Until(t, "the room to take the seeded row (its document's clock of the row's client)", func() (uint64, bool) {
				live := service.srv.GetDoc(artifactID)
				if live == nil {
					t.Fatal("the marked instance left the room before its close was let go")
				}
				clock := live.StateVector()[crdt.ClientID(seeded.client)]
				return clock, clock > 0
			})

			stale, response, err := dialPage(t, server.URL, artifactID, row.query())
			if err != nil {
				t.Fatalf("the control: open the document while the marked instance is resident: response=%#v err=%v, want an upgrade the server closes", response, err)
			}
			testcleanup.Add(t, func() { _ = stale.Close() })
			requireClosedBeforeAnySync(t, stale, documentAdmissionRevokedCloseCode)

			release()
			writerAnswers.requireClosedWithNoReceipt(t, "the writer's socket", documentAdmissionRevokedCloseCode)
			// Every frame the socket reads until the close is read, and none may be a SyncStatus 1.
			// The socket reads no answer for the seeded row at all here: its SyncStatus waits in ygo
			// behind the held relay of the writer's refused keystroke, which never goes, and the
			// close drops both. So the store check below, not this read, is what shows the gate
			// refused the row; this read catches a 1 only for an update the socket sent earlier.
			if positive := readSyncStatusesUntilClose(t, socket); positive > 0 {
				t.Fatalf("the room answered %d of the socket's updates with SyncStatus 1 before the refusal's close, the seeded row the gate refused among them", positive)
			}
			waitForRefusedAppendClose(t, service)
			if rowStored(t, database, artifactID, seeded) {
				t.Fatalf("a stored update holds an item of the seeded row's client %d, sent to an instance that dropped a refused update", seeded.client)
			}
		})
	}
}

// readSyncStatusesUntilClose reads the room's messages on connection until the server ends it,
// requires that end to be a close with 4412 (the close of the failed instance's room,
// closeSocketsForStore), and answers how many of the messages were a SyncStatus (Hocuspocus
// message type 8) of 1.
func readSyncStatusesUntilClose(t *testing.T, connection *gws.Conn) (positive int) {
	t.Helper()
	_ = connection.SetReadDeadline(socketDeadline(t))
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			if timeout := net.Error(nil); errors.As(err, &timeout) && timeout.Timeout() {
				t.Fatalf("the server never ended the socket: %v", err)
			}
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != documentAdmissionRevokedCloseCode {
				t.Fatalf("the socket ended with %v, want a close with %d: the close of the failed instance's room sends it", err, documentAdmissionRevokedCloseCode)
			}
			return positive
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			t.Fatalf("read the Hocuspocus document name: %v", err)
		}
		kind, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("read the Hocuspocus message type: %v", err)
		}
		if kind != 8 {
			continue
		}
		if flag, err := decoder.ReadVarUint(); err == nil && flag == 1 {
			positive++
		}
	}
}
