package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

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

func storeSizeRoom(t *testing.T, markdown string, shape func(*crdt.Doc)) sizeRoom {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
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
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(update))
	page.readUntil("the answer to "+what, func() bool { return len(page.statuses) > answered })
	if page.statuses[answered] != 1 {
		t.Fatalf("%s was answered %d, want 1", what, page.statuses[answered])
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
	answered := len(page.statuses)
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
	updates, step2s := other.updates, other.step2s
	other.sendSync(ygsync.EncodeSyncStep1(other.doc))
	other.readUntil("the other page's read of the document", func() bool { return other.step2s > step2s })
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

func mergedEdits(t *testing.T, edits ...[]byte) []byte {
	t.Helper()
	merged, err := mergeUpdates(edits)
	if err != nil {
		t.Fatal(err)
	}
	return merged
}

const (
	binaryContent   = 3
	anyContent      = 8
	documentContent = 9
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

func craftedItemInUnopenedRoot(client uint64, kind byte, content func(*encoding.Encoder)) []byte {
	return craftedItem(client, 0, kind, func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarString("unopened")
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
	const start, large = 1_047_000, 1_100_000
	r := openSizeRoom(t, textOfBytes("```go\ncode\n```\n\n", start), nil)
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
		{name: "a value of 200,000 control characters in a root no page opens", wire: 1 << 20,
			change: func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
				return craftedItemInUnopenedRoot(client, anyContent, func(e *encoding.Encoder) {
					e.WriteVarUint(1)
					e.WriteAny(strings.Repeat("\x01", 200_000))
				})
			}},
		{name: "a document inside a paragraph", wire: 64, change: func(t *testing.T, d *crdt.Doc, client uint64) []byte {
			return craftedItemAfter(client, 0, lastTextID(editedText(t, d)), documentContent, writeSubdocument)
		}},
		{name: "a document in a root no page opens", wire: 64, change: func(_ *testing.T, _ *crdt.Doc, client uint64) []byte {
			return craftedItemInUnopenedRoot(client, documentContent, writeSubdocument)
		}},
		{name: "1,100,000 bytes in a root no page opens", change: func(_ *testing.T, d *crdt.Doc, _ uint64) []byte {
			root := d.GetText("unopened")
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

func TestATextThatDoesNotRenderKeepsItsSizeLimit(t *testing.T) {
	t.Parallel()
	const start = 1_047_000
	r := openSizeRoom(t, textOfBytes("", start), nil)
	breaking, deleting, other := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	requireSaved(t, breaking, "a callout with no content", pageChild("", "callout")(t, r.writer(t, 860)))
	if verdict := schemaVerdict(r.service.renderingOf(r.service.srv.GetDoc(r.room)).verdict.Load()); verdict != verdictOutsideSchema {
		t.Fatalf("the document with the empty callout is %s the schema, want outside", verdict)
	}
	r.requireRefused(t, breaking, other, "4,096 characters", "DOC_TOO_LARGE",
		insertedText(t, r.writer(t, 861), strings.Repeat("x", 4096), nil), [][2]uint64{{861, 0}})
	writer := r.writer(t, 862)
	fragment := writer.GetXmlFragment(fragmentName)
	requireSaved(t, deleting, "a deletion", docspeer.Transact(writer, func(tx *crdt.Transaction) { fragment.Delete(tx, 1, 1) }))
	requireSaved(t, deleting, "900 characters", insertedText(t, writer, strings.Repeat("s", 900), nil))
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
			if verdict := schemaVerdict(r.service.renderingOf(live).verdict.Load()); verdict != verdictOutsideSchema {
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
			name: "1,100,000 bytes in a root no page opens",
			predecessor: func(d *crdt.Doc) []byte {
				root := d.GetText("unopened")
				return docspeer.Transact(d, func(tx *crdt.Transaction) { root.Insert(tx, 0, "x", nil) })
			},
			waiting: func(_ *testing.T, d *crdt.Doc) []byte {
				root := d.GetText("unopened")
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
