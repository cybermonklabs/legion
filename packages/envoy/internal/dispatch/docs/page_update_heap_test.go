//go:build !race

package docs

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The room's document is charged for what it stores, so what a refused edit makes in it must go with
// the edit. A text that is too large has all of its edit refused, also where the edit waited.
//
//nolint:paralleltest // it reads the heap of the whole process.
func TestARefusedPageUpdateLeavesNoMemoryInTheOpenDocument(t *testing.T) {
	const marks, paragraphs, most = 30_000, 5_000, 300 << 10
	for _, shape := range []struct {
		name, seed string
		write      func(txn *crdt.Transaction, fragment *crdt.YXmlFragment)
	}{
		{"marks", "Seed.", func(txn *crdt.Transaction, _ *crdt.YXmlFragment) {
			held := txn.GetMap("marks")
			for i := range marks {
				held.Set(txn, fmt.Sprintf("m%d", i), true)
			}
		}},
		{"attributes", strings.Repeat("Seed.\n\n", paragraphs), func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
			for _, child := range fragment.Children() {
				child.(*crdt.YXmlElement).SetAttribute(txn, "blockId", "b")
			}
		}},
	} {
		for _, waits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, waits %t", shape.name, waits), func(t *testing.T) {
				heldAfterRefusal(t, shape.seed, shape.write, waits)
				held := heldAfterRefusal(t, shape.seed, shape.write, waits)
				if held > most {
					t.Errorf("the open document holds %d bytes for an edit that was refused, want at most %d", held, most)
				}
			})
		}
	}
}

// heldAfterRefusal is what the heap holds more once a new room has refused an edit. The room stays
// open until t ends, so a second call measures without what the process makes once.
func heldAfterRefusal(t *testing.T, seed string, write func(*crdt.Transaction, *crdt.YXmlFragment), waits bool) int64 {
	t.Helper()
	s, room, page, other, _ := pageCheckRoom(t, seed)
	writerOf := func(client crdt.ClientID) *crdt.Doc {
		writer := newDocumentCopy(crdt.WithClientID(client))
		if err := decodeStoredState(writer, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)); err != nil {
			t.Fatal(err)
		}
		return writer
	}
	first, refused := func() (first, refused []byte) {
		writer := writerOf(807)
		defer writer.Destroy()
		first = docspeer.Transact(writer, typeParagraph(writer, "First."))
		tooLarge, fragment := typeParagraph(writer, strings.Repeat("z", pmdoc.MaxDocumentBytes)), writer.GetXmlFragment(fragmentName)
		return first, docspeer.Transact(writer, func(txn *crdt.Transaction) {
			write(txn, fragment)
			tooLarge(txn)
		})
	}()
	// The room renders its document at the first edit that lands, and keeps what it rendered.
	stranger := writerOf(808)
	other.sendSync(ygsync.EncodeUpdate(docspeer.Transact(stranger, typeParagraph(stranger, "Elsewhere."))))
	stranger.Destroy()
	if !waits {
		other.sendSync(ygsync.EncodeUpdate(first))
	}
	other.readTheAnswers("the paragraphs' answer")
	waitForLandedAppends(t, s, room)
	stored := make(chan error, 1)
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { stored <- err }
	for _, reader := range []*statusFramePage{page, other} {
		reader.lines, reader.doc = nil, newDocumentCopy()
		testcleanup.Add(t, reader.doc.Destroy)
	}
	before := settledHeap(t)

	page.sendSync(ygsync.EncodeUpdate(refused))
	if waits {
		page.awaitAnsweredZero(1, "the edit that waits")
		other.sendSync(ygsync.EncodeUpdate(first))
		other.readTheAnswers("the first paragraph's answer")
		if err := testwait.Receive(t, "the refusal of the edit that waited", stored); err != nil {
			t.Fatal(err)
		}
	} else {
		page.readToTheEnd("the refusal")
		requireRefusedUpdateClose(t, page, 1)
	}
	waitForLandedAppends(t, s, room)
	requirePageStillOpen(t, other)

	page.lines, other.lines = nil, nil
	held := heldHeap() - before
	t.Logf("%d bytes held after an edit of %d bytes was refused", held, len(refused))
	if pending := s.srv.GetDoc(room).PendingStats(); pending.Guarded != 0 {
		t.Fatalf("the refused edit still waits: %+v", pending)
	}
	runtime.KeepAlive(refused)
	runtime.KeepAlive(page)
	runtime.KeepAlive(other)
	return held
}

// settledHeap is heldHeap once the rooms that ended earlier have given their memory back.
func settledHeap(t *testing.T) int64 {
	t.Helper()
	held := heldHeap()
	testwait.Eventually(t, "the heap stops shrinking", func() bool {
		last := held
		held = heldHeap()
		return last-held < 16<<10
	})
	return held
}
