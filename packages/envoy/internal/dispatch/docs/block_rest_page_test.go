//go:build testhooks

package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	type reading struct {
		xml   string
		state []byte
	}
	send := func(name string, update []byte) reading {
		t.Helper()
		other := read(append(storedUpdatesInOrder(t, s.store, room), update)...)
		page.sendSync(ygsync.EncodeUpdate(update))
		page.readTheAnswers("the answer to " + name)
		if page.ended != nil {
			t.Fatalf("the socket ended (%v) at %s", page.ended, name)
		}
		waitForLandedAppends(t, s, room)
		readings := make(chan reading, 1)
		go func() {
			live := s.srv.GetDoc(room)
			readings <- reading{live.GetXmlFragment(fragmentName).ToXML(), crdt.EncodeStateAsUpdateV1(live, nil)}
		}()
		open := testwait.Receive(t, "a read of the open document after "+name, readings)
		for reader, doc := range map[string]*crdt.Doc{
			"the stored rows before it and the edit": other,
			"the stored rows after it":               read(storedUpdatesInOrder(t, s.store, room)...),
			"the encoded state":                      read(open.state),
		} {
			if want := doc.GetXmlFragment(fragmentName).ToXML(); open.xml != want {
				t.Errorf("after %s the open document holds %s; a reader of %s holds %s", name, open.xml, reader, want)
			}
		}
		return open
	}
	send("a quote with a paragraph", storedOrderHex(t, "0104f1060007010b70726f73656d6972726f72030970617261677261706887f10600030a626c6f636b71756f74650700f10601030970617261677261706881f106020100"))
	send("the rest of a removed block and a paragraph after it", storedOrderHex(t, "0102f1060301010b70726f73656d6972726f720287f10604030970617261677261706800"))
	later := read(send("the removal of the quote", storedOrderHex(t, "0001f106010101")).state)
	send("a paragraph typed after that", docspeer.Transact(later, typeParagraph(later, "later")))
}
