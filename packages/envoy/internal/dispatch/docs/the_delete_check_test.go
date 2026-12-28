package docs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pausedEdit  = "TYPED WHILE THE TOKEN STEP WAITED"
	refusedEdit = "TYPED INTO THE ROOM THAT OUTLIVED THE DELETE"
)

func capablePage(count string) url.Values {
	query := earlierPage(count)
	query.Set(contracts.WebCapabilitiesParam, contracts.WebCapabilityDocumentDelete)
	return query
}

func earlierPage(count string) url.Values {
	return deleteCheckPage(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), count)
}

func deleteCheckPage(version, creatable int, count string) url.Values {
	query := page(version, creatable)
	if count != "" {
		query.Set(deleteCountParameter, count)
	}
	return query
}

func requireEarlierPageRefused(t *testing.T, serverURL, artifactID string, query url.Values, when string) {
	t.Helper()
	connection, response, err := dialPage(t, serverURL, artifactID, query)
	if connection != nil {
		_ = connection.Close()
		t.Fatalf("an earlier page's socket %s (%s) was upgraded, want the upgrade is refused with 409 EARLIER_PAGE_REFUSED", when, query.Encode())
	}
	if err == nil || response == nil {
		t.Fatalf("an earlier page's socket %s (%s): response=%#v err=%v, want the upgrade is refused with 409", when, query.Encode(), response, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusConflict || !strings.HasPrefix(string(body), "EARLIER_PAGE_REFUSED:") {
		t.Fatalf("an earlier page's socket %s (%s): HTTP %d body=%q err=%v, want the upgrade is refused with 409 EARLIER_PAGE_REFUSED", when, query.Encode(), response.StatusCode, body, readErr)
	}
	t.Logf("an earlier page's socket %s (%s): HTTP 409 EARLIER_PAGE_REFUSED, no upgraded socket", when, query.Encode())
}

type loggedFrame struct {
	kind   string
	update []byte
}

type socketLog struct {
	frames    []loggedFrame
	closeCode int
}

func (l socketLog) kinds() []string {
	kinds := make([]string, 0, len(l.frames))
	for _, frame := range l.frames {
		kinds = append(kinds, frame.kind)
	}
	return kinds
}

func readSocketLog(t *testing.T, connection *gws.Conn) socketLog {
	t.Helper()
	_ = connection.SetReadDeadline(socketDeadline(t))
	var log socketLog
	for {
		_, message, err := connection.ReadMessage()
		if err == nil {
			log.frames = append(log.frames, logFrame(message))
			continue
		}
		if timeout := net.Error(nil); errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("the server never ended the socket (read %v): %v", log.kinds(), err)
		}
		var closed *gws.CloseError
		if errors.As(err, &closed) {
			log.closeCode = closed.Code
		}
		return log
	}
}

func logFrame(message []byte) loggedFrame {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return loggedFrame{kind: "unreadable"}
	}
	tag, err := decoder.ReadVarUint()
	if err != nil {
		return loggedFrame{kind: "unreadable"}
	}
	switch tag {
	case hocuspocusSync:
		subtype, _ := decoder.ReadVarUint()
		switch subtype {
		case ygsync.MsgSyncStep1:
			return loggedFrame{kind: "SyncStep1"}
		case ygsync.MsgSyncStep2, ygsync.MsgUpdate:
			update, _ := decoder.ReadVarBytes()
			kind := "SyncStep2"
			if subtype == ygsync.MsgUpdate {
				kind = "Update"
			}
			return loggedFrame{kind: kind, update: update}
		}
		return loggedFrame{kind: fmt.Sprintf("sync %d", subtype)}
	case hocuspocusAwareness:
		return loggedFrame{kind: "Awareness"}
	case hocuspocusAuth:
		return loggedFrame{kind: "Authenticated"}
	case hocuspocusSyncStatus:
		flag, _ := decoder.ReadVarUint()
		return loggedFrame{kind: fmt.Sprintf("SyncStatus %d", flag)}
	}
	return loggedFrame{kind: fmt.Sprintf("type %d", tag)}
}

func TestTheDeleteCheck(t *testing.T) {
	f0, f0NoCount, v44 := deleteCheckPage(18, 16, "0"), deleteCheckPage(18, 16, ""), deleteCheckPage(22, 18, "0")

	// Run the wall-clock check before the parallel database fixtures below.
	t.Run("at count 0 a token is answered from its admission within 100 ms while a writer holds the document's lock", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		open := documentOfIssue(t, database, service, 1)
		closed := documentOfIssue(t, database, service, 2)
		current := capablePage("0")
		currentScope := docstest.ExpectedScope(t, database.Pool, open, current)
		for _, artifactID := range []string{open, closed} {
			resident := mustDialPage(t, server.URL, artifactID, current)
			sendToken(t, resident, artifactID, current.Get("schema_version"))
			requireDeleteCheckScope(t, readTokenAnswer(t, resident), currentScope, "before the lock is taken")
		}
		writeIssueClosedAgo(t, database, "DOC-2", time.Minute)
		outsideSchema := capablePage("0")
		outsideSchema.Set("schema_creatable", strconv.Itoa(pmdoc.SchemaCreatable()+1))
		rows := []struct {
			name       string
			artifactID string
			query      url.Values
			scope      string
		}{
			{"an open document, a page with the capability", open, current, currentScope},
			{"an open document, an F0 page", open, f0, docstest.ExpectedScope(t, database.Pool, open, f0)},
			{"an open document, an F0 page with no count", open, f0NoCount, docstest.ExpectedScope(t, database.Pool, open, f0NoCount)},
			{"an open document, a v44.1.0 page", open, v44, docstest.ExpectedScope(t, database.Pool, open, v44)},
			{"a closed issue's document", closed, current, "readonly"},
			{"a page outside the schema", open, outsideSchema, docstest.ExpectedScope(t, database.Pool, open, outsideSchema)},
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the writer's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, artifactID := range []string{open, closed} {
			if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
				t.Fatalf("take the lock of %s: %v", artifactID, err)
			}
		}
		for _, row := range rows {
			socket := mustDialPage(t, server.URL, row.artifactID, row.query)
			sent := time.Now()
			sendToken(t, socket, row.artifactID, row.query.Get("schema_version"))
			answer := readTokenAnswer(t, socket)
			took := time.Since(sent)
			if answer.scope != row.scope {
				t.Fatalf("%s: the token was %s while a writer held the lock, want Authenticated %s", row.name, answer, row.scope)
			}
			if took >= 100*time.Millisecond {
				t.Fatalf("%s: the token was answered %s after it was sent while a writer held the lock, want under 100 ms", row.name, took)
			}
		}
	})

	t.Run("an earlier page's socket at count 1 is refused 409 at its upgrade and admitted at count 0", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		artifactID := documentOfIssue(t, database, service, 1)
		for _, query := range []url.Values{f0, f0NoCount, v44} {
			scope := docstest.ExpectedScope(t, database.Pool, artifactID, query)
			socket := mustDialPage(t, server.URL, artifactID, query)
			sendToken(t, socket, artifactID, query.Get("schema_version"))
			requireDeleteCheckScope(t, readTokenAnswer(t, socket), scope, "at count 0 ("+query.Encode()+")")
		}

		markDocumentDeleted(t, database, "DOC-1", artifactID)
		requireEarlierPageRefused(t, server.URL, artifactID, f0, "of a document still marked deleted (F0)")
		requireEarlierPageRefused(t, server.URL, artifactID, f0NoCount, "of a document still marked deleted (F0 with no count)")
		connection, response, err := dialPage(t, server.URL, artifactID, capablePage("1"))
		if connection != nil {
			_ = connection.Close()
		}
		if response != nil {
			_ = response.Body.Close()
		}
		if connection != nil || err == nil || response == nil || response.StatusCode != http.StatusNotFound {
			t.Fatalf("a page with the capability of a document marked deleted: response=%#v err=%v, want a 404 with no upgraded socket", response, err)
		}
		requireEarlierPageRefused(t, server.URL, artifactID, v44, "of a document still marked deleted (v44.1.0)")
		if err := service.CloseDeletedRoom(context.Background(), artifactID); err != nil {
			t.Fatalf("close the marked document's room: %v", err)
		}

		if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
			t.Fatal(err)
		}
		for _, query := range []url.Values{f0NoCount, f0, deleteCheckPage(18, 16, "1"), v44, deleteCheckPage(22, 18, "1")} {
			requireEarlierPageRefused(t, server.URL, artifactID, query, "of a restored document at count 1")
		}
		fresh := capablePage("1")
		scope := docstest.ExpectedScope(t, database.Pool, artifactID, fresh)
		socket := mustDialPage(t, server.URL, artifactID, fresh)
		sendToken(t, socket, artifactID, fresh.Get("schema_version"))
		requireDeleteCheckScope(t, readTokenAnswer(t, socket), scope, "for a page with the capability at the restored document's count")
	})

	t.Run("a page with the capability below the document's count is closed with 4410 at admission", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		artifactID := documentOfIssue(t, database, service, 1)
		markDocumentDeleted(t, database, "DOC-1", artifactID)
		if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
			t.Fatal(err)
		}
		for _, count := range []string{"0", ""} {
			connection, response, err := dialPage(t, server.URL, artifactID, capablePage(count))
			if err != nil {
				t.Fatalf("a page with the capability carrying count %q at count 1: response=%#v err=%v, want an upgrade the server closes", count, response, err)
			}
			testcleanup.Add(t, func() { _ = connection.Close() })
			requireClosedWithTheDeletedCode(t, connection)
		}
		if service.srv.GetDoc(artifactID) != nil {
			t.Fatalf("the refused sockets loaded a room of %s", artifactID)
		}
	})

	for _, row := range []struct {
		name  string
		query url.Values
		code  int
	}{
		{"before its token a page with the capability is closed with 4410", capablePage("0"), contracts.DocumentDeletedCloseCode},
		{"before its token an earlier page is closed with 4412", f0, contracts.DocumentAdmissionRevokedCloseCode},
		{"before its token an F0 page with no count is closed with 4412", f0NoCount, contracts.DocumentAdmissionRevokedCloseCode},
		{"before its token a v44.1.0 page is closed with 4412", v44, contracts.DocumentAdmissionRevokedCloseCode},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
			writer := rig.writerSocket(t)
			if err := rig.service.ArmSocketPause(rig.artifactID, SocketPauseBeforeToken); err != nil {
				t.Fatalf("arm the before-token pause: %v", err)
			}
			testcleanup.Add(t, func() { _, _ = rig.service.ReleaseSocketPause(rig.artifactID, SocketPauseBeforeToken) })
			socket := mustDialPage(t, rig.serverURL, rig.artifactID, row.query)
			paused := rig.watch("the paused socket", socket, anEdit(heldEdit), anEdit(pausedEdit))
			readers := map[string]*heldFrames{"the paused socket": paused}
			rig.holdTheStore(t)
			sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
			rig.roomHoldsUnstored(t, heldEdit)
			sendSyncStep1(t, socket, rig.artifactID)
			sendToken(t, socket, rig.artifactID, row.query.Get("schema_version"))
			if err := rig.service.AwaitSocketParked(testwait.Context(t), rig.artifactID, SocketPauseBeforeToken); err != nil {
				t.Fatalf("wait for the token step to park: %v", err)
			}
			testwait.Until(t, "the room to hold its messages to the paused socket, or the socket to receive the writer's edit", func() (string, bool) {
				if paused.saw(heldEdit) {
					return "the socket received it", true
				}
				instance := rig.service.liveInstance(rig.artifactID)
				if instance == nil {
					return "the room holds no instance", false
				}
				instance.unstoredMu.Lock()
				held := len(instance.delivery.waiting)
				instance.unstoredMu.Unlock()
				return fmt.Sprintf("%d commit positions held", held), held > 0
			})
			requireNoEarlyFrame(t, "a socket whose token step waited asked for the room's state while the store was held", readers)
			rig.releaseTheStore(t)
			awaitFrame(t, paused, "the paused socket", heldEdit)
			sendUpdate(t, socket, rig.artifactID, typedParagraph(t, pausedEdit))
			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
			if err := restoreDocument(context.Background(), rig.database, "DOC-1", rig.artifactID); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.service.ReleaseSocketPause(rig.artifactID, SocketPauseBeforeToken); err != nil {
				t.Fatalf("release the before-token pause: %v", err)
			}

			requireClosedWith(t, paused, "the paused socket", row.code)
			requireNoEarlyFrame(t, "a socket whose token step waited", readers)
			requireNoneSaw(t, readers, pausedEdit, "which it sent while its token step waited")
			paused.mu.Lock()
			auths, others := paused.auths, slices.Clone(paused.others)
			paused.mu.Unlock()
			if auths != 0 || len(others) != 0 {
				t.Fatalf("the paused socket read %d answers to its token and messages of the types %v before its close, want only the room's sync step 1, awareness and stored edits", auths, others)
			}
			waitForLandedAppends(t, rig.service, rig.artifactID)
			if held, err := rig.storeHolds(pausedEdit); err != nil || held {
				t.Fatalf("doc_updates holds the edit the socket sent while its token step waited: %t (%v)", held, err)
			}
		})
	}

	for _, row := range []struct {
		name    string
		query   url.Values
		capable bool
	}{
		{"after its token read a page with the capability types into a room that outlived the delete", capablePage("0"), true},
		{"after its token read a current-schema page with no capability types into a room that outlived the delete", earlierPage("0"), false},
		{"after its token read an earlier page types into a room that outlived the delete", f0, false},
		{"after its token read an F0 page with no count types into a room that outlived the delete", f0NoCount, false},
		{"after its token read a v44.1.0 page types into a room that outlived the delete", v44, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
			const keptEdit = "A real socket stored this new paragraph."
			rules := []frameRule{anEdit(keptEdit), anEdit(refusedEdit)}
			const capableReader = "the reading socket with the capability"
			current := capablePage("0")
			currentScope := docstest.ExpectedScope(t, rig.database.Pool, rig.artifactID, current)
			capable := mustDialPage(t, rig.serverURL, rig.artifactID, current)
			sendToken(t, capable, rig.artifactID, current.Get("schema_version"))
			requireDeleteCheckScope(t, readTokenAnswer(t, capable), currentScope, "before the stale writer joins")
			if currentScope != "read-write" {
				t.Fatal("the fixture's current page must be able to store the edit")
			}
			sockets := map[string]*heldFrames{capableReader: rig.watch(capableReader, capable, rules...)}
			earlierReaders := []struct {
				name  string
				query url.Values
			}{{"F0 reader", f0}, {"F0 reader with no count", f0NoCount}, {"v44.1.0 reader", v44}}
			for _, reader := range earlierReaders {
				scope := docstest.ExpectedScope(t, rig.database.Pool, rig.artifactID, reader.query)
				socket := mustDialPage(t, rig.serverURL, rig.artifactID, reader.query)
				sendToken(t, socket, rig.artifactID, reader.query.Get("schema_version"))
				requireDeleteCheckScope(t, readTokenAnswer(t, socket), scope, reader.name)
				sockets[reader.name] = rig.watch(reader.name, socket, rules...)
			}
			sendUpdate(t, capable, rig.artifactID, typedParagraph(t, keptEdit))
			for _, reader := range earlierReaders {
				awaitFrame(t, sockets[reader.name], reader.name, keptEdit)
			}
			requireNoEarlyFrame(t, "the readers' count-zero relay", sockets)

			pausedScope := docstest.ExpectedScope(t, rig.database.Pool, rig.artifactID, row.query)
			if err := rig.service.ArmSocketPause(rig.artifactID, SocketPauseAfterTokenRead); err != nil {
				t.Fatalf("arm the after-token-read pause: %v", err)
			}
			paused := mustDialPage(t, rig.serverURL, rig.artifactID, row.query)
			sendToken(t, paused, rig.artifactID, row.query.Get("schema_version"))
			if err := rig.service.AwaitSocketParked(testwait.Context(t), rig.artifactID, SocketPauseAfterTokenRead); err != nil {
				t.Fatalf("wait for the token step to park: %v", err)
			}
			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
			if err := restoreDocument(context.Background(), rig.database, "DOC-1", rig.artifactID); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.service.ReleaseSocketPause(rig.artifactID, SocketPauseAfterTokenRead); err != nil {
				t.Fatalf("release the after-token-read pause: %v", err)
			}
			requireDeleteCheckScope(t, readTokenAnswer(t, paused), pausedScope, "after the paused socket's token is released")

			sendUpdate(t, paused, rig.artifactID, typedParagraph(t, refusedEdit))
			if pausedScope == "readonly" {
				flag, err := readUntil(t, paused, hocuspocusSyncStatus).ReadVarUint()
				if err != nil || flag != 0 {
					t.Fatalf("the read-only socket's stale edit got SyncStatus %d (%v), want 0", flag, err)
				}
			}
			sockets["the paused socket"] = rig.watch("the paused socket", paused, anEdit(refusedEdit))
			if pausedScope == "readonly" {
				sendUpdate(t, capable, rig.artifactID, typedParagraph(t, refusedEdit))
			}
			pausedCode := contracts.DocumentAdmissionRevokedCloseCode
			if row.capable {
				pausedCode = contracts.DocumentDeletedCloseCode
			}
			requireClosedWith(t, sockets["the paused socket"], "the paused socket", pausedCode)
			requireClosedWith(t, sockets[capableReader], capableReader, contracts.DocumentDeletedCloseCode)
			for _, reader := range earlierReaders {
				requireClosedWith(t, sockets[reader.name], reader.name, contracts.DocumentAdmissionRevokedCloseCode)
			}
			requireNoneSaw(t, sockets, refusedEdit, "which the append gate refused")
			requireNoEarlyFrame(t, "a room that outlived the delete", sockets)
			waitForRefusedAppendClose(t, rig.service)

			if !row.capable {
				requireEarlierPageRefused(t, rig.serverURL, rig.artifactID, row.query, "that reconnects after the close")
			} else {
				reconnect, response, err := dialPage(t, rig.serverURL, rig.artifactID, capablePage("0"))
				if err != nil {
					t.Fatalf("the page's reconnect with the count it holds: response=%#v err=%v, want an upgrade the server closes", response, err)
				}
				testcleanup.Add(t, func() { _ = reconnect.Close() })
				requireClosedWithTheDeletedCode(t, reconnect)
				fresh := mustDialPage(t, rig.serverURL, rig.artifactID, capablePage("1"))
				requireTokenWritable(t, fresh, rig.artifactID, "for the fresh copy at the document's count")
				sendSyncStep1(t, fresh, rig.artifactID)
				decoder := readUntil(t, fresh, hocuspocusSync)
				for subtype, err := decoder.ReadVarUint(); subtype != ygsync.MsgSyncStep2; subtype, err = decoder.ReadVarUint() {
					if err != nil {
						t.Fatalf("read the fresh copy's sync messages: %v", err)
					}
					decoder = readUntil(t, fresh, hocuspocusSync)
				}
				if state, err := decoder.ReadVarBytes(); err != nil || strings.Contains(string(state), refusedEdit) {
					t.Fatalf("the fresh copy's stored state holds the refused edit, or is unreadable (%v)", err)
				}
				waitForLandedAppends(t, rig.service, rig.artifactID)
			}
			if held, err := rig.storeHolds(refusedEdit); err != nil || held {
				t.Fatalf("doc_updates never holds the refused edit: it holds it %t (%v)", held, err)
			}
		})
	}
}

func requireDeleteCheckScope(t *testing.T, answer tokenAnswer, scope, when string) {
	t.Helper()
	if answer.scope != scope {
		t.Fatalf("%s: the token was %s, want Authenticated %s", when, answer, scope)
	}
}

// A delete closes every socket of its document's room before the room's eviction ends them, each
// with its own code: an earlier page's with 4412, on which it keeps its editor and its typing, and
// a page with the capability's with 4410. ygo writes each close frame from the socket's context
// watcher, after the eviction could have ended the socket with no frame, so the listener holds each
// close frame until the eviction is waiting for it, or has ended a socket without it. The switch
// earlier_page_close_4410 closes the earlier page with 4410 instead, for the controls that need it.
func TestADeleteClosesAnEarlierPagesSocketWith4412(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		settings safedeletehooks.Settings
		earlier  int
	}{
		{"an earlier page's socket is closed with 4412", safedeletehooks.Settings{}, contracts.DocumentAdmissionRevokedCloseCode},
		{"with earlier_page_close_4410 an earlier page's socket is closed with 4410", safedeletehooks.Settings{EarlierPageClose4410: true}, contracts.DocumentDeletedCloseCode},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) {
				deps.CloseFrameDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
			})
			rig.switches.Set(row.settings)
			sockets := rig.watchedReaders(t)
			waiting := make(chan struct{})
			var once sync.Once
			rig.service.awaitingCloseFrames = func(room string) {
				if room == rig.artifactID {
					once.Do(func() { close(waiting) })
				}
			}
			hold := rig.listener.holdCloseFrames()
			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
			closed := make(chan error, 1)
			go func() { closed <- rig.service.CloseDeletedRoom(context.Background(), rig.artifactID) }()
			testwait.Receive(t, "a close frame to reach its connection", hold.held)
			testwait.Until(t, "the eviction to wait for the close frames, or to end a socket without one", func() (string, bool) {
				select {
				case <-waiting:
					return "the eviction waits for them", true
				default:
				}
				for who, frames := range sockets {
					if ended := frames.end(); ended != nil {
						return fmt.Sprintf("%s ended: %v", who, ended), true
					}
				}
				return "neither yet", false
			})
			close(hold.release)
			requireClosedWith(t, sockets["the reading socket without the capability"], "the earlier page's socket", row.earlier)
			requireClosedWith(t, sockets["the reading socket with the capability"], "the capable page's socket", contracts.DocumentDeletedCloseCode)
			if err := testwait.Receive(t, "the delete's close of the room to return", closed); err != nil {
				t.Fatalf("close the deleted document's room: %v", err)
			}
			if rig.service.srv.GetDoc(rig.artifactID) != nil {
				t.Fatal("the delete's close left the deleted document's room resident")
			}
		})
	}

	for _, row := range []struct {
		name     string
		settings safedeletehooks.Settings
		earlier  int
	}{
		{"a refused append on a deleted document closes a page with the capability with 4410 and an earlier page with 4412",
			safedeletehooks.Settings{}, contracts.DocumentAdmissionRevokedCloseCode},
		{"with earlier_page_close_4410 a refused append on a deleted document closes an earlier page with 4410",
			safedeletehooks.Settings{EarlierPageClose4410: true}, contracts.DocumentDeletedCloseCode},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(*Deps) {})
			rig.switches.Set(row.settings)
			sockets := rig.watchedReaders(t, anEdit(refusedEdit))
			const writing = "the writing socket with the capability"
			const closeWait = 10 * time.Second
			query := capablePage("0")
			scope := docstest.ExpectedScope(t, rig.database.Pool, rig.artifactID, query)
			writer := mustDialPage(t, rig.serverURL, rig.artifactID, query)
			sendToken(t, writer, rig.artifactID, query.Get("schema_version"))
			requireDeleteCheckScope(t, readTokenAnswerBefore(t, writer, time.Now().Add(closeWait)), scope, writing)
			if scope != "read-write" {
				t.Fatal("the fixture's writing socket must be able to send the append the delete will refuse")
			}
			sockets[writing] = rig.watch(writing, writer, anEdit(refusedEdit))
			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)

			sendUpdate(t, writer, rig.artifactID, typedParagraph(t, refusedEdit))
			testwait.WithinPolling(t, closeWait, testwait.Poll, "the refused append to close the writing and reading sockets with 4410 or 4412", func() bool {
				for _, frames := range sockets {
					if frames.end() == nil {
						return false
					}
				}
				return true
			})
			requireClosedWith(t, sockets[writing], writing, contracts.DocumentDeletedCloseCode)
			requireClosedWith(t, sockets["the reading socket with the capability"], "the reading socket with the capability", contracts.DocumentDeletedCloseCode)
			requireClosedWith(t, sockets["the reading socket without the capability"], "the reading socket without the capability", row.earlier)
			requireNoneSaw(t, sockets, refusedEdit, "which the append gate refused")
			waitForRefusedAppendClose(t, rig.service)
			if held, err := rig.storeHolds(refusedEdit); err != nil || held {
				t.Fatalf("doc_updates never holds the refused edit: it holds it %t (%v)", held, err)
			}
		})
	}

	for _, row := range []struct {
		name     string
		query    url.Values
		settings safedeletehooks.Settings
		code     int
	}{
		{"an earlier page's socket that joins during the delete's close is closed with 4412",
			earlierPage(""), safedeletehooks.Settings{}, contracts.DocumentAdmissionRevokedCloseCode},
		{"a page with the capability's socket that joins during the delete's close is closed with 4410",
			capablePage("0"), safedeletehooks.Settings{}, contracts.DocumentDeletedCloseCode},
		{"with earlier_page_close_4410 an earlier page's socket that joins during the delete's close is closed with 4410",
			earlierPage(""), safedeletehooks.Settings{EarlierPageClose4410: true}, contracts.DocumentDeletedCloseCode},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) {
				deps.CloseFrameDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
			})
			rig.switches.Set(row.settings)
			resident := rig.watchedReaders(t)
			instance := rig.service.liveInstance(rig.artifactID)
			if instance == nil {
				t.Fatalf("no live instance of %s holds the reading sockets", rig.artifactID)
			}
			admitted, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			testcleanup.Add(t, let)
			var admit sync.Once
			rig.service.afterSocketAdmitted = func(room string) {
				if room == rig.artifactID {
					admit.Do(func() {
						close(admitted)
						<-release
					})
				}
			}
			rig.service.awaitingCloseFrames = func(room string) {
				if room == rig.artifactID {
					let()
				}
			}
			type dialled struct {
				connection *gws.Conn
				refusal    string
				err        error
			}
			late := make(chan dialled, 1)
			go func() {
				connection, response, err := dialPage(t, rig.serverURL, rig.artifactID, row.query)
				var refusal string
				if response != nil && err != nil {
					body, _ := io.ReadAll(response.Body)
					refusal = fmt.Sprintf("%s %s", response.Status, body)
				}
				late <- dialled{connection, refusal, err}
			}()
			testwait.Receive(t, "the late socket's admission", admitted)
			hold := rig.listener.holdCloseFrames()
			letFrames := sync.OnceFunc(func() { close(hold.release) })
			testcleanup.Add(t, letFrames)
			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
			closed := make(chan error, 1)
			go func() { closed <- rig.service.CloseDeletedRoom(context.Background(), rig.artifactID) }()
			joined := testwait.Receive(t, "the late socket's upgrade once the close waits", late)
			if joined.err != nil {
				t.Fatalf("the late socket's upgrade: %v (%s), want an upgrade the server closes", joined.err, joined.refusal)
			}
			testcleanup.Add(t, func() { _ = joined.connection.Close() })
			frames := rig.watch("the late socket", joined.connection)
			testwait.Until(t, "the late socket to join the instance the delete's close closed", func() (int, bool) {
				instance.unstoredMu.Lock()
				defer instance.unstoredMu.Unlock()
				return len(instance.delivery.sockets), len(instance.delivery.sockets) == len(resident)+1
			})
			lateFrame := rig.listener.holdCloseFramesOf(t, joined.connection)
			letLate := sync.OnceFunc(func() { close(lateFrame.release) })
			testcleanup.Add(t, letLate)
			letFrames()
			for who, frames := range resident {
				requireEnded(t, frames, who)
			}
			letLate()
			requireClosedWith(t, frames, "the socket that joined during the delete's close", row.code)
			if err := testwait.Receive(t, "the delete's close to return once the late socket's close frame is out", closed); err != nil {
				t.Fatalf("close the deleted document's room: %v", err)
			}
			for who, frames := range resident {
				requireEnded(t, frames, who)
			}
		})
	}

	t.Run("a token step parked at its pause holds up no delete's close", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
		if err := rig.service.ArmSocketPause(rig.artifactID, SocketPauseBeforeToken); err != nil {
			t.Fatalf("arm the before-token pause: %v", err)
		}
		socket := mustDialPage(t, rig.serverURL, rig.artifactID, capablePage("0"))
		frames := rig.watch("the parked socket", socket)
		sendToken(t, socket, rig.artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
		if err := rig.service.AwaitSocketParked(testwait.Context(t), rig.artifactID, SocketPauseBeforeToken); err != nil {
			t.Fatalf("wait for the token step to park: %v", err)
		}
		markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
		closed := make(chan error, 1)
		go func() { closed <- rig.service.CloseDeletedRoom(context.Background(), rig.artifactID) }()
		if err := testwait.Receive(t, "the delete's close to return with the token step parked and no release", closed); err != nil {
			t.Fatalf("close the deleted document's room: %v", err)
		}
		requireClosedWith(t, frames, "the parked socket", contracts.DocumentDeletedCloseCode)
		frames.mu.Lock()
		defer frames.mu.Unlock()
		if frames.auths != 0 {
			t.Fatalf("the parked socket read %d answers to its token before its close", frames.auths)
		}
	})
}
