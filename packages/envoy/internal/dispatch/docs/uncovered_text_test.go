//go:build testhooks

package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	hidingClient  = 1401
	showingClient = 1402
)

func craftedLink(client, clock uint64, left crdt.ID, hrefBytes int) []byte {
	return craftedItemAfter(client, clock, left, formatContent, func(e *encoding.Encoder) {
		e.WriteVarString("link")
		e.WriteVarString(fmt.Sprintf(`{"href":"https://example.com/%s"}`, strings.Repeat("l", hrefBytes)))
	})
}

func craftedText(client, clock uint64, left crdt.ID, text string) []byte {
	return craftedItemAfter(client, clock, left, stringContent, func(e *encoding.Encoder) { e.WriteVarString(text) })
}

func craftedDeletion(id crdt.ID) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		for _, value := range []uint64{0, 1, uint64(id.Client), 1, id.Clock, 1} {
			e.WriteVarUint(value)
		}
	})
}

func TestTextThatAnEditMakesVisibleCountsAsItsOwn(t *testing.T) {
	t.Parallel()
	const start = 600_000
	hidden := func(clock uint64) crdt.ID { return crdt.ID{Client: hidingClient, Clock: clock} }
	shown := func(clock uint64) crdt.ID { return crdt.ID{Client: showingClient, Clock: clock} }
	linkAtTheEnd := func(t *testing.T, d *crdt.Doc, size int) []byte {
		return craftedLink(hidingClient, 0, lastTextID(editedText(t, d)), size)
	}
	linkUnderAnother := func(t *testing.T, d *crdt.Doc, size int) []byte {
		return mergedEdits(t, linkAtTheEnd(t, d, size), craftedLink(hidingClient, 1, hidden(0), 4))
	}
	letter := func(*testing.T, *crdt.Doc) []byte { return craftedText(showingClient, 0, hidden(0), "z") }
	for _, row := range []struct {
		name    string
		breaks  bool
		hides   func(t *testing.T, d *crdt.Doc, size int) []byte
		waiting []byte
		shows   func(t *testing.T, d *crdt.Doc) []byte
	}{
		{name: "a letter in a link around no text", hides: linkAtTheEnd, shows: letter},
		{name: "a letter in a link of a document that does not render", breaks: true, hides: linkAtTheEnd, shows: letter},
		{name: "a letter in place of the link over another link", hides: linkUnderAnother, shows: func(t *testing.T, _ *crdt.Doc) []byte {
			return mergedEdits(t, craftedText(showingClient, 0, hidden(1), "z"), craftedDeletion(hidden(1)))
		}},
		{name: "a letter in a link whose deletion came before it", hides: linkAtTheEnd, waiting: craftedDeletion(shown(0)),
			shows: func(t *testing.T, _ *crdt.Doc) []byte {
				return mergedEdits(t, craftedLink(showingClient, 0, hidden(0), 4), craftedText(showingClient, 1, shown(0), "z"))
			}},
		{name: "the link of an image that holds a link title",
			hides: func(t *testing.T, d *crdt.Doc, size int) []byte {
				paragraph := elementOfType(t, d.GetXmlFragment(fragmentName), "paragraph")
				return docspeer.Transact(d, func(tx *crdt.Transaction) {
					image := crdt.NewYXmlElement("image")
					paragraph.InsertElement(tx, paragraph.Len(), image)
					image.SetAttribute(tx, "src", "https://example.com/a.png")
					image.SetAttribute(tx, "linkTitle", strings.Repeat("t", size))
				})
			},
			shows: func(t *testing.T, d *crdt.Doc) []byte {
				image := elementOfType(t, d.GetXmlFragment(fragmentName), "image")
				return docspeer.Transact(d, func(tx *crdt.Transaction) { image.SetAttribute(tx, "link", "https://example.com") })
			}},
	} {
		for size, fits := range map[int]bool{440_000: true, 450_000: false} {
			t.Run(fmt.Sprintf("%s, %d bytes", row.name, size), func(t *testing.T) {
				t.Parallel()
				r := openSizeRoom(t, textOfBytes("", start), nil)
				page, other, reader := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
				requireSaved(t, other, "the bytes that the text does not show", row.hides(t, r.writer(t, hidingClient), size))
				if row.breaks {
					requireSaved(t, other, "a callout with no content", pageChild("", "callout")(t, r.writer(t, 1400)))
				}
				if row.waiting != nil {
					requireWaits(t, other, "the deletion of what is still to come", row.waiting)
				}
				edit := row.shows(t, r.writer(t, showingClient))
				if !fits {
					r.requireRefused(t, page, reader, row.name, "DOC_TOO_LARGE", edit, [][2]uint64{{showingClient, 0}})
					return
				}
				requireSaved(t, page, row.name, edit)
				if row.breaks {
					writer := r.writer(t, 1403)
					fragment := writer.GetXmlFragment(fragmentName)
					requireSaved(t, page, "the end of the callout", docspeer.Transact(writer, func(tx *crdt.Transaction) { fragment.Delete(tx, fragment.Len()-1, 1) }))
				}
				if got := len(r.text(t)) - start - size; got < 0 || got > 100 {
					t.Fatalf("the text is %d bytes longer than the %d before and the %d that the edit shows", got, start, size)
				}
				r.requireRefused(t, page, r.dial(t, currentPageCapabilities), "10,000 more characters", "DOC_TOO_LARGE",
					insertedText(t, r.writer(t, 1404), strings.Repeat("x", 10_000), nil), [][2]uint64{{1404, 0}})
			})
		}
	}
}

func TestAWaitingEditIsHeldToTheTextThatItMakesVisible(t *testing.T) {
	t.Parallel()
	for size, fits := range map[int]bool{440_000: true, 450_000: false} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", 600_000), nil)
			page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			last := lastTextID(editedText(t, r.writer(t, 1400)))
			requireSaved(t, other, "a link around no text", craftedLink(hidingClient, 0, last, size))
			answered := len(page.statuses)
			page.sendOwnEdit(craftedText(showingClient, 1, crdt.ID{Client: hidingClient}, "z"))
			page.awaitAnsweredZero(answered, "a letter in the link")
			requireSaved(t, other, "the edit before it", craftedItemInMarks(showingClient, stringContent, func(e *encoding.Encoder) { e.WriteVarString("x") }))
			if fits {
				page.readUntil("the answer once the letter is saved", func() bool { return page.statuses[len(page.statuses)-1] == 1 })
			} else {
				if !page.readUntilEndWithin(resyncWait) {
					t.Fatalf("the page of the letter is still open (statuses %v)", page.statuses)
				}
				requireSizeClose(t, page, "a letter in the link", "DOC_TOO_LARGE", [][2]uint64{{showingClient, 1}})
			}
			if got := len(r.text(t)); (got > 600_000) != fits {
				t.Fatalf("the text is %d bytes, want the link in it: %t", got, fits)
			}
		})
	}
}

func TestADeletionThatMakesTooMuchTextVisibleIsNotConfirmed(t *testing.T) {
	t.Parallel()
	const start = 600_000
	for size, fits := range map[int]bool{440_000: true, 450_000: false} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", start), nil)
			page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			hidden := func(clock uint64) crdt.ID { return crdt.ID{Client: hidingClient, Clock: clock} }
			requireSaved(t, other, "a letter in a link over another link", mergedEdits(t,
				craftedLink(hidingClient, 0, lastTextID(editedText(t, r.writer(t, 1400))), size),
				craftedLink(hidingClient, 1, hidden(0), 4), craftedText(hidingClient, 2, hidden(1), "z")))
			page.readUntil("the letter", func() bool { return page.doc.StateVector()[hidingClient] == 3 })
			before := r.text(t)

			answered := len(page.statuses)
			page.sendOwnEdit(craftedDeletion(hidden(1)))
			page.readUntil("the answer to the deletion", func() bool { return len(page.statuses) > answered })
			if fits {
				if got := len(r.text(t)) - start - size; page.statuses[answered] != 1 || got < 0 || got > 100 {
					t.Fatalf("the deletion was answered %d, and the text is %d bytes longer than what it shows", page.statuses[answered], got)
				}
				return
			}
			if page.statuses[answered] != 0 || page.ended != nil || r.text(t) != before {
				t.Fatalf("the deletion was answered %d (end %v) and left %d bytes, want 0 and the %d before", page.statuses[answered], page.ended, len(r.text(t)), len(before))
			}
			if lines := r.logs.Lines("is not confirmed, since the text that it makes visible"); strings.Count(lines, r.room) != 1 {
				t.Fatalf("the log of the deletion is %q", lines)
			}

			writer := r.writer(t, 1405)
			fragment := writer.GetXmlFragment(fragmentName)
			requireSaved(t, other, "the deletion of 11 paragraphs", docspeer.Transact(writer, func(tx *crdt.Transaction) { fragment.Delete(tx, 2, 11) }))
			again := dialStatusFramePage(t, r.url, r.room, writableStatusFramePage())
			again.doc = page.doc
			again.answerToken()
			again.handshake()
			if got := len(r.text(t)) - start - size + 11*fillerParagraph; again.statuses[0] != 1 || got < 0 || got > 100 {
				t.Fatalf("the deletion that came again was answered %d, and the text is %d bytes longer than what it shows", again.statuses[0], got)
			}
		})
	}
}

func TestALetterAtTheStartOfALinkThatShowsIsSavedPastTheLimit(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, textOfBytes("", pmdoc.MaxDocumentBytes), func(seed *crdt.Doc) {
		run := editedText(t, seed)
		seed.Transact(func(tx *crdt.Transaction) {
			run.Insert(tx, run.Len(), "shown", crdt.Attributes{"link": map[string]any{"href": "https://example.com/" + strings.Repeat("l", 4_000)}})
		})
	})
	var link crdt.ID
	editedText(t, r.writer(t, 1400)).EachTextItem(func(item crdt.TextItem) bool {
		if format, ok := item.Content.(*crdt.ContentFormat); ok && format.Val != nil {
			link = item.ID
		}
		return true
	})
	before := len(r.text(t))
	requireSaved(t, r.dial(t, currentPageCapabilities), "a letter before the text of the link", craftedText(showingClient, 0, link, "z"))
	r.requireTextBytes(t, "after the letter", before+1)
}
