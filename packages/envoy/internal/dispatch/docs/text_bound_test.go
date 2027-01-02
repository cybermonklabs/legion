//go:build testhooks

package docs

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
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

func TestTheRestOfASavedStartIsHeldToTheTextThatItsDeletionsMakeVisible(t *testing.T) {
	t.Parallel()
	const start = 600_000
	for size, fits := range map[int]bool{440_000: true, 450_000: false} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			t.Parallel()
			r := storeSizeRoom(t, textOfBytes("", start), nil)
			landingFails := &atomic.Bool{}
			landingFails.Store(true)
			r.service.pageCheckJudged = func(item crdt.InsertedItem) {
				if item.ID.Client == hidingClient && landingFails.Load() {
					panic("the check of the waiting message's landing")
				}
			}
			r.url = newTestServer(t, r.service).URL
			other, page := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			base := r.state()
			predecessor, unsent := typedPredecessor(t, r, 1400, "before"), typedPredecessor(t, r, 1407, "unsent")
			answered := len(other.statuses)
			other.sendSync(ygsync.EncodeUpdate(unknownDeleteRanges(maxWaitingDeletions)))
			other.awaitAnsweredZero(answered, "the deletions that fill the document's list")

			hidden := func(clock uint64) crdt.ID { return crdt.ID{Client: hidingClient, Clock: clock} }
			last := lastTextID(xmlTextWithPrefix(t, copyPageDocument(t, mergedEdits(t, base, predecessor), 1406).GetXmlFragment(fragmentName), "before"))
			link := mergedEdits(t, craftedLink(hidingClient, 0, last, size), craftedLink(hidingClient, 1, hidden(0), 4), craftedText(hidingClient, 2, hidden(1), "z"))
			requireWaits(t, other, "a letter in a link over another link", link)
			typedIn := func(writer *crdt.Doc, prefix, text string) []byte {
				run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), prefix)
				return docspeer.Transact(writer, func(tx *crdt.Transaction) { run.Insert(tx, 1, text, nil) })
			}
			waiting := typedIn(copyPageDocument(t, mergedEdits(t, base, unsent), 1408), "unsent", "w")
			requireWaits(t, other, "a letter in a text that nobody sent", waiting)

			writer := copyPageDocument(t, mergedEdits(t, base, predecessor, unsent, waiting), showingClient)
			first, rest := typedIn(writer, "before", "n"), typedIn(writer, "uwnsent", "i")
			message := mergedEdits(t, predecessor, link, waiting, first, rest, craftedDeletion(hidden(1)))
			requireWaits(t, page, "the message whose deletion has no room", message)
			waitForLandedAppends(t, r.service, r.room)
			requireUnfinishedMessage(t, r)
			if text := r.text(t); !strings.Contains(text, "bnefore") || strings.Contains(text, "bnefore[") {
				t.Fatalf("the message left %d bytes, want its start saved and the link still waiting", len(text))
			}

			landingFails.Store(false)
			requireSaved(t, other, "the letter in the link", link)
			requireWaits(t, page, "the message again", message)
			grown := len(r.text(t)) - start
			if fits {
				if grown < size || grown > size+200 {
					t.Fatalf("the text grew by %d bytes, want the %d that the deletion shows", grown, size)
				}
				requireSaved(t, other, "the text that was not sent", unsent)
				if text := r.text(t); !strings.Contains(text, "uiwnsent") {
					t.Fatal("the message's last letter did not land")
				}
				return
			}
			if page.ended != nil || grown > 200 {
				t.Fatalf("the page ended with %v, and the text grew by %d bytes, want the link out of it", page.ended, grown)
			}
			if lines := r.logs.Lines("is not confirmed, since the text that it makes visible"); !strings.Contains(lines, r.room) {
				t.Fatalf("the log of the deletion is %q", lines)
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

func TestAnEditIsHeldToTheTextThatItLeaves(t *testing.T) {
	t.Parallel()
	const typing = 1300
	hidden := func(clock uint64) crdt.ID { return crdt.ID{Client: hidingClient, Clock: clock} }
	typed := func(clock uint64) crdt.ID { return crdt.ID{Client: typing, Clock: clock} }
	address := func(size int) string { return "https://example.com/" + strings.Repeat("l", size) }
	link := func(size int) crdt.Attributes { return crdt.Attributes{"link": map[string]any{"href": address(size)}} }
	letter := func(left crdt.ID) func(*testing.T, *crdt.Doc, int) []byte {
		return func(*testing.T, *crdt.Doc, int) []byte { return craftedText(typing, 0, left, "z") }
	}
	mark := func(clock uint64, left crdt.ID, key, value string) []byte {
		return craftedItemAfter(typing, clock, left, formatContent, func(e *encoding.Encoder) { e.WriteVarString(key); e.WriteVarString(value) })
	}
	linkThen := func(kind byte, content func(*encoding.Encoder)) func(*testing.T, *crdt.Doc, int) []byte {
		return func(t *testing.T, d *crdt.Doc, size int) []byte {
			return mergedEdits(t, craftedLink(hidingClient, 0, lastTextID(editedText(t, d)), size),
				craftedItemAfter(hidingClient, 1, hidden(0), kind, content))
		}
	}
	linked := func(text func(size int) string) func(*testing.T, *crdt.Doc, int) []byte {
		return func(t *testing.T, d *crdt.Doc, size int) []byte {
			return mergedEdits(t, craftedLink(hidingClient, 0, lastTextID(editedText(t, d)), size), craftedText(hidingClient, 1, hidden(0), text(size)))
		}
	}
	quoted := func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) *crdt.YXmlElement {
		quote := crdt.NewYXmlElement("blockquote")
		fragment.InsertElement(tx, 0, quote)
		for range 19 {
			inner := crdt.NewYXmlElement("blockquote")
			quote.InsertElement(tx, 0, inner)
			quote = inner
		}
		return quote
	}
	code := func(d *crdt.Doc, text string) []byte {
		fragment := d.GetXmlFragment(fragmentName)
		return docspeer.Transact(d, func(tx *crdt.Transaction) {
			block, run := crdt.NewYXmlElement("code_block"), crdt.NewYXmlText()
			quoted(tx, fragment).InsertElement(tx, 0, block)
			block.InsertText(tx, 0, run)
			run.Insert(tx, 0, text, nil)
		})
	}
	references := func(size int) string { return strings.Repeat("[^a]", size) }
	definition := func(_ *testing.T, d *crdt.Doc, _ int) []byte {
		fragment := d.GetXmlFragment(fragmentName)
		return docspeer.Transact(d, func(tx *crdt.Transaction) {
			footnote, paragraph, run := crdt.NewYXmlElement("footnote_definition"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
			fragment.InsertElement(tx, fragment.Len(), footnote)
			footnote.SetAttribute(tx, "label", "a")
			footnote.InsertElement(tx, 0, paragraph)
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, "note", nil)
		})
	}
	tableRow := func(tx *crdt.Transaction, table *crdt.YXmlElement, rowType, cellType string) {
		row, cell := crdt.NewYXmlElement(rowType), crdt.NewYXmlElement(cellType)
		table.InsertElement(tx, table.Len(), row)
		row.InsertElement(tx, 0, cell)
		cell.InsertElement(tx, 0, crdt.NewYXmlElement("paragraph"))
	}
	for _, row := range []struct {
		name         string
		fits, tooBig int
		first, edit  func(*testing.T, *crdt.Doc, int) []byte
	}{
		{"a letter after a value that the text does not show", 400_000, 800_000,
			linkThen(8, func(e *encoding.Encoder) { e.WriteVarUint(1); e.WriteAny("x") }), letter(hidden(1))},
		{"a letter after an empty embed", 400_000, 800_000,
			linkThen(5, func(e *encoding.Encoder) { e.WriteVarString(`""`) }), letter(hidden(1))},
		{"a letter after bytes in the text", 400_000, 800_000,
			linkThen(3, func(e *encoding.Encoder) { e.WriteVarBytes([]byte("x")) }), letter(hidden(1))},
		{"an end of a link before the same link opens again", 200_000, 400_000, func(t *testing.T, d *crdt.Doc, size int) []byte {
			return mergedEdits(t, linked(func(int) string { return "a" })(t, d, size), craftedLink(hidingClient, 2, hidden(1), size), craftedText(hidingClient, 3, hidden(2), "b"))
		}, func(t *testing.T, _ *crdt.Doc, _ int) []byte {
			return mergedEdits(t, mark(0, hidden(1), "link", "null"), craftedText(typing, 1, typed(0), "z"))
		}},
		{"a small link of another key inside a link", 200_000, 400_000, linked(func(int) string { return strings.Repeat("a", 100) }),
			func(t *testing.T, _ *crdt.Doc, _ int) []byte {
				return mergedEdits(t, mark(0, hidden(4), "link--abcdefgh", `{"href":"0"}`), craftedText(typing, 1, typed(0), "z"), mark(2, typed(1), "link--abcdefgh", "null"))
			}},
		{"a letter in an address that links to itself", 200_000, 400_000, linked(address), letter(hidden(100))},
		{"the deletion of a letter in an address that links to itself", 200_000, 400_000, linked(address),
			func(*testing.T, *crdt.Doc, int) []byte { return craftedDeletion(hidden(100)) }},
		{"a line break between two texts of one link", 200_000, 400_000, func(t *testing.T, d *crdt.Doc, size int) []byte {
			paragraph := elementOfType(t, d.GetXmlFragment(fragmentName), "paragraph")
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				for range 2 {
					run := crdt.NewYXmlText()
					paragraph.InsertText(tx, paragraph.Len(), run)
					run.Insert(tx, 0, "a", link(size))
				}
			})
		}, func(t *testing.T, d *crdt.Doc, _ int) []byte {
			paragraph := elementOfType(t, d.GetXmlFragment(fragmentName), "paragraph")
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				paragraph.InsertElement(tx, paragraph.Len()-1, crdt.NewYXmlElement("hardbreak"))
			})
		}},
		{"a pasted link with ten small links in it", 20_000, 100_000, nil, func(_ *testing.T, d *crdt.Doc, size int) []byte {
			fragment := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				paragraph, run := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
				fragment.InsertElement(tx, 0, paragraph)
				paragraph.InsertText(tx, 0, run)
				run.Insert(tx, 0, strings.Repeat("ab", 10), link(size))
				for at := range 10 {
					run.Format(tx, 2*at, 1, crdt.Attributes{"link--abcdefgh": map[string]any{"href": "https://example.com"}})
				}
			})
		}},
		{"a pasted code block in 20 quotes", 10_000, 30_000, nil, func(_ *testing.T, d *crdt.Doc, size int) []byte {
			return code(d, strings.Repeat("\n", size))
		}},
		{"lines in a code block that stands in 20 quotes", 10_000, 30_000, func(_ *testing.T, d *crdt.Doc, _ int) []byte {
			return code(d, "code")
		}, func(t *testing.T, d *crdt.Doc, size int) []byte {
			run := elementOfType(t, d.GetXmlFragment(fragmentName), "code_block").Children()[0].(*crdt.YXmlText)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { run.Insert(tx, 2, strings.Repeat("\n", size), nil) })
		}},
		{"text of which each character is escaped", 300_000, 500_000, nil, func(t *testing.T, d *crdt.Doc, size int) []byte {
			return insertedText(t, d, strings.Repeat("*", size), nil)
		}},
		{"a footnote that makes each text like its reference an escape", 100_000, 180_000, func(t *testing.T, d *crdt.Doc, size int) []byte {
			return insertedText(t, d, references(size), nil)
		}, definition},
		{"a pasted paragraph of texts like the reference of a footnote", 100_000, 180_000, definition, func(_ *testing.T, d *crdt.Doc, size int) []byte {
			fragment := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { insertTypedParagraph(tx, fragment, 1, "pasted", references(size)) })
		}},
		{"a cell that spans each row of a table", 1_000, 9_000, func(_ *testing.T, d *crdt.Doc, size int) []byte {
			fragment := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				table := crdt.NewYXmlElement("table")
				fragment.InsertElement(tx, 0, table)
				tableRow(tx, table, "table_header_row", "table_header")
				for range size {
					tableRow(tx, table, "table_row", "table_cell")
				}
				insertTypedParagraph(tx, fragment, 1, "filler", strings.Repeat("a", 550_000))
			})
		}, func(t *testing.T, d *crdt.Doc, size int) []byte {
			firstRow := elementOfType(t, d.GetXmlFragment(fragmentName), "table").Children()[1].(*crdt.YXmlElement)
			cell := firstRow.Children()[0].(*crdt.YXmlElement)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				cell.SetAttributeValue(tx, "colspan", 11)
				cell.SetAttributeValue(tx, "rowspan", size)
			})
		}},
		{"a link over each paragraph", 1_500, 3_000, nil, func(_ *testing.T, d *crdt.Doc, size int) []byte {
			paragraphs := d.GetXmlFragment(fragmentName).Children()
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				for _, paragraph := range paragraphs {
					run := paragraph.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
					run.Format(tx, 0, run.Len(), link(size))
				}
			})
		}},
		{"bold in place of a link over a link that no text shows", 400_000, 800_000, func(t *testing.T, d *crdt.Doc, size int) []byte {
			return mergedEdits(t, craftedLink(hidingClient, 0, lastTextID(editedText(t, d)), size), craftedLink(hidingClient, 1, hidden(0), 4), craftedText(hidingClient, 2, hidden(1), "b"))
		}, func(t *testing.T, _ *crdt.Doc, _ int) []byte {
			return mergedEdits(t, mark(0, hidden(1), "strong", "{}"), craftedText(typing, 1, typed(0), "z"), craftedDeletion(hidden(1)))
		}},
	} {
		for size, fits := range map[int]bool{row.fits: true, row.tooBig: false} {
			t.Run(fmt.Sprintf("%s, %d bytes", row.name, size), func(t *testing.T) {
				t.Parallel()
				state := stateOfText(t, textOfBytes("", 300_000))
				live, judge := liveSizeJudge(t, state)
				apply := func(client crdt.ClientID, edit func(*testing.T, *crdt.Doc, int) []byte) error {
					return applyFromPage(t, live, judge, edit(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), client), size))
				}
				if err := apply(typing+1, func(t *testing.T, d *crdt.Doc, _ int) []byte { return insertedText(t, d, "y", nil) }); err != nil {
					t.Fatal(err)
				}
				if row.first != nil {
					if err := apply(hidingClient, row.first); err != nil {
						t.Fatal(err)
					}
				}
				before := judge.textBytes()
				err := apply(typing, row.edit)
				after := judge.textBytes()
				if fits && (err != nil || after > pmdoc.MaxDocumentBytes) {
					t.Fatalf("the edit took the text from %d bytes to %d: %v, want it saved within %d", before, after, err, pmdoc.MaxDocumentBytes)
				}
				if !fits && (err == nil || after != before) {
					t.Fatalf("the edit took the text from %d bytes to %d: %v, want it refused", before, after, err)
				}
			})
		}
	}
}
