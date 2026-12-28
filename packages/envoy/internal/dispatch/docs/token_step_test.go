//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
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

func readTokenAnswer(t *testing.T, connection *gws.Conn) tokenAnswer {
	t.Helper()
	return readTokenAnswerBefore(t, connection, rowDeadline(t))
}

func readTokenAnswerBefore(t *testing.T, connection *gws.Conn, deadline time.Time) tokenAnswer {
	t.Helper()
	_ = connection.SetReadDeadline(deadline)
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
		drainToGiveUp(t, service)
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
