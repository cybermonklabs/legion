//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func runAfter(client crdt.ClientID, letters int, after crdt.ID) []byte {
	const anOriginAndText = 0x84
	update := []byte{1, 1}
	update = binary.AppendUvarint(update, uint64(client))
	update = append(update, 0, anOriginAndText)
	update = binary.AppendUvarint(update, uint64(after.Client))
	update = binary.AppendUvarint(update, after.Clock)
	update = binary.AppendUvarint(update, uint64(letters))
	update = append(update, strings.Repeat("z", letters)...)
	return append(update, 0)
}

func TestARefusedEditLeavesTheStoredTextAsItWas(t *testing.T) {
	t.Parallel()
	const words, writer, other = "Acknowledged words.", crdt.ClientID(9001), crdt.ClientID(9002)
	for _, test := range []struct {
		name                  string
		behindABlock, refused bool
	}{
		{name: "the edit waits for a letter", refused: true},
		{name: "the edit waits for a block", behindABlock: true},
	} {
		for _, folded := range []bool{false, true} {
			name := test.name
			if folded {
				name += ", and the rows are folded meanwhile"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, room, first, second, history, _ := openGuardedPageRoom(t, false)
				third := dialWritableStatusFramePage(t, second.serverURL, room)
				third.handshake()
				refusals := make(chan error, 1)
				service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refusals <- err }

				page := copyPageDocument(t, history.base, writer)
				blocks := page.GetXmlFragment(fragmentName)
				paragraph, text := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
				end := blocks.Len()
				first.sendOwnEdit(docspeer.Transact(page, func(tx *crdt.Transaction) {
					blocks.InsertElement(tx, end, paragraph)
					paragraph.InsertText(tx, 0, text)
					text.Insert(tx, 0, words, nil)
					if !test.behindABlock {
						blocks.InsertElement(tx, end+1, crdt.NewYXmlElement("paragraph"))
					}
				}))
				first.readUntil("the answer to the words", func() bool { return len(first.statuses) == 2 })
				if first.statuses[1] != 1 {
					t.Fatalf("the words were answered %d, want 1", first.statuses[1])
				}
				waitForLandedAppends(t, service, room)

				page = copyPageDocument(t, history.base, other)
				blocks = page.GetXmlFragment(fragmentName)
				earlier := firstPageText(t, elementOfType(t, blocks, "paragraph"))
				end, letters := blocks.Len(), earlier.Len()
				missing := docspeer.Transact(page, func(tx *crdt.Transaction) {
					if test.behindABlock {
						blocks.InsertElement(tx, end, crdt.NewYXmlElement("paragraph"))
					} else {
						earlier.Insert(tx, letters, "x", nil)
					}
				})
				held := service.srv.GetDoc(room).StateVector()[writer]
				second.sendSync(ygsync.EncodeUpdate(runAfter(writer, int(held)+1, crdt.ID{Client: other})))
				second.readUntil("the answer to the edit that waits", func() bool { return len(second.statuses) == 2 })
				waitForLandedAppends(t, service, room)
				if folded {
					if result := compactAged(t, service.persistence.pgVersioned(), service.store, room); result.outcome != compactCompacted {
						t.Fatalf("the compaction while the edit waits answered %+v, want the rows folded", result)
					}
				}
				stored, err := loadRoomHistory(t.Context(), service.persistence.pgVersioned(), room)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(stored.Update, []byte(words)) {
					t.Error("the stored document lacks the words while the edit waits")
				}
				third.sendSync(ygsync.EncodeUpdate(missing))
				third.readUntil("the answer to the edit that was missing", func() bool { return len(third.statuses) == 2 })
				if test.refused {
					if err := testwait.Receive(t, "the refusal to be stored", refusals); err != nil {
						t.Fatalf("store the refusal: %v", err)
					}
				}
				waitForLandedAppends(t, service, room)
				if waiting := service.srv.GetDoc(room).PendingStats().Guarded; waiting != 0 {
					t.Fatalf("%d edits still wait", waiting)
				}
				if live := currentLiveMarkdown(t, service, room); !strings.Contains(live, words) {
					t.Errorf("the open document reads %q, want the words in it", live)
				} else if landed := strings.Contains(live, "z"); landed == test.refused {
					t.Errorf("the open document reads %q, want the letter that waited in it: %v", live, !test.refused)
				}
				if left := guardedMarkerCount(t, service.store, room); test.refused && left != 0 {
					t.Errorf("%d marks are left after the refusal, want none", left)
				}
				requireWords(t, service.store, room, words, "once the edit ended")
				if result := compactAged(t, service.persistence.pgVersioned(), service.store, room); result.outcome != compactCompacted {
					t.Errorf("the compaction once the edit ended answered %+v, want the rows folded", result)
				}
				if left := guardedMarkerCount(t, service.store, room); left != 0 {
					t.Errorf("%d marks are left once the rows are folded, and no edit waits", left)
				}
				requireWords(t, service.store, room, words, "once the rows are folded")
			})
		}
	}
}

func TestAFoldLeavesADocumentWithAWaitingPartAsItIs(t *testing.T) {
	t.Parallel()
	const writer, other = crdt.ClientID(74), crdt.ClientID(75)
	for _, test := range []struct {
		name    string
		waiting func(page *crdt.Doc, block *crdt.YXmlElement, letter crdt.ID) []byte
		client  crdt.ClientID
	}{
		{name: "the part sets an attribute that stands", client: writer, waiting: func(page *crdt.Doc, block *crdt.YXmlElement, _ crdt.ID) []byte {
			return docspeer.Transact(page, func(tx *crdt.Transaction) { block.SetAttribute(tx, pmdoc.BlockIDAttr, "another") })
		}},
		{name: "the part follows the first unit of a letter that has two", client: other, waiting: func(_ *crdt.Doc, _ *crdt.YXmlElement, letter crdt.ID) []byte {
			return runAfter(other, 2, letter)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			room := createDocument(t, database, "Earlier.")
			p, f := NewPgVersioned(database), makeGuardedHistory(t, false)
			state, err := mergeUpdates([][]byte{f.base, f.predecessor, f.update})
			if err != nil {
				t.Fatal(err)
			}
			page := copyPageDocument(t, state, writer)
			block := elementOfType(t, page.GetXmlFragment(fragmentName), "requirement")
			text, letter := firstPageText(t, block), crdt.ID{Client: writer}
			written := docspeer.Transact(page, func(tx *crdt.Transaction) { text.Insert(tx, 0, "\U0001F600", nil) })
			appendUpdates(t, p, room, f.base, f.predecessor, f.update, written)
			waiting, err := mergeUpdates([][]byte{written, test.waiting(page, block, letter)})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := p.AppendGuardedUpdate(ctx, room, waiting); err != nil {
				t.Fatalf("store the part that waits: %v", err)
			}
			contentOfState := func(state []byte) documentContent {
				t.Helper()
				doc := newDocumentCopy()
				testcleanup.Add(t, doc.Destroy)
				if err := decodeStoredState(doc, state); err != nil {
					t.Fatal(err)
				}
				content, err := contentOf(doc)
				if err != nil {
					t.Fatal(err)
				}
				return content
			}
			read := func() (standing, joined documentContent) {
				t.Helper()
				loaded, err := loadRoomHistory(ctx, p, room)
				if err != nil {
					t.Fatal(err)
				}
				return contentOfState(loaded.Update), contentOfState(mustGuardedState(t, loaded.Update, loaded.guarded))
			}
			standing, joined := read()
			taken, err := mergeUpdates([][]byte{state, waiting})
			if err != nil {
				t.Fatal(err)
			}
			if standing.differsFrom(contentOfState(taken)) == nil {
				t.Fatal("the part that waits changes nothing, so this test shows nothing")
			}
			if result := compactAged(t, p, database, room); result.outcome != compactCompacted {
				t.Fatalf("the compaction while the part waits answered %+v, want the rows folded", result)
			}
			folded, foldedJoined := read()
			if err := standing.differsFrom(folded); err != nil {
				t.Errorf("the fold changed the document without the part that waits: %v", err)
			}
			if err := joined.differsFrom(foldedJoined); err != nil {
				t.Errorf("the fold changed what the document is once the part lands: %v", err)
			}
			if _, _, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: test.client}}, errors.New("membership")); err != nil {
				t.Fatalf("refuse the part that waits: %v", err)
			}
			refused, _ := read()
			if err := standing.differsFrom(refused); err != nil {
				t.Errorf("the refusal after the fold changed the document: %v", err)
			}
			if left := guardedMarkerCount(t, database, room); left != 0 {
				t.Errorf("%d marks are left after the refusal, want none", left)
			}
		})
	}
}

func requireWords(t *testing.T, database *store.Store, room, words, when string) {
	t.Helper()
	service := newTestServiceOn(t, storetest.SecondProcess(t, database))
	service.settle = time.Hour
	if err := service.warmLiveDocument(context.Background(), room); err != nil {
		t.Fatalf("open the stored document %s: %v", when, err)
	}
	if text := currentLiveMarkdown(t, service, room); !strings.Contains(text, words) {
		t.Errorf("the document that another process opens %s reads %q, want the words in it", when, text)
	}
	if waiting := service.srv.GetDoc(room).PendingStats().Guarded; waiting != 0 {
		t.Errorf("%d edits wait in the document that another process opens %s", waiting, when)
	}
}

type countedType struct {
	crdt.SharedType
	parent crdt.SharedType
	asked  *int
}

func (c *countedType) Parent() crdt.SharedType {
	*c.asked++
	return c.parent
}

func TestTheRootOfEachNestedTypeIsFoundInOneWalk(t *testing.T) {
	t.Parallel()
	const depth = 1000
	asked := 0
	root := &countedType{asked: &asked}
	nested := []crdt.SharedType{root}
	for range depth {
		nested = append(nested, &countedType{parent: nested[len(nested)-1], asked: &asked})
	}
	known := make(map[crdt.SharedType]crdt.SharedType)
	for _, node := range nested {
		if found := rootAbove(known, node); found != root {
			t.Fatalf("the root above a nested type is %v, want the one that has no parent", found)
		}
	}
	if want := len(nested); asked != want {
		t.Errorf("the walks asked for %d parents, want one for each of the %d types", asked, want)
	}
}

func TestALandingAfterALoadKeepsToThePartsThatAPageWrites(t *testing.T) {
	t.Parallel()
	const outside = "outside"
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	persist, history := NewPgVersioned(database), makeGuardedHistory(t, false)
	server := copyPageDocument(t, history.base, 71)
	text := server.GetText(outside)
	stored := docspeer.Transact(server, func(tx *crdt.Transaction) { text.Insert(tx, 0, "stored", nil) })
	page := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(server, nil), 72)
	text = page.GetText(outside)
	letters := text.Len()
	waiting := docspeer.Transact(page, func(tx *crdt.Transaction) { text.Insert(tx, letters, " and more", nil) })
	appendUpdates(t, persist, room, history.base)
	if _, _, err := persist.AppendGuardedUpdate(ctx, room, waiting); err != nil {
		t.Fatalf("store an edit that waits: %v", err)
	}
	appendUpdates(t, persist, room, stored)

	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	refusals := make(chan error, 1)
	service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refusals <- err }
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	if err := testwait.Receive(t, "the refusal to be stored", refusals); err != nil {
		t.Fatalf("store the refusal: %v", err)
	}
	if text := service.srv.GetDoc(room).GetText(outside).ToString(); text != "stored" {
		t.Errorf("the part that no page writes reads %q, want %q", text, "stored")
	}
}

func TestADocumentWithATextInItsMarksOpensAndTakesEdits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	persist, history := NewPgVersioned(database), makeGuardedHistory(t, false)
	writer := crdt.New(crdt.WithClientID(9003))
	testcleanup.Add(t, writer.Destroy)
	text := writer.GetText(marksMapName)
	write := func(words string) []byte {
		end := text.Len()
		return docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, end, words, nil) })
	}
	stored, missing, waiting := write("one"), write(" two"), write(" three")
	appendUpdates(t, persist, room, history.base, stored)
	if _, _, err := persist.AppendGuardedUpdate(ctx, room, waiting); err != nil {
		t.Fatalf("store an edit that waits: %v", err)
	}

	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	server := newTestServer(t, service)
	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	if got := currentLiveMarkdown(t, service, room); got != "Earlier.\n" {
		t.Errorf("the opened document reads %q, want its text", got)
	}
	if waits := service.srv.GetDoc(room).PendingStats().Guarded; waits == 0 {
		t.Error("no edit waits in the opened document")
	}
	page.sendSync(ygsync.EncodeUpdate(missing))
	page.readUntil("the answer to the edit that was missing", func() bool { return len(page.statuses) == 2 })
	if page.statuses[1] != 1 {
		t.Errorf("the edit that was missing was answered %d, want 1", page.statuses[1])
	}
	waitForLandedAppends(t, service, room)
	if waits := service.srv.GetDoc(room).PendingStats().Guarded; waits != 0 {
		t.Errorf("%d edits still wait", waits)
	}
	editAsAgent(t, service, room, replaceWords("Earlier.", "Edited."))
	waitForLandedAppends(t, service, room)
	requireWords(t, database, room, "Edited.", "after the edit")

	loaded, err := loadRoomHistory(ctx, persist, room)
	if err != nil {
		t.Fatal(err)
	}
	reader := crdt.New()
	testcleanup.Add(t, reader.Destroy)
	if err := crdt.ApplyUpdateV1(reader, loaded.Update, nil); err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if got := reader.GetText(marksMapName).ToString(); got != "one two three" {
		t.Errorf("the stored marks hold the text %q, want %q", got, "one two three")
	}
}
