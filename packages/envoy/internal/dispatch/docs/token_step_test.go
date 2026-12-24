package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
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
