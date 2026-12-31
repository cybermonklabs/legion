//go:build testhooks

package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
)

func TestTheRestOfABlockStandsBesideItsFirstPart(t *testing.T) {
	t.Parallel()
	s, room, page, _, _ := pageCheckRoom(t, "")
	read := func(updates ...[]byte) *crdt.Doc {
		t.Helper()
		doc := newDocumentCopy()
		for _, update := range updates {
			if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
				t.Fatalf("a reader refuses an update: %v", err)
			}
		}
		return doc
	}
	send := func(name string, update []byte) {
		t.Helper()
		other := read(append(storedUpdatesInOrder(t, s.store, room), update)...)
		page.sendSync(ygsync.EncodeUpdate(update))
		page.readTheAnswers("the answer to " + name)
		if page.ended != nil {
			t.Fatalf("the socket ended (%v) at %s", page.ended, name)
		}
		waitForLandedAppends(t, s, room)
		live := s.srv.GetDoc(room)
		got := live.GetXmlFragment(fragmentName).ToXML()
		for reader, doc := range map[string]*crdt.Doc{
			"the stored rows before it and the edit": other,
			"the stored rows after it":               read(storedUpdatesInOrder(t, s.store, room)...),
			"the encoded state":                      read(crdt.EncodeStateAsUpdateV1(live, nil)),
		} {
			if want := doc.GetXmlFragment(fragmentName).ToXML(); got != want {
				t.Errorf("after %s the open document holds %s; a reader of %s holds %s", name, got, reader, want)
			}
		}
	}
	send("a quote with a paragraph", storedOrderHex(t, "0104f1060007010b70726f73656d6972726f72030970617261677261706887f10600030a626c6f636b71756f74650700f10601030970617261677261706881f106020100"))
	send("the rest of a removed block and a paragraph after it", storedOrderHex(t, "0102f1060301010b70726f73656d6972726f720287f10604030970617261677261706800"))
	send("the removal of the quote", storedOrderHex(t, "0001f106010101"))
	later := read(crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil))
	send("a paragraph typed after that", docspeer.Transact(later, typeParagraph(later, "later")))
}
