//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	currentPageCapabilities  = contracts.WebCapabilityDocumentDelete + "," + contracts.WebCapabilityDocumentTooLarge
	previousPageCapabilities = contracts.WebCapabilityDocumentDelete

	fillerParagraph = 1001
	typedParagraphs = 100
	typedBytes      = 1700
)

func textOfBytes(opening string, size int) string {
	paragraph := strings.Repeat("word ", 199) + "word\n\n"
	var text strings.Builder
	text.WriteString(opening)
	for text.Len()+2*len(paragraph) <= size {
		text.WriteString(paragraph)
	}
	text.WriteString(strings.Repeat("w", size-text.Len()-1))
	text.WriteString("\n")
	return text.String()
}

func authorMark(id string) crdt.Attributes {
	return crdt.Attributes{"proofAuthored": map[string]any{"id": id, "by": "user:alice"}}
}

func insertTypedParagraph(tx *crdt.Transaction, fragment *crdt.YXmlFragment, at int, id, text string) {
	paragraph := crdt.NewYXmlElement("paragraph")
	fragment.InsertElement(tx, at, paragraph)
	paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, id)
	run := crdt.NewYXmlText()
	paragraph.InsertText(tx, 0, run)
	run.Insert(tx, 0, text, authorMark("mark-"+id))
}

func insertTypedParagraphs(tx *crdt.Transaction, fragment *crdt.YXmlFragment, at int) {
	for index := range typedParagraphs {
		insertTypedParagraph(tx, fragment, at+index, fmt.Sprintf("typed-%03d", index), fmt.Sprintf("Typed line %03d.", index))
	}
}

type sizeRoom struct {
	service *Service
	room    string
	url     string
	logs    *storetest.LockedLog
}

func openSizeRoom(t *testing.T, markdown string, shape func(*crdt.Doc)) sizeRoom {
	t.Helper()
	room := storeSizeRoom(t, markdown, shape)
	room.url = newTestServer(t, room.service).URL
	return room
}

func stateOfText(t *testing.T, markdown string) []byte {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	state, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func storeSizeRoom(t *testing.T, markdown string, shape func(*crdt.Doc)) sizeRoom {
	t.Helper()
	update := stateOfText(t, markdown)
	if shape != nil {
		seed := copyPageDocument(t, update, 801)
		shape(seed)
		update = crdt.EncodeStateAsUpdateV1(seed, nil)
	}
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, update)
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	return sizeRoom{service: service, room: room, logs: logs}
}

func (r sizeRoom) dial(t *testing.T, capabilities string) *statusFramePage {
	t.Helper()
	query := writableStatusFramePage()
	query.Set(contracts.WebCapabilitiesParam, capabilities)
	page := dialStatusFramePage(t, r.url, r.room, query)
	page.answerToken()
	page.handshake()
	return page
}

func (r sizeRoom) state() []byte {
	return crdt.EncodeStateAsUpdateV1(r.service.srv.GetDoc(r.room), nil)
}

func (r sizeRoom) writer(t *testing.T, client crdt.ClientID) *crdt.Doc {
	t.Helper()
	if r.service.srv.GetDoc(r.room) == nil {
		if err := r.service.warmLiveDocument(context.Background(), r.room); err != nil {
			t.Fatal(err)
		}
	}
	doc := newDocumentCopy(crdt.WithClientID(client), crdt.WithGC(false))
	testcleanup.Add(t, doc.Destroy)
	if err := decodeStoredState(doc, r.state()); err != nil {
		t.Fatal(err)
	}
	return doc
}

func (r sizeRoom) text(t *testing.T) string {
	t.Helper()
	text, err := r.service.Text(context.Background(), r.room)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func (r sizeRoom) requireTextBytes(t *testing.T, when string, want int) {
	t.Helper()
	if got := len(r.text(t)); got != want {
		t.Fatalf("%s the text is %d bytes, want %d", when, got, want)
	}
}

func requireSaved(t *testing.T, page *statusFramePage, what string, update []byte) {
	t.Helper()
	requireAnswer(t, page, what, update, 1)
}

func requireWaits(t *testing.T, page *statusFramePage, what string, update []byte) {
	t.Helper()
	requireAnswer(t, page, what, update, 0)
}

func requireAnswer(t *testing.T, page *statusFramePage, what string, update []byte, want uint64) {
	t.Helper()
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(update))
	page.readUntil("the answer to "+what, func() bool { return len(page.statuses) > answered })
	if page.statuses[answered] != want {
		t.Fatalf("%s was answered %d, want %d", what, page.statuses[answered], want)
	}
}

func requireSizeClose(t *testing.T, page *statusFramePage, what, reason string, pairs [][2]uint64) {
	t.Helper()
	closed, framed := page.closeFrame()
	if !framed || closed.Code != 4413 || closed.Text != reason {
		t.Fatalf("the page that sent %s ended with %v, want the close 4413 %s", what, page.ended, reason)
	}
	got, _, _ := pageRefusalMessages(t, page.lines)
	if !reflect.DeepEqual(got, pairs) {
		t.Fatalf("the refusal of %s names %v, want %v", what, got, pairs)
	}
}

func (r sizeRoom) requireRefused(t *testing.T, page, other *statusFramePage, what, reason string, update []byte, pairs [][2]uint64) {
	t.Helper()
	ctx := context.Background()
	waitForLandedAppends(t, r.service, r.room)
	before, rows := r.state(), storedRows(t, r.service.store, r.room)
	text, textErr := r.service.Text(ctx, r.room)
	readDocument := func() {
		step2s := other.step2s
		other.sendSync(ygsync.EncodeSyncStep1(other.doc))
		other.readUntil("the other page's read of the document", func() bool { return other.step2s > step2s })
	}
	readDocument()
	updates, answered := other.updates, len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(update))
	page.readUntil("the answer to "+what, func() bool { return page.ended != nil || len(page.statuses) > answered })
	if len(page.statuses) > answered && page.statuses[answered] == 1 {
		t.Fatalf("%s was saved, want it refused for its size", what)
	}
	if !page.readUntilWithin(resyncWait, func() bool { return page.ended != nil }) {
		t.Fatalf("%s was answered %v and its page left open, want it refused for its size", what, page.statuses[answered:])
	}
	requireSizeClose(t, page, what, reason, pairs)

	waitForLandedAppends(t, r.service, r.room)
	if !bytes.Equal(before, r.state()) {
		t.Fatalf("%s was refused and changed the document", what)
	}
	requireRowsAsStored(t, r.service.store, r.room, rows)
	if after, err := r.service.Text(ctx, r.room); after != text || (err == nil) != (textErr == nil) {
		t.Fatalf("%s was refused and changed the text from %d bytes (%v) to %d (%v)", what, len(text), textErr, len(after), err)
	}
	readDocument()
	if other.updates != updates {
		t.Fatalf("%s was refused and reached the other page", what)
	}
}

func editedText(t *testing.T, doc *crdt.Doc) *crdt.YXmlText {
	t.Helper()
	return firstPageText(t, elementOfType(t, doc.GetXmlFragment(fragmentName), "paragraph"))
}

func insertedText(t *testing.T, doc *crdt.Doc, text string, marks crdt.Attributes) []byte {
	t.Helper()
	run := editedText(t, doc)
	return docspeer.Transact(doc, func(tx *crdt.Transaction) { run.Insert(tx, 0, text, marks) })
}

const (
	deletedContent     = 1
	binaryContent      = 3
	stringContent      = 4
	formatContent      = 6
	typeContent        = 7
	anyContent         = 8
	jsonContent        = 2
	subdocumentContent = 9
	hasKey             = 0x20

	xmlElementType = 3
	xmlHookType    = 5
	xmlTextType    = 6
)

func craftedItem(client, clock uint64, kind byte, place, content func(*encoding.Encoder)) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarUint(1)
		e.WriteVarUint(client)
		e.WriteVarUint(clock)
		e.WriteUint8(kind)
		place(e)
		content(e)
		e.WriteVarUint(0)
	})
}

func craftedItemAfter(client, clock uint64, left crdt.ID, kind byte, content func(*encoding.Encoder)) []byte {
	const hasLeft = 0x80
	return craftedItem(client, clock, kind|hasLeft, func(e *encoding.Encoder) {
		e.WriteVarUint(uint64(left.Client))
		e.WriteVarUint(left.Clock)
	}, content)
}

func craftedItemInMarks(client uint64, kind byte, content func(*encoding.Encoder)) []byte {
	return craftedItem(client, 0, kind, func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarString(marksMapName)
	}, content)
}

func writeSubdocument(e *encoding.Encoder) {
	e.WriteVarString("inner")
	e.WriteAny(map[string]any{})
}

func setNoteBehindAnEarlierValue(t *testing.T, doc *crdt.Doc, client uint64, earlier string) []byte {
	t.Helper()
	paragraph := elementOfType(t, doc.GetXmlFragment(fragmentName), "paragraph")
	first := docspeer.Transact(doc, func(tx *crdt.Transaction) { paragraph.SetAttribute(tx, "note", "a") })
	update := mergedEdits(t, first, craftedItemAfter(client, 1, crdt.ID{Client: crdt.ClientID(client)}, anyContent, func(e *encoding.Encoder) {
		e.WriteVarUint(2)
		e.WriteAny(earlier)
		e.WriteAny("b")
	}))
	if err := decodeStoredState(doc, update); err != nil {
		t.Fatal(err)
	}
	if value, _ := paragraph.GetAttributeValue("note"); value != "b" {
		t.Fatalf("the crafted entry reads as a value of %T, want its last value", value)
	}
	return update
}

func lastTextID(text *crdt.YXmlText) crdt.ID {
	var last crdt.ID
	text.EachTextItem(func(item crdt.TextItem) bool {
		last = crdt.ID{Client: item.ID.Client, Clock: item.ID.Clock + item.Len - 1}
		return true
	})
	return last
}

func TestAPageEditThatPassesTheSizeLimitIsRefusedWithNoEffect(t *testing.T) {
	t.Parallel()
	const start, large, smallMark = 1_047_000, 1_100_000, 980
	r := openSizeRoom(t, textOfBytes("---\ntitle: One\n---\n\n```go\ncode\n```\n\n", start), nil)
	other := r.dial(t, currentPageCapabilities)
	r.requireTextBytes(t, "before the edits", start)
	for index, row := range []struct {
		name         string
		change       func(*testing.T, *crdt.Doc, uint64) []byte
		capabilities string
		reason       string
		wire         int
	}{
		{name: "4,096 characters", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			return insertedText(t, d, strings.Repeat("x", 4096), nil)
		}},
		{name: "4,096 characters from a page of the previous release", capabilities: previousPageCapabilities, reason: "DOC_UPDATE_REFUSED",
			change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
				return insertedText(t, d, strings.Repeat("x", 4096), nil)
			}},
		{name: "20 new paragraphs of 200 characters", change: func(_ *testing.T, d *crdt.Doc, _ uint64) []byte {
			fragment := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				for paragraph := range 20 {
					insertTypedParagraph(tx, fragment, 1, fmt.Sprintf("new-%d", paragraph), strings.Repeat("p", 200))
				}
			})
		}},
		{name: "a code language of 4,096 characters", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			code := elementOfType(t, d.GetXmlFragment(fragmentName), "code_block")
			return docspeer.Transact(d, func(tx *crdt.Transaction) { code.SetAttribute(tx, "language", strings.Repeat("g", 4096)) })
		}},
		{name: "three edits of 900 characters in one message", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			var edits [][]byte
			for range 3 {
				edits = append(edits, insertedText(t, d, strings.Repeat("o", 900), nil))
			}
			return mergedEdits(t, edits...)
		}},
		{name: "1,100,000 binary bytes in a paragraph", change: func(t *testing.T, d *crdt.Doc, client uint64) []byte {
			return craftedItemAfter(client, 0, lastTextID(editedText(t, d)), binaryContent, func(e *encoding.Encoder) { e.WriteVarBytes(make([]byte, large)) })
		}},
		{name: "an author mark of 1,100,000 bytes", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			run := editedText(t, d)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { run.Format(tx, 0, 4, authorMark(strings.Repeat("m", large))) })
		}},
		{name: "author marks of 1,100,000 bytes, all different", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			run := editedText(t, d)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				for index := range large / smallMark {
					run.Insert(tx, 0, "m", authorMark(fmt.Sprintf("%0*d", smallMark, index)))
				}
			})
		}},
		{name: "two author marks with a list in each, whose copies pass 1 MiB", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			run := editedText(t, d)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				for index := range large / smallMark {
					author := []any{strings.Repeat([]string{"l", "m"}[index%2], smallMark)}
					run.Insert(tx, 0, "m", crdt.Attributes{"proofAuthored": map[string]any{"by": author}})
				}
			})
		}},
		{name: "a link that holds 1,100,000 bytes the text does not show", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			run := editedText(t, d)
			link := map[string]any{"href": "https://example.com", "note": strings.Repeat("l", large)}
			return docspeer.Transact(d, func(tx *crdt.Transaction) { run.Format(tx, 0, 4, crdt.Attributes{"link": link}) })
		}},
		{name: "a link of 1,100,000 bytes around no text", change: func(t *testing.T, d *crdt.Doc, client uint64) []byte {
			href, err := json.Marshal(map[string]string{"href": "https://example.com/" + strings.Repeat("l", large)})
			if err != nil {
				t.Fatal(err)
			}
			mark := func(value string) func(*encoding.Encoder) {
				return func(e *encoding.Encoder) {
					e.WriteVarString("link")
					e.WriteVarString(value)
				}
			}
			return mergedEdits(t,
				craftedItemAfter(client, 0, lastTextID(editedText(t, d)), formatContent, mark(string(href))),
				craftedItemAfter(client, 1, crdt.ID{Client: crdt.ClientID(client)}, formatContent, mark("null")))
		}},
		{name: "1,100,000 bytes in an attribute the text does not show", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			paragraph := elementOfType(t, d.GetXmlFragment(fragmentName), "paragraph")
			return docspeer.Transact(d, func(tx *crdt.Transaction) { paragraph.SetAttribute(tx, "note", strings.Repeat("n", large)) })
		}},
		{name: "1,100,000 bytes before the last value of an attribute", change: func(t *testing.T, d *crdt.Doc, client uint64) []byte {
			return setNoteBehindAnEarlierValue(t, d, client, strings.Repeat("v", large))
		}},
		{name: "200,000 control characters before the last value of an attribute", wire: 1 << 20,
			change: func(t *testing.T, d *crdt.Doc, client uint64) []byte {
				return setNoteBehindAnEarlierValue(t, d, client, strings.Repeat("\x01", 200_000))
			}},
		{name: "a value of 200,000 control characters in the root of the marks", wire: 1 << 20,
			change: func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
				return craftedItemInMarks(client, anyContent, func(e *encoding.Encoder) {
					e.WriteVarUint(1)
					e.WriteAny(strings.Repeat("\x01", 200_000))
				})
			}},
		{name: "an element in the root of the marks with a name of 1,100,000 bytes", change: func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
			return craftedItemInMarks(client, typeContent, func(e *encoding.Encoder) {
				e.WriteUint8(xmlElementType)
				e.WriteVarString(strings.Repeat("e", large))
			})
		}},
		{name: "a hook in the root of the marks with a name of 1,100,000 bytes", change: func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
			return craftedItemInMarks(client, typeContent, func(e *encoding.Encoder) {
				e.WriteUint8(xmlHookType)
				e.WriteVarString(strings.Repeat("h", large))
			})
		}},
		{name: "a deleted entry of the marks with a key of 1,100,000 bytes", change: func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
			return craftedItem(client, 0, deletedContent|hasKey, func(e *encoding.Encoder) {
				e.WriteVarUint(1)
				e.WriteVarString(marksMapName)
				e.WriteVarString(strings.Repeat("k", large))
			}, func(e *encoding.Encoder) { e.WriteVarUint(1) })
		}},
		{name: "two ends of an author mark with a key of 600,000 bytes", change: func(t *testing.T, d *crdt.Doc, client uint64) []byte {
			end := func(e *encoding.Encoder) {
				e.WriteVarString("proofAuthored--" + strings.Repeat("k", 600_000))
				e.WriteVarString("null")
			}
			return mergedEdits(t, craftedItemAfter(client, 0, lastTextID(editedText(t, d)), formatContent, end),
				craftedItemAfter(client, 1, crdt.ID{Client: crdt.ClientID(client)}, formatContent, end))
		}},
		{name: "1,100,000 bytes in the link title of an image without a link", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			paragraph := elementOfType(t, d.GetXmlFragment(fragmentName), "paragraph")
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				image := crdt.NewYXmlElement("image")
				paragraph.InsertElement(tx, paragraph.Len(), image)
				image.SetAttribute(tx, "src", "https://example.com/a.png")
				image.SetAttribute(tx, "linkTitle", strings.Repeat("t", large))
			})
		}},
		{name: "1,100,000 bytes in the title of a link in the front matter", change: func(t *testing.T, d *crdt.Doc, _ uint64) []byte {
			run := elementOfType(t, d.GetXmlFragment(fragmentName), "frontmatter").Children()[0].(*crdt.YXmlText)
			link := crdt.Attributes{"link": map[string]any{"href": "https://example.com", "title": strings.Repeat("t", large)}}
			return docspeer.Transact(d, func(tx *crdt.Transaction) { run.Format(tx, 0, len("title"), link) })
		}},
		{name: "1,100,000 bytes in the root of the marks", change: func(_ *testing.T, d *crdt.Doc, _ uint64) []byte {
			root := d.GetText(marksMapName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { root.Insert(tx, 0, strings.Repeat("r", large), nil) })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := crdt.ClientID(810 + index)
			update := row.change(t, r.writer(t, client), uint64(client))
			if row.wire > 0 && len(update) > row.wire {
				t.Fatalf("the edit takes %d bytes to send, want at most %d", len(update), row.wire)
			}
			control := r.writer(t, 809)
			if err := decodeStoredState(control, update); err != nil || control.PendingStats().Items > 0 {
				t.Fatalf("the fixture without the limit: %v, pending %+v", err, control.PendingStats())
			}
			capabilities, reason := row.capabilities, row.reason
			if capabilities == "" {
				capabilities, reason = currentPageCapabilities, "DOC_TOO_LARGE"
			}
			r.requireRefused(t, r.dial(t, capabilities), other, row.name, reason, update, [][2]uint64{{uint64(client), 0}})
		})
	}
	if lines := r.logs.Lines("Proof schema never admits"); lines != "" {
		t.Fatalf("a refusal for size is logged as one of the schema: %s", lines)
	}
}

func TestAPageEditThatDoesNotLengthenTheTextIsSavedNearAndPastTheLimit(t *testing.T) {
	t.Parallel()
	for _, start := range []int{1_047_000, 1_200_000} {
		t.Run(fmt.Sprint(start), func(t *testing.T) {
			t.Parallel()
			opening := strings.Repeat("a", 10_000) + "\n\n"
			r := openSizeRoom(t, textOfBytes(opening, start-typedBytes), func(seed *crdt.Doc) {
				fragment := seed.GetXmlFragment(fragmentName)
				seed.Transact(func(tx *crdt.Transaction) { insertTypedParagraphs(tx, fragment, fragment.Len()) })
			})
			page := r.dial(t, currentPageCapabilities)
			r.requireTextBytes(t, "before the edits", start)
			original := r.text(t)

			if start < 1<<20 {
				writer := r.writer(t, 830)
				fragment := writer.GetXmlFragment(fragmentName)
				undo := crdt.NewUndoManager(writer, []crdt.SharedType{fragment})
				testcleanup.Add(t, undo.Destroy)
				requireSaved(t, page, "the deletion of 100 typed paragraphs", docspeer.Transact(writer, func(tx *crdt.Transaction) {
					fragment.Delete(tx, fragment.Len()-typedParagraphs, typedParagraphs)
				}))
				r.requireTextBytes(t, "after the deletion", start-typedBytes)
				var undone [][]byte
				stop := writer.OnUpdate(func(update []byte, _ any) { undone = append(undone, bytes.Clone(update)) })
				if !undo.Undo() {
					t.Fatal("the page had nothing to undo")
				}
				stop()
				requireSaved(t, page, "the undo of that deletion", mergedEdits(t, undone...))
				if r.text(t) != original {
					t.Fatal("the undo did not give the text back")
				}
			} else {
				writer := r.writer(t, 831)
				fragment := writer.GetXmlFragment(fragmentName)
				requireSaved(t, page, "the move of 100 typed paragraphs", docspeer.Transact(writer, func(tx *crdt.Transaction) {
					fragment.Delete(tx, fragment.Len()-typedParagraphs, typedParagraphs)
					insertTypedParagraphs(tx, fragment, 1)
				}))
				r.requireTextBytes(t, "after the move", start)
				if !strings.HasPrefix(r.text(t), opening+"Typed line 000.\n") {
					t.Fatal("the paragraphs did not move")
				}
			}

			writer := r.writer(t, 832)
			run := editedText(t, writer)
			requireSaved(t, page, "a paste deleted before it was sent", mergedEdits(t,
				docspeer.Transact(writer, func(tx *crdt.Transaction) { run.Insert(tx, 0, strings.Repeat("d", 4096), nil) }),
				docspeer.Transact(writer, func(tx *crdt.Transaction) { run.Delete(tx, 0, 4096) })))
			r.requireTextBytes(t, "after the deleted paste", start)

			requireSaved(t, page, "9,000 characters in place of 10,000", docspeer.Transact(writer, func(tx *crdt.Transaction) {
				run.Delete(tx, 0, 10_000)
				run.Insert(tx, 0, strings.Repeat("b", 9_000), nil)
			}))
			r.requireTextBytes(t, "after the replacement", start-1_000)

			fragment := writer.GetXmlFragment(fragmentName)
			requireSaved(t, page, "the deletion of a paragraph", docspeer.Transact(writer, func(tx *crdt.Transaction) {
				fragment.Delete(tx, fragment.Len()/2+typedParagraphs, 1)
			}))
			r.requireTextBytes(t, "after the deletion of a paragraph", start-1_000-fillerParagraph)
		})
	}
}

func TestSmallPageEditsAreSavedUntil64KiBPastTheLimit(t *testing.T) {
	t.Parallel()
	const start = 1_111_287
	r := openSizeRoom(t, textOfBytes("", start), nil)
	page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	r.requireTextBytes(t, "before the edits", start)
	r.requireRefused(t, r.dial(t, currentPageCapabilities), other, "1,025 characters", "DOC_TOO_LARGE",
		insertedText(t, r.writer(t, 840), strings.Repeat("s", 1025), nil), [][2]uint64{{840, 0}})

	writer := r.writer(t, 841)
	want := start
	for index, size := range []int{1024, 900, 900, 900} {
		mark := authorMark(fmt.Sprintf("typed-%d", index))
		requireSaved(t, page, fmt.Sprintf("typed edit %d", index), insertedText(t, writer, strings.Repeat("s", size), mark))
		want += size
	}
	r.requireTextBytes(t, "after the typed edits", want)
	from := writer.StateVector()[841]
	r.requireRefused(t, page, other, "900 characters past 64 KiB over the limit", "DOC_TOO_LARGE",
		insertedText(t, writer, strings.Repeat("s", 900), authorMark("typed-last")), [][2]uint64{{841, from}})

	next := r.writer(t, 842)
	fragment := next.GetXmlFragment(fragmentName)
	requireSaved(t, r.dial(t, currentPageCapabilities), "a deletion after the refusal", docspeer.Transact(next, func(tx *crdt.Transaction) { fragment.Delete(tx, 1, 1) }))
	r.requireTextBytes(t, "after the deletion", want-fillerParagraph)
}

func TestAPageThatSendsItsWholeDocumentAgainIsSavedPastTheLimit(t *testing.T) {
	t.Parallel()
	const start = 1_110_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	page := r.dial(t, currentPageCapabilities)
	writer := r.writer(t, 850)
	insertedText(t, writer, "s", nil)
	state := crdt.EncodeStateAsUpdateV1(writer, nil)
	if len(state) <= 1<<20 {
		t.Fatalf("the document sent again is %d bytes, want more than the limit", len(state))
	}
	requireSaved(t, page, "the whole document with one new character", state)
	r.requireTextBytes(t, "after the document came again", start+1)
}

func lastBlockReplacedByText(t *testing.T, writer *crdt.Doc, characters int) []byte {
	t.Helper()
	fragment, run := writer.GetXmlFragment(fragmentName), editedText(t, writer)
	return docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.Delete(tx, fragment.Len()-1, 1)
		run.Insert(tx, 0, strings.Repeat("s", characters), nil)
	})
}

func TestATextThatDoesNotRenderKeepsItsSizeLimit(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	breaking, ending, deleting, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	requireSaved(t, breaking, "a callout with no content", pageChild("", "callout")(t, r.writer(t, 860)))
	if verdict := r.service.renderingOf(r.service.srv.GetDoc(r.room)).verdictUnder(pmdoc.ServedSchema()); verdict != verdictOutsideSchema {
		t.Fatalf("the document with the empty callout is %s the schema, want outside", verdict)
	}
	r.requireRefused(t, breaking, other, "4,096 characters", "DOC_TOO_LARGE",
		insertedText(t, r.writer(t, 861), strings.Repeat("x", 4096), nil), [][2]uint64{{861, 0}})
	r.requireRefused(t, ending, other, "the end of the callout and 4,096 characters in one edit", "DOC_TOO_LARGE",
		lastBlockReplacedByText(t, r.writer(t, 862), 4096), [][2]uint64{{862, 0}})
	writer := r.writer(t, 863)
	fragment := writer.GetXmlFragment(fragmentName)
	requireSaved(t, deleting, "the deletion of 11 paragraphs", docspeer.Transact(writer, func(tx *crdt.Transaction) { fragment.Delete(tx, 2, 11) }))
	requireSaved(t, deleting, "the same edit of a shorter text", lastBlockReplacedByText(t, writer, 4096))
	r.requireTextBytes(t, "after the edits", start-11*1001+4096)
}

func TestAnEditThatMakesATextRenderAgainIsHeldToWhatTheTextShows(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, textOfBytes("", 500_000), nil)
	page, ending, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	requireSaved(t, page, "a callout with no content", pageChild("", "callout")(t, r.writer(t, 864)))
	for _, client := range []crdt.ClientID{865, 866} {
		writer := r.writer(t, client)
		paragraph := elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph")
		requireSaved(t, page, "1,000,000 bytes that the text does not show", docspeer.Transact(writer, func(tx *crdt.Transaction) {
			paragraph.SetAttribute(tx, "note", strings.Repeat("n", 1_000_000))
		}))
	}
	r.requireRefused(t, ending, other, "the end of the callout and 1,900,000 characters in one edit", "DOC_TOO_LARGE",
		lastBlockReplacedByText(t, r.writer(t, 867), 1_900_000), [][2]uint64{{867, 0}})
	requireSaved(t, page, "the end of the callout and 500,000 characters in one edit", lastBlockReplacedByText(t, r.writer(t, 868), 500_000))
	r.requireTextBytes(t, "after the edits", 1_000_000)
}

func TestASmallEditThatMakesATextRenderAgainIsSavedNearTheLimit(t *testing.T) {
	t.Parallel()
	const start = 1_048_500
	for _, row := range []struct {
		name  string
		waits bool
	}{{"sent after the edit before it", false}, {"sent before the edit before it", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", start), nil)
			page, sender := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			requireSaved(t, page, "a callout with no content", pageChild("", "callout")(t, r.writer(t, 864)))
			writer := r.writer(t, 865)
			paragraph := elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph")
			hidden := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				paragraph.SetAttribute(tx, "note", strings.Repeat("n", 100_000))
			})
			small := lastBlockReplacedByText(t, writer, 512)
			if row.waits {
				requireWaits(t, sender, "the end of the callout and 512 characters", small)
			}
			requireSaved(t, page, "100,000 bytes that the text does not show", hidden)
			if !row.waits {
				requireSaved(t, sender, "the end of the callout and 512 characters", small)
			}
			r.requireTextBytes(t, "after the edits", start+512)
		})
	}
}

func TestAnEditThatStopsATextFromRenderingIsHeldToTheTextBeforeIt(t *testing.T) {
	t.Parallel()
	const stars = 523_500
	r := storeSizeRoom(t, "> w\n", func(seed *crdt.Doc) {
		run := editedText(t, seed)
		seed.Transact(func(tx *crdt.Transaction) { run.Insert(tx, 0, strings.Repeat("*", stars), nil) })
	})
	if err := r.service.warmLiveDocument(context.Background(), r.room); err != nil {
		t.Fatal(err)
	}
	r.requireTextBytes(t, "before the edits", len("> w\n")+len(`\*`)*stars)
	live, page := r.service.srv.GetDoc(r.room), &struct{ page bool }{true}
	r.service.pageApplies.Store(page, []byte(nil))
	for _, row := range []struct {
		client  crdt.ClientID
		deleted int
		refused bool
	}{{client: 870, refused: true}, {client: 871, deleted: 4096}} {
		writer := r.writer(t, row.client)
		run, quote := editedText(t, writer), elementOfType(t, writer.GetXmlFragment(fragmentName), "blockquote")
		err := crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) {
			run.Delete(tx, 0, row.deleted)
			run.Insert(tx, 0, strings.Repeat("x", 4096), nil)
			quote.InsertElement(tx, quote.Len(), crdt.NewYXmlElement("callout"))
		}), page)
		if (textLimitRefusalIn(err) != nil) != row.refused || err != nil && !row.refused {
			t.Fatalf("4,096 characters in place of %d, with a callout that stops the quote from rendering: %v, want them refused: %t", row.deleted, err, row.refused)
		}
	}
	if verdict := r.service.renderingOf(live).verdictUnder(pmdoc.ServedSchema()); verdict != verdictOutsideSchema {
		t.Fatalf("the document with the empty callout is %s the schema, want outside", verdict)
	}
}

func TestADocumentThatLoadsWithNoRenderingIsHeldToTheSizeOfItsContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		size    int
		refused bool
	}{{"a small document", 10_000, false}, {"a document past the limit", 1_200_000, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := storeSizeRoom(t, textOfBytes("", row.size), func(seed *crdt.Doc) {
				fragment := seed.GetXmlFragment(fragmentName)
				seed.Transact(func(tx *crdt.Transaction) { fragment.InsertElement(tx, fragment.Len(), crdt.NewYXmlElement("callout")) })
			})
			if err := r.service.warmLiveDocument(context.Background(), r.room); err != nil {
				t.Fatal(err)
			}
			live := r.service.srv.GetDoc(r.room)
			if verdict := r.service.renderingOf(live).verdictUnder(pmdoc.ServedSchema()); verdict != verdictOutsideSchema {
				t.Fatalf("the loaded document is %s the schema, want outside", verdict)
			}
			page := &struct{ page bool }{true}
			r.service.pageApplies.Store(page, []byte(nil))
			err := crdt.ApplyUpdateV1(live, insertedText(t, r.writer(t, 870), strings.Repeat("x", 4096), nil), page)
			var refused *crdt.RefusedItemsError
			if errors.As(err, &refused) != row.refused || err != nil && !row.refused {
				t.Fatalf("4,096 characters: %v, want them refused: %t", err, row.refused)
			}
			writer := r.writer(t, 871)
			fragment := writer.GetXmlFragment(fragmentName)
			if err := crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) { fragment.Delete(tx, 1, 1) }), page); err != nil {
				t.Fatalf("a deletion: %v", err)
			}
			run := editedText(t, writer)
			replace := func(from, to int) error {
				return crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) {
					run.Delete(tx, 0, from)
					run.Insert(tx, 0, strings.Repeat("r", to), nil)
				}), page)
			}
			if err := replace(999, 900); err != nil {
				t.Fatalf("900 characters in place of 999: %v", err)
			}
			if err := replace(900, 900); err != nil {
				t.Fatalf("900 characters in place of 900: %v", err)
			}
			if err := replace(900, 901); errors.As(err, &refused) != row.refused || err != nil && !row.refused {
				t.Fatalf("901 characters in place of 900: %v, want them refused: %t", err, row.refused)
			}
		})
	}
}

func TestAWaitingPageEditThatPassesTheSizeLimitIsRefusedWhenItLands(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	for _, row := range []struct {
		name        string
		predecessor func(*crdt.Doc) []byte
		waiting     func(*testing.T, *crdt.Doc) []byte
		grown       int
	}{
		{
			name: "4,096 characters",
			predecessor: func(d *crdt.Doc) []byte {
				return docspeer.Transact(d, typeParagraph(d, "before"))
			},
			waiting: func(t *testing.T, d *crdt.Doc) []byte { return insertedText(t, d, strings.Repeat("z", 4096), nil) },
			grown:   len("before\n\n"),
		},
		{
			name: "1,100,000 bytes in the root of the marks",
			predecessor: func(d *crdt.Doc) []byte {
				root := d.GetText(marksMapName)
				return docspeer.Transact(d, func(tx *crdt.Transaction) { root.Insert(tx, 0, "x", nil) })
			},
			waiting: func(_ *testing.T, d *crdt.Doc) []byte {
				root := d.GetText(marksMapName)
				return docspeer.Transact(d, func(tx *crdt.Transaction) { root.Insert(tx, 1, strings.Repeat("z", 1_100_000), nil) })
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", start), nil)
			sender, predecessorPage := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			refused := make(chan error, 1)
			r.service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refused <- err }

			first := r.writer(t, 880)
			predecessor := row.predecessor(first)
			waiting := row.waiting(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(first, nil), 881))
			answered := len(sender.statuses)
			sender.sendOwnEdit(waiting)
			sender.awaitAnsweredZero(answered, "the waiting edit")

			requireSaved(t, predecessorPage, "the edit it waits for", predecessor)
			if bytes.Contains(r.state(), []byte("zzzz")) {
				t.Fatal("the waiting edit landed and took the document past the limit")
			}
			if err := testwait.Receive(t, "the waiting edit's stored refusal", refused); err != nil {
				t.Fatal(err)
			}
			r.requireTextBytes(t, "after the refusal", start+row.grown)
			if !sender.readUntilWithin(resyncWait, func() bool { return sender.ended != nil }) {
				t.Fatalf("the sender of the refused edit was still open (statuses %v)", sender.statuses)
			}
			requireSizeClose(t, sender, "the waiting edit", "DOC_TOO_LARGE", [][2]uint64{{881, 0}})

			restarted := sizeRoom{service: newTestServiceOn(t, storetest.SecondProcess(t, r.service.store)), room: r.room}
			restarted.service.settle = time.Hour
			restarted.url = newTestServer(t, restarted.service).URL
			again := restarted.dial(t, currentPageCapabilities)
			again.sendSync(ygsync.EncodeUpdate(waiting))
			again.readUntil("the end of the page that sent the refused edit again", func() bool { return again.ended != nil })
			requireSizeClose(t, again, "the refused edit after a restart", "DOC_TOO_LARGE", [][2]uint64{{881, 0}})
		})
	}
}

func TestTheSizeLimitHoldsNoWriteOfTheServer(t *testing.T) {
	t.Parallel()
	const start, added = 1_047_000, 100_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	elsewhere := r.writer(t, 890)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, r.service.store)), r.room, insertedText(t, elsewhere, strings.Repeat("t", added), nil))
	if _, err := r.service.catchUpRoom(context.Background(), r.service.store.Pool, r.room, r.service.srv.GetDoc(r.room)); err != nil {
		t.Fatal(err)
	}
	r.requireTextBytes(t, "after another process's write", start+added)
	r.requireRefused(t, page, other, "900 characters", "DOC_TOO_LARGE",
		insertedText(t, r.writer(t, 891), strings.Repeat("s", 900), nil), [][2]uint64{{891, 0}})
}

func TestARefusedEditLeavesTheKeptRenderingAsItWas(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	live := r.service.srv.GetDoc(r.room)
	kept := r.service.renderingOf(live)
	read := func() (rendering *layoutRendering, ids []string) {
		live.View(func(*crdt.ApplyView) {
			rendering = kept.rendering
			for _, block := range kept.blocks {
				ids = append(ids, block.id)
			}
		})
		return rendering, ids
	}
	rendering, ids := read()

	writer := r.writer(t, 895)
	paragraph := elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph")
	run := firstPageText(t, paragraph)
	r.requireRefused(t, page, other, "4,096 characters and a new block id", "DOC_TOO_LARGE", docspeer.Transact(writer, func(tx *crdt.Transaction) {
		paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, "refused-id")
		run.Insert(tx, 0, strings.Repeat("x", 4096), nil)
	}), [][2]uint64{{895, 0}})
	if afterRendering, afterIDs := read(); afterRendering != rendering || !reflect.DeepEqual(afterIDs, ids) {
		t.Fatal("the refused edit changed the room's kept rendering or its block ids")
	}

	before, spliced := r.text(t), r.service.renderPaths.noteIncremental.Load()
	requireSaved(t, other, "900 characters after the refusal", insertedText(t, r.writer(t, 896), strings.Repeat("s", 900), nil))
	if got := r.text(t); got != strings.Repeat("s", 900)+before {
		t.Fatal("the next edit did not render on the kept text")
	}
	if got := r.service.renderPaths.noteIncremental.Load(); got != spliced+1 {
		t.Fatalf("the next edit rendered %d blocks' changes on the kept rendering, want 1", got-spliced)
	}
}

func TestAStoredWaitingEditIsJudgedForSizeAsTheRoomJudgesIt(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	state := stateOfText(t, textOfBytes("", start))
	for _, row := range []struct {
		name  string
		text  string
		lands bool
	}{
		{"900 characters", strings.Repeat("s", 900), true},
		{"4,096 characters", strings.Repeat("x", 4096), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			scratch := copyPageDocument(t, state, 900)
			update := insertedText(t, copyPageDocument(t, state, 901), row.text, nil)
			ranges, err := insertedRanges(update)
			if err != nil {
				t.Fatal(err)
			}
			if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{update}, messages: []waitingMessage{{version: 1, ranges: ranges, size: &messageSize{}}}}); err != nil {
				t.Fatal(err)
			}
			if landed := bytes.Contains(crdt.EncodeStateAsUpdateV1(scratch, nil), []byte(row.text)); landed != row.lands {
				t.Fatalf("the waiting edit landed on the stored document: %t, want %t", landed, row.lands)
			}
		})
	}
}

func TestTextInsideAnAttributeIsHeldToTheLimitOfWhatTheTextDoesNotShow(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"note", ""} {
		t.Run(fmt.Sprintf("the attribute %q", key), func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", 10_000), nil)
			page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			writer := r.writer(t, 905)
			fragment := writer.GetXmlFragment(fragmentName)
			paragraph := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				holder := crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(tx, 1, holder)
				holder.SetAttribute(tx, pmdoc.BlockIDAttr, "holder")
			})
			text := writer.StateVector()[905]
			requireSaved(t, page, "an attribute that holds a text", mergedEdits(t, paragraph,
				craftedItem(905, text, typeContent|hasKey, func(e *encoding.Encoder) {
					e.WriteVarUint(0)
					e.WriteVarUint(905)
					e.WriteVarUint(0)
					e.WriteVarString(key)
				}, func(e *encoding.Encoder) { e.WriteUint8(xmlTextType) })))
			filling := craftedItem(905, text+1, stringContent, func(e *encoding.Encoder) {
				e.WriteVarUint(0)
				e.WriteVarUint(905)
				e.WriteVarUint(text)
			}, func(e *encoding.Encoder) { e.WriteVarString(strings.Repeat("h", 1_100_000)) })
			r.requireRefused(t, page, other, "1,100,000 bytes in the text of an attribute", "DOC_TOO_LARGE", filling, [][2]uint64{{905, text + 1}})
		})
	}
}

func TestATypedCharacterCostsTheSizeCheckTheSameInEveryDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		size    int
		renders bool
		blocks  uint64
	}{
		{10_240, true, 0}, {1_047_000, true, 0}, {1_100_000, true, 0},
		{10_240, false, 1}, {1_047_000, false, 1}, {1_100_000, false, 1},
	} {
		t.Run(fmt.Sprintf("%d bytes that render %t", row.size, row.renders), func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", row.size), nil)
			page := r.dial(t, currentPageCapabilities)
			r.requireTextBytes(t, "before the edit", row.size)
			if !row.renders {
				writer := r.writer(t, 909)
				fragment := writer.GetXmlFragment(fragmentName)
				requireSaved(t, page, "a callout with no content", docspeer.Transact(writer, func(tx *crdt.Transaction) {
					callout := crdt.NewYXmlElement("callout")
					fragment.InsertElement(tx, fragment.Len(), callout)
					callout.SetAttribute(tx, pmdoc.BlockIDAttr, "empty")
				}))
				if _, err := r.service.Text(context.Background(), r.room); err == nil {
					t.Fatal("the document with the empty callout renders")
				}
			}
			paths := &r.service.renderPaths
			items, blocks := paths.limitItems.Load(), paths.limitBlocks.Load()
			requireSaved(t, page, "one character", insertedText(t, r.writer(t, 910), "s", nil))
			items, blocks = paths.limitItems.Load()-items, paths.limitBlocks.Load()-blocks
			if items != 1 || blocks != row.blocks {
				t.Fatalf("one character visited %d items and %d blocks, want 1 and %d", items, blocks, row.blocks)
			}
		})
	}
}

func TestAnEditThatCouldPassTheLimitIsMeasuredOnce(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	page := r.dial(t, currentPageCapabilities)
	writer := r.writer(t, 915)
	fragment := writer.GetXmlFragment(fragmentName)
	count := uint64(fragment.Len())
	paths := &r.service.renderPaths
	before := paths.limitBlocks.Load()
	requireSaved(t, page, "a paragraph of 1,999 characters in place of two", docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.Delete(tx, 1, 2)
		insertTypedParagraph(tx, fragment, 1, "joined", strings.Repeat("j", 1999))
	}))
	r.requireTextBytes(t, "after the replacement", start-2*fillerParagraph+2001)
	if got := paths.limitBlocks.Load() - before; got != count {
		t.Fatalf("the edit measured %d blocks, want the %d the document holds after it and its new block once more", got, count-1)
	}
}

func TestMessagesThatLandTogetherAreMeasuredByWhatTheyDelete(t *testing.T) {
	t.Parallel()
	const messages = 40
	for _, row := range []struct {
		name       string
		paragraphs int
		text       string
		most       uint64
	}{
		{"from a paragraph each", messages, "xy", 6 * messages},
		{"from one paragraph", 1, strings.Repeat("xy", messages), 6 * messages},
		{"from one long paragraph", 1, strings.Repeat("xy", 450_000), 2 * messages},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := openSizeRoom(t, textOfBytes("", 100_000), nil)
			page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
			writer := r.writer(t, 1400)
			paragraph := typeParagraph(writer, row.text)
			typed := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				for range row.paragraphs {
					paragraph(tx)
				}
			})
			held := mergedEdits(t, r.state(), typed)
			for index := range messages {
				editor := copyPageDocument(t, held, crdt.ClientID(1500+index))
				edited, at := index, 0
				if row.paragraphs == 1 {
					edited, at = 0, 2*index
				}
				run := editor.GetXmlFragment(fragmentName).Children()[edited].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
				answered := len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(docspeer.Transact(editor, func(tx *crdt.Transaction) {
					run.Delete(tx, at, 1)
					run.Insert(tx, at+1, "z", nil)
				})))
				page.awaitAnsweredZero(answered, "an edit that waits for the text")
			}
			waitForLandedAppends(t, r.service, r.room)
			paths := &r.service.renderPaths
			before, began := paths.limitBlocks.Load(), time.Now()
			requireSaved(t, other, "the text that the edits wait for", typed)
			testwait.Until(t, "every edit in the text", func() (int, bool) {
				landed := strings.Count(r.text(t), "yz")
				return landed, landed == messages
			})
			blocks := paths.limitBlocks.Load() - before
			t.Logf("%d messages landed in %s and measured %d blocks", messages, time.Since(began), blocks)
			if blocks > row.most {
				t.Fatalf("%d messages that landed together measured %d blocks, want at most %d", messages, blocks, row.most)
			}
		})
	}
}

func TestAPasteWhoseMarksTakeItPastTheLimitIsSavedWhereItsTextFits(t *testing.T) {
	t.Parallel()
	const start, paragraphs, characters = 10_000, 900, 1000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	page := r.dial(t, currentPageCapabilities)
	writer := r.writer(t, 920)
	fragment := writer.GetXmlFragment(fragmentName)
	paste := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		for index := range paragraphs {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(tx, 1+index, paragraph)
			paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, fmt.Sprintf("pasted-%d", index))
			run := crdt.NewYXmlText()
			paragraph.InsertText(tx, 0, run)
			run.Insert(tx, 0, strings.Repeat("p", characters), authorMark(fmt.Sprintf("%0300d", index)))
		}
	})
	if len(paste) <= 1<<20 {
		t.Fatalf("the paste is %d bytes, want more than the limit", len(paste))
	}
	requireSaved(t, page, "the paste", paste)
	r.requireTextBytes(t, "after the paste", start+paragraphs*(characters+len("\n\n")))
}

func TestARefusalByAnotherProcessReachesThePageWithItsReason(t *testing.T) {
	t.Parallel()
	size := &textLimitRefusal{text: 1_047_000, inserted: insertedContent{shown: 4096}}
	for _, row := range []struct {
		name, capabilities, reason string
		cause                      error
	}{
		{"for size", currentPageCapabilities, "DOC_TOO_LARGE", size},
		{"for size, to a page of the previous release", previousPageCapabilities, "DOC_UPDATE_REFUSED", size},
		{"for its content", currentPageCapabilities, "DOC_UPDATE_REFUSED", errors.New("membership")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := makeGuardedHistory(t, true)
			database := storetest.Open(t)
			r := sizeRoom{service: newTestServiceOn(t, database), room: createDocument(t, database, "Earlier.")}
			appendUpdates(t, NewPgVersioned(database), r.room, f.base)
			r.service.settle = time.Hour
			r.url = newTestServer(t, r.service).URL
			page := r.dial(t, row.capabilities)
			elsewhere := NewPgVersioned(storetest.SecondProcess(t, database))
			if _, _, err := elsewhere.RefuseGuarded(context.Background(), r.room, []crdt.ID{{Client: f.client, Clock: f.clock}}, row.cause); err != nil {
				t.Fatal(err)
			}
			page.sendSync(ygsync.EncodeUpdate(f.later))
			if !page.readUntilEndWithin(resyncWait) {
				t.Fatalf("the page that sent the refused client's next edit was still open (statuses %v)", page.statuses)
			}
			if closed, framed := page.closeFrame(); !framed || closed.Code != 4413 || closed.Text != row.reason {
				t.Fatalf("the page ended with %v, want the close 4413 %s", page.ended, row.reason)
			}
		})
	}
}

func TestAStoredCopyThatIsJudgedForSizeIsCollected(t *testing.T) {
	t.Parallel()
	state := stateOfText(t, textOfBytes("", 10_000))
	waiting := insertedText(t, copyPageDocument(t, state, 930), "s", nil)
	judged := func() weak.Pointer[crdt.Doc] {
		scratch := newDocumentCopy()
		if err := decodeStoredState(scratch, state); err != nil {
			t.Fatal(err)
		}
		if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{waiting}}); err != nil {
			t.Fatal(err)
		}
		return weak.Make(scratch)
	}()
	for range 10 {
		runtime.GC()
		if judged.Value() == nil {
			return
		}
	}
	t.Fatal("the size check keeps a stored copy that nothing else holds")
}

func attributeNames(declared ...any) []string {
	names := []string{pmdoc.BlockIDAttr, "note"}
	seen := make(map[string]bool)
	for _, attributes := range declared {
		typ := reflect.TypeOf(attributes)
		for index := range typ.NumField() {
			if name := typ.Field(index).Tag.Get("attr"); !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

func markdownIn(doc *crdt.Doc) string {
	fragment := doc.GetXmlFragment(fragmentName)
	var markdown string
	doc.View(func(view *crdt.ApplyView) {
		if tree, err := pmdoc.ReadInView(view, fragment); err == nil {
			markdown, _ = pmdoc.Render(tree)
		}
	})
	return markdown
}

func TestTheSizeCheckCountsAsTextWhatTheRendererWrites(t *testing.T) {
	t.Parallel()
	var schema struct {
		Nodes, Marks []struct{ Name string }
	}
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Nodes) == 0 || len(schema.Marks) == 0 {
		t.Fatal("the schema names no node or no mark")
	}
	probe := strings.Repeat("probe", 40)

	t.Run("marks", func(t *testing.T) {
		t.Parallel()
		state := stateOfText(t, "Some words.\n")
		fields := attributeNames(pmdoc.LinkAttrs{}, pmdoc.StrongAttrs{}, pmdoc.EmphasisAttrs{}, pmdoc.RecordMarkAttrs{}, pmdoc.SuggestionMarkAttrs{})
		marked := func(name, field, value string) (string, int) {
			attributes := map[string]any{"href": "https://example.com", "id": "m1", "by": "user:alice"}
			attributes[field] = value
			doc := copyPageDocument(t, state, 940)
			run := editedText(t, doc)
			doc.Transact(func(tx *crdt.Transaction) { run.Format(tx, 0, 4, crdt.Attributes{name: attributes}) })
			return markdownIn(doc), shownMarkBytes(name, attributes)
		}
		for _, mark := range schema.Marks {
			for _, name := range []string{mark.Name, mark.Name + "--AbCdEf12"} {
				if markdown, counted := marked(name, "id", "m1"); (markdown != "Some words.\n") != (counted > 0) {
					t.Errorf("the mark %q counts %d bytes, and the text with it is %q", name, counted, markdown)
				}
				for _, field := range fields {
					if markdown, counted := marked(name, field, probe); strings.Contains(markdown, probe) != (counted >= len(probe)) {
						t.Errorf("%d bytes in %q of the mark %q count %d, and the text with them is %q", len(probe), field, name, counted, markdown)
					}
				}
			}
		}
	})

	t.Run("attributes", func(t *testing.T) {
		t.Parallel()
		state := stateOfText(t, "# Heading\n\nText[^a] [![alt](https://example.com/a.png)](https://example.com) one\\\ntwo <b>three</b>\n\n> Quote\n\n- item\n\nBetween.\n\n1. one\n\n"+
			"```go\ncode\n```\n\n---\n\n| a |\n| - |\n| b |\n\n[^a]: note\n")
		keys := attributeNames(pmdoc.HeadingAttrs{}, pmdoc.CodeBlockAttrs{}, pmdoc.ImageAttrs{}, pmdoc.HardbreakAttrs{}, pmdoc.HTMLAttrs{},
			pmdoc.BulletListAttrs{}, pmdoc.OrderedListAttrs{}, pmdoc.ListItemAttrs{}, pmdoc.TableCellAttrs{}, pmdoc.FootnoteAttrs{})
		for _, node := range schema.Nodes {
			if node.Name == "doc" || node.Name == "text" || node.Name == "frontmatter" {
				continue
			}
			for _, key := range keys {
				value := probe
				if node.Name == "html" {
					value = "<!-- " + probe + " -->"
				}
				doc := copyPageDocument(t, state, 941)
				element := elementOfType(t, doc.GetXmlFragment(fragmentName), node.Name)
				doc.Transact(func(tx *crdt.Transaction) { element.SetAttribute(tx, key, value) })
				counted := shownAttributeBytes(node.Name, key, value)
				if markdown := markdownIn(doc); strings.Contains(markdown, probe) != (counted >= len(probe)) {
					t.Errorf("%d bytes in %q of the node %q count %d, and the text with them is %q", len(value), key, node.Name, counted, markdown)
				}
			}
		}
	})
}

func TestAPageEditThatCarriesADocumentIsNotSaved(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, textOfBytes("", 10_000), nil)
	for index, row := range []struct {
		name   string
		change func(*testing.T, *crdt.Doc, uint64) []byte
	}{
		{"inside a paragraph", func(t *testing.T, d *crdt.Doc, client uint64) []byte {
			return craftedItemAfter(client, 0, lastTextID(editedText(t, d)), subdocumentContent, writeSubdocument)
		}},
		{"in the root of the marks", func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
			return craftedItemInMarks(client, subdocumentContent, writeSubdocument)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := crdt.ClientID(950 + index)
			update := row.change(t, r.writer(t, client), uint64(client))
			if err := decodeStoredState(r.writer(t, 949), update); err != nil {
				t.Fatalf("the fixture on a document that judges nothing: %v", err)
			}
			page := r.dial(t, currentPageCapabilities)
			waitForLandedAppends(t, r.service, r.room)
			before, rows := r.state(), storedRows(t, r.service.store, r.room)
			answered := len(page.statuses)
			page.sendSync(ygsync.EncodeUpdate(update))
			page.readUntil("the answer to the document", func() bool { return page.ended != nil || len(page.statuses) > answered })
			if len(page.statuses) == answered || page.statuses[answered] != 0 {
				t.Fatalf("the document was answered %v (ended %v), want 0", page.statuses[answered:], page.ended)
			}
			waitForLandedAppends(t, r.service, r.room)
			if !bytes.Equal(before, r.state()) {
				t.Fatal("the document was answered 0 and changed the room")
			}
			requireRowsAsStored(t, r.service.store, r.room, rows)
		})
	}
}

const (
	sizeLimit       = 1_048_576
	emptyParagraphs = 50
	twoLists        = "- one\n- two\n\n* three\n\n"

	emptyCalloutID    = "empty"
	emptyCalloutBytes = len(emptyCalloutID) + len("\n\n")
	addedCalloutBytes = 1 + len(pmdoc.BlockIDAttr) + len(`"`+emptyCalloutID+`"`)
)

func addEmptyParagraphs(tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
	for range emptyParagraphs {
		fragment.InsertElement(tx, 2, crdt.NewYXmlElement("paragraph"))
	}
}

func addEmptyCallout(tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
	callout := crdt.NewYXmlElement("callout")
	fragment.InsertElement(tx, fragment.Len(), callout)
	callout.SetAttribute(tx, pmdoc.BlockIDAttr, emptyCalloutID)
}

func fillerText(t *testing.T, fragment *crdt.YXmlFragment) *crdt.YXmlText {
	t.Helper()
	filler, ok := fragment.Children()[2+emptyParagraphs+5].(*crdt.YXmlElement)
	if !ok {
		t.Fatal("the fixture has no filler paragraph")
	}
	return firstPageText(t, filler)
}

func TestTheSizeLimitIsExactWhetherOrNotADocumentRenders(t *testing.T) {
	t.Parallel()
	const pastHeadroom = sizeLimit + 70_000
	addParagraph := func(characters int) func(*testing.T, *crdt.Transaction, *crdt.YXmlFragment) {
		return func(_ *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
			insertTypedParagraph(tx, fragment, 10, fmt.Sprintf("added-%d", characters), strings.Repeat("x", characters))
		}
	}
	type edit = func(*testing.T, *crdt.Transaction, *crdt.YXmlFragment)
	for _, document := range []struct {
		name          string
		breaks, loads bool
	}{
		{name: "renders"},
		{name: "stopped rendering", breaks: true},
		{name: "loaded without rendering", breaks: true, loads: true},
	} {
		for _, row := range []struct {
			name           string
			size, grows    int
			saved, refused edit
		}{
			{"a paragraph up to the limit", sizeLimit - 2_002, 2_002, addParagraph(2_000), addParagraph(2_001)},
			{"a paragraph in place of two", pastHeadroom, 0,
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fragment.Delete(tx, 100, 2)
					addParagraph(2_000)(t, tx, fragment)
				},
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fragment.Delete(tx, 100, 2)
					addParagraph(2_001)(t, tx, fragment)
				}},
			{"characters in place of an empty paragraph", pastHeadroom, 0,
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fillerText(t, fragment).Insert(tx, 0, "xx", nil)
					fragment.Delete(tx, 5, 1)
				},
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fillerText(t, fragment).Insert(tx, 0, "xxx", nil)
					fragment.Delete(tx, 5, 1)
				}},
			{"an empty paragraph in place of characters", pastHeadroom, 0,
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fillerText(t, fragment).Delete(tx, 0, 2)
					fragment.InsertElement(tx, 5, crdt.NewYXmlElement("paragraph"))
				},
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fillerText(t, fragment).Delete(tx, 0, 1)
					fragment.InsertElement(tx, 5, crdt.NewYXmlElement("paragraph"))
				}},
			{"characters in place of the second of two lists", pastHeadroom, 0,
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fillerText(t, fragment).Insert(tx, 0, strings.Repeat("x", 9), nil)
					fragment.Delete(tx, 1, 1)
				},
				func(t *testing.T, tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
					fillerText(t, fragment).Insert(tx, 0, strings.Repeat("x", 10), nil)
					fragment.Delete(tx, 1, 1)
				}},
		} {
			t.Run(document.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				rendered := row.size
				switch {
				case document.loads:
					rendered -= emptyCalloutBytes
				case document.breaks:
					rendered -= addedCalloutBytes
				}
				r := storeSizeRoom(t, textOfBytes(twoLists, rendered-emptyParagraphs*len("\n\n")), func(seed *crdt.Doc) {
					fragment := seed.GetXmlFragment(fragmentName)
					seed.Transact(func(tx *crdt.Transaction) {
						addEmptyParagraphs(tx, fragment)
						if document.loads {
							addEmptyCallout(tx, fragment)
						}
					})
				})
				if err := r.service.warmLiveDocument(context.Background(), r.room); err != nil {
					t.Fatal(err)
				}
				if !document.loads {
					r.requireTextBytes(t, "before the edits", rendered)
				}
				live := r.service.srv.GetDoc(r.room)
				page, server := &struct{ page bool }{true}, &struct{ page bool }{false}
				r.service.pageApplies.Store(page, []byte(nil))
				apply := func(origin any, client crdt.ClientID, change func(*crdt.Transaction, *crdt.YXmlFragment)) error {
					writer := r.writer(t, client)
					fragment := writer.GetXmlFragment(fragmentName)
					return crdt.ApplyUpdateV1(live, docspeer.Transact(writer, func(tx *crdt.Transaction) { change(tx, fragment) }), origin)
				}
				if document.breaks && !document.loads {
					if err := apply(server, 959, addEmptyCallout); err != nil {
						t.Fatal(err)
					}
				}
				if err := apply(page, 960, func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) { row.refused(t, tx, fragment) }); textLimitRefusalIn(err) == nil {
					t.Fatalf("one character too many: %v, want it refused for its size", err)
				}
				if err := apply(page, 961, func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) { row.saved(t, tx, fragment) }); err != nil {
					t.Fatalf("exactly as many characters as fit: %v", err)
				}
				if !document.breaks {
					r.requireTextBytes(t, "after the saved edit", row.size+row.grows)
				}
			})
		}
	}
}

func TestAStoredCopyJudgesAWaitingEditByTheExactTextBeforeIt(t *testing.T) {
	t.Parallel()
	for _, renders := range []bool{true, false} {
		for characters, lands := range map[int]bool{2_000: true, 2_001: false} {
			t.Run(fmt.Sprintf("%d characters on a document that renders %t", characters, renders), func(t *testing.T) {
				t.Parallel()
				size := sizeLimit - 2_002 - emptyParagraphs*len("\n\n")
				if !renders {
					size -= emptyCalloutBytes
				}
				seed := copyPageDocument(t, stateOfText(t, textOfBytes(twoLists, size)), 970)
				if !renders {
					fragment := seed.GetXmlFragment(fragmentName)
					seed.Transact(func(tx *crdt.Transaction) { addEmptyCallout(tx, fragment) })
				}
				state := crdt.EncodeStateAsUpdateV1(seed, nil)
				first := copyPageDocument(t, state, 971)
				firstFragment := first.GetXmlFragment(fragmentName)
				predecessor := docspeer.Transact(first, func(tx *crdt.Transaction) { addEmptyParagraphs(tx, firstFragment) })
				second := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(first, nil), 972)
				secondFragment := second.GetXmlFragment(fragmentName)
				text := strings.Repeat("x", characters)
				waiting := docspeer.Transact(second, func(tx *crdt.Transaction) { insertTypedParagraph(tx, secondFragment, 10, "waiting", text) })

				scratch := copyPageDocument(t, state, 973)
				ranges, err := insertedRanges(waiting)
				if err != nil {
					t.Fatal(err)
				}
				if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{waiting}, messages: []waitingMessage{{version: 1, ranges: ranges, size: &messageSize{}}}}); err != nil {
					t.Fatal(err)
				}
				if scratch.PendingStats().Guarded == 0 {
					t.Fatal("the edit did not wait for the one before it")
				}
				if err := decodeStoredState(scratch, predecessor); err != nil {
					t.Fatal(err)
				}
				if landed := bytes.Contains(crdt.EncodeStateAsUpdateV1(scratch, nil), []byte(text)); landed != lands {
					t.Fatalf("the waiting edit landed: %t, want %t", landed, lands)
				}
			})
		}
	}
}

func TestATypedEditIsMeasuredByWhatItAddsToTheText(t *testing.T) {
	t.Parallel()
	const start = 1_100_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	writer := r.writer(t, 980)
	fragment := writer.GetXmlFragment(fragmentName)
	run := editedText(t, writer)
	transact := func(change func(*crdt.Transaction)) []byte { return docspeer.Transact(writer, change) }
	requireSaved(t, r.dial(t, currentPageCapabilities), "900 characters beside 500 characters and 200 paragraphs that it takes back", mergedEdits(t,
		transact(func(tx *crdt.Transaction) { run.Insert(tx, 0, strings.Repeat("v", 900), nil) }),
		transact(func(tx *crdt.Transaction) { run.Insert(tx, 0, strings.Repeat("d", 500), nil) }),
		transact(func(tx *crdt.Transaction) { run.Delete(tx, 0, 500) }),
		transact(func(tx *crdt.Transaction) {
			for range 200 {
				fragment.InsertElement(tx, 1, crdt.NewYXmlElement("paragraph"))
			}
		}),
		transact(func(tx *crdt.Transaction) { fragment.Delete(tx, 1, 200) })))
	r.requireTextBytes(t, "after the edit", start+900)
}

func TestAPasteOfManyShortBoldRunsIsNotCountedAsContentTheTextHides(t *testing.T) {
	t.Parallel()
	const paragraphs, runs = 450, 100
	r := openSizeRoom(t, textOfBytes("", 10_000), nil)
	writer := r.writer(t, 985)
	fragment := writer.GetXmlFragment(fragmentName)
	bold, plain := crdt.Attributes{"strong": map[string]any{"marker": "*"}}, crdt.Attributes{"strong": nil}
	requireSaved(t, r.dial(t, currentPageCapabilities), "45,000 bold characters", docspeer.Transact(writer, func(tx *crdt.Transaction) {
		for index := range paragraphs {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(tx, 1, paragraph)
			paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, fmt.Sprintf("bold-%d", index))
			run := crdt.NewYXmlText()
			paragraph.InsertText(tx, 0, run)
			for at := range runs {
				run.Insert(tx, 2*at, "b", bold)
				run.Insert(tx, 2*at+1, " ", plain)
			}
		}
	}))
	if got := strings.Count(r.text(t), "**"); got != 2*paragraphs*runs {
		t.Fatalf("the text holds %d bold delimiters, want %d", got, 2*paragraphs*runs)
	}
}

func TestAPagesLargeWaitingEditDoesNotCostAnotherPageItsSmallOne(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	large, small, predecessorPage := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	refused := make(chan []crdt.ID, 1)
	r.service.afterGuardedRefusal = func(_ string, won []crdt.ID, _ error) { refused <- won }

	first := r.writer(t, 990)
	predecessor := docspeer.Transact(first, typeParagraph(first, "before"))
	state := crdt.EncodeStateAsUpdateV1(first, nil)
	for _, waiting := range []struct {
		page *statusFramePage
		edit []byte
	}{
		{large, insertedText(t, copyPageDocument(t, state, 991), strings.Repeat("z", 4096), nil)},
		{small, insertedText(t, copyPageDocument(t, state, 992), strings.Repeat("s", 900), nil)},
	} {
		answered := len(waiting.page.statuses)
		waiting.page.sendOwnEdit(waiting.edit)
		waiting.page.awaitAnsweredZero(answered, "the waiting edit")
	}

	requireSaved(t, predecessorPage, "the edit both wait for", predecessor)
	if won := testwait.Receive(t, "the large edit's stored refusal", refused); len(won) != 1 || won[0].Client != 991 {
		t.Fatalf("the landing refused %v, want only the client of the large edit", won)
	}
	r.requireTextBytes(t, "after the landing", start+len("before\n\n")+900)
	if text := r.text(t); !strings.Contains(text, strings.Repeat("s", 900)) || strings.Contains(text, "zz") {
		t.Fatal("the landing did not keep the small edit alone")
	}
	waitForLandedAppends(t, r.service, r.room)
	stored, _, err := readRefusedSuffixes(context.Background(), r.service.store.Pool, r.room)
	if _, listed := stored[991]; err != nil || !listed || len(stored) != 1 {
		t.Fatalf("the stored refusals are %v (%v), want only the client of the large edit", stored, err)
	}
	if !large.readUntilWithin(resyncWait, func() bool { return large.ended != nil }) {
		t.Fatalf("the page of the large edit was still open (statuses %v)", large.statuses)
	}
	requireSizeClose(t, large, "the large waiting edit", "DOC_TOO_LARGE", [][2]uint64{{991, 0}})
}

func TestHiddenContentOfSeveralClientsCountsTogether(t *testing.T) {
	t.Parallel()
	const each = 600_000
	marked := func(t *testing.T, state []byte, client crdt.ClientID, letter string) []byte {
		return insertedText(t, copyPageDocument(t, state, client), "s", authorMark(strings.Repeat(letter, each)))
	}
	t.Run("in one message", func(t *testing.T) {
		t.Parallel()
		r := openSizeRoom(t, textOfBytes("", 10_000), nil)
		page, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
		state := r.state()
		r.requireRefused(t, page, other, "two clients' marks", "DOC_TOO_LARGE",
			mergedEdits(t, marked(t, state, 995, "a"), marked(t, state, 996, "b")), [][2]uint64{{995, 0}, {996, 0}})
	})
	t.Run("in one landing", func(t *testing.T) {
		t.Parallel()
		state := stateOfText(t, textOfBytes("", 10_000))
		first := copyPageDocument(t, state, 994)
		predecessor := docspeer.Transact(first, typeParagraph(first, "before"))
		after := crdt.EncodeStateAsUpdateV1(first, nil)
		scratch := copyPageDocument(t, state, 997)
		update := mergedEdits(t, marked(t, after, 995, "a"), marked(t, after, 996, "b"))
		ranges, err := insertedRanges(update)
		if err != nil {
			t.Fatal(err)
		}
		if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{update}, messages: []waitingMessage{{version: 1, ranges: ranges, size: &messageSize{}}}}); err != nil {
			t.Fatal(err)
		}
		if err := decodeStoredState(scratch, predecessor); err != nil {
			t.Fatal(err)
		}
		landed := crdt.EncodeStateAsUpdateV1(scratch, nil)
		a, b := bytes.Contains(landed, []byte(strings.Repeat("a", each))), bytes.Contains(landed, []byte(strings.Repeat("b", each)))
		if a || b {
			t.Fatalf("the marks of the two clients landed: %t and %t, want neither part of the oversized message", a, b)
		}
	})
}
