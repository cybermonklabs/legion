package docs

import (
	"bytes"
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
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const typedEarlyText = "typed before the token"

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

func TestTheFirstSyncReplyAfterAuthenticationUsesThePagesSchemaAdmission(t *testing.T) {
	t.Parallel()
	database, service, serverURL, artifactID := tokenStepDocument(t)
	const text = "Paragraph carried in the sync reply."
	local := crdt.New()
	testcleanup.Add(t, local.Destroy)
	if err := crdt.ApplyUpdateV1(local, typedParagraph(t, text), nil); err != nil {
		t.Fatalf("put the unsent paragraph in the page: %v", err)
	}
	before := storedHead(t, database, artifactID)
	var replay []byte
	for _, row := range []struct {
		name    string
		version int
		scope   string
		status  uint64
	}{
		{name: "stale", version: 0, scope: "readonly", status: 0},
		{name: "compatible", version: pmdoc.SchemaVersion(), scope: "read-write", status: 1},
	} {
		if !t.Run(row.name, func(t *testing.T) {
			socket := mustDialPage(t, serverURL, artifactID, page(row.version, -1))
			first := readUntil(t, socket, hocuspocusSync).RemainingBytes()
			step2, err := ygsync.EncodeSyncStep2(local, first)
			if err != nil || !bytes.Contains(step2, []byte(text)) {
				t.Fatalf("reply to the room's SyncStep1 did not carry the unsent paragraph: %v", err)
			}
			if replay == nil {
				replay = step2
			} else if !bytes.Equal(step2, replay) {
				t.Fatal("the compatible page did not compute the same SyncStep2 as the stale page")
			}

			sendToken(t, socket, artifactID, strconv.Itoa(row.version))
			auth := readUntil(t, socket, 2)
			subtype, err := auth.ReadVarUint()
			if err != nil || subtype != 2 {
				t.Fatalf("authentication subtype = %d (%v), want Authenticated (2)", subtype, err)
			}
			scope, err := auth.ReadVarString()
			if err != nil || scope != row.scope {
				t.Fatalf("authenticated scope = %q (%v), want %q", scope, err, row.scope)
			}
			if err := socket.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, replay)); err != nil {
				t.Fatalf("send the nonempty SyncStep2 after authentication: %v", err)
			}
			status, err := readUntil(t, socket, hocuspocusSyncStatus).ReadVarUint()
			if err != nil || status != row.status {
				t.Fatalf("authenticated %s page's SyncStep2 = SyncStatus %d (%v), want %d", scope, status, err, row.status)
			}

			room := residentRoomMarkdown(t, service, artifactID)
			stored := storedMarkdown(t, database, artifactID)
			head := storedHead(t, database, artifactID)
			if row.status == 0 {
				if room != "before\n" || stored != "before\n" || head != before {
					t.Fatalf("stale page changed room %q or store %q (head %d -> %d)", room, stored, before, head)
				}
			} else if !strings.Contains(room, text) || !strings.Contains(stored, text) || head <= before {
				t.Fatalf("compatible page's paragraph did not reach the room and store: room %q, store %q, head %d -> %d", room, stored, before, head)
			}
		}) {
			return
		}
	}
}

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

func countFreePage() url.Values { return page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()) }

func countedPage() url.Values {
	query := countFreePage()
	query.Set(deleteCountParameter, "0")
	return query
}

func requireTokenWritable(t *testing.T, connection *gws.Conn, artifactID, when string) {
	t.Helper()
	sendToken(t, connection, artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
	requireAnsweredWritable(t, connection, artifactID, when)
}

func requireAnsweredWritable(t *testing.T, connection *gws.Conn, artifactID, when string) {
	t.Helper()
	decoder := readUntil(t, connection, 2)
	subtype, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatalf("read the authentication subtype: %v", err)
	}
	scope, err := decoder.ReadVarString()
	if err != nil || subtype != 2 || scope != "read-write" {
		t.Fatalf("the token of a socket its admission found writable was answered subtype %d scope %q (%v) %s, want Authenticated read-write, the admission's answer", subtype, scope, err, when)
	}
}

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

func (a tokenAnswer) prunesTheRow() bool { return a.scope == "readonly" }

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
		} else if kind != 2 {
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

func requireAdmissionsAnswerKeepingTheRow(t *testing.T, answer tokenAnswer, row otherClientsRow, when string) {
	t.Helper()
	if answer.prunesTheRow() {
		t.Fatalf("the token of a socket its admission found writable was answered %s %s: a page of legion-envoy-v36.7.0 prunes the seeded row of client %d, which changes nothing a reader sees, from its browser store", answer, when, row.client)
	}
	if answer.scope != "read-write" {
		t.Fatalf("the token of a socket its admission found writable was %s %s, want Authenticated read-write, the admission's answer, on which the page sends the seeded row of client %d", answer, when, row.client)
	}
}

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
			waitForDatabaseLock(t, database)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("give the document's lock back: %v", err)
			}
			if flag, err := readUntil(t, socket, 8).ReadVarUint(); err != nil || flag != 1 {
				t.Fatalf("the room answered the seeded row with SyncStatus %d (%v), want 1: stored once the lock was given back", flag, err)
			}
			if !rowStored(t, database, artifactID, seeded) {
				t.Fatalf("no stored update holds an item of the seeded row's client %d, which the room answered stored", seeded.client)
			}
		})
	}
}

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
// The token step reads the document's count of deletes again, with no lock. A removal that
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
			name      string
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

func TestATokenIsAnsweredFromItsAdmissionInARoomThatDroppedARefusedUpdate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		query func() url.Values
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
