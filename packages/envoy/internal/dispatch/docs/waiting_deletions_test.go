package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writeAndThin types a paragraph into the page and then deletes every second character of it.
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
