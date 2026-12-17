package docs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The delete check of a document socket (c-sockets): the socket's count of deletes against the
// document's, at its upgrade, at its token and in the room it joins. Each delete here is the mark
// and the clear a delete and a restore of a written document write (markDocumentDeleted,
// restoreDocument), with no close of the room, so the socket's own checks are the only ones that
// meet it.

const (
	// pausedEdit is what a socket parked at its token step sends while a delete and a restore
	// commit.
	pausedEdit = "TYPED WHILE THE TOKEN STEP WAITED"
	// refusedEdit is what a socket whose token step read the count before a delete types into
	// the room that outlived the delete and its restore.
	refusedEdit = "TYPED INTO THE ROOM THAT OUTLIVED THE DELETE"
)

// capablePage is the query of the document socket of a page with the document-delete capability,
// carrying count as delete_count, or no count where count is "".
func capablePage(count string) url.Values {
	query := earlierPage(count)
	query.Set(contracts.WebCapabilitiesParam, contracts.WebCapabilityDocumentDelete)
	return query
}

// earlierPage is the query of an earlier page's document socket: no capability, and count as
// delete_count where count is not "", as an F0 page sends it; a page of legion-envoy-v37.0.0
// sends none.
func earlierPage(count string) url.Values {
	query := page(pmdoc.SchemaVersion(), -1)
	if count != "" {
		query.Set(deleteCountParameter, count)
	}
	return query
}

// requireEarlierPageRefused fails the test unless the upgrade of a socket presenting query is
// refused 409 with EARLIER_PAGE_REFUSED, so no frame of the document reaches it.
func requireEarlierPageRefused(t *testing.T, serverURL, artifactID string, query url.Values, when string) {
	t.Helper()
	connection, response, err := dialPage(t, serverURL, artifactID, query)
	if err == nil {
		_ = connection.Close()
		t.Fatalf("an earlier page's socket %s was upgraded, want the upgrade is refused with 409 EARLIER_PAGE_REFUSED", when)
	}
	if response == nil || response.StatusCode != http.StatusConflict {
		t.Fatalf("an earlier page's socket %s: response=%#v err=%v, want the upgrade is refused with 409", when, response, err)
	}
	body, _ := io.ReadAll(response.Body)
	if !strings.HasPrefix(string(body), "EARLIER_PAGE_REFUSED") {
		t.Fatalf("an earlier page's socket %s was refused 409 with %q, want EARLIER_PAGE_REFUSED", when, body)
	}
}

// loggedFrame is one message a socket read: its Hocuspocus kind, and the update a SyncStep2 or an
// Update carries.
type loggedFrame struct {
	kind   string
	update []byte
}

// socketLog is every message one socket read until the server ended it, and the close code it
// ended with, 0 for an end with no close frame.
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

// readSocketLog reads connection's messages until the server ends it.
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

// logFrame names a message's Hocuspocus kind.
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
	// Not parallel: its first row holds a wall-clock bound, an answer within 100 ms, which misses
	// under parallel load, so it runs before every other row of the binary; the rows after it run
	// beside each other.

	// At count 0 the token is answered as the admission decided while a writer holds the
	// document's lock, which it holds until every answer is in, within 100 ms of the token: the step
	// reads the count with no lock.
	t.Run("at count 0 a token is answered from its admission within 100 ms while a writer holds the document's lock", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		open := documentOfIssue(t, database, service, 1)
		closed := documentOfIssue(t, database, service, 2)
		for _, artifactID := range []string{open, closed} {
			resident := mustDialPage(t, server.URL, artifactID, capablePage("0"))
			requireTokenWritable(t, resident, artifactID, "before the lock is taken")
		}
		writeIssueClosedAgo(t, database, "DOC-2", time.Minute)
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
		outsideSchema := capablePage("0")
		outsideSchema.Set("schema_creatable", strconv.Itoa(pmdoc.SchemaCreatable()+1))
		for _, row := range []struct {
			name       string
			artifactID string
			query      url.Values
			scope      string
		}{
			{"a writable document, a page with the capability", open, capablePage("0"), "read-write"},
			{"a writable document, an earlier page", open, earlierPage(""), "read-write"},
			{"a closed issue's document", closed, capablePage("0"), "readonly"},
			{"a page outside the schema", open, outsideSchema, "readonly"},
		} {
			socket := mustDialPage(t, server.URL, row.artifactID, row.query)
			sent := time.Now()
			sendToken(t, socket, row.artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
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

	// An earlier page's socket is refused at its upgrade at a count above 0, before the read of
	// the document's issue: so a marked document refuses it 409 too, where it refuses a page with
	// the capability 404. At count 0 the same socket is admitted, and a page with the capability at
	// the document's count is admitted after the restore.
	t.Run("an earlier page's socket at count 1 is refused 409 at its upgrade and admitted at count 0", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		artifactID := documentOfIssue(t, database, service, 1)
		for _, count := range []string{"", "0"} {
			socket := mustDialPage(t, server.URL, artifactID, earlierPage(count))
			requireTokenWritable(t, socket, artifactID, fmt.Sprintf("for an earlier page carrying count %q at count 0", count))
		}

		markDocumentDeleted(t, database, "DOC-1", artifactID)
		requireEarlierPageRefused(t, server.URL, artifactID, earlierPage(""), "of a document marked deleted")
		if _, response, err := dialPage(t, server.URL, artifactID, capablePage("1")); err == nil || response == nil || response.StatusCode != http.StatusNotFound {
			t.Fatalf("a page with the capability of a document marked deleted: response=%#v err=%v, want 404", response, err)
		}
		if err := service.CloseDeletedRoom(context.Background(), artifactID); err != nil {
			t.Fatalf("close the marked document's room: %v", err)
		}

		if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
			t.Fatal(err)
		}
		for _, count := range []string{"", "0", "1"} {
			requireEarlierPageRefused(t, server.URL, artifactID, earlierPage(count), fmt.Sprintf("carrying count %q at count 1", count))
		}
		socket := mustDialPage(t, server.URL, artifactID, capablePage("1"))
		requireTokenWritable(t, socket, artifactID, "for a page with the capability at the restored document's count")
	})

	// A page with the capability whose count is below the document's is closed with 4410 before
	// any sync, and one that sends no count is held to count 0.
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

	// A delete and a restore commit while a socket's token step waits before it reads the count
	// again: the step closes the socket before any answer to its token, 4410 for a page with the
	// capability and 4412 for an earlier page, and the socket has read only the room's sync step 1,
	// awareness and the stored document: the answer to its sync step 1 and any update the room
	// relayed, which the store hold lets out only once stored (TestNoSocketReceivesAnUnstoredEdit).
	// What it sent while the step waited is in none of them and stored nowhere.
	for _, row := range []struct {
		name  string
		query url.Values
		code  int
	}{
		{"before its token a page with the capability is closed with 4410", capablePage("0"), contracts.DocumentDeletedCloseCode},
		{"before its token an earlier page is closed with 4412", earlierPage(""), contracts.DocumentAdmissionRevokedCloseCode},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
			if err := rig.service.ArmSocketPause(rig.artifactID, SocketPauseBeforeToken); err != nil {
				t.Fatalf("arm the before-token pause: %v", err)
			}
			socket := mustDialPage(t, rig.serverURL, rig.artifactID, row.query)
			sendSyncStep1(t, socket, rig.artifactID)
			sendToken(t, socket, rig.artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
			if err := rig.service.AwaitSocketParked(testwait.Context(t), rig.artifactID, SocketPauseBeforeToken); err != nil {
				t.Fatalf("wait for the token step to park: %v", err)
			}
			sendUpdate(t, socket, rig.artifactID, typedParagraph(t, pausedEdit))
			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
			if err := restoreDocument(context.Background(), rig.database, "DOC-1", rig.artifactID); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.service.ReleaseSocketPause(rig.artifactID, SocketPauseBeforeToken); err != nil {
				t.Fatalf("release the before-token pause: %v", err)
			}

			log := readSocketLog(t, socket)
			if log.closeCode != row.code {
				t.Fatalf("the socket ended with close %d after reading %v, want %d before any answer to its token", log.closeCode, log.kinds(), row.code)
			}
			answered := false
			for _, frame := range log.frames {
				switch frame.kind {
				case "SyncStep1", "Awareness":
				case "SyncStep2", "Update":
					answered = answered || frame.kind == "SyncStep2"
					if strings.Contains(string(frame.update), pausedEdit) {
						t.Fatalf("the socket read its own edit back in the room's state: %v", log.kinds())
					}
				default:
					t.Fatalf("the socket read a %s before its close (read %v), want only the room's sync step 1, awareness and its stored state", frame.kind, log.kinds())
				}
			}
			if !answered {
				t.Fatalf("the socket read %v: the room never answered its sync step 1 with the stored state, so the check of what it read tests nothing", log.kinds())
			}
			waitForLandedAppends(t, rig.service, rig.artifactID)
			if held, err := rig.storeHolds(pausedEdit); err != nil || held {
				t.Fatalf("doc_updates holds the edit the socket sent while its token step waited: %t (%v)", held, err)
			}
		})
	}

	// A delete and a restore commit once a socket's token step has read the count, before it
	// judges it: the socket is answered as its admission decided and types into a room that
	// outlived the delete. The append gate refuses that edit; no socket of the room ever receives
	// it, since every socket's document messages wait for the store, which never takes it; the
	// paused socket reads only stored state; and doc_updates never holds it. The page then does
	// what it does on the close: a page with the capability reconnects with the count it holds, is
	// closed with 4410, and opens a fresh copy at the document's count; an earlier page is refused
	// its reconnect.
	for _, row := range []struct {
		name    string
		capable bool
	}{
		{"after its token read a page with the capability types into a room that outlived the delete", true},
		{"after its token read an earlier page types into a room that outlived the delete", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
			sockets := rig.watchedReaders(t, anEdit(refusedEdit))
			if err := rig.service.ArmSocketPause(rig.artifactID, SocketPauseAfterTokenRead); err != nil {
				t.Fatalf("arm the after-token-read pause: %v", err)
			}
			query := earlierPage("")
			if row.capable {
				query = capablePage("0")
			}
			paused := mustDialPage(t, rig.serverURL, rig.artifactID, query)
			sockets["the paused socket"] = rig.watch("the paused socket", paused, anEdit(refusedEdit))
			sendToken(t, paused, rig.artifactID, strconv.Itoa(pmdoc.SchemaVersion()))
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
			awaitJoined(t, sockets["the paused socket"], "the paused socket")

			sendUpdate(t, paused, rig.artifactID, typedParagraph(t, refusedEdit))
			for who, frames := range sockets {
				requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
			}
			requireNoneSaw(t, sockets, refusedEdit, "which the append gate refused")
			requireNoEarlyFrame(t, "a room that outlived the delete", sockets)
			waitForRefusedAppendClose(t, rig.service)

			if !row.capable {
				requireEarlierPageRefused(t, rig.serverURL, rig.artifactID, earlierPage(""), "that reconnects after the close")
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

	// A token step parked at its pause is on the socket's read loop, which ygo's close of the
	// room waits for; the delete's close cancels the socket first, so the step goes on with no
	// release and the close returns. The socket is closed with 4410 and reads no answer to its
	// token.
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
