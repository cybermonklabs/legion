//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *statusFramePage) writeAndThin(deletions int) (text, deletion []byte) {
	s.t.Helper()
	text = docspeer.Transact(s.doc, typeParagraph(s.doc, strings.Repeat("xy", deletions)))
	run := s.doc.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	return text, docspeer.Transact(s.doc, func(txn *crdt.Transaction) {
		for at := deletions - 1; at >= 0; at-- {
			run.Delete(txn, 2*at, 1)
		}
	})
}

func requireWaitingDeletions(t *testing.T, live *crdt.Doc, want int) {
	t.Helper()
	if got := live.PendingStats().DeleteRanges; got != want {
		t.Fatalf("%d deletions wait in the document, want %d", got, want)
	}
}

func TestADeletionWithNoRoomToWaitComesAgainOnceItHasRoom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name             string
		before, deletion int
	}{
		{"beside those of another page", maxWaitingDeletions, 1},
		{"in an edit with too many alone", 0, maxWaitingDeletions + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, room, a, b, _, _ := openGuardedPageRoom(t, false)
			live := s.srv.GetDoc(room)
			text, deletion := a.writeAndThin(c.deletion)
			if c.before > 0 {
				other := dialWritableStatusFramePage(t, a.serverURL, room)
				other.handshake()
				var deletions []byte
				text, deletions = other.writeAndThin(c.before)
				other.sendSync(ygsync.EncodeUpdate(deletions))
				other.awaitAnsweredZero(1, "the deletions that take all the room")
			}
			requireWaitingDeletions(t, live, c.before)

			a.sendSync(ygsync.EncodeUpdate(deletion))
			a.awaitAnsweredZero(1, "the deletion that has no room")
			requireWaitingDeletions(t, live, c.before)

			b.sendOwnEdit(text)
			a.requireResyncedTo1(1, "the arrival of the text that the waiting deletions are of")
			requireWaitingDeletions(t, live, 0)
			waitForLandedAppends(t, s, room)
			if got, want := replayedMarkdown(t, s.store, room), docMarkdown(live); got != want || !strings.Contains(got, strings.Repeat("y", c.deletion)) || strings.Contains(got, "xy") {
				t.Fatalf("the stored document holds %d bytes and the room %d, or a deletion is missing", len(got), len(want))
			}
		})
	}
}

// Each writer's character is a row of the message, and each row holds every deletion of it.
func TestAMessageWithTooManyRowsForItsDeletionsComesAgainOnceTheyLand(t *testing.T) {
	t.Parallel()
	const writers, deletions = 600, 8000
	ctx := context.Background()
	s, room, a, b, f, _ := openGuardedPageRoom(t, false)
	live := s.srv.GetDoc(room)
	other, caughtUp := openInAnotherProcess(t, sizeRoom{service: s, room: room})

	text, deletion := a.writeAndThin(deletions)
	typed, edits := mergedEdits(t, f.base, text), [][]byte{deletion}
	for index := range writers {
		writer := copyPageDocument(t, typed, crdt.ClientID(2000+index))
		run := editedText(t, writer)
		edits = append(edits, docspeer.Transact(writer, func(tx *crdt.Transaction) { run.Insert(tx, 2*index+1, "z", nil) }))
	}
	message := mergedEdits(t, edits...)
	if err := crdt.ApplyUpdateV1(a.doc, message, nil); err != nil {
		t.Fatal(err)
	}
	a.sendSync(ygsync.EncodeUpdate(message))
	a.awaitAnsweredZero(1, "the message with too many rows")
	waitForLandedAppends(t, s, room)

	requireSaved(t, b, "another page's edit", docspeer.Transact(b.doc, typeParagraph(b.doc, "Newer.")))
	waitForLandedAppends(t, s, room)
	if _, err := other.catchUpRoom(ctx, other.store.Pool, room, caughtUp); err != nil {
		t.Fatalf("another process reads the newer rows: %v", err)
	}
	if got := docMarkdown(caughtUp); !strings.Contains(got, "Newer.") {
		t.Fatalf("another process reads %q, want the newer edit in it", got)
	}
	if rows := guardedMarkerCount(t, s.store, room); rows != 0 {
		t.Fatalf("the document stores %d rows of the message, want none", rows)
	}
	requireWaitingDeletions(t, live, 0)

	b.sendOwnEdit(text)
	a.requireResyncedTo1(1, "the arrival of the text that the message waits for")
	waitForLandedAppends(t, s, room)
	got, want := replayedMarkdown(t, s.store, room), docMarkdown(live)
	if got != want || strings.Count(got, "y") != deletions || strings.Count(got, "z") != writers || strings.Contains(got, "x") || !strings.Contains(got, "Newer.") {
		t.Fatalf("the stored document holds %d bytes and the room %d, or a part of an edit is missing", len(got), len(want))
	}
}

func TestAPagesDeletionsKeepTheirLimitWhileAnotherProcessesRowIsRead(t *testing.T) {
	t.Parallel()
	const waits = 4
	s, room, _, _, _, _ := openGuardedPageRoom(t, false)
	live := s.srv.GetDoc(room)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, s.store)), room, unknownDeleteRanges(waits))
	update, answered := unknownDeleteRanges(maxWaitingDeletions+1), make(chan error, 1)
	testcleanup.Add(t, live.OnAfterTransaction(func(txn *crdt.Transaction) {
		if _, row := txn.Origin.(*remoteUpdateOrigin); !row {
			return
		}
		go func() {
			answered <- s.onPeerUpdate(websocket.PeerUpdateInfo{Room: room, Doc: live, Origin: "page", Update: update}, func() error {
				return crdt.ApplyUpdateV1(live, update, "page")
			})
		}()
		testwait.Span(t, 200*time.Millisecond, "the span lets the page's message in where nothing holds it until the row is read")
	}))
	if _, err := s.catchUpRoom(t.Context(), s.store.Pool, room, live); err != nil {
		t.Fatal(err)
	}
	_ = testwait.Receive(t, "the answer to the page's message", answered)
	requireWaitingDeletions(t, live, waits)
}

func TestADocumentPastTheLimitOfWaitingDeletionsTakesWhatAddsNone(t *testing.T) {
	t.Parallel()
	const waits = maxWaitingDeletions + 8
	for _, source := range []string{"the stored rows", "another process"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			room := createDocument(t, database, "Earlier.")
			appendUpdates(t, NewPgVersioned(database), room, makeGuardedHistory(t, false).base)
			if source == "the stored rows" {
				appendUpdates(t, NewPgVersioned(database), room, unknownDeleteRanges(waits))
			}
			s := newTestServiceOn(t, database)
			s.settle = time.Hour
			page := dialWritableStatusFramePage(t, newTestServer(t, s).URL, room)
			page.handshake()
			live := s.srv.GetDoc(room)
			if source == "another process" {
				appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, database)), room, unknownDeleteRanges(waits))
				if _, err := s.catchUpRoom(context.Background(), s.store.Pool, room, live); err != nil {
					t.Fatal(err)
				}
			}
			requireWaitingDeletions(t, live, waits)

			page.sendOwnEdit(docspeer.Transact(page.doc, typeParagraph(page.doc, "Typed.")))
			page.sendSync(ygsync.EncodeUpdate(mergedEdits(t, unknownDeleteRanges(waits), docspeer.Transact(page.doc, typeParagraph(page.doc, "Beside.")))))
			page.sendSync(ygsync.EncodeUpdate(unknownDeleteRanges(waits + 1)))
			page.readUntil("the answers", func() bool { return len(page.statuses) == 4 })
			if page.statuses[1] != 1 || page.statuses[3] != 0 {
				t.Fatalf("the page read the SyncStatus flags %v, want 1 for the edit and 0 for the deletion that has no room", page.statuses)
			}
			if got := docMarkdown(live); !strings.HasPrefix(got, "Beside.\n\nTyped.\n\n") {
				t.Fatalf("the document reads %q, want both edits at its start", got)
			}
			requireWaitingDeletions(t, live, waits)
			if s.srv.GetDoc(room) != live {
				t.Fatal("the room started again")
			}
		})
	}
}
